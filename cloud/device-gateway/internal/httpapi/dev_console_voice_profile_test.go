package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"device-gateway/internal/config"
	"device-gateway/internal/observability"
)

func TestDevConsoleVoiceProfileRequiresSignedSession(t *testing.T) {
	_, httpServer := newDevConsoleTestServer(t)

	response, err := http.Get(httpServer.URL + devConsoleVoiceProfilePath)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("voice profile without session status=%d body=%s", response.StatusCode, body)
	}
	if response.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control=%q, want no-store", response.Header.Get("Cache-Control"))
	}
}

func TestDevConsoleVoiceProfileProxiesAgentAndFiltersProviderID(t *testing.T) {
	const providerVoiceprintID = "provider-voiceprint-must-not-reach-browser"
	var requestCount atomic.Int64
	speechIdentity := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestCount.Add(1)
		if r.Header.Get(internalTokenHeader) != "test-token" {
			t.Fatalf("internal token=%q", r.Header.Get(internalTokenHeader))
		}
		if r.URL.Path != "/internal/consumer/v1/devices/device-001/voice-profile" {
			t.Fatalf("Agent path=%q", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.Method {
		case http.MethodGet:
			_, _ = w.Write([]byte(`{"device_id":"device-001","voiceprint_id":"` + providerVoiceprintID + `","owner_label":"主人","threshold":0.37,"version":2,"registered":true,"updated_at":"2026-07-22T00:00:00Z","source":"agent-voice-profile"}`))
		case http.MethodDelete:
			_, _ = w.Write([]byte(`{"device_id":"device-001","voiceprint_id":"` + providerVoiceprintID + `","owner_label":"主人","threshold":0.37,"registered":false,"source":"agent-voice-profile"}`))
		default:
			t.Fatalf("Agent method=%s", r.Method)
		}
	}))
	defer speechIdentity.Close()

	_, httpServer := newDevConsoleVoiceProfileTestServer(t, speechIdentity.URL)
	cookie := issueDevConsoleTestCookie(t, httpServer.URL)

	for _, method := range []string{http.MethodGet, http.MethodDelete} {
		request, err := http.NewRequest(method, httpServer.URL+devConsoleVoiceProfilePath, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Origin", httpServer.URL)
		request.AddCookie(cookie)
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		body, readErr := io.ReadAll(response.Body)
		response.Body.Close()
		if readErr != nil {
			t.Fatal(readErr)
		}
		if response.StatusCode != http.StatusOK {
			t.Fatalf("%s voice profile status=%d body=%s", method, response.StatusCode, body)
		}
		if strings.Contains(string(body), providerVoiceprintID) || strings.Contains(string(body), "voiceprint_id") {
			t.Fatalf("%s response exposed provider voiceprint id: %s", method, body)
		}
	}
	if requestCount.Load() != 2 {
		t.Fatalf("Agent request count=%d, want 2", requestCount.Load())
	}
}

func TestDevConsoleVoiceEnrollmentUsesAuthenticatedDeviceIdentity(t *testing.T) {
	const providerVoiceprintID = "provider-enrollment-id"
	var called atomic.Bool
	speechIdentity := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called.Store(true)
		if r.Header.Get(internalTokenHeader) != "test-token" {
			t.Fatalf("internal token=%q", r.Header.Get(internalTokenHeader))
		}
		if r.Method != http.MethodPost || r.URL.Path != "/internal/consumer/v1/devices/device-001/voice-profile/enrollment-sessions" {
			t.Fatalf("unexpected Agent request %s %s", r.Method, r.URL.Path)
		}
		var request map[string]any
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Fatalf("decode Agent request: %v", err)
		}
		if request["device_id"] != nil || request["owner_label"] != "主人" || request["duration_ms"] != float64(5000) {
			t.Fatalf("Agent enrollment request=%#v", request)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"session_id":"vpe-test","device_id":"device-001","status":"succeeded","message":"声纹已录入","voice_profile":{"device_id":"device-001","voiceprint_id":"` + providerVoiceprintID + `","owner_label":"主人","threshold":0.37,"registered":true,"source":"agent-voice-profile"},"created_at":"2026-07-22T00:00:00Z","updated_at":"2026-07-22T00:00:01Z","expires_at":"2026-07-22T00:05:00Z","source":"agent-voice-profile"}`))
	}))
	defer speechIdentity.Close()

	gateway, httpServer := newDevConsoleVoiceProfileTestServer(t, speechIdentity.URL)
	cookie := issueDevConsoleTestCookie(t, httpServer.URL)
	tokenPayload := devConsoleTestTokenPayload(t, gateway, cookie)
	gateway.sessionsMu.Lock()
	gateway.sessions["dev-console-online"] = &Session{
		ID: "dev-console-online", TenantID: config.DefaultTenantID, ProductID: devConsoleProductID,
		DeviceID: devConsoleDeviceID, RobotDeviceID: devConsoleDeviceID, ConnectedAt: time.Now().UTC(),
		devConsoleSessionID: tokenPayload.TokenID,
	}
	gateway.sessionsMu.Unlock()
	t.Cleanup(func() {
		gateway.sessionsMu.Lock()
		delete(gateway.sessions, "dev-console-online")
		gateway.sessionsMu.Unlock()
	})
	request, err := http.NewRequest(http.MethodPost, httpServer.URL+devConsoleVoiceEnrollmentPath, strings.NewReader(`{"owner_label":"主人","threshold":0.37,"duration_ms":5000}`))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Origin", httpServer.URL)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(devConsoleSessionHeader, tokenPayload.TokenID)
	request.AddCookie(cookie)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusAccepted || !called.Load() {
		t.Fatalf("enrollment status=%d called=%t body=%s", response.StatusCode, called.Load(), body)
	}
	if strings.Contains(string(body), providerVoiceprintID) || strings.Contains(string(body), "voiceprint_id") {
		t.Fatalf("enrollment response exposed provider voiceprint id: %s", body)
	}
}

func TestDevConsoleVoiceEnrollmentRejectsCrossOriginRequest(t *testing.T) {
	_, httpServer := newDevConsoleTestServer(t)
	cookie := issueDevConsoleTestCookie(t, httpServer.URL)
	request, err := http.NewRequest(http.MethodPost, httpServer.URL+devConsoleVoiceEnrollmentPath, strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Origin", "https://untrusted.example")
	request.AddCookie(cookie)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusForbidden {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("cross-origin enrollment status=%d body=%s", response.StatusCode, body)
	}
}

func newDevConsoleVoiceProfileTestServer(t *testing.T, speechIdentityURL string) (*Server, *httptest.Server) {
	t.Helper()
	cfg := testConfig()
	cfg.Environment = config.EnvironmentDev
	cfg.DevConsoleEnabled = true
	cfg.Phase6Gateway.SpeechIdentityHTTPURL = speechIdentityURL
	cfg.InternalToken = "test-token"
	gateway := NewServer(cfg, observability.New(io.Discard))
	httpServer := httptest.NewServer(gateway.Routes())
	t.Cleanup(func() {
		httpServer.Close()
		_ = gateway.Close()
	})
	return gateway, httpServer
}

func issueDevConsoleTestCookie(t *testing.T, gatewayURL string) *http.Cookie {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, gatewayURL+devConsoleBasePath+"/api/session", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Origin", gatewayURL)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusCreated || len(response.Cookies()) != 1 {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("issue dev console session status=%d cookies=%d body=%s", response.StatusCode, len(response.Cookies()), body)
	}
	return response.Cookies()[0]
}
