package httpapi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
	"device-gateway/internal/agentbridge"
	"device-gateway/internal/audio"
	"device-gateway/internal/command"
	"device-gateway/internal/config"
	"device-gateway/internal/deviceregistry"
	"device-gateway/internal/observability"
	"device-gateway/internal/robot"
	"device-gateway/internal/twin"
)

func TestPublicBaseURLAddsListenerPortWhenHostOmitsIt(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "http://192.168.31.235/v1/websocket", nil)
	request.Host = "192.168.31.235"
	request = request.WithContext(context.WithValue(
		request.Context(),
		http.LocalAddrContextKey,
		&net.TCPAddr{IP: net.IPv4zero, Port: 18080},
	))

	if got, want := publicBaseURL("", request), "http://192.168.31.235:18080"; got != want {
		t.Fatalf("publicBaseURL() = %q, want %q", got, want)
	}
}

func TestPublicBaseURLKeepsExplicitRequestPort(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "http://192.168.31.235:18080/v1/websocket", nil)

	if got, want := publicBaseURL("", request), "http://192.168.31.235:18080"; got != want {
		t.Fatalf("publicBaseURL() = %q, want %q", got, want)
	}
}

func TestRobotTokenChecksumSuccess(t *testing.T) {
	srv := NewServer(testConfig(), observability.New(io.Discard))
	httpServer := httptest.NewServer(srv.Routes())
	defer httpServer.Close()

	curtime := time.Now().Unix()
	body := fmt.Sprintf(`{"productId":"product_dev","deviceId":"robot_dev","curtime":%d,"checksum":"%s"}`,
		curtime,
		robot.ExpectedChecksum("robot-secret", "robot_dev", curtime),
	)
	resp, err := http.Post(httpServer.URL+"/v1/auth/tokens", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	var out struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	payload, err := robot.VerifyToken("token-signing-key", out.Token, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if payload.TenantID != "tenant_dev" || payload.ProductID != "product_dev" || payload.DeviceID != "device_dev" || payload.RobotDeviceID != "robot_dev" {
		t.Fatalf("unexpected trusted token payload: %+v", payload)
	}
}

func TestRobotTokenAcceptsRegisteredDeviceIDWithoutProductOrSecretInDevCompatibilityMode(t *testing.T) {
	binding := config.Binding{
		TenantID:      "tenant_db",
		ProductID:     "product_db",
		DeviceID:      "device_db",
		RobotDeviceID: "robot_db",
	}
	cfg := testConfig()
	cfg.Binding.ProductID = ""
	cfg.AllowInsecureRegisteredDeviceAuth = true
	srv := NewServerWithDependencies(cfg, observability.New(io.Discard), Dependencies{
		DeviceRegistry: testDeviceRegistry{binding: binding},
	})
	httpServer := httptest.NewServer(srv.Routes())
	defer httpServer.Close()

	curtime := time.Now().Unix()
	body := fmt.Sprintf(`{"deviceId":"robot_db","curtime":%d}`, curtime)
	resp, err := http.Post(httpServer.URL+"/v1/auth/tokens", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusOK)
	}
	var out struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	payload, err := robot.VerifyToken("token-signing-key", out.Token, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if payload.ProductID != binding.ProductID {
		t.Fatalf("token product_id = %q, want trusted database product %q", payload.ProductID, binding.ProductID)
	}
}

func TestRobotTokenRegisteredDeviceIDCompatibilityAcceptsMismatchedProduct(t *testing.T) {
	cfg := testConfig()
	cfg.AllowInsecureRegisteredDeviceAuth = true
	srv := NewServer(cfg, observability.New(io.Discard))
	httpServer := httptest.NewServer(srv.Routes())
	defer httpServer.Close()

	curtime := time.Now().Unix()
	body := fmt.Sprintf(`{"productId":"stale-product","deviceId":"robot_dev","curtime":%d,"checksum":"invalid"}`, curtime)
	resp, err := http.Post(httpServer.URL+"/v1/auth/tokens", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusOK)
	}
}

func TestRobotTokenDoesNotBypassProductOrSecretInProduction(t *testing.T) {
	cfg := testConfig()
	cfg.Environment = config.EnvironmentProd
	cfg.AllowInsecureRegisteredDeviceAuth = true
	srv := NewServer(cfg, observability.New(io.Discard))
	httpServer := httptest.NewServer(srv.Routes())
	defer httpServer.Close()

	curtime := time.Now().Unix()
	body := fmt.Sprintf(`{"productId":"stale-product","deviceId":"robot_dev","curtime":%d}`, curtime)
	resp, err := http.Post(httpServer.URL+"/v1/auth/tokens", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusUnauthorized)
	}
}

func TestRegisteredDeviceAuthEnvironmentBoundary(t *testing.T) {
	for _, tc := range []struct {
		name     string
		env      string
		enabled  bool
		deviceID string
		stale    bool
		want     int
	}{
		{"test enabled", "test", true, "robot_dev", false, http.StatusOK},
		{"test disabled", "test", false, "robot_dev", false, http.StatusUnauthorized},
		{"prod enabled", "prod", true, "robot_dev", false, http.StatusUnauthorized},
		{"test unknown device", "test", true, "unknown_device", false, http.StatusUnauthorized},
		{"test stale timestamp", "test", true, "robot_dev", true, http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testConfig()
			cfg.Environment = tc.env
			cfg.AllowInsecureRegisteredDeviceAuth = tc.enabled
			srv := NewServer(cfg, observability.New(io.Discard))
			now := time.Now().Unix()
			if tc.stale {
				now -= 86400
			}
			body := fmt.Sprintf(`{"productId":"product_dev","deviceId":%q,"curtime":%d,"checksum":"invalid"}`, tc.deviceID, now)
			req := httptest.NewRequest(http.MethodPost, "/v1/auth/tokens", strings.NewReader(body))
			rec := httptest.NewRecorder()
			srv.Routes().ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d", rec.Code, tc.want)
			}
		})
	}
}

func TestRobotTokenAutoBindsConsumerDevice(t *testing.T) {
	var received consumerDeviceEnsureRequest
	consumer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/internal/gateway/v1/devices/ensure-binding" {
			t.Errorf("path = %q", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer test-internal-token" {
			t.Errorf("authorization = %q", r.Header.Get("Authorization"))
		}
		if err := json.NewDecoder(r.Body).Decode(&received); err != nil {
			t.Errorf("decode request: %v", err)
		}
		writeJSON(w, http.StatusOK, consumerDeviceEnsureResponse{
			DeviceID:       "device_dev",
			UserID:         "consumer-test-user",
			BindingCreated: true,
			Bound:          true,
			Source:         "device-auth",
		})
	}))
	defer consumer.Close()

	cfg := testConfig()
	cfg.ConsumerServiceURL = consumer.URL
	cfg.AutoBindConsumerDevice = true
	cfg.AgentRuntime.AgentID = "default"
	srv := NewServer(cfg, observability.New(io.Discard))
	httpServer := httptest.NewServer(srv.Routes())
	defer httpServer.Close()

	curtime := time.Now().Unix()
	body := fmt.Sprintf(`{"productId":"product_dev","deviceId":"robot_dev","curtime":%d,"checksum":"%s"}`,
		curtime, robot.ExpectedChecksum("robot-secret", "robot_dev", curtime))
	resp, err := http.Post(httpServer.URL+"/v1/auth/tokens", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusOK)
	}
	if received.DeviceID != "device_dev" || received.ProductID != "product_dev" || received.TenantID != "tenant_dev" || received.AgentID != "default" || received.Source != "device-auth" {
		t.Fatalf("consumer ensure request = %#v", received)
	}
}

func TestRobotTokenAutoBindFailureDoesNotRejectAuthentication(t *testing.T) {
	consumer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "temporarily_unavailable"})
	}))
	defer consumer.Close()

	cfg := testConfig()
	cfg.ConsumerServiceURL = consumer.URL
	cfg.AutoBindConsumerDevice = true
	srv := NewServer(cfg, observability.New(io.Discard))
	httpServer := httptest.NewServer(srv.Routes())
	defer httpServer.Close()

	curtime := time.Now().Unix()
	body := fmt.Sprintf(`{"productId":"product_dev","deviceId":"robot_dev","curtime":%d,"checksum":"%s"}`,
		curtime, robot.ExpectedChecksum("robot-secret", "robot_dev", curtime))
	resp, err := http.Post(httpServer.URL+"/v1/auth/tokens", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want authentication to remain available", resp.StatusCode)
	}
}

