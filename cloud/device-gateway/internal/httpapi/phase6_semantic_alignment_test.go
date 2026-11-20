package httpapi

import (
	"context"
	speechidentityv1 "device-gateway/api/gen/speechidentity/v1"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestPhase6SemanticEndpointEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, provider, kind, message, raw string
		want                               bool
	}{
		{"official", "aliyun", "transcript_final", "provider_sentence_end", "", true},
		{"revision", "aliyun", "utterance_correction", "provider_sentence_end_revision", "", true},
		{"raw", "aliyun", "transcript_final", "", `{"type":"sentence_end"}`, true},
		{"unknown", "aliyun", "transcript_final", "", "", false},
		{"partial", "aliyun", "transcript_final", "stable_partial_timeout", `{"type":"sentence_end"}`, false},
		{"other", "xfyun", "transcript_final", "provider_sentence_end", "", false},
		{"not final", "aliyun", "transcript_partial", "provider_sentence_end", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := phase6TrustedProviderEndpoint(&speechidentityv1.RecognizeEvent{Provider: tc.provider, Type: tc.kind, Message: tc.message, Raw: tc.raw}); got != tc.want {
				t.Fatalf("got %v", got)
			}
		})
	}
}
func TestPhase6SemanticEndpointOmitsAcousticVeto(t *testing.T) {
	for _, endpoint := range []bool{true, false} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			_, present := body["vad_silence_ms"]
			if present == endpoint {
				t.Errorf("endpoint=%v silence present=%v", endpoint, present)
			}
			_, _ = w.Write([]byte(`{"is_complete":true}`))
		}))
		_, err := newPhase6SemanticEOUHTTPClient(server.URL, "").Classify(context.Background(), "讲个笑话", 232, endpoint)
		server.Close()
		if err != nil {
			t.Fatal(err)
		}
	}
}
func TestPhase6SemanticV1HoldCategories(t *testing.T) {
	for _, tc := range []struct {
		name     string
		endpoint bool
		result   phase6SemanticEOUClassification
		want     time.Duration
	}{
		{"official complete", true, phase6SemanticEOUClassification{IsComplete: true}, 0},
		{"local short silence", false, phase6SemanticEOUClassification{IsComplete: true}, 1800 * time.Millisecond},
		{"Chinese guard", true, phase6SemanticEOUClassification{GuardReason: "zh_incomplete_suffix", Probability: .5, Threshold: .1}, time.Second},
		{"acoustic guard", true, phase6SemanticEOUClassification{GuardReason: "vad_silence_too_short", Probability: .5, Threshold: .1}, 1800 * time.Millisecond},
		{"low probability", true, phase6SemanticEOUClassification{Probability: .001, Threshold: .1}, 1800 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &phase6SemanticEOUClassifierFake{results: []phase6SemanticEOUClassification{tc.result}}
			s, calls := newPhase6SemanticEOUTestSession(t, fake, time.Second)
			s.server.config.Phase6Gateway.SemanticEOUStrongHold = 1800 * time.Millisecond
			st := &s.phase6SemanticEOU
			st.clientTurnID = "turn-1"
			st.generation = 1
			st.hardDeadline = time.Now().Add(3 * time.Second)
			st.latest = phase6FinalASRInput{ClientTurnID: "turn-1", Text: "讲个笑话", AudioEpoch: 7, Revision: 1}
			s.classifyPhase6SemanticEOU("turn-1", 1, "讲个笑话", 232, true, tc.endpoint)
			if tc.want == 0 {
				receivePhase6SemanticEOUCall(t, calls)
			} else {
				st.mu.Lock()
				got := st.holdWindow
				st.mu.Unlock()
				if got != tc.want {
					t.Fatalf("hold=%v want=%v", got, tc.want)
				}
			}
		})
	}
}
func TestPhase6SemanticWeakHoldActivityStaysWeak(t *testing.T) {
	s, _ := newPhase6SemanticEOUTestSession(t, &phase6SemanticEOUClassifierFake{}, time.Second)
	s.server.config.Phase6Gateway.SemanticEOUStrongHold = 1800 * time.Millisecond
	s.humanSpeechGateEnabled = false
	st := &s.phase6SemanticEOU
	st.clientTurnID = "turn-1"
	st.generation = 1
	st.latest.AudioEpoch = 7
	st.lastActivityAt = time.Now().Add(-time.Second)
	st.hardDeadline = time.Now().Add(3 * time.Second)
	s.holdPhase6SemanticEOU("turn-1", 1, time.Second, "hold")
	s.refreshPhase6SemanticEOUVoiceActivity(time.Now(), 7)
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.holdWindow != time.Second {
		t.Fatalf("weak upgraded: %v", st.holdWindow)
	}
}

func TestPhase6SemanticRefinementFencesAndFallback(t *testing.T) {
	for _, mode := range []string{"complete", "stale", "failure"} {
		t.Run(mode, func(t *testing.T) {
			s, calls := newPhase6SemanticEOUTestSession(t, &phase6SemanticEOUClassifierFake{}, time.Second)
			s.server.config.Phase6Gateway.SemanticEOUTimeout = 250 * time.Millisecond
			st := &s.phase6SemanticEOU
			st.clientTurnID = "turn-1"
			st.generation = 1
			st.latest = phase6FinalASRInput{ClientTurnID: "turn-1", Text: "今天周几", AudioEpoch: 7, Revision: 1}
			st.hardDeadline = time.Now().Add(3 * time.Second)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("X-Gateway-Media-Token") != "test-token" {
					t.Error("missing authentication")
				}
				if mode == "failure" {
					http.Error(w, "unavailable", 503)
					return
				}
				if mode == "stale" {
					st.mu.Lock()
					st.generation++
					st.mu.Unlock()
				}
				_, _ = w.Write([]byte(`{"is_complete":true}`))
			}))
			defer server.Close()
			s.server.config.AgentRuntime.ManagementURL = server.URL
			s.server.config.InternalToken = "test-token"
			s.holdPhase6SemanticEOU("turn-1", 1, time.Second, "hold")
			st.mu.Lock()
			original := st.holdDeadline
			st.mu.Unlock()
			s.refinePhase6SemanticEOU("turn-1", 1, "今天周几")
			if mode == "complete" {
				call := receivePhase6SemanticEOUCall(t, calls)
				if call.EOUReason != "semantic_eou_refined_complete" {
					t.Fatal(call.EOUReason)
				}
			} else {
				select {
				case call := <-calls:
					t.Fatalf("invalid admission %+v", call)
				default:
				}
				st.mu.Lock()
				defer st.mu.Unlock()
				if !st.holdDeadline.Equal(original) || st.admitted {
					t.Fatal("refinement altered original HOLD")
				}
			}
		})
	}
}
