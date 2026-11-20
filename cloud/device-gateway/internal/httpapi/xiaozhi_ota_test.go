package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"device-gateway/internal/config"
	"device-gateway/internal/observability"
	"device-gateway/internal/robot"
)

func TestXiaozhiDevOTAIssuesBoundShortLivedToken(t *testing.T) {
	cfg := testConfig()
	cfg.Environment = config.EnvironmentTest
	cfg.XiaozhiOTABootstrapEnabled = true
	cfg.PublicBaseURL = "http://192.168.31.111:18080"
	cfg.XiaozhiDevBootstrapToken = "local-bootstrap"
	srv := NewServer(cfg, observability.New(io.Discard))
	request := httptest.NewRequest(
		http.MethodPost,
		"/xiaozhi/ota/?bootstrap="+url.QueryEscape(cfg.XiaozhiDevBootstrapToken),
		nil,
	)
	request.Header.Set("Device-Id", "robot_dev")
	request.Header.Set("Client-Id", "client-test")
	response := httptest.NewRecorder()

	srv.Routes().ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
	var body struct {
		WebSocket struct {
			URL     string `json:"url"`
			Token   string `json:"token"`
			Version int    `json:"version"`
		} `json:"websocket"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.WebSocket.URL != "ws://192.168.31.111:18080/xiaozhi/v1/ws" ||
		body.WebSocket.Version != robot.XiaozhiProtocolVersion {
		t.Fatalf("unexpected OTA response: %+v", body.WebSocket)
	}
	payload, err := robot.VerifyToken(cfg.TokenSigningKey, body.WebSocket.Token, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if payload.RobotDeviceID != "robot_dev" || payload.DeviceID != "device_dev" || payload.TenantID != "tenant_dev" {
		t.Fatalf("unexpected trusted token binding: %+v", payload)
	}
	if response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", response.Header().Get("Cache-Control"))
	}
}

func TestXiaozhiDevOTARejectsInvalidBootstrap(t *testing.T) {
	cfg := testConfig()
	cfg.XiaozhiOTABootstrapEnabled = true
	cfg.PublicBaseURL = "http://192.168.31.111:18080"
	cfg.XiaozhiDevBootstrapToken = "local-bootstrap"
	srv := NewServer(cfg, observability.New(io.Discard))
	request := httptest.NewRequest(http.MethodPost, "/xiaozhi/ota/?bootstrap=wrong", nil)
	request.Header.Set("Device-Id", "robot_dev")
	response := httptest.NewRecorder()

	srv.Routes().ServeHTTP(response, request)

	if response.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusUnauthorized)
	}
}

func TestXiaozhiDevOTARouteIsNotRegisteredOutsideDev(t *testing.T) {
	cfg := testConfig()
	cfg.Environment = config.EnvironmentProd
	cfg.XiaozhiOTABootstrapEnabled = true
	cfg.XiaozhiDevBootstrapToken = "must-not-enable-route"
	srv := NewServer(cfg, observability.New(io.Discard))
	request := httptest.NewRequest(http.MethodPost, "/xiaozhi/ota/?bootstrap=must-not-enable-route", nil)
	response := httptest.NewRecorder()

	srv.Routes().ServeHTTP(response, request)

	if response.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusNotFound)
	}
}

func TestXiaozhiWebSocketURL(t *testing.T) {
	for _, test := range []struct {
		base string
		want string
	}{
		{base: "http://192.168.31.111:18080", want: "ws://192.168.31.111:18080/xiaozhi/v1/ws"},
		{base: "https://gateway.example/base?ignored=true", want: "wss://gateway.example/xiaozhi/v1/ws"},
	} {
		got, err := xiaozhiWebSocketURL(test.base)
		if err != nil {
			t.Fatalf("xiaozhiWebSocketURL(%q): %v", test.base, err)
		}
		if got != test.want {
			t.Fatalf("xiaozhiWebSocketURL(%q) = %q, want %q", test.base, got, test.want)
		}
	}
}