func TestRobotTokenUsesDeviceSpecificSecrets(t *testing.T) {
	cfg := testConfig()
	cfg.Binding.Secrets = []string{"device-secret-a", "device-secret-b"}
	srv := NewServer(cfg, observability.New(io.Discard))
	httpServer := httptest.NewServer(srv.Routes())
	defer httpServer.Close()

	requestStatus := func(secret string) int {
		t.Helper()
		curtime := time.Now().Unix()
		body := fmt.Sprintf(`{"productId":"product_dev","deviceId":"robot_dev","curtime":%d,"checksum":"%s"}`,
			curtime, robot.ExpectedChecksum(secret, "robot_dev", curtime))
		resp, err := http.Post(httpServer.URL+"/v1/auth/tokens", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		return resp.StatusCode
	}

	for _, secret := range cfg.Binding.Secrets {
		if status := requestStatus(secret); status != http.StatusOK {
			t.Fatalf("device-specific secret status = %d, want %d", status, http.StatusOK)
		}
	}
	for _, secret := range []string{"legacy-global-secret", "other-device-secret"} {
		if status := requestStatus(secret); status != http.StatusUnauthorized {
			t.Fatalf("unrelated secret status = %d, want %d", status, http.StatusUnauthorized)
		}
	}
}

func TestRobotTokenUsesDatabaseDeviceBinding(t *testing.T) {
	binding := config.Binding{TenantID: "tenant_db", ProductID: "product_db", DeviceID: "device_db", RobotDeviceID: "robot_db", Secrets: []string{"robot-secret"}}
	cfg := testConfig()
	cfg.Binding.ProductID = ""
	srv := NewServerWithDependencies(cfg, observability.New(io.Discard), Dependencies{
		DeviceRegistry: testDeviceRegistry{binding: binding},
	})
	httpServer := httptest.NewServer(srv.Routes())
	defer httpServer.Close()

	curtime := time.Now().Unix()
	body := fmt.Sprintf(`{"productId":"product_db","deviceId":"robot_db","curtime":%d,"checksum":"%s"}`,
		curtime, robot.ExpectedChecksum("robot-secret", "robot_db", curtime))
	resp, err := http.Post(httpServer.URL+"/v1/auth/tokens", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusOK)
	}
	var result struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	payload, err := robot.VerifyToken("token-signing-key", result.Token, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if payload.TenantID != binding.TenantID || payload.ProductID != binding.ProductID || payload.DeviceID != binding.DeviceID || payload.RobotDeviceID != binding.RobotDeviceID {
		t.Fatalf("token payload = %+v, want database binding %+v", payload, binding)
	}
}

func TestRobotTokenDatabaseSecretsTakePrecedence(t *testing.T) {
	binding := config.Binding{
		TenantID:      "tenant_db",
		ProductID:     "product_db",
		DeviceID:      "device_db",
		RobotDeviceID: "robot_db",
		Secrets:       []string{"database-secret"},
	}
	cfg := testConfig()
	cfg.Binding.ProductID = ""
	srv := NewServerWithDependencies(cfg, observability.New(io.Discard), Dependencies{
		DeviceRegistry: testDeviceRegistry{binding: binding},
	})
	httpServer := httptest.NewServer(srv.Routes())
	defer httpServer.Close()

	requestStatus := func(secret string) int {
		t.Helper()
		curtime := time.Now().Unix()
		body := fmt.Sprintf(`{"productId":"product_db","deviceId":"robot_db","curtime":%d,"checksum":"%s"}`,
			curtime, robot.ExpectedChecksum(secret, "robot_db", curtime))
		resp, err := http.Post(httpServer.URL+"/v1/auth/tokens", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		return resp.StatusCode
	}

	if status := requestStatus("database-secret"); status != http.StatusOK {
		t.Fatalf("database secret status = %d, want %d", status, http.StatusOK)
	}
	for _, secret := range []string{"configured-device-secret", "legacy-global-secret"} {
		if status := requestStatus(secret); status != http.StatusUnauthorized {
			t.Fatalf("fallback secret status = %d, want %d", status, http.StatusUnauthorized)
		}
	}
}

func TestRobotTokenAcceptsConfiguredFirmwareProductWithDatabaseBinding(t *testing.T) {
	binding := config.Binding{TenantID: "tenant_db", ProductID: "platform_product", DeviceID: "device_db", RobotDeviceID: "robot_db", Secrets: []string{"robot-secret"}}
	cfg := testConfig()
	cfg.Binding.ProductID = "firmware_product"
	srv := NewServerWithDependencies(cfg, observability.New(io.Discard), Dependencies{
		DeviceRegistry: testDeviceRegistry{binding: binding},
	})
	httpServer := httptest.NewServer(srv.Routes())
	defer httpServer.Close()

	curtime := time.Now().Unix()
	body := fmt.Sprintf(`{"productId":"firmware_product","deviceId":"robot_db","curtime":%d,"checksum":"%s"}`,
		curtime, robot.ExpectedChecksum("robot-secret", "robot_db", curtime))
	resp, err := http.Post(httpServer.URL+"/v1/auth/tokens", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusOK)
	}
	var result struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	payload, err := robot.VerifyToken("token-signing-key", result.Token, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if payload.ProductID != binding.ProductID || payload.DeviceID != binding.DeviceID || payload.RobotDeviceID != binding.RobotDeviceID {
		t.Fatalf("token payload = %+v, want platform binding %+v", payload, binding)
	}
}

func TestEmojiSearchReturnsRobotCompatibleMappedPNG(t *testing.T) {
	srv := NewServer(testConfig(), observability.New(io.Discard))
	handler := srv.Routes()

	request := httptest.NewRequest(http.MethodPost, "http://gateway.example/v1/emoji/search", strings.NewReader(`{"words":"开心"}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+issueTokenForTest(t))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("search status = %d, want %d", response.Code, http.StatusOK)
	}

	var body struct {
		Code int `json:"code"`
		Data struct {
			Results []string `json:"results"`
		} `json:"data"`
	}
	if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body.Code != http.StatusOK || len(body.Data.Results) != 1 {
		t.Fatalf("unexpected robot response: %+v", body)
	}
	if got, want := body.Data.Results[0], "http://gateway.example/v1/emoji/assets/happy.png"; got != want {
		t.Fatalf("result URL = %q, want %q", got, want)
	}

	imageURL, err := url.Parse(body.Data.Results[0])
	if err != nil {
		t.Fatal(err)
	}
	imageRequest := httptest.NewRequest(http.MethodGet, imageURL.String(), nil)
	imageResponse := httptest.NewRecorder()
	handler.ServeHTTP(imageResponse, imageRequest)
	if imageResponse.Code != http.StatusOK {
		t.Fatalf("image status = %d, want %d", imageResponse.Code, http.StatusOK)
	}
	if contentType := imageResponse.Header().Get("Content-Type"); contentType != "image/png" {
		t.Fatalf("content type = %q, want image/png", contentType)
	}
	imageContents := imageResponse.Body.Bytes()
	if got, want := imageResponse.Header().Get("Content-Length"), fmt.Sprint(len(imageContents)); got != want {
		t.Fatalf("content length = %q, want %q", got, want)
	}
	if got, max := len(imageContents), 64<<10; got > max {
		t.Fatalf("image size = %d bytes, want at most %d", got, max)
	}
	decoded, err := png.Decode(bytes.NewReader(imageContents))
	if err != nil {
		t.Fatalf("decode image: %v", err)
	}
	if got := decoded.Bounds().Size(); got.X != emojiOutputWidth || got.Y != emojiOutputHeight {
		t.Fatalf("image size = %v, want %dx%d", got, emojiOutputWidth, emojiOutputHeight)
	}
}

func TestEmojiSearchRejectsInvalidWordsAndMethod(t *testing.T) {
	srv := NewServer(testConfig(), observability.New(io.Discard))

	for _, test := range []struct {
		name   string
		method string
		body   string
		status int
		error  string
	}{
		{name: "empty words", method: http.MethodPost, body: `{"words":" "}`, status: http.StatusBadRequest, error: "invalid_words"},
		{name: "malformed body", method: http.MethodPost, body: `{`, status: http.StatusBadRequest, error: "invalid_words"},
		{name: "method", method: http.MethodGet, status: http.StatusMethodNotAllowed, error: "method_not_allowed"},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(test.method, "/v1/emoji/search", strings.NewReader(test.body))
			request.Header.Set("Authorization", "Bearer "+issueTokenForTest(t))
			response := httptest.NewRecorder()
			srv.Routes().ServeHTTP(response, request)
			if response.Code != test.status {
				t.Fatalf("status = %d, want %d", response.Code, test.status)
			}
			var body map[string]string
			if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			if body["error"] != test.error {
				t.Fatalf("error = %q, want %q", body["error"], test.error)
			}
		})
	}
}

func TestEmojiSearchRequiresValidBearerToken(t *testing.T) {
	srv := NewServer(testConfig(), observability.New(io.Discard))

	for _, test := range []struct {
		name  string
		token string
	}{
		{name: "missing token"},
		{name: "invalid token", token: "not-a-signed-token"},
		{name: "expired token", token: issueExpiredTokenForTest(t)},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/v1/emoji/search", strings.NewReader(`{"words":"开心"}`))
			if test.token != "" {
				request.Header.Set("Authorization", "Bearer "+test.token)
			}
			response := httptest.NewRecorder()
			srv.Routes().ServeHTTP(response, request)

			if response.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want %d", response.Code, http.StatusUnauthorized)
			}
			var body map[string]string
			if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			if body["error"] != "invalid_token" {
				t.Fatalf("error = %q, want %q", body["error"], "invalid_token")
			}
		})
	}
}

func TestEmojiNameForWordsMatchesRobotAliases(t *testing.T) {
	for words, want := range map[string]string{
		"爱心":   "love",
		"伤心":   "sad",
		"笑":    "happy",
		"眯眼":   "squint",
		"生气":   "angry",
		"眨眼":   "blink",
		"开心":   "happy",
		"可爱":   "cute",
		"思索":   "thinking",
		"平和":   "neutral",
		"未知状态": "neutral",
	} {
		if got := emojiNameForWords(words); got != want {
			t.Errorf("emojiNameForWords(%q) = %q, want %q", words, got, want)
		}
	}
}

func TestRobotTokenRejectsProductOrRobotDeviceBindingMismatch(t *testing.T) {
	srv := NewServer(testConfig(), observability.New(io.Discard))
	httpServer := httptest.NewServer(srv.Routes())
	defer httpServer.Close()

	for _, test := range []struct {
		name      string
		productID string
		deviceID  string
	}{
		{name: "product", productID: "different-product", deviceID: "robot_dev"},
		{name: "robot_device", productID: "product_dev", deviceID: "different-device"},
	} {
		t.Run(test.name, func(t *testing.T) {
			curtime := time.Now().Unix()
			body := fmt.Sprintf(`{"productId":"%s","deviceId":"%s","curtime":%d,"checksum":"%s"}`,
				test.productID,
				test.deviceID,
				curtime,
				robot.ExpectedChecksum("robot-secret", test.deviceID, curtime),
			)
			resp, err := http.Post(httpServer.URL+"/v1/auth/tokens", "application/json", strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("expected 401 for binding mismatch, got %d", resp.StatusCode)
			}
		})
	}
}

func TestRobotTokenRejectionLogsBindingDetailsWithoutSecrets(t *testing.T) {
	var logs bytes.Buffer
	srv := NewServer(testConfig(), observability.New(&logs, "info"))
	curtime := time.Now().Unix()
	req := httptest.NewRequest(http.MethodPost, "/v1/auth/tokens", strings.NewReader(fmt.Sprintf(
		`{"productId":"different-product","deviceId":"robot_dev","curtime":%d,"checksum":"%s"}`,
		curtime,
		robot.ExpectedChecksum("robot-secret", "robot_dev", curtime),
	)))
	response := httptest.NewRecorder()

	srv.Routes().ServeHTTP(response, req)

	if response.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", response.Code)
	}
	for _, expected := range []string{
		`"event":"device_gateway.token.rejected"`,
		`"reason":"invalid_device_binding"`,
		`"received_product_id":"different-product"`,
		`"expected_product_id":"product_dev"`,
		`"expected_product_source":"config"`,
		`"platform_product_id":"product_dev"`,
		`"received_robot_device_id":"robot_dev"`,
		`"expected_robot_device_id":"robot_dev"`,
		`"request_curtime_unix":`,
		`"request_curtime_delta_sec":`,
		`"allowed_curtime_skew_sec":60`,
		`"auth_signature_valid_for_id":true`,
	} {
		if !strings.Contains(logs.String(), expected) {
			t.Fatalf("log missing %s: %s", expected, logs.String())
		}
	}
	for _, forbidden := range []string{"robot-secret", "checksum", "token-signing-key"} {
		if strings.Contains(logs.String(), forbidden) {
			t.Fatalf("log leaked sensitive data %q: %s", forbidden, logs.String())
		}
	}
}

func TestRobotTokenUsesVerifiedBindingCacheWhenRegistryIsTemporarilyUnavailable(t *testing.T) {
	binding := config.Binding{
		TenantID: "tenant_db", ProductID: "product_db", DeviceID: "device_db",
		RobotDeviceID: "robot_db", Secrets: []string{"robot-secret"},
	}
	registry := &mutableTestDeviceRegistry{binding: binding}
	cfg := testConfig()
	cfg.Binding.ProductID = ""
	cfg.DeviceRegistry.StaleBindingTTL = time.Minute
	srv := NewServerWithDependencies(cfg, observability.New(io.Discard), Dependencies{DeviceRegistry: registry})
	httpServer := httptest.NewServer(srv.Routes())
	defer httpServer.Close()

	requestStatus := func() int {
		t.Helper()
		curtime := time.Now().Unix()
		body := fmt.Sprintf(`{"productId":"product_db","deviceId":"robot_db","curtime":%d,"checksum":"%s"}`,
			curtime, robot.ExpectedChecksum("robot-secret", "robot_db", curtime))
		response, err := http.Post(httpServer.URL+"/v1/auth/tokens", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		return response.StatusCode
	}

	if status := requestStatus(); status != http.StatusOK {
		t.Fatalf("initial token status = %d, want %d", status, http.StatusOK)
	}
	registry.err = errors.New("platform database timeout")
	if status := requestStatus(); status != http.StatusOK {
		t.Fatalf("cached token status = %d, want %d", status, http.StatusOK)
	}
}

func TestRobotTokenDoesNotUseBindingCacheWhenDeviceIsExplicitlyUnregistered(t *testing.T) {
	binding := config.Binding{
		TenantID: "tenant_db", ProductID: "product_db", DeviceID: "device_db",
		RobotDeviceID: "robot_db", Secrets: []string{"robot-secret"},
	}
	registry := &mutableTestDeviceRegistry{binding: binding}
	cfg := testConfig()
	cfg.Binding.ProductID = ""
	srv := NewServerWithDependencies(cfg, observability.New(io.Discard), Dependencies{DeviceRegistry: registry})
	httpServer := httptest.NewServer(srv.Routes())
	defer httpServer.Close()

	requestStatus := func() int {
		t.Helper()
		curtime := time.Now().Unix()
		body := fmt.Sprintf(`{"productId":"product_db","deviceId":"robot_db","curtime":%d,"checksum":"%s"}`,
			curtime, robot.ExpectedChecksum("robot-secret", "robot_db", curtime))
		response, err := http.Post(httpServer.URL+"/v1/auth/tokens", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		return response.StatusCode
	}

	if status := requestStatus(); status != http.StatusOK {
		t.Fatalf("initial token status = %d, want %d", status, http.StatusOK)
	}
	registry.err = deviceregistry.ErrNotFound
	if status := requestStatus(); status != http.StatusUnauthorized {
		t.Fatalf("unregistered token status = %d, want %d", status, http.StatusUnauthorized)
	}
}

func TestRobotTokenRegistryUnavailableLogsAvailabilityFailure(t *testing.T) {
	var logs bytes.Buffer
	registry := &mutableTestDeviceRegistry{err: errors.New("platform database timeout")}
	srv := NewServerWithDependencies(testConfig(), observability.New(&logs, "info"), Dependencies{DeviceRegistry: registry})
	request := httptest.NewRequest(http.MethodPost, "/v1/auth/tokens", strings.NewReader(
		`{"productId":"product_dev","deviceId":"robot_dev","curtime":1,"checksum":"invalid"}`))
	response := httptest.NewRecorder()

	srv.Routes().ServeHTTP(response, request)

	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusServiceUnavailable)
	}
	if !strings.Contains(logs.String(), `"event":"device_gateway.token.registry_unavailable"`) {
		t.Fatalf("registry availability failure not logged: %s", logs.String())
	}
	if strings.Contains(logs.String(), `"reason":"device_not_registered"`) {
		t.Fatalf("registry availability failure mislabeled as unregistered: %s", logs.String())
	}
}

func TestAgentTurnAttributesApplyConsumerTTSVoice(t *testing.T) {
	consumer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/internal/gateway/v1/devices/device_dev/config" {
			t.Fatalf("unexpected consumer config request: %s %s", r.Method, r.URL.String())
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"device_id":"device_dev",
			"revision":8,
			"tts":{"engine":"VOLC_DOUBAO_TTS","voice_id":"zh_male_wennuanahu_moon_bigtts","speed":1},
			"interaction":{"mode":"half_duplex","followup_idle_seconds":120,"auto_companion_mode_enabled":false}
		}`))
	}))
	defer consumer.Close()

	cfg := testConfig()
	cfg.ConsumerServiceURL = consumer.URL
	srv := NewServer(cfg, observability.New(io.Discard))
	session := newSession(context.Background(), srv, cfg.Binding, nil, robot.InteractionParam{}, "http://gateway.test")

	session.applyInitialConsumerRuntimeConfig()
	attributes := session.agentTurnAttributes(context.Background())

	if attributes["tts_voice_id"] != "zh_male_wennuanahu_moon_bigtts" {
		t.Fatalf("attributes = %#v, want selected TTS voice", attributes)
	}
	if attributes["interaction_mode"] != "half_duplex" ||
		attributes["interaction_continuous"] != "true" ||
		attributes["playback_barge_in_enabled"] != "false" ||
		attributes["auto_companion_mode_enabled"] != "false" ||
		attributes["followup_idle_seconds"] != "120" {
		t.Fatalf("attributes = %#v, want selected interaction config", attributes)
	}
	if !session.currentInteractionContinuous() || session.currentPlaybackBargeInEnabled() {
		t.Fatalf("session interaction continuous=%v barge_in=%v, want half duplex",
			session.currentInteractionContinuous(), session.currentPlaybackBargeInEnabled())
	}
}

func TestConsumerVoiceprintPolicyIsCapturedForTheConnection(t *testing.T) {
	requests := 0
	consumer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		w.Header().Set("Content-Type", "application/json")
		if requests == 1 {
			_, _ = w.Write([]byte(`{
				"device_id":"device_dev",
				"revision":21,
				"interaction":{"mode":"full_duplex","voiceprint_enabled":false,"auto_companion_mode_enabled":true}
			}`))
			return
		}
		// A configuration refresh during a live session must not flip the
		// StartAudioStream policy after the Agent Runtime has been opened.
		_, _ = w.Write([]byte(`{
			"device_id":"device_dev",
			"revision":22,
			"interaction":{"mode":"full_duplex","voiceprint_enabled":true,"auto_companion_mode_enabled":true}
		}`))
	}))
	defer consumer.Close()

	cfg := testConfig()
	cfg.ConsumerServiceURL = consumer.URL
	srv := NewServer(cfg, observability.New(io.Discard))
	defer srv.Close()
	session := newSession(context.Background(), srv, cfg.Binding, nil, robot.InteractionParam{}, "http://gateway.test")

	session.applyInitialConsumerRuntimeConfig()
	if session.voiceprintEnabledForSession() {
		t.Fatal("voiceprint policy = enabled, want disabled from Consumer configuration")
	}
	if !session.agentRuntimeScope().DisableVoiceprint {
		t.Fatal("Agent Runtime scope did not disable voiceprint")
	}
	// An explicit runtime refresh may update non-identity settings, but cannot
	// change the audio policy that was captured for this connection.
	session.applyConsumerRuntimeConfig(context.Background(), nil)
	if session.voiceprintEnabledForSession() {
		t.Fatal("runtime refresh changed the connection voiceprint policy")
	}
	attributes := session.agentTurnAttributes(context.Background())
	if attributes["gateway_voiceprint_enabled"] != "false" || attributes["auto_companion_mode_enabled"] != "false" {
		t.Fatalf("attributes = %#v, want ASR-only policy and no automatic companion mode", attributes)
	}
	if requests != 2 {
		t.Fatalf("consumer requests = %d, want initial policy fetch plus explicit runtime refresh", requests)
	}
}

func TestAgentTurnAttributesPreferDevConsoleTTSVoice(t *testing.T) {
	consumer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"device_id":"device_dev",
			"revision":9,
			"tts":{"engine":"VOLC_DOUBAO_TTS","voice_id":"configured-voice","speed":1}
		}`))
	}))
	defer consumer.Close()

	cfg := testConfig()
	cfg.ConsumerServiceURL = consumer.URL
	srv := NewServer(cfg, observability.New(io.Discard))
	session := newSession(context.Background(), srv, cfg.Binding, nil, robot.InteractionParam{}, "http://gateway.test")
	session.setDevConsoleTTSVoice("session-voice")

	session.applyInitialConsumerRuntimeConfig()
	attributes := session.agentTurnAttributes(context.Background())
	if attributes["tts_voice_id"] != "session-voice" {
		t.Fatalf("attributes=%#v, want development session voice override", attributes)
	}
}

func TestConsumerRuntimeConfigAppliesWithoutAgentAttributes(t *testing.T) {
	consumer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/internal/gateway/v1/devices/device_dev/config" {
			t.Fatalf("unexpected consumer config request: %s %s", r.Method, r.URL.String())
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"device_id":"device_dev",
			"revision":9,
			"tts":{"engine":"VOLC_DOUBAO_TTS","voice_id":"zh_male_wennuanahu_moon_bigtts","speed":1},
			"interaction":{"mode":"full_duplex","followup_idle_seconds":45}
		}`))
	}))
	defer consumer.Close()

	cfg := testConfig()
	cfg.ConsumerServiceURL = consumer.URL
	srv := NewServer(cfg, observability.New(io.Discard))
	session := newSession(context.Background(), srv, cfg.Binding, nil, robot.InteractionParam{}, "http://gateway.test")

	session.applyConsumerRuntimeConfig(context.Background(), nil)

	if !session.currentInteractionContinuous() || !session.currentPlaybackBargeInEnabled() {
		t.Fatalf("session interaction continuous=%v barge_in=%v, want full duplex",
			session.currentInteractionContinuous(), session.currentPlaybackBargeInEnabled())
	}
	if got := session.followupIdleTimeout(); got != 45*time.Second {
		t.Fatalf("followup idle timeout = %s, want 45s", got)
	}
}

func TestTTSVoiceIDForRuntimeSkipsUnsupportedEngine(t *testing.T) {
	got := ttsVoiceIDForRuntime(consumerRuntimeTTSConfig{Engine: "EDGE_TTS", VoiceID: "zh-CN-XiaoxiaoNeural"})
	if got != "" {
		t.Fatalf("voice id = %q, want unsupported engine to fall back", got)
	}
}

func TestFirmwareInteractionModeMapsPlatformModes(t *testing.T) {
	tests := []struct {
		mode       string
		wantV2     string
		wantLegacy string
		ok         bool
	}{
		{mode: "full_duplex", wantV2: "duplex", wantLegacy: "full_duplex", ok: true},
		{mode: "half_duplex", wantV2: "duplex_no_interrupt", wantLegacy: "full_duplex", ok: true},
		{mode: "simplex", wantV2: "single", wantLegacy: "single", ok: true},
		{mode: "", ok: false},
	}
	for _, test := range tests {
		t.Run(test.mode, func(t *testing.T) {
			gotV2, okV2 := firmwareInteractionModeV2(test.mode)
			gotLegacy, okLegacy := firmwareInteractionModeLegacy(test.mode)
			if gotV2 != test.wantV2 || okV2 != test.ok {
				t.Fatalf("firmwareInteractionModeV2(%q) = (%q, %v), want (%q, %v)",
					test.mode, gotV2, okV2, test.wantV2, test.ok)
			}
			if gotLegacy != test.wantLegacy || okLegacy != test.ok {
				t.Fatalf("firmwareInteractionModeLegacy(%q) = (%q, %v), want (%q, %v)",
					test.mode, gotLegacy, okLegacy, test.wantLegacy, test.ok)
			}
		})
	}
}

