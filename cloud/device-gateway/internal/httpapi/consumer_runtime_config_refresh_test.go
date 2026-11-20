package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"device-gateway/internal/observability"
)

func TestNormalizeConsumerInteractionConfigDefaultsFollowupOpenPercentTo75(t *testing.T) {
	got, ok := normalizeConsumerInteractionConfig(consumerRuntimeInteractionConfig{
		Mode:                "full_duplex",
		FollowupIdleSeconds: 60,
		FollowupPolicyMode:  followupPolicyStagedWakeWord,
	})
	if !ok {
		t.Fatal("normalizeConsumerInteractionConfig rejected full_duplex mode")
	}
	if got.FollowupOpenPercent != 75 {
		t.Fatalf("followup open percent = %d, want 75", got.FollowupOpenPercent)
	}
}

func TestConsumerRuntimeConfigRefreshUpdatesMatchingOnlineSession(t *testing.T) {
	const deviceID = "a0:f2:62:38:f9:10"
	consumer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/internal/gateway/v1/devices/"+deviceID+"/config" {
			t.Fatalf("request = %s %s", r.Method, r.URL.Path)
		}
		writeJSON(w, http.StatusOK, consumerRuntimeConfigResponse{
			DeviceID: deviceID,
			Revision: 8,
			TTS: consumerRuntimeTTSConfig{
				Engine:       "VOLC_DOUBAO_TTS",
				VoiceID:      "zh_female_peiqi_uranus_bigtts",
				ContextTexts: []string{"请使用自然北京话，带适度儿化音。"},
				Speed:        1.4,
			},
		})
	}))
	defer consumer.Close()

	cfg := testConfig()
	cfg.ConsumerServiceURL = consumer.URL
	server := NewServer(cfg, observability.New(io.Discard))
	session := &Session{
		Context:  context.Background(),
		ID:       "session-peiqi",
		DeviceID: deviceID,
		server:   server,
	}
	other := &Session{
		Context:            context.Background(),
		ID:                 "session-other",
		DeviceID:           "other-device",
		server:             server,
		consumerTTSVoiceID: "unchanged-voice",
	}
	server.sessions[session.ID] = session
	server.sessions[other.ID] = other

	request := httptest.NewRequest(http.MethodPost, "/internal/consumer/v1/devices/"+deviceID+"/runtime-config/refresh", nil)
	request.Header.Set(internalTokenHeader, cfg.InternalToken)
	response := httptest.NewRecorder()
	server.Routes().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", response.Code, response.Body.String())
	}
	var result consumerRuntimeConfigRefreshResponse
	if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	if !result.Online || result.SessionsUpdated != 1 || result.VoiceID != "zh_female_peiqi_uranus_bigtts" {
		t.Fatalf("refresh result = %+v", result)
	}
	if got := session.currentSelectedTTSVoiceID(); got != "zh_female_peiqi_uranus_bigtts" {
		t.Fatalf("selected voice = %q", got)
	}
	attributes := session.agentTurnAttributes(context.Background())
	if got := attributes["tts_context_texts"]; got != `["请使用自然北京话，带适度儿化音。"]` {
		t.Fatalf("tts context texts = %q", got)
	}
	if got := attributes["tts_rate"]; got != "1.4" {
		t.Fatalf("tts rate = %q", got)
	}
	if got := other.currentSelectedTTSVoiceID(); got != "unchanged-voice" {
		t.Fatalf("other selected voice = %q", got)
	}
}
