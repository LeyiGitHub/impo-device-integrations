package httpapi

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"device-gateway/internal/config"
	"device-gateway/internal/observability"
	"device-gateway/internal/robot"
)

func TestDevConsoleRouteRequiresDevAndExplicitEnablement(t *testing.T) {
	tests := []struct {
		name        string
		environment string
		enabled     bool
	}{
		{name: "disabled in dev", environment: config.EnvironmentDev, enabled: false},
		{name: "disabled in test", environment: config.EnvironmentTest, enabled: true},
		{name: "disabled in prod", environment: config.EnvironmentProd, enabled: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := testConfig()
			cfg.Environment = test.environment
			cfg.DevConsoleEnabled = test.enabled
			server := NewServer(cfg, observability.New(io.Discard))
			httpServer := httptest.NewServer(server.Routes())
			t.Cleanup(func() {
				httpServer.Close()
				_ = server.Close()
			})

			response, err := http.Get(httpServer.URL + devConsoleBasePath + "/")
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			if response.StatusCode != http.StatusNotFound {
				t.Fatalf("GET dev console status = %d, want 404", response.StatusCode)
			}
		})
	}
}

func TestDevConsoleBootstrapAndStaticPageDoNotExposeSecrets(t *testing.T) {
	_, httpServer := newDevConsoleTestServer(t)

	pageResponse, err := http.Get(httpServer.URL + devConsoleBasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer pageResponse.Body.Close()
	if pageResponse.StatusCode != http.StatusOK || pageResponse.Request.URL.Path != devConsoleBasePath+"/" {
		t.Fatalf("static page status/path = %d %q", pageResponse.StatusCode, pageResponse.Request.URL.Path)
	}

	missingAssetResponse, err := http.Get(httpServer.URL + devConsoleBasePath + "/assets/missing-console-bundle.js")
	if err != nil {
		t.Fatal(err)
	}
	defer missingAssetResponse.Body.Close()
	if missingAssetResponse.StatusCode != http.StatusNotFound {
		t.Fatalf("missing static asset status = %d, want %d", missingAssetResponse.StatusCode, http.StatusNotFound)
	}

	response, err := http.Get(httpServer.URL + devConsoleBasePath + "/api/bootstrap")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("bootstrap status = %d body=%s", response.StatusCode, body)
	}
	for _, secret := range []string{"robot-secret", "token-signing-key", "debug-only-secret"} {
		if strings.Contains(string(body), secret) {
			t.Fatalf("bootstrap exposed secret %q: %s", secret, body)
		}
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatal(err)
	}
	if payload["mode"] != "browser_device" || payload["device_id"] != devConsoleDeviceID {
		t.Fatalf("unexpected bootstrap payload: %+v", payload)
	}
	if payload["voice_profile_endpoint"] != devConsoleVoiceProfilePath || payload["voice_enrollment_endpoint"] != devConsoleVoiceEnrollmentPath {
		t.Fatalf("bootstrap voice profile endpoints are missing: %+v", payload)
	}
	if payload["tts_voices_endpoint"] != devConsoleTTSVoicesPath || payload["tts_voice_endpoint"] != devConsoleTTSVoicePath {
		t.Fatalf("bootstrap TTS voice endpoints are missing: %+v", payload)
	}
	if payload["itoy_viewer_url"] != config.DefaultIToyViewerURL {
		t.Fatalf("bootstrap iToy viewer URL = %q, want %q", payload["itoy_viewer_url"], config.DefaultIToyViewerURL)
	}
	capabilities, _ := payload["capabilities"].([]any)
	foundVoiceprintCapture := false
	foundActionSequence := false
	for _, capability := range capabilities {
		if capability == "voiceprint_enroll_capture" {
			foundVoiceprintCapture = true
		}
		if capability == "build_action_sequence" {
			foundActionSequence = true
		}
	}
	if !foundVoiceprintCapture {
		t.Fatalf("bootstrap capabilities do not advertise voiceprint capture: %+v", capabilities)
	}
	if !foundActionSequence {
		t.Fatalf("bootstrap capabilities do not advertise action sequence: %+v", capabilities)
	}
}