func TestDeviceInteractionConfigSyncsModeAndFollowupTimeout(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	client := dialRobotWS(t, httpServer.URL, issueTokenForTest(t))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")

	session := srv.latestSession("tenant_dev", "device_dev")
	if session == nil {
		t.Fatal("expected active session")
	}
	session.applyDeviceInteractionConfigAsync(normalizedConsumerInteractionConfig{
		Mode:                "half_duplex",
		FollowupIdleSeconds: 15,
	})

	initialize := client.readJSON(t)["data"].(map[string]any)
	if initialize["method"] != "initialize" {
		t.Fatalf("expected MCP initialize, got %+v", initialize)
	}
	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"initialize","result":{}}`, initialize["id"]))
	list := client.readJSON(t)["data"].(map[string]any)
	if list["method"] != "tools/list" {
		t.Fatalf("expected MCP tools/list, got %+v", list)
	}
	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"tools/list","result":{"tools":[{"name":"ls.built_in.switch_full_duplex_v2"},{"name":"ls.built_in.set_interaction_config"}]}}`, list["id"]))

	modeCall := client.readJSON(t)["data"].(map[string]any)
	modeParams := modeCall["params"].(map[string]any)
	if modeCall["method"] != "tools/call" || modeParams["name"] != "ls.built_in.switch_full_duplex_v2" ||
		modeParams["arguments"].(map[string]any)["mode"] != "duplex_no_interrupt" {
		t.Fatalf("expected half-duplex mode MCP call, got %+v", modeCall)
	}
	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"tools/call","result":{"content":"ok","tool":"ls.built_in.switch_full_duplex_v2"}}`, modeCall["id"]))

	timeoutCall := client.readJSON(t)["data"].(map[string]any)
	timeoutParams := timeoutCall["params"].(map[string]any)
	if timeoutCall["method"] != "tools/call" || timeoutParams["name"] != "ls.built_in.set_interaction_config" ||
		timeoutParams["arguments"].(map[string]any)["idle_exit_timeout_ms"] != float64(15000) {
		t.Fatalf("expected followup timeout MCP call, got %+v", timeoutCall)
	}
	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"tools/call","result":{"content":"ok","tool":"ls.built_in.set_interaction_config"}}`, timeoutCall["id"]))

	eventually(t, func() bool {
		session.mu.Lock()
		defer session.mu.Unlock()
		return session.deviceInteractionModeSynced == "half_duplex:15"
	})
}

func TestFollowupIdleTimeoutFinishesContinuousSession(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	client := dialRobotWS(t, httpServer.URL, issueTokenForTest(t))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")

	session := srv.latestSession("tenant_dev", "device_dev")
	if session == nil {
		t.Fatal("expected active session")
	}
	session.mu.Lock()
	session.interactionKnown = true
	session.interactionContinuous = true
	session.interactionMode = "full_duplex"
	session.interactionRuntimeConfigured = true
	session.followupIdleSeconds = 1
	session.currentCID = "cid-followup"
	session.currentRID = "rid-followup"
	session.mu.Unlock()
	session.finishOrRearmAgentAudio("test_followup_idle")

	if err := client.conn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	result := client.readJSON(t)
	expectAction(t, result, "finish")
	if result["cid"] != "cid-followup" || result["rid"] != "rid-followup" {
		t.Fatalf("finish frame = %+v", result)
	}
}

func TestAccessLogCompletesWithRequestContext(t *testing.T) {
	var logs bytes.Buffer
	srv := NewServer(testConfig(), observability.New(&logs, "info"))
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	req.Header.Set("X-Request-ID", "request-1")
	req.Header.Set("X-Trace-ID", "trace-1")
	req.Header.Set("Authorization", "Bearer should-not-appear")
	response := httptest.NewRecorder()

	srv.Routes().ServeHTTP(response, req)

	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusOK)
	}
	if got := response.Header().Get("X-Request-ID"); got != "request-1" {
		t.Fatalf("X-Request-ID = %q", got)
	}
	if got := response.Header().Get("X-Trace-ID"); got != "trace-1" {
		t.Fatalf("X-Trace-ID = %q", got)
	}
	if strings.Contains(logs.String(), "should-not-appear") {
		t.Fatalf("authorization leaked into access log: %s", logs.String())
	}

	var record map[string]any
	if err := json.Unmarshal(logs.Bytes(), &record); err != nil {
		t.Fatal(err)
	}
	if record["event"] != "http.request.complete" || record["request_id"] != "request-1" || record["trace_id"] != "trace-1" {
		t.Fatalf("unexpected access log: %+v", record)
	}
}

func TestMetricsIncludesAgentRuntimeResilience(t *testing.T) {
	runtime := metricAgentRuntime{snapshot: agentbridge.MetricsSnapshot{
		OpenAttempts: 4, OpenSuccesses: 2, OpenFailures: 2, OpenRetries: 1,
		CircuitOpenRejections: 3, StreamFailures: 5, CommandFailures: 6, CircuitOpen: true,
	}}
	srv := NewServerWithDependencies(testConfig(), observability.New(io.Discard), Dependencies{AgentRuntime: runtime})
	request := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	response := httptest.NewRecorder()

	srv.Routes().ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("metrics status = %d, want %d", response.Code, http.StatusOK)
	}
	for _, line := range []string{
		"device_gateway_agent_runtime_open_attempts_total 4",
		"device_gateway_agent_runtime_open_successes_total 2",
		"device_gateway_agent_runtime_open_failures_total 2",
		"device_gateway_agent_runtime_open_retries_total 1",
		"device_gateway_agent_runtime_circuit_open_rejections_total 3",
		"device_gateway_agent_runtime_stream_failures_total 5",
		"device_gateway_agent_runtime_command_failures_total 6",
		"device_gateway_agent_runtime_circuit_open 1",
	} {
		if !strings.Contains(response.Body.String(), line) {
			t.Fatalf("metrics missing %q:\n%s", line, response.Body.String())
		}
	}
}

func TestRobotTokenChecksumFailure(t *testing.T) {
	srv := NewServer(testConfig(), observability.New(io.Discard))
	httpServer := httptest.NewServer(srv.Routes())
	defer httpServer.Close()

	curtime := time.Now().Unix()
	resp, err := http.Post(httpServer.URL+"/v1/auth/tokens", "application/json", strings.NewReader(fmt.Sprintf(
		`{"productId":"product_dev","deviceId":"robot_dev","curtime":%d,"checksum":"bad"}`,
		curtime,
	)))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", resp.StatusCode)
	}
}

func TestTokenCurtimeSkewRejected(t *testing.T) {
	srv := NewServer(testConfig(), observability.New(io.Discard))
	httpServer := httptest.NewServer(srv.Routes())
	defer httpServer.Close()

	curtime := time.Now().Add(-time.Hour).Unix()
	resp, err := http.Post(httpServer.URL+"/v1/auth/tokens", "application/json", strings.NewReader(fmt.Sprintf(
		`{"productId":"product_dev","deviceId":"robot_dev","curtime":%d,"checksum":"%s"}`,
		curtime,
		robot.ExpectedChecksum("robot-secret", "robot_dev", curtime),
	)))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", resp.StatusCode)
	}
}

func TestInteractionParamBase64Parse(t *testing.T) {
	tests := []struct {
		name                 string
		payload              string
		interactionType      string
		asrRejectionFeedback bool
		playbackFeedback     bool
		voiceStateSnapshot   bool
	}{
		{name: "legacy string mcp", payload: `{"scene":"main","type":"fullduplex","mcp":"true"}`, interactionType: "fullduplex"},
		{name: "official bool mcp", payload: `{"scene":"main","mcp":true,"tool_protocol_version":"v2","type":"fullduplex","firmware_info":{"type":"arcs-mini","version":"2.5.1"}}`, interactionType: "fullduplex"},
		{name: "simulator rejection feedback", payload: `{"scene":"main","mcp":true,"asr_rejection_feedback":true}`, asrRejectionFeedback: true},
		{name: "firmware playback feedback", payload: `{"scene":"main","mcp":true,"playback_feedback":true}`, playbackFeedback: true},
		{name: "firmware state projection", payload: `{"scene":"main","mcp":true,"voice_state_snapshot":true}`, voiceStateSnapshot: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			encoded := base64.StdEncoding.EncodeToString([]byte(tt.payload))
			param, err := robot.DecodeInteractionParam(encoded)
			if err != nil {
				t.Fatal(err)
			}
			if param.Scene != "main" || param.Type != tt.interactionType || param.MCP != "true" {
				t.Fatalf("unexpected param: %+v", param)
			}
			if param.ASRRejectionFeedback != tt.asrRejectionFeedback {
				t.Fatalf("ASR rejection feedback capability was not decoded: %+v", param)
			}
			if param.PlaybackFeedback != tt.playbackFeedback {
				t.Fatalf("playback feedback capability was not decoded: %+v", param)
			}
			if param.VoiceStateSnapshot != tt.voiceStateSnapshot {
				t.Fatalf("voice state snapshot capability was not decoded: %+v", param)
			}
		})
	}
}

func TestAIUIFrameFormats(t *testing.T) {
	tests := []struct {
		name   string
		frame  map[string]any
		action string
	}{
		{"connected", robot.ConnectedFrame(), "connected"},
		{"voice state", robot.VoiceStateFrame(map[string]any{"state_version": uint64(7)}), "voice_state"},
		{"started", robot.StartedFrame("cid-1", "1001", ""), "started"},
		{"finish", robot.FinishFrame("cid-1", "1001"), "finish"},
		{"error", robot.ErrorFrame("401", "invalid token"), "error"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw, err := json.Marshal(tt.frame)
			if err != nil {
				t.Fatal(err)
			}
			var got map[string]any
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			if got["action"] != tt.action {
				t.Fatalf("expected action %q, got %+v", tt.action, got)
			}
		})
	}
}

func TestEventPayloadIdentityCleaning(t *testing.T) {
	event := robot.BuildEventRecord(robot.HostData{
		Type: "EVENT_MCP",
		Msg:  `{"tool_name":"audio_speaker_set_volume","tenant_id":"spoof","device_id":"spoof","params":[{"name":"volume","value":60}]}`,
	}, time.Now())
	if event.TypedPayload["tenant_id"] != nil || event.TypedPayload["device_id"] != nil {
		t.Fatalf("identity fields leaked: %+v", event.TypedPayload)
	}
	if event.TypedPayload["tool_name"] != "audio_speaker_set_volume" {
		t.Fatalf("expected safe MCP fields, got %+v", event.TypedPayload)
	}
	rawMsg := event.RawPayload["msg"].(map[string]any)
	if rawMsg["tenant_id"] != nil || rawMsg["device_id"] != nil {
		t.Fatalf("raw msg identity fields leaked: %+v", rawMsg)
	}
}

func TestEventIMGRedaction(t *testing.T) {
	event := robot.BuildEventRecord(robot.HostData{
		Type: "EVENT_IMG",
		Msg:  base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1, 2, 3}, 10)),
	}, time.Now())
	if event.RawPayload["msg"] != nil {
		t.Fatalf("raw base64 image should not be retained: %+v", event.RawPayload)
	}
	if event.TypedPayload["image_base64_redacted"] != true {
		t.Fatalf("expected redaction metadata, got %+v", event.TypedPayload)
	}
}

func TestEventIATUpdateTextParse(t *testing.T) {
	event := robot.BuildEventRecord(robot.HostData{
		Type: "EVENT_IAT_UPDATE_TEXT",
		Msg:  `{"text":"帮我把音量调大","is_last":"true","utterance_id":"legacy-utt-1","result_id":42}`,
	}, time.Now())
	if event.TypedPayload["text"] != "帮我把音量调大" || event.TypedPayload["is_last"] != true ||
		event.TypedPayload["utterance_id"] != "legacy-utt-1" || event.TypedPayload["result_id"] != "42" {
		t.Fatalf("unexpected IAT payload: %+v", event.TypedPayload)
	}
}

func TestStatusParsing(t *testing.T) {
	bodyTrack := robot.BuildStatusReported(robot.HostData{Type: "STATUS_BODY_TRACK", Value: "ON"})
	bodyCount := robot.BuildStatusReported(robot.HostData{Type: "STATUS_BODY_COUNT", Value: "3"})
	micMute := robot.BuildStatusReported(robot.HostData{Type: "STATUS_MIC_MUTE", Value: "OFF"})
	if bodyTrack["body_track"] != true {
		t.Fatalf("unexpected body_track: %+v", bodyTrack)
	}
	if bodyCount["body_count"] != 3 {
		t.Fatalf("unexpected body_count: %+v", bodyCount)
	}
	if micMute["mic_mute"] != false {
		t.Fatalf("unexpected mic_mute: %+v", micMute)
	}
}

func TestWebSocketSessionOnlineOffline(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	client := dialRobotWS(t, httpServer.URL, issueTokenForTest(t))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")

	record := getTwin(t, httpServer.URL)
	if record.ConnectionStatus != twin.StatusOnline || record.SessionID == "" {
		t.Fatalf("expected online twin with session, got %+v", record)
	}

	client.writeClose(t)
	eventually(t, func() bool {
		record = getTwin(t, httpServer.URL)
		return record.ConnectionStatus == twin.StatusOffline && hasStatus(record, twin.StatusPendingOffline)
	})
	if srv.activeSessions.Load() != 0 {
		t.Fatalf("expected no active sessions")
	}
}

func TestWebSocketControlReconnectResumesLogicalSession(t *testing.T) {
	cfg := testConfig()
	cfg.WebSocketResumeGrace = 500 * time.Millisecond
	srv, httpServer := newTestHTTPServerWithConfig(t, cfg)
	token := issueTokenForTest(t)
	first := dialRobotWS(t, httpServer.URL, token)
	firstConnected := first.readJSON(t)
	expectAction(t, firstConnected, "connected")
	firstSessionID, _ := firstConnected["control_session_id"].(string)
	if firstSessionID == "" {
		t.Fatalf("initial connected frame has no control_session_id: %+v", firstConnected)
	}
	firstSession := srv.sessionByID(firstSessionID)
	if firstSession == nil {
		t.Fatal("initial logical session was not registered")
	}
	firstSession.agentStateMu.Lock()
	firstSession.agentRunID = "run-preserved-across-control-reconnect"
	firstSession.agentGeneration = 7
	firstSession.agentStateMu.Unlock()

	// Abrupt TCP loss, unlike an explicit WebSocket Close, is eligible for the
	// bounded resume window.
	first.close()
	second := dialRobotWS(t, httpServer.URL, token)
	defer second.close()
	secondConnected := second.readJSON(t)
	expectAction(t, secondConnected, "connected")
	if secondConnected["resumed"] != true {
		t.Fatalf("replacement connected frame = %+v, want resumed=true", secondConnected)
	}
	if got, _ := secondConnected["control_session_id"].(string); got != firstSessionID {
		t.Fatalf("replacement control_session_id = %q, want %q", got, firstSessionID)
	}
	if got := srv.sessionByID(firstSessionID); got != firstSession {
		t.Fatalf("logical session pointer changed across resume: got=%p want=%p", got, firstSession)
	}
	firstSession.agentStateMu.Lock()
	retainedRunID, retainedGeneration := firstSession.agentRunID, firstSession.agentGeneration
	firstSession.agentStateMu.Unlock()
	if retainedRunID != "run-preserved-across-control-reconnect" || retainedGeneration != 7 {
		t.Fatalf("agent run state was not retained: run=%q generation=%d", retainedRunID, retainedGeneration)
	}
	if got := srv.activeSessions.Load(); got != 1 {
		t.Fatalf("active sessions after resume = %d, want 1", got)
	}
	if got := srv.controlResumes.Load(); got != 1 {
		t.Fatalf("control resumes = %d, want 1", got)
	}

	second.writeClose(t)
	eventually(t, func() bool { return srv.activeSessions.Load() == 0 })
}

func TestWebSocketControlGracefulCloseResumesLogicalSession(t *testing.T) {
	cfg := testConfig()
	cfg.WebSocketResumeGrace = 500 * time.Millisecond
	srv, httpServer := newTestHTTPServerWithConfig(t, cfg)
	token := issueTokenForTest(t)
	first := dialRobotWS(t, httpServer.URL, token)
	defer first.close()
	firstConnected := first.readJSON(t)
	expectAction(t, firstConnected, "connected")
	firstSessionID, _ := firstConnected["control_session_id"].(string)
	if firstSessionID == "" {
		t.Fatalf("initial connected frame has no control_session_id: %+v", firstConnected)
	}

	// Wait until the server has consumed the Close frame. Dialling immediately
	// would only prove that a live control socket can be replaced, not that a
	// graceful transport close retains the logical session for recovery.
	first.writeClose(t)
	eventually(t, func() bool {
		record := getTwin(t, httpServer.URL)
		return record.ConnectionStatus == twin.StatusPendingOffline &&
			record.SessionID == firstSessionID
	})

	second := dialRobotWS(t, httpServer.URL, token)
	defer second.close()
	secondConnected := second.readJSON(t)
	expectAction(t, secondConnected, "connected")
	if secondConnected["resumed"] != true {
		t.Fatalf("replacement connected frame = %+v, want resumed=true", secondConnected)
	}
	if got, _ := secondConnected["control_session_id"].(string); got != firstSessionID {
		t.Fatalf("replacement control_session_id = %q, want %q", got, firstSessionID)
	}
	if got := srv.activeSessions.Load(); got != 1 {
		t.Fatalf("active sessions after graceful-close resume = %d, want 1", got)
	}
}

