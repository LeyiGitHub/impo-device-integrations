package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"device-gateway/internal/observability"
	"device-gateway/internal/robot"
)

func TestConsumerDeviceConfigRefreshAppliesToOnlineSession(t *testing.T) {
	consumer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/internal/gateway/v1/devices/device_dev/config" {
			t.Fatalf("unexpected consumer request: %s %s", r.Method, r.URL.String())
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"device_id":"device_dev",
			"revision":31,
			"tts":{"engine":"VOLC_DOUBAO_TTS","voice_id":"zh_female_peiqi_uranus_bigtts","speed":1},
			"resolved_wake_word":{"enabled":true,"primary":"小蓝","aliases":["蓝蓝"],"source":"persona_wake_words","config_revision":31,"persona_revision":8},
			"interaction":{"mode":"full_duplex","followup_idle_seconds":80,"followup_policy_mode":"staged_wake_word","followup_open_percent":25,"auto_companion_mode_enabled":false}
		}`))
	}))
	defer consumer.Close()

	cfg := testConfig()
	cfg.ConsumerServiceURL = consumer.URL
	srv := NewServer(cfg, observability.New(io.Discard))
	session := newSession(context.Background(), srv, cfg.Binding, nil, robot.InteractionParam{}, "http://gateway.test")
	defer session.cancel()
	session.ID = "session-config-refresh"
	session.ConnectedAt = time.Now().UTC()
	srv.sessionsMu.Lock()
	srv.sessions[session.ID] = session
	srv.sessionsMu.Unlock()

	req := httptest.NewRequest(http.MethodPost, "/internal/consumer/v1/devices/device_dev/config/refresh", nil)
	req.Header.Set(internalTokenHeader, cfg.InternalToken)
	response := httptest.NewRecorder()
	srv.Routes().ServeHTTP(response, req)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", response.Code, http.StatusOK, response.Body.String())
	}
	var actual deviceConfigRefreshResponse
	if err := json.NewDecoder(response.Body).Decode(&actual); err != nil {
		t.Fatal(err)
	}
	if actual.DeviceID != "device_dev" || actual.SessionID != session.ID || actual.Revision != 31 || !actual.Online || !actual.Applied {
		t.Fatalf("refresh response = %+v", actual)
	}
	if got := session.currentSelectedTTSVoiceID(); got != "zh_female_peiqi_uranus_bigtts" {
		t.Fatalf("voice id = %q", got)
	}
	if !session.currentInteractionContinuous() || !session.currentPlaybackBargeInEnabled() {
		t.Fatalf("interaction continuous=%v barge_in=%v, want full duplex",
			session.currentInteractionContinuous(), session.currentPlaybackBargeInEnabled())
	}
	if got := session.followupIdleTimeout(); got != 80*time.Second {
		t.Fatalf("followup idle timeout = %s, want 80s", got)
	}
	session.followupGateMu.Lock()
	latest := session.followupLatest
	session.followupGateMu.Unlock()
	if !latest.Enabled || latest.Revision != 31 || latest.OpenPercent != 25 ||
		len(latest.WakeWords) != 2 || latest.WakeWords[0] != "小蓝" || latest.WakeWords[1] != "蓝蓝" {
		t.Fatalf("followup config = %+v", latest)
	}
}

func TestConsumerDeviceConfigRefreshReportsOfflineDevice(t *testing.T) {
	cfg := testConfig()
	cfg.ConsumerServiceURL = "http://consumer-service"
	srv := NewServer(cfg, observability.New(io.Discard))

	req := httptest.NewRequest(http.MethodPost, "/internal/consumer/v1/devices/device_dev/config/refresh", nil)
	req.Header.Set(internalTokenHeader, cfg.InternalToken)
	response := httptest.NewRecorder()
	srv.Routes().ServeHTTP(response, req)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", response.Code, http.StatusOK, response.Body.String())
	}
	var actual deviceConfigRefreshResponse
	if err := json.NewDecoder(response.Body).Decode(&actual); err != nil {
		t.Fatal(err)
	}
	if actual.DeviceID != "device_dev" || actual.Online || actual.Applied {
		t.Fatalf("refresh response = %+v", actual)
	}
}