func TestDevConsoleSessionUsesHttpOnlySameSiteCookie(t *testing.T) {
	gateway, httpServer := newDevConsoleTestServer(t)
	request, err := http.NewRequest(http.MethodPost, httpServer.URL+devConsoleBasePath+"/api/session", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Origin", httpServer.URL)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusCreated {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("session status = %d body=%s", response.StatusCode, body)
	}
	var created struct {
		ConsoleSessionID string `json:"console_session_id"`
	}
	if err := json.NewDecoder(response.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	if normalizeDevConsoleSessionID(created.ConsoleSessionID) == "" {
		t.Fatalf("invalid console session selector %q", created.ConsoleSessionID)
	}
	cookies := response.Cookies()
	if len(cookies) != 1 {
		t.Fatalf("Set-Cookie count = %d, want 1", len(cookies))
	}
	cookie := cookies[0]
	if cookie.Name != devConsoleCookieName || cookie.Value == "" || !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || cookie.Path != devConsoleBasePath {
		t.Fatalf("unexpected session cookie: %+v", cookie)
	}
	payload, err := robot.VerifyToken(gateway.config.TokenSigningKey, cookie.Value, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if payload.DeviceID != devConsoleDeviceID || payload.ProductID != devConsoleProductID ||
		payload.RobotDeviceID != devConsoleDeviceID ||
		payload.AgentID != firstNonEmpty(strings.TrimSpace(gateway.config.AgentRuntime.AgentID), config.DefaultAgentID) {
		t.Fatalf("default signed identity = %+v", payload)
	}
}

func TestDevConsoleSessionAcceptsCustomSignedIdentity(t *testing.T) {
	gateway, httpServer := newDevConsoleTestServer(t)
	request, err := http.NewRequest(
		http.MethodPost,
		httpServer.URL+devConsoleBasePath+"/api/session",
		strings.NewReader(`{"device_id":"  browser-alice  ","product_id":" product.alpha ","agent_id":" agent:alice ","voiceprint_mode":"asr_only"}`),
	)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Origin", httpServer.URL)
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusCreated {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("custom session status=%d body=%s", response.StatusCode, body)
	}
	var created struct {
		DeviceID         string `json:"device_id"`
		RobotDeviceID    string `json:"robot_device_id"`
		ProductID        string `json:"product_id"`
		AgentID          string `json:"agent_id"`
		VoiceprintMode   string `json:"voiceprint_mode"`
		ConsoleSessionID string `json:"console_session_id"`
	}
	if err := json.NewDecoder(response.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	if created.DeviceID != "browser-alice" || created.RobotDeviceID != "browser-alice" ||
		created.ProductID != "product.alpha" || created.AgentID != "agent:alice" ||
		created.VoiceprintMode != devConsoleASROnlyMode ||
		normalizeDevConsoleSessionID(created.ConsoleSessionID) == "" {
		t.Fatalf("custom session response=%+v", created)
	}
	cookies := response.Cookies()
	if len(cookies) != 1 || cookies[0].Name != devConsoleSessionCookieName(created.ConsoleSessionID) ||
		!cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteStrictMode {
		t.Fatalf("custom session cookie=%+v", cookies)
	}
	payload, err := robot.VerifyToken(gateway.config.TokenSigningKey, cookies[0].Value, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if payload.TokenID != created.ConsoleSessionID || payload.DeviceID != created.DeviceID ||
		payload.RobotDeviceID != created.DeviceID || payload.ProductID != created.ProductID ||
		payload.AgentID != created.AgentID || payload.SessionKind != "browser-dev-console" || !payload.DisableVoiceprint {
		t.Fatalf("custom signed identity=%+v", payload)
	}

	session := newSessionWithAgentID(
		context.Background(),
		gateway,
		config.Binding{
			TenantID: payload.TenantID, ProductID: payload.ProductID,
			DeviceID: payload.DeviceID, RobotDeviceID: payload.RobotDeviceID,
		},
		nil,
		defaultInteractionParam(),
		httpServer.URL,
		payload.AgentID,
	)
	session.devConsoleSessionID = payload.TokenID
	session.disableVoiceprint = payload.DisableVoiceprint
	gateway.sessionsMu.Lock()
	gateway.sessions[session.ID] = session
	gateway.sessionsMu.Unlock()
	defer func() {
		session.shutdown()
		gateway.sessionsMu.Lock()
		delete(gateway.sessions, session.ID)
		gateway.sessionsMu.Unlock()
	}()

	statusRequest, err := http.NewRequest(http.MethodGet, httpServer.URL+devConsoleBasePath+"/api/status", nil)
	if err != nil {
		t.Fatal(err)
	}
	statusRequest.Header.Set("Origin", httpServer.URL)
	statusRequest.Header.Set(devConsoleSessionHeader, payload.TokenID)
	statusRequest.AddCookie(cookies[0])
	statusResponse, err := http.DefaultClient.Do(statusRequest)
	if err != nil {
		t.Fatal(err)
	}
	var statusPayload struct {
		Device struct {
			DeviceID      string `json:"device_id"`
			RobotDeviceID string `json:"robot_device_id"`
			ProductID     string `json:"product_id"`
			SessionID     string `json:"session_id"`
			Online        bool   `json:"online"`
		} `json:"device"`
	}
	if err := json.NewDecoder(statusResponse.Body).Decode(&statusPayload); err != nil {
		statusResponse.Body.Close()
		t.Fatal(err)
	}
	statusResponse.Body.Close()
	if statusResponse.StatusCode != http.StatusOK || statusPayload.Device.DeviceID != created.DeviceID ||
		statusPayload.Device.RobotDeviceID != created.DeviceID || statusPayload.Device.ProductID != created.ProductID ||
		statusPayload.Device.SessionID != session.ID || !statusPayload.Device.Online {
		t.Fatalf("custom selected status=%d payload=%+v", statusResponse.StatusCode, statusPayload)
	}

	mismatchRequest, err := http.NewRequest(http.MethodGet, httpServer.URL+devConsoleBasePath+"/api/status", nil)
	if err != nil {
		t.Fatal(err)
	}
	mismatchRequest.Header.Set("Origin", httpServer.URL)
	mismatchRequest.Header.Set(devConsoleSessionHeader, "devtab-mismatch")
	mismatchRequest.AddCookie(cookies[0])
	mismatchResponse, err := http.DefaultClient.Do(mismatchRequest)
	if err != nil {
		t.Fatal(err)
	}
	mismatchResponse.Body.Close()
	if mismatchResponse.StatusCode != http.StatusUnauthorized {
		t.Fatalf("mismatched selector status=%d, want 401", mismatchResponse.StatusCode)
	}

	deleteRequest, err := http.NewRequest(http.MethodDelete, httpServer.URL+devConsoleBasePath+"/api/session", nil)
	if err != nil {
		t.Fatal(err)
	}
	deleteRequest.Header.Set("Origin", httpServer.URL)
	deleteRequest.Header.Set(devConsoleSessionHeader, payload.TokenID)
	deleteResponse, err := http.DefaultClient.Do(deleteRequest)
	if err != nil {
		t.Fatal(err)
	}
	deleteResponse.Body.Close()
	deletedCookies := deleteResponse.Cookies()
	if deleteResponse.StatusCode != http.StatusNoContent || len(deletedCookies) != 1 ||
		deletedCookies[0].Name != devConsoleSessionCookieName(payload.TokenID) || deletedCookies[0].MaxAge >= 0 {
		t.Fatalf("session delete status=%d cookies=%+v", deleteResponse.StatusCode, deletedCookies)
	}

	scope := session.agentRuntimeScope()
	if scope.ProductID != created.ProductID || scope.DeviceID != created.DeviceID ||
		scope.SessionID == "" || scope.AgentID != created.AgentID {
		t.Fatalf("custom Agent Runtime scope=%+v", scope)
	}
}

func TestDevConsoleLiveSessionRefreshesCredential(t *testing.T) {
	gateway, httpServer := newDevConsoleTestServer(t)
	payload, cookie := createDevConsoleChatHistorySession(t, gateway, httpServer.URL, "browser-refresh")
	session := newSessionWithAgentID(
		context.Background(),
		gateway,
		config.Binding{
			TenantID: payload.TenantID, ProductID: payload.ProductID,
			DeviceID: payload.DeviceID, RobotDeviceID: payload.RobotDeviceID,
		},
		nil,
		defaultInteractionParam(),
		httpServer.URL,
		payload.AgentID,
	)
	session.devConsoleSessionID = payload.TokenID
	session.disableVoiceprint = payload.DisableVoiceprint
	gateway.sessionsMu.Lock()
	gateway.sessions[session.ID] = session
	gateway.sessionsMu.Unlock()
	t.Cleanup(func() {
		session.shutdown()
		gateway.sessionsMu.Lock()
		delete(gateway.sessions, session.ID)
		gateway.sessionsMu.Unlock()
	})

	request, err := http.NewRequest(http.MethodPost, httpServer.URL+devConsoleSessionRefreshPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Origin", httpServer.URL)
	request.Header.Set(devConsoleSessionHeader, payload.TokenID)
	request.AddCookie(cookie)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("refresh status=%d body=%s", response.StatusCode, body)
	}
	var refreshed struct {
		ConsoleSessionID string `json:"console_session_id"`
		ExpiresAt        string `json:"expires_at"`
	}
	if err := json.NewDecoder(response.Body).Decode(&refreshed); err != nil {
		t.Fatal(err)
	}
	if refreshed.ConsoleSessionID != payload.TokenID || refreshed.ExpiresAt == "" {
		t.Fatalf("refresh response=%+v", refreshed)
	}
	cookies := response.Cookies()
	if len(cookies) != 1 || cookies[0].Name != cookie.Name {
		t.Fatalf("refresh cookies=%+v", cookies)
	}
	refreshedPayload, err := robot.VerifyToken(gateway.config.TokenSigningKey, cookies[0].Value, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if refreshedPayload.TokenID != payload.TokenID || refreshedPayload.DeviceID != payload.DeviceID ||
		refreshedPayload.ProductID != payload.ProductID || refreshedPayload.AgentID != payload.AgentID {
		t.Fatalf("refreshed signed identity=%+v", refreshedPayload)
	}
}

func TestDevConsoleSessionEnsuresConsumerH5Binding(t *testing.T) {
	var sawEnsure bool
	var ensureRequest consumerDevConsoleDeviceEnsureRequest
	consumerServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/internal/gateway/v1/dev-console/devices" {
			t.Fatalf("unexpected consumer request: %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer test-internal-token" {
			t.Fatalf("consumer request Authorization = %q", r.Header.Get("Authorization"))
		}
		sawEnsure = true
		if err := json.NewDecoder(r.Body).Decode(&ensureRequest); err != nil {
			t.Fatalf("decode ensure request: %v", err)
		}
		writeJSON(w, http.StatusOK, consumerDevConsoleDeviceEnsureResponse{
			DeviceID:       ensureRequest.DeviceID,
			UserID:         "consumer-test-user",
			TenantID:       ensureRequest.TenantID,
			ProductID:      ensureRequest.ProductID,
			DeviceCreated:  true,
			BindingCreated: true,
			Bound:          true,
			Source:         "platform-db",
			TemplateDevice: "f17c0a1a5628d2ad",
		})
	}))
	defer consumerServer.Close()

	cfg := testConfig()
	cfg.Environment = config.EnvironmentDev
	cfg.DevConsoleEnabled = true
	cfg.DebugToken = "debug-only-secret"
	cfg.PublicBaseURL = "https://configured-device-origin.example"
	cfg.ConsumerServiceURL = consumerServer.URL
	gateway := NewServer(cfg, observability.New(io.Discard))
	httpServer := httptest.NewServer(gateway.Routes())
	t.Cleanup(func() {
		httpServer.Close()
		_ = gateway.Close()
	})

	request, err := http.NewRequest(
		http.MethodPost,
		httpServer.URL+devConsoleBasePath+"/api/session",
		strings.NewReader(`{"device_id":"debug-auto-001","product_id":"browser-device","agent_id":"agent:dev"}`),
	)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Origin", httpServer.URL)
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusCreated {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("session status=%d body=%s", response.StatusCode, body)
	}
	var created struct {
		DeviceID  string                                 `json:"device_id"`
		H5Binding consumerDevConsoleDeviceEnsureResponse `json:"h5_binding"`
	}
	if err := json.NewDecoder(response.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	if !sawEnsure || ensureRequest.DeviceID != "debug-auto-001" || ensureRequest.ProductID != "browser-device" ||
		ensureRequest.TenantID != "tenant_dev" || ensureRequest.AgentID != "agent:dev" {
		t.Fatalf("ensure request not sent correctly: saw=%v request=%+v", sawEnsure, ensureRequest)
	}
	if created.DeviceID != "debug-auto-001" || !created.H5Binding.Bound || !created.H5Binding.DeviceCreated {
		t.Fatalf("session h5 binding=%+v created=%+v", created.H5Binding, created)
	}
}

func TestDevConsoleSessionRejectsInvalidIdentity(t *testing.T) {
	_, httpServer := newDevConsoleTestServer(t)
	tests := []string{
		`{"device_id":"bad/device"}`,
		`{"product_id":"含中文"}`,
		`{"agent_id":"agent space"}`,
		`{"device_id":"` + strings.Repeat("x", devConsoleIdentityMaxBytes+1) + `"}`,
		`{"unknown":"value"}`,
		`{"device_id":"valid"} {}`,
	}
	for _, body := range tests {
		request, err := http.NewRequest(http.MethodPost, httpServer.URL+devConsoleBasePath+"/api/session", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Origin", httpServer.URL)
		request.Header.Set("Content-Type", "application/json")
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		responseBody, _ := io.ReadAll(response.Body)
		response.Body.Close()
		if response.StatusCode != http.StatusBadRequest || len(response.Cookies()) != 0 {
			t.Fatalf("invalid identity body=%q status=%d cookies=%d response=%s", body, response.StatusCode, len(response.Cookies()), responseBody)
		}
	}
}

func TestDevConsoleSessionsRequireDistinctActiveIdentity(t *testing.T) {
	gateway, httpServer := newDevConsoleTestServer(t)
	binding := gateway.devConsoleBinding()
	first := newSessionWithAgentID(
		context.Background(), gateway, binding, nil, defaultInteractionParam(), httpServer.URL, "agent-one",
	)
	first.devConsoleSessionID = "devtab-first"
	gateway.sessionsMu.Lock()
	gateway.sessions[first.ID] = first
	gateway.sessionsMu.Unlock()
	defer func() {
		first.shutdown()
		gateway.sessionsMu.Lock()
		delete(gateway.sessions, first.ID)
		gateway.sessionsMu.Unlock()
	}()

	post := func(body string) (*http.Response, []byte) {
		t.Helper()
		request, err := http.NewRequest(http.MethodPost, httpServer.URL+devConsoleBasePath+"/api/session", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Origin", httpServer.URL)
		request.Header.Set("Content-Type", "application/json")
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		responseBody, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		return response, responseBody
	}

	conflict, conflictBody := post(`{"device_id":"device-001","product_id":"browser-device","agent_id":"agent-two"}`)
	if conflict.StatusCode != http.StatusConflict || len(conflict.Cookies()) != 0 ||
		!strings.Contains(string(conflictBody), `"error":"dev_console_device_in_use"`) ||
		!strings.Contains(string(conflictBody), "device-001") {
		t.Fatalf("same identity conflict status=%d cookies=%d body=%s", conflict.StatusCode, len(conflict.Cookies()), conflictBody)
	}
	crossProductConflict, crossProductBody := post(`{"device_id":"device-001","product_id":"another-browser-product","agent_id":"agent-two"}`)
	if crossProductConflict.StatusCode != http.StatusConflict || len(crossProductConflict.Cookies()) != 0 ||
		!strings.Contains(string(crossProductBody), `"error":"dev_console_device_in_use"`) {
		t.Fatalf("canonical device conflict status=%d cookies=%d body=%s", crossProductConflict.StatusCode, len(crossProductConflict.Cookies()), crossProductBody)
	}
	parallel, parallelBody := post(`{"device_id":"device-002","product_id":"browser-device","agent_id":"agent-two"}`)
	if parallel.StatusCode != http.StatusCreated || len(parallel.Cookies()) != 1 {
		t.Fatalf("parallel identity status=%d cookies=%d body=%s", parallel.StatusCode, len(parallel.Cookies()), parallelBody)
	}

	conflictingBinding := binding
	conflictingBinding.ProductID = "another-browser-product"
	second := newSessionWithAgentID(
		context.Background(), gateway, conflictingBinding, nil, defaultInteractionParam(), httpServer.URL, "agent-two",
	)
	second.devConsoleSessionID = "devtab-second"
	if gateway.registerSession(second) {
		t.Fatal("atomic registration accepted duplicate developer-console identity")
	}
	second.shutdown()
}

func TestDevConsoleSessionRejectsCrossOriginRequest(t *testing.T) {
	_, httpServer := newDevConsoleTestServer(t)
	request, err := http.NewRequest(http.MethodPost, httpServer.URL+devConsoleBasePath+"/api/session", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Origin", "https://untrusted.example")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusForbidden || len(response.Cookies()) != 0 {
		t.Fatalf("cross-origin session status/cookies = %d/%d, want 403/0", response.StatusCode, len(response.Cookies()))
	}
}

func TestDevConsoleRejectsSecondActiveVirtualDevice(t *testing.T) {
	gateway, httpServer := newDevConsoleTestServer(t)
	binding := gateway.devConsoleBinding()
	first := newSession(context.Background(), gateway, binding, nil, defaultInteractionParam(), httpServer.URL)
	first.devConsoleSessionID = "devtab-first"
	if !gateway.registerSession(first) {
		t.Fatal("first developer console session was rejected")
	}

	second := newSession(context.Background(), gateway, binding, nil, defaultInteractionParam(), httpServer.URL)
	second.devConsoleSessionID = "devtab-second"
	if gateway.registerSession(second) {
		t.Fatal("second developer console session for device-001 was accepted")
	}
	second.shutdown()
	if got := gateway.activeSessions.Load(); got != 1 {
		t.Fatalf("active sessions = %d, want 1", got)
	}

	request, err := http.NewRequest(http.MethodPost, httpServer.URL+devConsoleBasePath+"/api/session", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Origin", httpServer.URL)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusConflict || !strings.Contains(string(body), `"error":"dev_console_device_in_use"`) {
		t.Fatalf("second tab status/body = %d/%s, want 409 device-in-use", response.StatusCode, body)
	}
	if len(response.Cookies()) != 0 {
		t.Fatalf("conflicting tab replaced the shared credential with %d cookies", len(response.Cookies()))
	}
}

func TestDevConsoleCookieUpgradesToGatewaySession(t *testing.T) {
	gateway, httpServer := newDevConsoleTestServer(t)
	response, err := http.Post(
		httpServer.URL+devConsoleBasePath+"/api/session",
		"application/json",
		strings.NewReader(`{"voiceprint_mode":"asr_only"}`),
	)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusCreated || len(response.Cookies()) != 1 {
		response.Body.Close()
		t.Fatalf("session status/cookies = %d/%d", response.StatusCode, len(response.Cookies()))
	}
	var created struct {
		ConsoleSessionID string `json:"console_session_id"`
		VoiceprintMode   string `json:"voiceprint_mode"`
	}
	if err := json.NewDecoder(response.Body).Decode(&created); err != nil {
		response.Body.Close()
		t.Fatal(err)
	}
	response.Body.Close()
	if normalizeDevConsoleSessionID(created.ConsoleSessionID) == "" || created.VoiceprintMode != devConsoleASROnlyMode {
		t.Fatalf("invalid console session selector %q", created.ConsoleSessionID)
	}

	parsed, err := url.Parse(httpServer.URL)
	if err != nil {
		t.Fatal(err)
	}
	connection, err := net.Dial("tcp", parsed.Host)
	if err != nil {
		t.Fatal(err)
	}
	key := base64.StdEncoding.EncodeToString([]byte("dev-console-key!"))
	_, _ = fmt.Fprintf(connection, "GET %s/ws?%s=%s HTTP/1.1\r\n", devConsoleBasePath, devConsoleSessionQuery, url.QueryEscape(created.ConsoleSessionID))
	_, _ = fmt.Fprintf(connection, "Host: %s\r\n", parsed.Host)
	_, _ = fmt.Fprintf(connection, "Origin: %s\r\n", httpServer.URL)
	_, _ = fmt.Fprintf(connection, "Upgrade: websocket\r\n")
	_, _ = fmt.Fprintf(connection, "Connection: Upgrade\r\n")
	_, _ = fmt.Fprintf(connection, "Sec-WebSocket-Key: %s\r\n", key)
	_, _ = fmt.Fprintf(connection, "Sec-WebSocket-Version: 13\r\n")
	_, _ = fmt.Fprintf(connection, "Cookie: %s=%s\r\n\r\n", response.Cookies()[0].Name, response.Cookies()[0].Value)
	reader := bufio.NewReader(connection)
	upgrade, err := http.ReadResponse(reader, &http.Request{Method: http.MethodGet})
	if err != nil {
		_ = connection.Close()
		t.Fatal(err)
	}
	if upgrade.StatusCode != http.StatusSwitchingProtocols {
		_ = connection.Close()
		t.Fatalf("websocket status = %d, want 101", upgrade.StatusCode)
	}
	client := &testWSClient{conn: connection, reader: reader}
	t.Cleanup(client.close)
	expectAction(t, client.readJSON(t), "connected")
	session := gateway.latestSessionForDevice(devConsoleDeviceID)
	gotBaseURL := "<no session>"
	if session != nil {
		gotBaseURL = session.publicBaseURL
	}
	if gotBaseURL != httpServer.URL {
		t.Fatalf("dev console public base URL = %q, want browser origin %q", gotBaseURL, httpServer.URL)
	}
	gotSelector := "<no session>"
	if session != nil {
		gotSelector = session.devConsoleSessionID
	}
	if gotSelector != created.ConsoleSessionID {
		t.Fatalf("Gateway Session selector=%q, want %q", gotSelector, created.ConsoleSessionID)
	}
	if session == nil || !session.disableVoiceprint {
		t.Fatalf("Gateway Session non-voiceprint policy was not frozen: %#v", session)
	}
	if !session.param.PlaybackFeedback || !session.param.PCMStreamPlayback {
		t.Fatalf("Gateway Session did not advertise direct PCM playback: %#v", session.param)
	}
}

func newDevConsoleTestServer(t *testing.T) (*Server, *httptest.Server) {
	t.Helper()
	cfg := testConfig()
	cfg.Environment = config.EnvironmentDev
	cfg.DevConsoleEnabled = true
	cfg.DebugToken = "debug-only-secret"
	cfg.PublicBaseURL = "https://configured-device-origin.example"
	cfg.IToyViewerURL = config.DefaultIToyViewerURL
	server := NewServer(cfg, observability.New(io.Discard))
	httpServer := httptest.NewServer(server.Routes())
	t.Cleanup(func() {
		httpServer.Close()
		_ = server.Close()
	})
	return server, httpServer
}