func TestPhysicalDeviceReconnectReusesSessionWithEquivalentCapabilityQuery(t *testing.T) {
	cfg := testConfig()
	cfg.WebSocketResumeGrace = 500 * time.Millisecond
	srv, httpServer := newTestHTTPServerWithConfig(t, cfg)
	token := issueTokenForTest(t)
	first := dialRobotWS(t, httpServer.URL, token)
	firstConnected := first.readJSON(t)
	expectAction(t, firstConnected, "connected")
	firstSessionID, _ := firstConnected["control_session_id"].(string)
	firstGeneration := firstConnected["session_generation"]
	first.close()

	// JSON field order and MCP's bool/string compatibility do not change the
	// negotiated wire contract, so this remains a transport-only resume.
	equivalentParam := base64.StdEncoding.EncodeToString([]byte(`{"mcp":true,"scene":"main"}`))
	second := dialRobotWSPath(t, httpServer.URL, token,
		"/v1/interaction?param="+url.QueryEscape(equivalentParam))
	defer second.close()
	secondConnected := second.readJSON(t)
	expectAction(t, secondConnected, "connected")
	if secondConnected["resumed"] != true || secondConnected["control_session_id"] != firstSessionID {
		t.Fatalf("equivalent capability query created another logical session: %+v", secondConnected)
	}
	if secondConnected["session_generation"] != firstGeneration {
		t.Fatalf("session generation changed across transport-only reconnect: first=%v second=%v",
			firstGeneration, secondConnected["session_generation"])
	}
	if got := srv.activeSessions.Load(); got != 1 {
		t.Fatalf("active sessions after capability-drift reconnect = %d, want 1", got)
	}
}

func TestWebSocketControlReconnectAfterGraceCreatesNewSession(t *testing.T) {
	cfg := testConfig()
	cfg.WebSocketResumeGrace = 40 * time.Millisecond
	srv, httpServer := newTestHTTPServerWithConfig(t, cfg)
	token := issueTokenForTest(t)
	first := dialRobotWS(t, httpServer.URL, token)
	firstConnected := first.readJSON(t)
	firstSessionID, _ := firstConnected["control_session_id"].(string)
	first.close()
	eventually(t, func() bool { return srv.activeSessions.Load() == 0 })
	if got := srv.controlResumeTimeouts.Load(); got != 1 {
		t.Fatalf("control resume timeouts = %d, want 1", got)
	}

	second := dialRobotWS(t, httpServer.URL, token)
	defer second.close()
	secondConnected := second.readJSON(t)
	if secondConnected["resumed"] == true {
		t.Fatalf("late replacement unexpectedly resumed: %+v", secondConnected)
	}
	if got, _ := secondConnected["control_session_id"].(string); got == "" || got == firstSessionID {
		t.Fatalf("late replacement control_session_id = %q, want a new session", got)
	}
}

func TestWebSocketCapabilityChangeSupersedesStalePhysicalSession(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	token := issueTokenForTest(t)
	first := dialRobotWS(t, httpServer.URL, token)
	defer first.close()
	firstConnected := first.readJSON(t)
	expectAction(t, firstConnected, "connected")
	firstSessionID, _ := firstConnected["control_session_id"].(string)
	if firstSessionID == "" {
		t.Fatalf("initial connected frame has no control_session_id: %+v", firstConnected)
	}

	// Simulate a device reboot into firmware that advertises the newer
	// control-plane playback feedback capability while the Gateway has not yet
	// observed the old TCP connection closing.
	changedParam := base64.StdEncoding.EncodeToString([]byte(`{"scene":"main","mcp":"true","playback_feedback_control":true}`))
	second := dialRobotWSPath(t, httpServer.URL, token, "/v1/interaction?param="+url.QueryEscape(changedParam))
	defer second.close()
	secondConnected := second.readJSON(t)
	expectAction(t, secondConnected, "connected")
	secondSessionID, _ := secondConnected["control_session_id"].(string)
	if secondSessionID == "" || secondSessionID == firstSessionID {
		t.Fatalf("replacement control_session_id = %q, want a new session distinct from %q", secondSessionID, firstSessionID)
	}
	if secondConnected["resumed"] == true {
		t.Fatalf("capability-changing replacement must not resume old session: %+v", secondConnected)
	}

	eventually(t, func() bool {
		return srv.sessionByID(firstSessionID) == nil && srv.activeSessions.Load() == 1
	})
	active := srv.latestSession("tenant_dev", "device_dev")
	if active == nil || active.ID != secondSessionID {
		t.Fatalf("active physical session = %#v, want %q", active, secondSessionID)
	}
}

func TestServerShutdownClosesActiveWebSocketSessions(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	client := dialRobotWS(t, httpServer.URL, issueTokenForTest(t))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown() error = %v", err)
	}
	if srv.activeSessions.Load() != 0 {
		t.Fatalf("active sessions = %d, want 0", srv.activeSessions.Load())
	}
	if err := client.conn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	opcode, payload := client.readFrame(t)
	if opcode != 8 || len(payload) < 2 || binary.BigEndian.Uint16(payload[:2]) != 1001 {
		t.Fatalf("shutdown frame = opcode %d payload %v, want close code 1001", opcode, payload)
	}
}

func TestServerShutdownWaitsForSessionRuntimeCleanup(t *testing.T) {
	runtime := newBlockingCloseAgentRuntime()
	cfg := testConfig()
	srv := NewServerWithDependencies(cfg, observability.New(io.Discard), Dependencies{AgentRuntime: runtime})
	httpServer := httptest.NewServer(srv.Routes())
	t.Cleanup(httpServer.Close)
	client := dialRobotWS(t, httpServer.URL, issueTokenForTest(t))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")
	select {
	case <-runtime.opened:
	case <-time.After(time.Second):
		t.Fatal("agent runtime was not attached")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	shutdownDone := make(chan error, 1)
	go func() {
		shutdownDone <- srv.Shutdown(ctx)
	}()
	if err := client.conn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	var payload []byte
	for {
		opcode, framePayload := client.readFrame(t)
		if opcode == 8 {
			payload = framePayload
			break
		}
		// Session startup may still have a valid asynchronous control frame in
		// flight when Shutdown begins. Drain it before asserting the close
		// handshake; the behavior under test is runtime cleanup ordering.
		if opcode == 9 {
			client.writeFrame(t, 10, framePayload)
			continue
		}
		if opcode != 1 {
			t.Fatalf("shutdown frame opcode = %d, want close or pending text frame", opcode)
		}
	}
	client.writeFrame(t, 8, payload)
	select {
	case <-runtime.closeStarted:
	case <-time.After(time.Second):
		t.Fatal("session runtime cleanup did not start")
	}
	select {
	case err := <-shutdownDone:
		t.Fatalf("Shutdown() returned before runtime cleanup completed: %v", err)
	default:
	}

	close(runtime.allowClose)
	if err := <-shutdownDone; err != nil {
		t.Fatalf("Shutdown() error = %v", err)
	}
}

func TestWebSocketHeartbeatKeepsResponsiveSessionOnline(t *testing.T) {
	cfg := testConfig()
	cfg.WebSocketPingInterval = 20 * time.Millisecond
	cfg.WebSocketPongTimeout = 80 * time.Millisecond
	srv, httpServer := newTestHTTPServerWithConfig(t, cfg)
	client := dialRobotWS(t, httpServer.URL, issueTokenForTest(t))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")

	if err := client.conn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	opcode, payload := client.readFrame(t)
	if opcode != 9 {
		t.Fatalf("heartbeat opcode = %d, want ping", opcode)
	}
	if got, want := string(payload), webSocketHeartbeatPayload; got != want {
		t.Fatalf("heartbeat payload = %q, want %q", got, want)
	}
	client.writeFrame(t, 10, payload)
	if err := client.conn.SetReadDeadline(time.Time{}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Millisecond)
	if got := srv.activeSessions.Load(); got != 1 {
		t.Fatalf("active sessions = %d, want 1 after pong", got)
	}
}

func TestWebSocketHeartbeatDoesNotReclaimSilentSession(t *testing.T) {
	cfg := testConfig()
	cfg.WebSocketPingInterval = 20 * time.Millisecond
	cfg.WebSocketPongTimeout = 70 * time.Millisecond
	srv, httpServer := newTestHTTPServerWithConfig(t, cfg)
	client := dialRobotWS(t, httpServer.URL, issueTokenForTest(t))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")

	// Gateway may continue to send Ping frames, but a quiet connection alone
	// must not be reclaimed by a read deadline. State-machine recovery is not a
	// transport failure.
	time.Sleep(200 * time.Millisecond)
	if got := srv.activeSessions.Load(); got != 1 {
		t.Fatalf("active sessions = %d, want 1 for a silent connection", got)
	}
}

func TestMediaWebSocketHeartbeatKeepsResponsiveConnectionOnline(t *testing.T) {
	cfg := testConfig()
	cfg.WebSocketPingInterval = 20 * time.Millisecond
	cfg.WebSocketPongTimeout = 80 * time.Millisecond
	srv, httpServer := newTestHTTPServerWithConfig(t, cfg)
	token := issueTokenForTest(t)
	control := dialRobotWS(t, httpServer.URL, token)
	defer control.close()
	connected := control.readJSON(t)
	expectAction(t, connected, "connected")
	media := dialBoundMediaWS(t, httpServer.URL, token, connected, 1)
	defer media.close()

	if err := media.conn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	opcode, payload := media.readFrame(t)
	if opcode != 9 {
		t.Fatalf("media heartbeat opcode = %d, want ping", opcode)
	}
	if got, want := string(payload), webSocketHeartbeatPayload; got != want {
		t.Fatalf("media heartbeat payload = %q, want %q", got, want)
	}
	media.writeFrame(t, 10, payload)
	if err := media.conn.SetReadDeadline(time.Time{}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Millisecond)

	session := srv.latestSession("tenant_dev", "device_dev")
	if session == nil {
		t.Fatal("expected active robot session")
	}
	session.mediaMu.RLock()
	mediaConnected := session.mediaConn != nil
	session.mediaMu.RUnlock()
	if !mediaConnected {
		t.Fatal("responsive media connection was detached after pong")
	}
}

func TestMediaWebSocketHeartbeatReclaimsInactiveConnectionOnly(t *testing.T) {
	cfg := testConfig()
	cfg.WebSocketPingInterval = 20 * time.Millisecond
	cfg.WebSocketPongTimeout = 70 * time.Millisecond
	srv, httpServer := newTestHTTPServerWithConfig(t, cfg)
	token := issueTokenForTest(t)
	control := dialRobotWS(t, httpServer.URL, token)
	defer control.close()
	connected := control.readJSON(t)
	expectAction(t, connected, "connected")
	media := dialBoundMediaWS(t, httpServer.URL, token, connected, 1)
	defer media.close()

	session := srv.latestSession("tenant_dev", "device_dev")
	if session == nil {
		t.Fatal("expected active robot session")
	}
	eventually(t, func() bool {
		session.mediaMu.RLock()
		defer session.mediaMu.RUnlock()
		return session.mediaConn == nil
	})
	if got := srv.activeSessions.Load(); got != 1 {
		t.Fatalf("active sessions = %d, want control session to remain online", got)
	}
}

func TestConsumerRuntimeStatusUsesTwin(t *testing.T) {
	srv := NewServer(testConfig(), observability.New(io.Discard))
	now := time.Date(2026, 7, 20, 10, 30, 0, 0, time.UTC)
	srv.twins.MarkOnline(srv.config.Binding, "session-runtime-1", "trace-runtime-1", now)

	req := httptest.NewRequest(http.MethodGet, "/internal/consumer/v1/devices/device_dev/runtime-status", nil)
	req.Header.Set(internalTokenHeader, srv.config.InternalToken)
	response := httptest.NewRecorder()
	srv.Routes().ServeHTTP(response, req)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", response.Code, http.StatusOK, response.Body.String())
	}
	var actual deviceRuntimeStatusResponse
	if err := json.NewDecoder(response.Body).Decode(&actual); err != nil {
		t.Fatal(err)
	}
	if actual.DeviceID != "device_dev" || !actual.Online || actual.ConnectionStatus != twin.StatusOnline ||
		actual.SessionID != "session-runtime-1" || actual.LastSeenAt == "" || actual.Source != "device-gateway-runtime" {
		t.Fatalf("runtime status = %+v", actual)
	}
}

func TestInternalEndpointRequiresConfiguredToken(t *testing.T) {
	srv := NewServer(testConfig(), observability.New(io.Discard))
	srv.twins.MarkOnline(srv.config.Binding, "session-auth-1", "trace-auth-1", time.Now())

	for name, token := range map[string]string{
		"missing": "",
		"wrong":   "wrong-internal-token",
	} {
		t.Run(name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/internal/consumer/v1/devices/device_dev/runtime-status", nil)
			if token != "" {
				req.Header.Set(internalTokenHeader, token)
			}
			response := httptest.NewRecorder()
			srv.Routes().ServeHTTP(response, req)
			if response.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want %d", response.Code, http.StatusUnauthorized)
			}
		})
	}

	req := httptest.NewRequest(http.MethodGet, "/internal/consumer/v1/devices/device_dev/runtime-status", nil)
	req.Header.Set(internalTokenHeader, srv.config.InternalToken)
	response := httptest.NewRecorder()
	srv.Routes().ServeHTTP(response, req)
	if response.Code != http.StatusOK {
		t.Fatalf("authorized status = %d, want %d: %s", response.Code, http.StatusOK, response.Body.String())
	}
}

func TestDebugStateEndpointsRequireDevelopmentToken(t *testing.T) {
	srv := NewServer(testConfig(), observability.New(io.Discard))
	srv.twins.MarkOnline(srv.config.Binding, "session-debug-auth", "trace-debug-auth", time.Now())

	for _, path := range []string{
		"/debug/twin/tenant_dev/device_dev",
		"/debug/commands/tenant_dev/missing-command",
	} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		response := httptest.NewRecorder()
		srv.Routes().ServeHTTP(response, req)
		if response.Code != http.StatusUnauthorized {
			t.Fatalf("%s without token status = %d, want %d", path, response.Code, http.StatusUnauthorized)
		}

		req = httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("X-Debug-Token", srv.config.DebugToken)
		response = httptest.NewRecorder()
		srv.Routes().ServeHTTP(response, req)
		if response.Code == http.StatusUnauthorized {
			t.Fatalf("%s rejected valid debug token", path)
		}
	}

	cfg := testConfig()
	cfg.Environment = config.EnvironmentTest
	testServer := NewServer(cfg, observability.New(io.Discard))
	req := httptest.NewRequest(http.MethodGet, "/debug/twin/tenant_dev/device_dev", nil)
	req.Header.Set("X-Debug-Token", cfg.DebugToken)
	response := httptest.NewRecorder()
	testServer.Routes().ServeHTTP(response, req)
	if response.Code != http.StatusNotFound {
		t.Fatalf("non-development status = %d, want %d", response.Code, http.StatusNotFound)
	}
}

func TestConsumerRuntimeStatusUsesActiveDatabaseBoundSession(t *testing.T) {
	cfg := testConfig()
	cfg.Binding.TenantID = ""
	cfg.Binding.ProductID = "firmware_product"
	cfg.Binding.DeviceID = ""
	cfg.Binding.RobotDeviceID = ""
	binding := config.Binding{
		TenantID:      "tenant_db",
		ProductID:     "platform_product",
		DeviceID:      "device_db",
		RobotDeviceID: "robot_db",
		Secrets:       []string{"robot-secret"},
	}
	srv := NewServerWithDependencies(cfg, observability.New(io.Discard), Dependencies{
		DeviceRegistry: testDeviceRegistry{binding: binding},
	})
	httpServer := httptest.NewServer(srv.Routes())
	defer httpServer.Close()

	client := dialRobotWS(t, httpServer.URL, issueTokenForBinding(t, cfg.TokenSigningKey, binding))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")

	req := httptest.NewRequest(http.MethodGet, "/internal/consumer/v1/devices/device_db/runtime-status", nil)
	req.Header.Set(internalTokenHeader, srv.config.InternalToken)
	response := httptest.NewRecorder()
	srv.Routes().ServeHTTP(response, req)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", response.Code, http.StatusOK, response.Body.String())
	}
	var actual deviceRuntimeStatusResponse
	if err := json.NewDecoder(response.Body).Decode(&actual); err != nil {
		t.Fatal(err)
	}
	if actual.DeviceID != "device_db" || !actual.Online || actual.SessionID == "" {
		t.Fatalf("runtime status = %+v", actual)
	}
}

func TestWebSocketCompatibilityPathUsesDefaultInteractionParam(t *testing.T) {
	_, httpServer := newTestHTTPServer(t)
	client := dialRobotWSPath(t, httpServer.URL, issueTokenForTest(t), "/v1/websocket")
	defer client.close()

	expectAction(t, client.readJSON(t), "connected")
}

func TestInteractionAcceptsEmptyParamForOfficialFirmware(t *testing.T) {
	_, httpServer := newTestHTTPServer(t)
	client := dialRobotWSPath(t, httpServer.URL, issueTokenForTest(t), "/v1/interaction?param=")
	defer client.close()

	expectAction(t, client.readJSON(t), "connected")
}

func TestWebSocketAcceptsExpiredRobotTokenWhenConfigured(t *testing.T) {
	cfg := testConfig()
	cfg.AcceptExpiredRobotTokens = true
	_, httpServer := newTestHTTPServerWithConfig(t, cfg)
	client := dialRobotWS(t, httpServer.URL, issueExpiredTokenForTest(t))
	defer client.close()

	expectAction(t, client.readJSON(t), "connected")
}

func TestMediaAcceptsExpiredRobotTokenWhenConfigured(t *testing.T) {
	cfg := testConfig()
	cfg.AcceptExpiredRobotTokens = true
	_, httpServer := newTestHTTPServerWithConfig(t, cfg)

	req, err := http.NewRequest(http.MethodGet,
		httpServer.URL+"/v1/media?control_session_id=missing&media_epoch=1", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+issueExpiredTokenForTest(t))
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	// Authentication succeeds; no control session exists yet, so media can
	// only proceed as far as the expected conflict response.
	if response.StatusCode != http.StatusConflict {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("status = %d, want %d: %s", response.StatusCode, http.StatusConflict, body)
	}
}

func TestFailedMediaHandshakeDoesNotConsumeEpoch(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	token := issueTokenForTest(t)
	control := dialRobotWS(t, httpServer.URL, token)
	defer control.close()
	connected := control.readJSON(t)
	expectAction(t, connected, "connected")
	if connected["current_media_epoch"] != float64(0) ||
		connected["next_media_epoch"] != float64(1) {
		t.Fatalf("unexpected initial media epoch hint: %+v", connected)
	}
	controlSessionID, _ := connected["control_session_id"].(string)
	path := "/v1/media?control_session_id=" + url.QueryEscape(controlSessionID) + "&media_epoch=1"

	// Authentication and binding are valid, but this is deliberately not a
	// WebSocket upgrade. It must not fence out the still-valid epoch.
	req, err := http.NewRequest(http.MethodGet, httpServer.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode == http.StatusSwitchingProtocols {
		t.Fatal("plain HTTP request unexpectedly upgraded")
	}
	session := srv.sessionByID(controlSessionID)
	if session == nil {
		t.Fatal("control session disappeared after failed media handshake")
	}
	if epoch := session.currentMediaEpoch(); epoch != 0 {
		t.Fatalf("failed handshake consumed media epoch: %d", epoch)
	}

	media := dialBoundMediaWS(t, httpServer.URL, token, connected, 1)
	defer media.close()
	stale, err := http.NewRequest(http.MethodGet, httpServer.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	stale.Header.Set("Authorization", "Bearer "+token)
	staleResponse, err := http.DefaultClient.Do(stale)
	if err != nil {
		t.Fatal(err)
	}
	defer staleResponse.Body.Close()
	if staleResponse.StatusCode != http.StatusConflict {
		t.Fatalf("reused media epoch status = %d, want %d", staleResponse.StatusCode, http.StatusConflict)
	}
	var staleBody map[string]any
	if err := json.NewDecoder(staleResponse.Body).Decode(&staleBody); err != nil {
		t.Fatal(err)
	}
	if staleBody["error"] != "stale_media_epoch" ||
		staleBody["current_media_epoch"] != float64(1) ||
		staleBody["next_media_epoch"] != float64(2) {
		t.Fatalf("unexpected stale media epoch response: %+v", staleBody)
	}
}

func TestMediaPlayerRecoveryStateIsTelemetryOnly(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	token := issueTokenForTest(t)
	param := base64.StdEncoding.EncodeToString([]byte(
		`{"scene":"main","playback_feedback":true,"pcm_stream_playback":true,"media_websocket":true}`))
	control := dialRobotWSPath(t, httpServer.URL, token,
		"/v1/interaction?param="+url.QueryEscape(param))
	defer control.close()
	connected := control.readJSON(t)
	expectAction(t, connected, "connected")
	media := dialBoundMediaWS(t, httpServer.URL, token, connected, 1)
	defer media.close()

	controlSessionID, _ := connected["control_session_id"].(string)
	session := srv.sessionByID(controlSessionID)
	if session == nil {
		t.Fatal("expected bound control session")
	}
	media.writeText(t, fmt.Sprintf(
		`{"action":"player_health","control_session_id":%q,"media_epoch":1,"player_state":"recovering"}`,
		controlSessionID))
	tts := playbackFeedbackTestTTS("media-ready-telemetry-only")
	if !session.reserveActivePCMStream(&pendingPCMStreamWrite{
		tts: tts, streamID: "media-ready-telemetry-stream", start: true,
	}) {
		t.Fatal("player telemetry incorrectly gated logical output admission")
	}
	session.agentStateMu.Lock()
	session.clearActivePCMStreamLocked(tts.GetDeliveryId(), "media-ready-telemetry-stream")
	session.agentStateMu.Unlock()

	media.writeText(t, fmt.Sprintf(
		`{"action":"player_health","control_session_id":%q,"media_epoch":1,"player_state":"idle"}`,
		controlSessionID))
	session.mediaMu.RLock()
	stillConnected := session.mediaConn != nil
	session.mediaMu.RUnlock()
	if !stillConnected {
		t.Fatal("player telemetry changed Media link ownership")
	}
}

func TestCommandAckSuccessAndFailed(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	client := dialRobotWS(t, httpServer.URL, issueTokenForTest(t))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")

	dispatched, err := srv.DispatchMCPCommand("cmd-success", "tools/call", map[string]any{
		"name":      "audio_speaker_set_volume",
		"arguments": map[string]any{"volume": 60},
	})
	if err != nil {
		t.Fatal(err)
	}
	if dispatched.Status != command.StatusDispatched {
		t.Fatalf("expected dispatched, got %+v", dispatched)
	}
	request := client.readJSON(t)
	expectAction(t, request, "mcp")
	data := request["data"].(map[string]any)
	if data["id"] != "cmd-success" || data["method"] != "tools/call" {
		t.Fatalf("unexpected MCP request: %+v", request)
	}
	client.writeText(t, `{"id":"cmd-success","action":"mcp","method":"tools/call","result":{"content":"ok","executionTime":5,"tool":"audio_speaker_set_volume"}}`)
	eventually(t, func() bool {
		record := getCommand(t, httpServer.URL, "cmd-success")
		return record.Status == command.StatusAckSuccess
	})

	if _, err := srv.DispatchMCPCommand("cmd-failed", "tools/call", map[string]any{
		"name":      "audio_speaker_set_volume",
		"arguments": map[string]any{"volume": 101},
	}); err != nil {
		t.Fatal(err)
	}
	request = client.readJSON(t)
	data = request["data"].(map[string]any)
	client.writeText(t, fmt.Sprintf(`{"id":"%s","action":"mcp","method":"tools/call","error":{"code":2,"message":"invalid volume","tool":"audio_speaker_set_volume","executionTime":1}}`, data["id"]))
	eventually(t, func() bool {
		record := getCommand(t, httpServer.URL, "cmd-failed")
		return record.Status == command.StatusAckFailed && record.ErrorCode == "MCP_INVALID_PARAM"
	})
}

func TestMCPCapabilitiesDiscoverAndExecuteToolOverActiveDeviceSession(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	client := dialRobotWS(t, httpServer.URL, issueTokenForTest(t))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")

	capabilitiesDone := make(chan struct {
		value MCPCapabilitySnapshot
		err   error
	}, 1)
	go func() {
		value, err := srv.MCPCapabilities(context.Background(), MCPCapabilityRequest{ProductID: "product_dev", DeviceID: "device_dev"})
		capabilitiesDone <- struct {
			value MCPCapabilitySnapshot
			err   error
		}{value, err}
	}()

	initialize := client.readJSON(t)
	expectAction(t, initialize, "mcp")
	initializeData := initialize["data"].(map[string]any)
	if initializeData["method"] != "initialize" {
		t.Fatalf("expected initialize request, got %+v", initialize)
	}
	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"initialize","result":{"protocolVersion":"2024-11-05"}}`, initializeData["id"]))

	list := client.readJSON(t)
	expectAction(t, list, "mcp")
	listData := list["data"].(map[string]any)
	if listData["method"] != "tools/list" {
		t.Fatalf("expected tools/list request, got %+v", list)
	}
	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"tools/list","result":{"tools":[{"name":"audio_speaker_set_volume","description":"Set speaker volume","inputSchema":{"type":"object","properties":{"volume":{"type":"integer"}}}}]}}`, listData["id"]))

	capabilities := <-capabilitiesDone
	if capabilities.err != nil {
		t.Fatal(capabilities.err)
	}
	if capabilities.value.SessionID == "" || capabilities.value.CatalogVersion == "" || len(capabilities.value.Tools) != 1 || capabilities.value.Tools[0].Name != "audio_speaker_set_volume" {
		t.Fatalf("unexpected capabilities: %+v", capabilities.value)
	}

	executeDone := make(chan struct {
		value MCPToolResult
		err   error
	}, 1)
	go func() {
		value, err := srv.ExecuteMCPTool(context.Background(), MCPToolRequest{
			ProductID: "product_dev", DeviceID: "device_dev", SessionID: capabilities.value.SessionID, CatalogVersion: capabilities.value.CatalogVersion,
			ActionID: "agent-action-1", ToolName: "audio_speaker_set_volume", Arguments: map[string]any{"volume": 60},
		})
		executeDone <- struct {
			value MCPToolResult
			err   error
		}{value, err}
	}()

	call := client.readJSON(t)
	expectAction(t, call, "mcp")
	callData := call["data"].(map[string]any)
	if callData["method"] != "tools/call" {
		t.Fatalf("expected tools/call request, got %+v", call)
	}
	params := callData["params"].(map[string]any)
	if params["name"] != "audio_speaker_set_volume" || params["arguments"].(map[string]any)["volume"] != float64(60) {
		t.Fatalf("unexpected tools/call params: %+v", params)
	}
	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"tools/call","result":{"content":"ok","tool":"audio_speaker_set_volume"}}`, callData["id"]))

	executed := <-executeDone
	if executed.err != nil {
		t.Fatal(executed.err)
	}
	if executed.value.Status != command.StatusAckSuccess || executed.value.Result["mcp"].(map[string]any)["content"] != "ok" {
		t.Fatalf("unexpected MCP execution: %+v", executed.value)
	}

	retried, err := srv.ExecuteMCPTool(context.Background(), MCPToolRequest{
		ProductID: "product_dev", DeviceID: "device_dev", SessionID: capabilities.value.SessionID, CatalogVersion: capabilities.value.CatalogVersion,
		ActionID: "agent-action-1", ToolName: "audio_speaker_set_volume", Arguments: map[string]any{"volume": 60},
	})
	if err != nil || retried.Status != command.StatusAckSuccess || retried.Result["mcp"].(map[string]any)["content"] != "ok" {
		t.Fatalf("completed action should be idempotent: result=%+v err=%v", retried, err)
	}
}

func TestPlaybackHumanVoiceDoesNotAdjustSpeakerVolume(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	client := dialRobotWS(t, httpServer.URL, issueTokenForTest(t))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")

	session := srv.latestSession("tenant_dev", "device_dev")
	if session == nil {
		t.Fatal("expected active session")
	}
	session.mu.Lock()
	session.currentCodec = audio.CodecPCM16
	session.mu.Unlock()
	session.markPlaybackAudioWindow(3*time.Second, "我正在播报一段很长的内容。")
	session.handleAgentAudioEvent(&agentv1.AudioStreamEvent{
		Body: &agentv1.AudioStreamEvent_Asr{Asr: &agentv1.ASRResult{
			Type: "transcript_partial", Text: "等一下", Revision: 1, QualityStatus: "ACCEPTED",
			ObservedUnixMs: time.Now().UnixMilli(),
			Words:          []*agentv1.WordTiming{{Text: "等一下", StartTimeMs: 0, EndTimeMs: 500}},
		}},
	})

	frame := make([]byte, 320*2)
	for index := 0; index < len(frame); index += 2 {
		binary.LittleEndian.PutUint16(frame[index:index+2], uint16(2000))
	}
	for range 8 {
		session.handleBinary(frame)
	}

	if err := client.conn.SetReadDeadline(time.Now().Add(150 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	_, err := client.reader.Peek(1)
	if err == nil {
		t.Fatal("human voice detection unexpectedly sent a speaker-volume command")
	}
	var netErr net.Error
	if !errors.As(err, &netErr) || !netErr.Timeout() {
		t.Fatalf("waiting for speaker-volume command failed: %v", err)
	}
	if err := client.conn.SetReadDeadline(time.Time{}); err != nil {
		t.Fatal(err)
	}
}

func TestPlaybackBargeInSendsIATBeforeAgentInterrupt(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	client := dialRobotWS(t, httpServer.URL, issueTokenForTest(t))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")

	session := srv.latestSession("tenant_dev", "device_dev")
	if session == nil {
		t.Fatal("expected active session")
	}
	session.param.MCP = ""
	voice := &idleVoiceSession{
		inputRevisions: make(chan *agentv1.InputRevision, 1),
	}
	session.agent = voice
	session.audioEpoch = 6
	session.audioAwaiting = true
	session.audioStarted = true
	session.markPlaybackAudioWindow(30*time.Second, "我正在播报一段很长的故事。")
	primeNearPlaybackDistance(session)

	session.handleAgentAudioEvent(asrCommitted("停一下", 2, true))

	result := client.readJSON(t)
	expectAction(t, result, "result")
	data := result["data"].(map[string]any)
	if data["sub"] != "iat" || data["is_last"] != false || data["text"] != "停一下" || data["result_id"] != float64(1) {
		t.Fatalf("expected numbered non-final IAT result, got %+v", result)
	}
	select {
	case revision := <-voice.inputRevisions:
		if revision.GetText() != "停一下" || !revision.GetIsFinal() {
			t.Fatalf("unexpected revision: %+v", revision)
		}
	case <-time.After(time.Second):
		t.Fatal("explicit playback interrupt was not submitted to Agent")
	}
}

func TestIdlePlaybackInterruptDoesNotEnqueueSilenceTTS(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	client := dialRobotWS(t, httpServer.URL, issueTokenForTest(t))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")

	session := srv.latestSession("tenant_dev", "device_dev")
	if session == nil {
		t.Fatal("expected active session")
	}
	session.handlePlaybackInterrupt(&agentv1.PlaybackInterrupt{
		InterruptId: "interrupt-idle", ReasonCode: "AUTHENTICATED_NEW_VOICE_TURN", PlaybackGeneration: 1,
	})

	srv.tts.mu.RLock()
	stored := len(srv.tts.objects)
	srv.tts.mu.RUnlock()
	if stored != 0 {
		t.Fatalf("idle playback interrupt stored %d synthetic TTS objects", stored)
	}
	session.agentStateMu.Lock()
	interrupted := session.playbackEarlySilenced
	session.agentStateMu.Unlock()
	if interrupted {
		t.Fatal("idle playback interrupt claimed an active player")
	}
}

func TestPlaybackInterruptUsesOfficialPlaybackStopTool(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	client := dialRobotWS(t, httpServer.URL, issueTokenForTest(t))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")

	session := srv.latestSession("tenant_dev", "device_dev")
	if session == nil {
		t.Fatal("expected active session")
	}
	done := make(chan struct{}, 1)
	go func() {
		session.stopRobotPlaybackWithTool("test_stop")
		done <- struct{}{}
	}()

	initialize := client.readJSON(t)["data"].(map[string]any)
	if initialize["method"] != "initialize" {
		t.Fatalf("expected MCP initialize, got %+v", initialize)
	}
	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"initialize","result":{}}`, initialize["id"]))
	list := client.readJSON(t)["data"].(map[string]any)
	if list["method"] != "tools/list" {
		t.Fatalf("expected MCP tools/list, got %+v", list)
	}
	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"tools/list","result":{"tools":[{"name":"ls.playback_control"}]}}`, list["id"]))
	call := client.readJSON(t)["data"].(map[string]any)
	params := call["params"].(map[string]any)
	if call["method"] != "tools/call" || params["name"] != "ls.playback_control" ||
		params["arguments"].(map[string]any)["intent"] != "STOP" {
		t.Fatalf("expected playback STOP call, got %+v", call)
	}
	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"tools/call","result":{"content":"执行成功","tool":"ls.playback_control"}}`, call["id"]))

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("playback stop tool call did not complete")
	}
}

func TestVoiceprintCaptureEndpointExecutesDeviceMCPTool(t *testing.T) {
	_, httpServer := newTestHTTPServer(t)
	client := dialRobotWS(t, httpServer.URL, issueTokenForTest(t))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")

	type captureResult struct {
		status int
		body   string
		err    error
	}
	done := make(chan captureResult, 1)
	go func() {
		req, err := http.NewRequest(http.MethodPost, httpServer.URL+"/internal/consumer/v1/devices/device_dev/voiceprint-captures", strings.NewReader(`{"owner_label":"主人","duration_ms":3000}`))
		if err != nil {
			done <- captureResult{err: err}
			return
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Trace-ID", "trace-voiceprint-capture")
		req.Header.Set(internalTokenHeader, "test-internal-token")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			done <- captureResult{err: err}
			return
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		done <- captureResult{status: resp.StatusCode, body: string(body)}
	}()

	initialize := client.readJSON(t)
	expectAction(t, initialize, "mcp")
	initializeData := initialize["data"].(map[string]any)
	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"initialize","result":{"protocolVersion":"2024-11-05"}}`, initializeData["id"]))

	list := client.readJSON(t)
	expectAction(t, list, "mcp")
	listData := list["data"].(map[string]any)
	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"tools/list","result":{"tools":[{"name":"voiceprint_enroll_capture","description":"Capture voiceprint audio","inputSchema":{"type":"object"}}]}}`, listData["id"]))

	call := client.readJSON(t)
	expectAction(t, call, "mcp")
	callData := call["data"].(map[string]any)
	params := callData["params"].(map[string]any)
	if params["name"] != "voiceprint_enroll_capture" {
		t.Fatalf("unexpected capture tool call: %+v", params)
	}
	args := params["arguments"].(map[string]any)
	if args["duration_ms"] != float64(3000) || args["sample_rate"] != float64(16000) || args["channels"] != float64(1) {
		t.Fatalf("unexpected capture arguments: %+v", args)
	}
	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"tools/call","result":{"content":"{\"audio_url\":\"https://audio.example/voiceprint.wav\",\"content_type\":\"audio/wav\"}","tool":"voiceprint_enroll_capture"}}`, callData["id"]))

	result := <-done
	if result.err != nil {
		t.Fatal(result.err)
	}
	if result.status != http.StatusOK || !strings.Contains(result.body, `"audio_url":"https://audio.example/voiceprint.wav"`) || !strings.Contains(result.body, `"status":"succeeded"`) {
		t.Fatalf("capture status=%d body=%s", result.status, result.body)
	}
}

func TestVoiceprintCaptureEndpointReturnsDeviceFailureMessage(t *testing.T) {
	_, httpServer := newTestHTTPServer(t)
	client := dialRobotWS(t, httpServer.URL, issueTokenForTest(t))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")

	type captureResult struct {
		status int
		body   string
		err    error
	}
	done := make(chan captureResult, 1)
	go func() {
		req, err := http.NewRequest(http.MethodPost, httpServer.URL+"/internal/consumer/v1/devices/device_dev/voiceprint-captures", strings.NewReader(`{"owner_label":"主人","duration_ms":3000}`))
		if err != nil {
			done <- captureResult{err: err}
			return
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(internalTokenHeader, "test-internal-token")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			done <- captureResult{err: err}
			return
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		done <- captureResult{status: resp.StatusCode, body: string(body)}
	}()

	initialize := client.readJSON(t)
	expectAction(t, initialize, "mcp")
	initializeData := initialize["data"].(map[string]any)
	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"initialize","result":{"protocolVersion":"2024-11-05"}}`, initializeData["id"]))

	list := client.readJSON(t)
	expectAction(t, list, "mcp")
	listData := list["data"].(map[string]any)
	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"tools/list","result":{"tools":[{"name":"voiceprint_enroll_capture","description":"Capture voiceprint audio","inputSchema":{"type":"object"}}]}}`, listData["id"]))

	call := client.readJSON(t)
	expectAction(t, call, "mcp")
	callData := call["data"].(map[string]any)
	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"tools/call","result":{"content":"{\"message\":\"device microphone capture failed: observer=1 direct=0 stream=0\",\"isError\":true}","tool":"voiceprint_enroll_capture"}}`, callData["id"]))

	result := <-done
	if result.err != nil {
		t.Fatal(result.err)
	}
	if result.status != http.StatusBadGateway || !strings.Contains(result.body, `"message":"device microphone capture failed: observer=1 direct=0 stream=0"`) {
		t.Fatalf("capture status=%d body=%s", result.status, result.body)
	}
}

func TestMCPExecutionRejectsStaleSessionOrCatalogBeforeDeviceCall(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	client := dialRobotWS(t, httpServer.URL, issueTokenForTest(t))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")

	capabilitiesDone := make(chan MCPCapabilitySnapshot, 1)
	go func() {
		value, err := srv.MCPCapabilities(context.Background(), MCPCapabilityRequest{ProductID: "product_dev", DeviceID: "device_dev"})
		if err != nil {
			t.Errorf("discover capabilities: %v", err)
			return
		}
		capabilitiesDone <- value
	}()
	initialize := client.readJSON(t)["data"].(map[string]any)
	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"initialize","result":{}}`, initialize["id"]))
	list := client.readJSON(t)["data"].(map[string]any)
	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"tools/list","result":{"tools":[{"name":"camera.capture"}]}}`, list["id"]))
	capabilities := <-capabilitiesDone

	_, err := srv.ExecuteMCPTool(context.Background(), MCPToolRequest{
		ProductID: "product_dev", DeviceID: "device_dev", SessionID: "stale-session", CatalogVersion: capabilities.CatalogVersion,
		ActionID: "agent-action-stale-session", ToolName: "camera.capture",
	})
	if !errors.Is(err, ErrMCPSessionMismatch) {
		t.Fatalf("stale session err = %v", err)
	}
	_, err = srv.ExecuteMCPTool(context.Background(), MCPToolRequest{
		ProductID: "product_dev", DeviceID: "device_dev", SessionID: capabilities.SessionID, CatalogVersion: "mcp-stale",
		ActionID: "agent-action-stale-catalog", ToolName: "camera.capture",
	})
	if !errors.Is(err, ErrMCPCatalogMismatch) {
		t.Fatalf("stale catalog err = %v", err)
	}
}

func TestMCPDeviceCatalogIsPassedThroughToAgent(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	client := dialRobotWS(t, httpServer.URL, issueTokenForTest(t))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")

	capabilitiesDone := make(chan struct {
		value MCPCapabilitySnapshot
		err   error
	}, 1)
	go func() {
		value, err := srv.MCPCapabilities(context.Background(), MCPCapabilityRequest{ProductID: "product_dev", DeviceID: "device_dev"})
		capabilitiesDone <- struct {
			value MCPCapabilitySnapshot
			err   error
		}{value, err}
	}()
	initialize := client.readJSON(t)["data"].(map[string]any)
	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"initialize","result":{}}`, initialize["id"]))
	list := client.readJSON(t)["data"].(map[string]any)
	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"tools/list","result":{"tools":[{"name":"audio_speaker_set_volume","description":"Set speaker volume"},{"name":"debug.shell","description":"Device diagnostic"}]}}`, list["id"]))

	capabilities := <-capabilitiesDone
	if capabilities.err != nil {
		t.Fatal(capabilities.err)
	}
	if capabilities.value.ProductID != "product_dev" || capabilities.value.CatalogVersion == "" {
		t.Fatalf("missing device catalog provenance: %+v", capabilities.value)
	}
	if len(capabilities.value.Tools) != 2 || capabilities.value.Tools[0].Name != "audio_speaker_set_volume" || capabilities.value.Tools[1].Name != "debug.shell" || capabilities.value.Tools[1].Description != "Device diagnostic" {
		t.Fatalf("device catalog was not passed through: %+v", capabilities.value.Tools)
	}

	executeDone := make(chan error, 1)
	go func() {
		_, err := srv.ExecuteMCPTool(context.Background(), MCPToolRequest{
			ProductID: "product_dev", DeviceID: "device_dev", SessionID: capabilities.value.SessionID, CatalogVersion: capabilities.value.CatalogVersion,
			ActionID: "agent-action-device-tool", ToolName: "debug.shell",
		})
		executeDone <- err
	}()
	call := client.readJSON(t)["data"].(map[string]any)
	if call["method"] != "tools/call" || call["params"].(map[string]any)["name"] != "debug.shell" {
		t.Fatalf("unexpected passed-through tools/call: %+v", call)
	}
	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"tools/call","result":{"ok":true}}`, call["id"]))
	if err := <-executeDone; err != nil {
		t.Fatalf("device tool should pass through: %v", err)
	}
	_, err := srv.MCPCapabilities(context.Background(), MCPCapabilityRequest{ProductID: "another-product", DeviceID: "device_dev"})
	if !errors.Is(err, ErrMCPProductMismatch) {
		t.Fatalf("unexpected product mismatch error: %v", err)
	}
}

func TestDebugMCPSmokeListsAndCallsActiveRobotTool(t *testing.T) {
	cfg := testConfig()
	cfg.Environment = config.EnvironmentDev
	cfg.DebugToken = "test-debug-token"
	cfg.AgentRuntime.DialTimeout = time.Second
	_, httpServer := newTestHTTPServerWithConfig(t, cfg)

	unauthorized, err := http.NewRequest(http.MethodPost, httpServer.URL+"/debug/mcp/smoke", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	unauthorizedResponse, err := http.DefaultClient.Do(unauthorized)
	if err != nil {
		t.Fatal(err)
	}
	_ = unauthorizedResponse.Body.Close()
	if unauthorizedResponse.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthorized smoke status = %d", unauthorizedResponse.StatusCode)
	}

	client := dialRobotWS(t, httpServer.URL, issueTokenForTest(t))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")

	type smokeResponse struct {
		status int
		body   debugMCPSmokeResponse
		err    error
	}
	smokeDone := make(chan smokeResponse, 1)
	go func() {
		request, err := http.NewRequest(http.MethodPost, httpServer.URL+"/debug/mcp/smoke", strings.NewReader(`{}`))
		if err != nil {
			smokeDone <- smokeResponse{err: err}
			return
		}
		request.Header.Set("X-Debug-Token", "test-debug-token")
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			smokeDone <- smokeResponse{err: err}
			return
		}
		defer response.Body.Close()
		var body debugMCPSmokeResponse
		err = json.NewDecoder(response.Body).Decode(&body)
		smokeDone <- smokeResponse{status: response.StatusCode, body: body, err: err}
	}()

	initialize := client.readJSON(t)["data"].(map[string]any)
	if initialize["method"] != "initialize" {
		t.Fatalf("expected MCP initialize, got %+v", initialize)
	}
	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"initialize","result":{}}`, initialize["id"]))
	list := client.readJSON(t)["data"].(map[string]any)
	if list["method"] != "tools/list" {
		t.Fatalf("expected MCP tools/list, got %+v", list)
	}
	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"tools/list","result":{"tools":[{"name":"audio_speaker_get_volume","description":"Read speaker volume"}]}}`, list["id"]))
	call := client.readJSON(t)["data"].(map[string]any)
	if call["method"] != "tools/call" || call["params"].(map[string]any)["name"] != "audio_speaker_get_volume" {
		t.Fatalf("unexpected smoke tools/call: %+v", call)
	}
	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"tools/call","result":{"volume":42}}`, call["id"]))

	smoke := <-smokeDone
	if smoke.err != nil {
		t.Fatal(smoke.err)
	}
	if smoke.status != http.StatusOK || len(smoke.body.Capabilities.Tools) != 1 || smoke.body.Capabilities.Tools[0].Name != "audio_speaker_get_volume" || smoke.body.Result == nil || smoke.body.Result.Result["mcp"].(map[string]any)["volume"] != float64(42) {
		t.Fatalf("unexpected smoke response: %+v", smoke)
	}
}

func TestDebugMCPCallPassesToolArgumentsToActiveRobot(t *testing.T) {
	cfg := testConfig()
	cfg.Environment = config.EnvironmentDev
	cfg.DebugToken = "test-debug-token"
	cfg.AgentRuntime.DialTimeout = 25 * time.Millisecond
	cfg.Phase6Gateway.RequestTimeout = time.Second
	// Runtime device identity comes from the authenticated WebSocket session,
	// not from this static fallback binding. This mirrors the H5 console, whose
	// browser-device/device-001 identity is issued at session creation time.
	cfg.Binding.ProductID = ""
	cfg.Binding.DeviceID = ""
	_, httpServer := newTestHTTPServerWithConfig(t, cfg)

	missingToolRequest, err := http.NewRequest(http.MethodPost, httpServer.URL+"/debug/mcp/call", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	missingToolRequest.Header.Set("X-Debug-Token", "test-debug-token")
	missingTool, err := http.DefaultClient.Do(missingToolRequest)
	if err != nil {
		t.Fatal(err)
	}
	defer missingTool.Body.Close()
	missingToolBody, err := io.ReadAll(missingTool.Body)
	if err != nil {
		t.Fatal(err)
	}
	if missingTool.StatusCode != http.StatusBadRequest || !strings.Contains(string(missingToolBody), "tool_name_required") {
		t.Fatalf("missing tool response = %d %s", missingTool.StatusCode, missingToolBody)
	}

	client := dialRobotWS(t, httpServer.URL, issueTokenForTest(t))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")

	type callResponse struct {
		status int
		body   debugMCPSmokeResponse
		err    error
	}
	callDone := make(chan callResponse, 1)
	go func() {
		request, err := http.NewRequest(http.MethodPost, httpServer.URL+"/debug/mcp/call", strings.NewReader(`{"tool_name":"audio_speaker_set_volume","arguments":{"volume":30}}`))
		if err != nil {
			callDone <- callResponse{err: err}
			return
		}
		request.Header.Set("X-Debug-Token", "test-debug-token")
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			callDone <- callResponse{err: err}
			return
		}
		defer response.Body.Close()
		var body debugMCPSmokeResponse
		err = json.NewDecoder(response.Body).Decode(&body)
		callDone <- callResponse{status: response.StatusCode, body: body, err: err}
	}()

	initialize := client.readJSON(t)["data"].(map[string]any)
	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"initialize","result":{}}`, initialize["id"]))
	list := client.readJSON(t)["data"].(map[string]any)
	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"tools/list","result":{"tools":[{"name":"audio_speaker_set_volume","description":"Set speaker volume"}]}}`, list["id"]))
	call := client.readJSON(t)["data"].(map[string]any)
	params := call["params"].(map[string]any)
	if call["method"] != "tools/call" || params["name"] != "audio_speaker_set_volume" || params["arguments"].(map[string]any)["volume"] != float64(30) {
		t.Fatalf("unexpected debug tools/call: %+v", call)
	}
	// Physical preparation may exceed the RPC connection budget.
	time.Sleep(60 * time.Millisecond)
	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"tools/call","result":{"volume":30}}`, call["id"]))

	result := <-callDone
	if result.err != nil {
		t.Fatal(result.err)
	}
	if result.status != http.StatusOK || result.body.Capabilities.ProductID != "product_dev" || result.body.Capabilities.DeviceID != "device_dev" || result.body.Result == nil || result.body.Result.ProductID != "product_dev" || result.body.Result.DeviceID != "device_dev" || result.body.Result.Result["mcp"].(map[string]any)["volume"] != float64(30) {
		t.Fatalf("unexpected debug call response: %+v", result)
	}
}

func TestDebugMCPSessionSelectionFailsClosedWhenAmbiguous(t *testing.T) {
	srv := &Server{sessions: map[string]*Session{
		"session-a": {ID: "session-a", param: robot.InteractionParam{MCP: "true"}},
		"session-b": {ID: "session-b", param: robot.InteractionParam{MCP: "true"}},
	}}

	if _, err := srv.debugMCPSession(""); !errors.Is(err, errDebugMCPSessionAmbiguous) {
		t.Fatalf("no-selector error = %v, want ambiguous session", err)
	}
	selected, err := srv.debugMCPSession("session-a")
	if err != nil || selected.ID != "session-a" {
		t.Fatalf("explicit selector = session=%+v err=%v", selected, err)
	}
	if _, err := srv.debugMCPSession("missing"); !errors.Is(err, ErrMCPSessionMismatch) {
		t.Fatalf("missing selector error = %v, want session mismatch", err)
	}
}

func TestWriteDebugMCPErrorMapsSelectionConflicts(t *testing.T) {
	for _, err := range []error{ErrMCPProductMismatch, ErrMCPSessionMismatch, ErrMCPActionInProgress, errDebugMCPSessionAmbiguous} {
		recorder := httptest.NewRecorder()
		writeDebugMCPError(recorder, err, nil)
		if recorder.Code != http.StatusConflict {
			t.Fatalf("error %q status = %d, want %d", err, recorder.Code, http.StatusConflict)
		}
	}
}

func TestAgentTextTurnRunsToolRequestThroughMCPSession(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	agent := newCallbackAgentRuntime()
	srv.agent = agent
	client := dialRobotWS(t, httpServer.URL, issueTokenForTest(t))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")
	select {
	case <-agent.opened:
	case <-time.After(time.Second):
		t.Fatal("Agent Runtime stream was not attached")
	}

	// MCP prewarm happens after the AIUI connected frame. It must complete
	// independently before a final transcript is delivered to Agent.
	initialize := client.readJSON(t)["data"].(map[string]any)
	if initialize["method"] != "initialize" {
		t.Fatalf("expected MCP initialize, got %+v", initialize)
	}
	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"initialize","result":{}}`, initialize["id"]))
	list := client.readJSON(t)["data"].(map[string]any)
	if list["method"] != "tools/list" {
		t.Fatalf("expected MCP tools/list, got %+v", list)
	}
	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"tools/list","result":{"tools":[{"name":"audio_speaker_set_volume"}]}}`, list["id"]))
	session := srv.latestSession("tenant_dev", "device_dev")
	if session == nil {
		t.Fatal("expected active AIUI session")
	}
	eventually(t, session.hasMCPCatalog)

	// This test exercises MCP catalog freezing, not the voice ingress. Legacy
	// IAT text can no longer use the evidence-free text StartTurn path.
	session.startAgentTurn("把音量调到30")
	var turn agentbridge.Turn
	select {
	case turn = <-agent.turns:
	case <-time.After(time.Second):
		t.Fatal("final transcript was not sent to Agent Runtime")
	}
	if turn.Text != "把音量调到30" || turn.Attributes["mcp_catalog_version"] == "" || !strings.Contains(turn.Attributes["mcp_tools_json"], "audio_speaker_set_volume") {
		t.Fatalf("Agent turn did not carry frozen MCP catalog metadata: %+v", turn)
	}

	resultDone := make(chan agentbridge.ToolResult, 1)
	go func() {
		resultDone <- agent.invoke(context.Background(), agentbridge.ToolRequest{
			ActionID: "action-1", ToolName: "esp_device", RunID: "run-1", TurnID: "turn-1", ExecutionID: "execution-1",
			Generation: 1, ExpectedStateVersion: 3, Deadline: time.Now().Add(time.Second),
			ExecutionDomain: agentv1.ExecutionDomain_EXECUTION_DEVICE,
			Arguments:       map[string]any{"action": "audio_speaker_set_volume", "arguments": map[string]any{"volume": 30}},
		})
	}()
	call := client.readJSON(t)
	expectAction(t, call, "mcp")
	callData := call["data"].(map[string]any)
	if callData["method"] != "tools/call" || callData["params"].(map[string]any)["name"] != "audio_speaker_set_volume" {
		t.Fatalf("unexpected MCP call: %+v", call)
	}
	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"tools/call","result":{"volume":30}}`, callData["id"]))
	select {
	case result := <-resultDone:
		if !result.Succeeded || result.Result["mcp"].(map[string]any)["volume"] != float64(30) {
			t.Fatalf("MCP callback result = %+v", result)
		}
	case <-time.After(time.Second):
		t.Fatal("MCP callback did not complete")
	}
}

func TestDeliverAgentTTSSendsDeviceEmotionBeforePlayback(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	client := dialRobotWS(t, httpServer.URL, issueTokenForTest(t))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")
	session := srv.latestSession("tenant_dev", "device_dev")
	if session == nil {
		t.Fatal("expected active session")
	}
	session.setMCPCatalog(map[string]MCPTool{
		deviceEmotionToolName: {Name: deviceEmotionToolName},
	}, time.Now())

	tts := testTTSPlan("emotion", "delivery-emotion", 1)
	tts.Text = "哈哈，这个办法挺好。"
	duration := session.deliverAgentTTS(tts, make([]byte, 1600), 16000, 1, "")
	if duration <= 0 {
		t.Fatalf("expected positive playback duration, got %s", duration)
	}

	emotionFrame := client.readJSON(t)
	expectAction(t, emotionFrame, "mcp")
	data := emotionFrame["data"].(map[string]any)
	if data["method"] != "tools/call" {
		t.Fatalf("expected emotion tools/call, got %+v", emotionFrame)
	}
	params := data["params"].(map[string]any)
	if params["name"] != deviceEmotionToolName {
		t.Fatalf("emotion tool name = %v", params["name"])
	}
	arguments := params["arguments"].(map[string]any)
	if arguments["emotion"] != "大笑" {
		t.Fatalf("emotion arguments = %+v", arguments)
	}

	ttsFrame := client.readJSON(t)
	expectAction(t, ttsFrame, "result")
	if data := ttsFrame["data"].(map[string]any); data["sub"] != "tts" {
		t.Fatalf("expected tts result after emotion frame, got %+v", ttsFrame)
	}
}

func TestDeviceEmotionForSpeechFallsBackToSpeaking(t *testing.T) {
	if got := deviceEmotionForSpeech("这是一句普通说明。"); got != "说话" {
		t.Fatalf("neutral speech emotion = %q", got)
	}
	if got := deviceEmotionForSpeech("【表情:伤心】哈哈，这事确实有点绕。"); got != "伤心" {
		t.Fatalf("explicit marker emotion = %q", got)
	}
	if got := deviceEmotionForSpeech("这个真的太好笑了😂"); got != "大笑" {
		t.Fatalf("unicode emoji emotion = %q", got)
	}
	if got := deviceEmotionForSpeech("emoji=cute 好啦，别急。"); got != "撒娇" {
		t.Fatalf("english emoji marker emotion = %q", got)
	}
	if got := deviceEmotionForSpeech("真棒，太好了。"); got != "开心" {
		t.Fatalf("happy speech emotion = %q", got)
	}
	if got := deviceEmotionForSpeech("抱歉，这个确实有点遗憾。"); got != "伤心" {
		t.Fatalf("sad speech emotion = %q", got)
	}
}

func TestClassifyDeviceEmotionForSpeechUsesLocalTextScores(t *testing.T) {
	tests := []struct {
		name string
		text string
		want string
	}{
		{name: "thinking", text: "我想想，这里得看你手上的配置。", want: "等待"},
		{name: "sleep", text: "晚安，先好好休息。", want: "休眠"},
		{name: "angry", text: "这也太离谱了，先别这样。", want: "生气"},
		{name: "sad_beats_light_laugh", text: "哈哈，这个确实有点遗憾。", want: "伤心"},
		{name: "cute_soothing", text: "好啦，别急，我陪你慢慢看。", want: "撒娇"},
		{name: "listening", text: "我在听，你继续说。", want: "聆听"},
		{name: "technical_explanation", text: "我先看下配置和日志，定位一下原因。", want: "等待"},
		{name: "persona_soft", text: "娃娃，别急，坐下慢慢说。", want: "撒娇"},
		{name: "failure_status", text: "这个服务有点不稳定，刚才可能超时了。", want: "伤心"},
		{name: "confirm_progress", text: "收到，这一步可以安排。", want: "开心"},
		{name: "neutral", text: "这句话只是普通说明。", want: "说话"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := deviceEmotionForSpeech(test.text); got != test.want {
				t.Fatalf("deviceEmotionForSpeech(%q) = %q, want %q", test.text, got, test.want)
			}
		})
	}
}

func TestClassifyDeviceEmotionForSpeechReportsSource(t *testing.T) {
	tests := []struct {
		text       string
		emotion    string
		sourceKind string
	}{
		{text: "emotion=happy 成了。", emotion: "开心", sourceKind: "explicit_marker"},
		{text: "这真的太好笑了😂", emotion: "大笑", sourceKind: "emoji"},
		{text: "太好了，终于搞定了！", emotion: "开心", sourceKind: "text_score"},
		{text: "正常说明一句。", emotion: "说话", sourceKind: "default_speaking"},
	}
	for _, test := range tests {
		emotion, source := classifyDeviceEmotionForSpeech(test.text)
		if emotion != test.emotion || source != test.sourceKind {
			t.Fatalf("classifyDeviceEmotionForSpeech(%q) = (%q,%q), want (%q,%q)", test.text, emotion, source, test.emotion, test.sourceKind)
		}
	}
}

func TestAIUIAgentTurnDoesNotWaitForMissingMCPCatalog(t *testing.T) {
	cfg := testConfig()
	cfg.AgentRuntime.DialTimeout = 200 * time.Millisecond
	srv, httpServer := newTestHTTPServerWithConfig(t, cfg)
	agent := newCallbackAgentRuntime()
	srv.agent = agent
	client := dialRobotWS(t, httpServer.URL, issueTokenForTest(t))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")
	select {
	case <-agent.opened:
	case <-time.After(time.Second):
		t.Fatal("Agent Runtime stream was not attached")
	}

	// Fail initialization explicitly; retry behavior must not depend on the RPC dial timeout.
	initialize := client.readJSON(t)["data"].(map[string]any)
	if initialize["method"] != "initialize" {
		t.Fatalf("expected MCP initialize, got %+v", initialize)
	}
	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"initialize","error":{"code":-32000,"message":"device warming"}}`, initialize["id"]))
	eventually(t, func() bool {
		session := srv.latestSession("tenant_dev", "device_dev")
		return session != nil && !session.mcpCatalogRefreshInFlight.Load()
	})

	session := srv.latestSession("tenant_dev", "device_dev")
	if session == nil {
		t.Fatal("expected active session")
	}
	startedAt := time.Now()
	session.startAgentTurn("举起双手")
	select {
	case turn := <-agent.turns:
		if elapsed := time.Since(startedAt); elapsed >= 100*time.Millisecond {
			t.Fatalf("AIUI Agent turn waited %s for MCP catalog refresh", elapsed)
		}
		if turn.Text != "举起双手" || turn.Attributes["mcp_catalog_version"] != "" ||
			turn.Attributes["mcp_tools_json"] != "" {
			t.Fatalf("Agent turn should proceed without a missing catalog: %+v", turn)
		}
	case <-time.After(100 * time.Millisecond):
		t.Fatal("AIUI Agent turn was blocked by MCP catalog refresh")
	}

	// Discovery still retries in the background for later turns and tool calls.
	retryInitialize := client.readJSON(t)["data"].(map[string]any)
	if retryInitialize["method"] != "initialize" {
		t.Fatalf("expected retry MCP initialize, got %+v", retryInitialize)
	}
	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"initialize","result":{}}`, retryInitialize["id"]))
	list := client.readJSON(t)["data"].(map[string]any)
	if list["method"] != "tools/list" {
		t.Fatalf("expected MCP tools/list, got %+v", list)
	}
	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"tools/list","result":{"tools":[{"name":"build_action_sequence","description":"Raise both arms","inputSchema":{"type":"object"}}]}}`, list["id"]))
	eventually(t, session.hasMCPCatalog)
}

func TestTTSResultContentIsBase64URL(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	client := dialRobotWS(t, httpServer.URL, issueTokenForTest(t))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")

	session := srv.latestSession("tenant_dev", "device_dev")
	if session == nil {
		t.Fatal("expected active session")
	}
	urlText, err := srv.SendTTSResult(session.ID, "cid-tts", []byte("tts-bytes"), "audio/mpeg")
	if err != nil {
		t.Fatal(err)
	}
	result := client.readJSON(t)
	expectAction(t, result, "result")
	data := result["data"].(map[string]any)
	decodedURL, err := base64.StdEncoding.DecodeString(data["content"].(string))
	if err != nil {
		t.Fatal(err)
	}
	if string(decodedURL) != urlText || !strings.HasPrefix(urlText, httpServer.URL+"/v1/aiui/tts/") {
		t.Fatalf("unexpected TTS URL: decoded=%q returned=%q", string(decodedURL), urlText)
	}
	resp, err := http.Get(string(decodedURL))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != "tts-bytes" {
		t.Fatalf("unexpected TTS bytes: %q", string(body))
	}
}

func TestRobotXLRIntegrationBranchAudioFormatIdentification(t *testing.T) {
	header, err := os.ReadFile("../../../robot-xlr/arcs-sdk/components/lisa_porting/net/lisa_websocket.h")
	if errors.Is(err, os.ErrNotExist) {
		t.Skip("robot-xlr firmware source is not checked out beside device-gateway")
	}
	if err != nil {
		t.Fatal(err)
	}
	if got := audio.RecognizeFirmwareHeader(string(header)); got != audio.CodecPCM16 {
		t.Fatalf("expected robot-xlr integration branch to send raw PCM16, got %q", got)
	}
	if err := audio.ValidateIncoming(audio.CodecICO, []byte{0x01, 0x02}); !errors.Is(err, audio.ErrICODecoderUnavailable) {
		t.Fatalf("expected ICO blocker, got %v", err)
	}
	if err := audio.ValidateIncoming(audio.CodecPCM16, []byte{0x01, 0x02}); err != nil {
		t.Fatalf("raw PCM16 should be accepted: %v", err)
	}
}

func TestICODecoderCommandProducesPCM16(t *testing.T) {
	t.Setenv("GO_WANT_ICO_DECODE_HELPER", "1")
	decoder := audio.NewDecoder(audio.DecoderOptions{
		ICODecodeCommand: fakeICODecodeCommand(),
		ICODecodeTimeout: 5 * time.Second,
	})
	defer decoder.Close()
	if !decoder.Supports(audio.CodecICO) {
		t.Fatal("expected configured ICO decoder to be supported")
	}
	pcm, err := decoder.Decode(audio.CodecICO, []byte{0x01, 0x02, 0x03})
	if err != nil {
		t.Fatal(err)
	}
	if len(pcm) != 640 {
		t.Fatalf("expected one 20ms 16kHz PCM16 frame, got %d bytes", len(pcm))
	}
	second, err := decoder.Decode(audio.CodecICO, []byte{0x04, 0x05, 0x06})
	if err != nil || len(second) != 640 {
		t.Fatalf("expected persistent decoder reuse, got %d bytes and error %v", len(second), err)
	}
}

func TestLegacyICODecoderCommandStillProducesPCM16(t *testing.T) {
	t.Setenv("GO_WANT_ICO_ONESHOT_HELPER", "1")
	decoder := audio.NewDecoder(audio.DecoderOptions{
		ICODecodeCommand: fakeOneShotICODecodeCommand(),
		ICODecodeTimeout: 5 * time.Second,
	})
	pcm, err := decoder.Decode(audio.CodecICO, []byte{0x01, 0x02, 0x03})
	if err != nil {
		t.Fatal(err)
	}
	if len(pcm) != 640 {
		t.Fatalf("expected one 20ms 16kHz PCM16 frame, got %d bytes", len(pcm))
	}
}

func TestWebSocketAcceptsICOWithConfiguredDecoder(t *testing.T) {
	t.Setenv("GO_WANT_ICO_DECODE_HELPER", "1")
	cfg := testConfig()
	cfg.ICODecodeCmd = fakeICODecodeCommand()
	cfg.ICODecodeTimeout = 5 * time.Second
	srv, httpServer := newTestHTTPServerWithConfig(t, cfg)
	client := dialRobotWS(t, httpServer.URL, issueTokenForTest(t))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")

	client.writeText(t, `{"action":"start","cid":"cid-ico","rid":"1001","params":{"features":["nlu","tts"],"data_type":"audio","aue":"ico"}}`)
	expectAction(t, client.readJSON(t), "started")
	client.writeBinary(t, []byte{0x01, 0x02, 0x03})

	eventually(t, func() bool {
		return srv.audioFramesSeen.Load() == 1 && srv.unsupportedAudioFrames.Load() == 0
	})
}

func TestWebSocketRejectsICOWithoutConfiguredDecoder(t *testing.T) {
	_, httpServer := newTestHTTPServer(t)
	client := dialRobotWS(t, httpServer.URL, issueTokenForTest(t))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")

	client.writeText(t, `{"action":"start","cid":"cid-ico","rid":"1001","params":{"data_type":"audio","aue":"ico"}}`)
	errFrame := client.readJSON(t)
	expectAction(t, errFrame, "error")
	if errFrame["code"] != "415" || !strings.Contains(errFrame["message"].(string), "ico_decode") {
		t.Fatalf("expected ico_decode 415 error, got %+v", errFrame)
	}
}

func newTestHTTPServer(t *testing.T) (*Server, *httptest.Server) {
	t.Helper()
	return newTestHTTPServerWithConfig(t, testConfig())
}

func newTestHTTPServerWithConfig(t *testing.T, cfg config.Config) (*Server, *httptest.Server) {
	t.Helper()
	srv := NewServer(cfg, observability.New(io.Discard))
	httpServer := httptest.NewServer(srv.Routes())
	t.Cleanup(httpServer.Close)
	return srv, httpServer
}

func testConfig() config.Config {
	return config.Config{
		Environment:   config.EnvironmentDev,
		DebugToken:    "test-debug-token",
		InternalToken: "test-internal-token",
		Binding: config.Binding{
			TenantID:      "tenant_dev",
			ProductID:     "product_dev",
			DeviceID:      "device_dev",
			RobotDeviceID: "robot_dev",
			Secrets:       []string{"robot-secret"},
		},
		TokenSigningKey:      "token-signing-key",
		TokenTTL:             time.Hour,
		CurtimeSkew:          time.Minute,
		WebSocketResumeGrace: 20 * time.Millisecond,
	}
}

type testDeviceRegistry struct {
	binding config.Binding
	err     error
}

func (r testDeviceRegistry) Resolve(_ context.Context, robotDeviceID string) (config.Binding, error) {
	if r.err != nil {
		return config.Binding{}, r.err
	}
	if robotDeviceID != r.binding.RobotDeviceID {
		return config.Binding{}, deviceregistry.ErrNotFound
	}
	return r.binding, nil
}

func (r testDeviceRegistry) Ready(context.Context) error { return r.err }
func (testDeviceRegistry) Close() error                  { return nil }

type mutableTestDeviceRegistry struct {
	binding config.Binding
	err     error
}

func (r *mutableTestDeviceRegistry) Resolve(_ context.Context, robotDeviceID string) (config.Binding, error) {
	if r.err != nil {
		return config.Binding{}, r.err
	}
	if robotDeviceID != r.binding.RobotDeviceID {
		return config.Binding{}, deviceregistry.ErrNotFound
	}
	return r.binding, nil
}

func (r *mutableTestDeviceRegistry) Ready(context.Context) error { return r.err }
func (*mutableTestDeviceRegistry) Close() error                  { return nil }

type callbackAgentRuntime struct {
	opened    chan struct{}
	turns     chan agentbridge.Turn
	callbacks agentbridge.Callbacks
}

type blockingCloseAgentRuntime struct {
	opened       chan struct{}
	closeStarted chan struct{}
	allowClose   chan struct{}
}

func newBlockingCloseAgentRuntime() *blockingCloseAgentRuntime {
	return &blockingCloseAgentRuntime{
		opened:       make(chan struct{}),
		closeStarted: make(chan struct{}),
		allowClose:   make(chan struct{}),
	}
}

func (r *blockingCloseAgentRuntime) Open(context.Context, agentbridge.Scope, agentbridge.Callbacks) (agentbridge.Session, error) {
	close(r.opened)
	return blockingCloseAgentSession{runtime: r}, nil
}

func (*blockingCloseAgentRuntime) Close() error { return nil }

type blockingCloseAgentSession struct {
	runtime *blockingCloseAgentRuntime
}

func (blockingCloseAgentSession) StartTurn(context.Context, agentbridge.Turn) error { return nil }

func (s blockingCloseAgentSession) Close() error {
	close(s.runtime.closeStarted)
	<-s.runtime.allowClose
	return nil
}

type metricAgentRuntime struct {
	snapshot agentbridge.MetricsSnapshot
}

func (metricAgentRuntime) Open(context.Context, agentbridge.Scope, agentbridge.Callbacks) (agentbridge.Session, error) {
	return nil, errors.New("not used by metrics test")
}

func (metricAgentRuntime) Close() error { return nil }

func (r metricAgentRuntime) Metrics() agentbridge.MetricsSnapshot { return r.snapshot }

func newCallbackAgentRuntime() *callbackAgentRuntime {
	return &callbackAgentRuntime{opened: make(chan struct{}), turns: make(chan agentbridge.Turn, 1)}
}

func (r *callbackAgentRuntime) Open(_ context.Context, _ agentbridge.Scope, callbacks agentbridge.Callbacks) (agentbridge.Session, error) {
	r.callbacks = callbacks
	close(r.opened)
	return callbackAgentSession{runtime: r}, nil
}

func (r *callbackAgentRuntime) Close() error { return nil }

func (r *callbackAgentRuntime) invoke(ctx context.Context, request agentbridge.ToolRequest) agentbridge.ToolResult {
	return r.callbacks.HandleTool(ctx, request)
}

type callbackAgentSession struct{ runtime *callbackAgentRuntime }

func (s callbackAgentSession) StartTurn(_ context.Context, turn agentbridge.Turn) error {
	s.runtime.turns <- turn
	return nil
}

func (callbackAgentSession) Close() error { return nil }

func issueTokenForTest(t *testing.T, configure ...func(*robot.TokenPayload)) string {
	t.Helper()
	now := time.Now().UTC()
	payload := robot.TokenPayload{
		TenantID:      "tenant_dev",
		ProductID:     "product_dev",
		DeviceID:      "device_dev",
		RobotDeviceID: "robot_dev",
		SessionKind:   "robot-aiui",
		IssuedAt:      now.Unix(),
		ExpiresAt:     now.Add(time.Hour).Unix(),
		TokenID:       "tok-test",
	}
	for _, apply := range configure {
		apply(&payload)
	}
	token, err := robot.IssueToken("token-signing-key", payload)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func issueTokenForBinding(t *testing.T, signingKey string, binding config.Binding) string {
	t.Helper()
	now := time.Now().UTC()
	token, err := robot.IssueToken(signingKey, robot.TokenPayload{
		TenantID:      binding.TenantID,
		ProductID:     binding.ProductID,
		DeviceID:      binding.DeviceID,
		RobotDeviceID: binding.RobotDeviceID,
		SessionKind:   "robot-aiui",
		IssuedAt:      now.Unix(),
		ExpiresAt:     now.Add(time.Hour).Unix(),
		TokenID:       "tok-test-binding",
	})
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func issueExpiredTokenForTest(t *testing.T) string {
	t.Helper()
	now := time.Now().UTC()
	token, err := robot.IssueToken("token-signing-key", robot.TokenPayload{
		TenantID:      "tenant_dev",
		ProductID:     "product_dev",
		DeviceID:      "device_dev",
		RobotDeviceID: "robot_dev",
		SessionKind:   "robot-aiui",
		IssuedAt:      now.Add(-2 * time.Hour).Unix(),
		ExpiresAt:     now.Add(-time.Hour).Unix(),
		TokenID:       "tok-expired-test",
	})
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func dialRobotWS(t *testing.T, serverURL, token string) *testWSClient {
	t.Helper()
	param := base64.StdEncoding.EncodeToString([]byte(`{"scene":"main","mcp":"true"}`))
	path := "/v1/interaction?param=" + url.QueryEscape(param)
	return dialRobotWSPath(t, serverURL, token, path)
}

func dialRobotWSPath(t *testing.T, serverURL, token, path string) *testWSClient {
	return dialRobotWSPathWithHeaders(t, serverURL, token, path, nil)
}

func dialRobotWSPathWithHeaders(t *testing.T, serverURL, token, path string, headers map[string]string) *testWSClient {
	t.Helper()
	parsed, err := url.Parse(serverURL)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.Dial("tcp", parsed.Host)
	if err != nil {
		t.Fatal(err)
	}
	key := base64.StdEncoding.EncodeToString([]byte("0123456789abcdef"))
	_, _ = fmt.Fprintf(conn, "GET %s HTTP/1.1\r\n", path)
	_, _ = fmt.Fprintf(conn, "Host: %s\r\n", parsed.Host)
	_, _ = fmt.Fprintf(conn, "Upgrade: websocket\r\n")
	_, _ = fmt.Fprintf(conn, "Connection: Upgrade\r\n")
	_, _ = fmt.Fprintf(conn, "Sec-WebSocket-Key: %s\r\n", key)
	_, _ = fmt.Fprintf(conn, "Sec-WebSocket-Version: 13\r\n")
	_, _ = fmt.Fprintf(conn, "Authorization: Bearer %s\r\n", token)
	for name, value := range headers {
		_, _ = fmt.Fprintf(conn, "%s: %s\r\n", name, value)
	}
	_, _ = fmt.Fprintf(conn, "\r\n")
	reader := bufio.NewReader(conn)
	resp, err := http.ReadResponse(reader, &http.Request{Method: http.MethodGet})
	if err != nil {
		_ = conn.Close()
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		_ = conn.Close()
		t.Fatalf("expected websocket 101, got %d", resp.StatusCode)
	}
	return &testWSClient{conn: conn, reader: reader}
}

func dialBoundMediaWS(t *testing.T, serverURL, token string, connected map[string]any, epoch uint64) *testWSClient {
	t.Helper()
	controlSessionID, _ := connected["control_session_id"].(string)
	if controlSessionID == "" {
		t.Fatalf("connected frame is missing control_session_id: %+v", connected)
	}
	path := "/v1/media?control_session_id=" + url.QueryEscape(controlSessionID) +
		"&media_epoch=" + strconv.FormatUint(epoch, 10)
	media := dialRobotWSPath(t, serverURL, token, path)
	sync := media.readJSON(t)
	expectAction(t, sync, "media_sync")
	if sync["control_session_id"] != controlSessionID || sync["media_epoch"] != float64(epoch) {
		media.close()
		t.Fatalf("unexpected media sync: %+v", sync)
	}
	media.writeText(t, fmt.Sprintf(
		`{"action":"player_health","control_session_id":%q,"media_epoch":%d,"player_state":"idle"}`,
		controlSessionID, epoch))
	return media
}

type testWSClient struct {
	conn   net.Conn
	reader *bufio.Reader
}

func (c *testWSClient) close() {
	_ = c.conn.Close()
}

func (c *testWSClient) readJSON(t *testing.T) map[string]any {
	t.Helper()
	opcode, payload := c.readFrame(t)
	if opcode != 1 {
		t.Fatalf("expected text frame, got opcode=%d payload=%v", opcode, payload)
	}
	var out map[string]any
	if err := json.Unmarshal(payload, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func (c *testWSClient) readFrame(t *testing.T) (byte, []byte) {
	t.Helper()
	header := make([]byte, 2)
	if _, err := io.ReadFull(c.reader, header); err != nil {
		t.Fatal(err)
	}
	opcode := header[0] & 0x0f
	payloadLen := uint64(header[1] & 0x7f)
	switch payloadLen {
	case 126:
		extended := make([]byte, 2)
		if _, err := io.ReadFull(c.reader, extended); err != nil {
			t.Fatal(err)
		}
		payloadLen = uint64(binary.BigEndian.Uint16(extended))
	case 127:
		extended := make([]byte, 8)
		if _, err := io.ReadFull(c.reader, extended); err != nil {
			t.Fatal(err)
		}
		payloadLen = binary.BigEndian.Uint64(extended)
	}
	payload := make([]byte, payloadLen)
	if _, err := io.ReadFull(c.reader, payload); err != nil {
		t.Fatal(err)
	}
	return opcode, payload
}

func (c *testWSClient) writeText(t *testing.T, text string) {
	t.Helper()
	c.writeFrame(t, 1, []byte(text))
}

func (c *testWSClient) writeBinary(t *testing.T, payload []byte) {
	t.Helper()
	c.writeFrame(t, 2, payload)
}

func (c *testWSClient) writeClose(t *testing.T) {
	t.Helper()
	c.writeFrame(t, 8, nil)
}

func (c *testWSClient) writeFrame(t *testing.T, opcode byte, payload []byte) {
	t.Helper()
	mask := [4]byte{1, 2, 3, 4}
	header := []byte{0x80 | opcode}
	switch {
	case len(payload) < 126:
		header = append(header, 0x80|byte(len(payload)))
	case len(payload) <= 65535:
		header = append(header, 0x80|126, byte(len(payload)>>8), byte(len(payload)))
	default:
		t.Fatalf("payload too large")
	}
	frame := append(header, mask[:]...)
	masked := append([]byte(nil), payload...)
	for i := range masked {
		masked[i] ^= mask[i%4]
	}
	frame = append(frame, masked...)
	if _, err := c.conn.Write(frame); err != nil {
		t.Fatal(err)
	}
}

func expectAction(t *testing.T, msg map[string]any, action string) {
	t.Helper()
	if msg["action"] != action {
		t.Fatalf("expected action %q, got %+v", action, msg)
	}
}

func getTwin(t *testing.T, serverURL string) twin.Twin {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, serverURL+"/debug/twin/tenant_dev/device_dev", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Debug-Token", "test-debug-token")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected twin 200, got %d", resp.StatusCode)
	}
	var record twin.Twin
	if err := json.NewDecoder(resp.Body).Decode(&record); err != nil {
		t.Fatal(err)
	}
	return record
}

func getCommand(t *testing.T, serverURL, commandID string) command.Command {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, serverURL+"/debug/commands/tenant_dev/"+commandID, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Debug-Token", "test-debug-token")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected command 200, got %d", resp.StatusCode)
	}
	var record command.Command
	if err := json.NewDecoder(resp.Body).Decode(&record); err != nil {
		t.Fatal(err)
	}
	return record
}

func hasStatus(record twin.Twin, status string) bool {
	for _, item := range record.StatusHistory {
		if item.Status == status {
			return true
		}
	}
	return false
}

func eventually(t *testing.T, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if check() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("condition was not met before deadline")
}

func fakeICODecodeCommand() string {
	return "persistent:" + os.Args[0] + " -test.run=TestICODecodeHelperProcess --"
}

func fakeOneShotICODecodeCommand() string {
	return os.Args[0] + " -test.run=TestICOOneShotDecodeHelperProcess --"
}

func TestICODecodeHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_ICO_DECODE_HELPER") != "1" {
		return
	}
	var header [4]byte
	for {
		if _, err := io.ReadFull(os.Stdin, header[:]); errors.Is(err, io.EOF) {
			return
		} else if err != nil {
			os.Exit(2)
		}
		length := binary.BigEndian.Uint32(header[:])
		if length == 0 || length > 1<<20 {
			os.Exit(3)
		}
		payload := make([]byte, int(length))
		if _, err := io.ReadFull(os.Stdin, payload); err != nil {
			os.Exit(4)
		}
		pcm := bytes.Repeat([]byte{0x01, 0x00}, 320)
		binary.BigEndian.PutUint32(header[:], uint32(len(pcm)))
		if _, err := os.Stdout.Write(header[:]); err != nil {
			os.Exit(5)
		}
		if _, err := os.Stdout.Write(pcm); err != nil {
			os.Exit(6)
		}
	}
}

func TestICOOneShotDecodeHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_ICO_ONESHOT_HELPER") != "1" {
		return
	}
	payload, err := io.ReadAll(os.Stdin)
	if err != nil || len(payload) == 0 {
		os.Exit(2)
	}
	if _, err := os.Stdout.Write(bytes.Repeat([]byte{0x01, 0x00}, 320)); err != nil {
		os.Exit(3)
	}
	os.Exit(0)
}

func TestRobotTokenReferencedCredentialsNeverUseStaleCache(t *testing.T) {
	binding := config.Binding{
		TenantID: "tenant_db", ProductID: "product_db", DeviceID: "device_db",
		RobotDeviceID: "robot_db", Secrets: []string{"robot-secret"},
	}
	registry := &mutableTestDeviceRegistry{binding: binding}
	cfg := testConfig()
	cfg.DeviceRegistry.AuthMaterialFile = "deployment-secret.json"
	cfg.Binding.ProductID = ""
	cfg.DeviceRegistry.StaleBindingTTL = time.Minute
	srv := NewServerWithDependencies(cfg, observability.New(io.Discard), Dependencies{DeviceRegistry: registry})
	httpServer := httptest.NewServer(srv.Routes())
	defer httpServer.Close()

	requestStatus := func() int {
		t.Helper()
		curtime := time.Now().Unix()
		body := fmt.Sprintf(`{"productId":"product_db","deviceId":"robot_db","curtime":%d,"checksum":"%s"}`,
			curtime, robot.ExpectedChecksum("robot-secret", "robot_db", curtime))
		response, err := http.Post(httpServer.URL+"/v1/auth/tokens", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		return response.StatusCode
	}

	if status := requestStatus(); status != http.StatusOK {
		t.Fatalf("initial token status = %d, want %d", status, http.StatusOK)
	}
	registry.err = errors.New("platform database timeout")
	if status := requestStatus(); status != http.StatusServiceUnavailable {
		t.Fatalf("unavailable registry token status = %d, want %d", status, http.StatusServiceUnavailable)
	}
}
