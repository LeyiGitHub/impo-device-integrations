package httpapi

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"device-gateway/internal/config"
	"device-gateway/internal/observability"
	"device-gateway/internal/robot"
)

type phase6SemanticEOUClassifierFake struct {
	mu      sync.Mutex
	results []phase6SemanticEOUClassification
	errs    []error
	calls   chan string
	wait    bool
}

func (f *phase6SemanticEOUClassifierFake) Classify(
	ctx context.Context,
	text string,
	_ int,
	_ bool,
) (phase6SemanticEOUClassification, error) {
	if f.calls != nil {
		f.calls <- text
	}
	if f.wait {
		<-ctx.Done()
		return phase6SemanticEOUClassification{}, ctx.Err()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var result phase6SemanticEOUClassification
	if len(f.results) > 0 {
		result = f.results[0]
		f.results = f.results[1:]
	}
	var err error
	if len(f.errs) > 0 {
		err = f.errs[0]
		f.errs = f.errs[1:]
	}
	return result, err
}

func TestPhase6SemanticEOUCompleteAdmitsMeasuredFinal(t *testing.T) {
	fake := &phase6SemanticEOUClassifierFake{results: []phase6SemanticEOUClassification{{
		IsComplete: true, ModelComplete: true, Probability: 0.8, Threshold: 0.1, Language: "zh",
	}}}
	session, calls := newPhase6SemanticEOUTestSession(t, fake, 50*time.Millisecond)
	setPhase6SemanticEOUMeasuredSilence(session, 7, 600*time.Millisecond)

	session.queuePhase6SemanticEOU(phase6FinalASRInput{
		RequestID: "request-1", ClientTurnID: "turn-1", UtteranceID: "utterance-1",
		Text: "帮我查一下天气", AudioEpoch: 7, Revision: 1,
	})

	call := receivePhase6SemanticEOUCall(t, calls)
	if call.Text != "帮我查一下天气" || call.EOUReason != "semantic_eou_complete" {
		t.Fatalf("admitted call = %+v, want complete semantic turn", call)
	}
}

func TestPhase6SemanticEOUMergesSplitUtterancesBeforeAdmission(t *testing.T) {
	fake := &phase6SemanticEOUClassifierFake{
		calls: make(chan string, 2),
		results: []phase6SemanticEOUClassification{
			{Probability: 0.01, Threshold: 0.1, GuardReason: "zh_dangling_phrase"},
			{IsComplete: true, ModelComplete: true, Probability: 0.8, Threshold: 0.1},
		},
	}
	session, calls := newPhase6SemanticEOUTestSession(t, fake, 80*time.Millisecond)
	setPhase6SemanticEOUMeasuredSilence(session, 7, 600*time.Millisecond)

	session.queuePhase6SemanticEOU(phase6FinalASRInput{
		RequestID: "request-1", ClientTurnID: "turn-1", UtteranceID: "utterance-1",
		Text: "我想查", AudioEpoch: 7, Revision: 1,
	})
	select {
	case <-fake.calls:
	case <-time.After(time.Second):
		t.Fatal("first semantic EOU classification was not called")
	}
	select {
	case call := <-calls:
		t.Fatalf("held fragment admitted early: %+v", call)
	case <-time.After(15 * time.Millisecond):
	}

	setPhase6SemanticEOUMeasuredSilence(session, 7, 600*time.Millisecond)
	session.queuePhase6SemanticEOU(phase6FinalASRInput{
		RequestID: "request-2", ClientTurnID: "turn-1", UtteranceID: "utterance-2",
		Text: "明天的天气", AudioEpoch: 7, Revision: 2,
	})
	call := receivePhase6SemanticEOUCall(t, calls)
	if call.Text != "我想查明天的天气" || call.Revision != 2 {
		t.Fatalf("merged call = %+v, want one canonical split utterance", call)
	}
	select {
	case duplicate := <-calls:
		t.Fatalf("semantic turn admitted more than once: %+v", duplicate)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestPhase6SemanticEOUDetectorTimeoutFailsOpenOnce(t *testing.T) {
	fake := &phase6SemanticEOUClassifierFake{wait: true}
	session, calls := newPhase6SemanticEOUTestSession(t, fake, 25*time.Millisecond)
	setPhase6SemanticEOUMeasuredSilence(session, 7, 600*time.Millisecond)

	session.queuePhase6SemanticEOU(phase6FinalASRInput{
		ClientTurnID: "turn-1", UtteranceID: "utterance-1", Text: "超时也不能卡住",
		AudioEpoch: 7, Revision: 1,
	})

	call := receivePhase6SemanticEOUCall(t, calls)
	if call.EOUReason != "semantic_eou_detector_timeout" {
		t.Fatalf("timeout reason = %q, want bounded fail-open", call.EOUReason)
	}
	select {
	case duplicate := <-calls:
		t.Fatalf("timeout admitted twice: %+v", duplicate)
	case <-time.After(60 * time.Millisecond):
	}
}

func TestPhase6SemanticEOUHoldExpiresWithinConfiguredWindow(t *testing.T) {
	fake := &phase6SemanticEOUClassifierFake{results: []phase6SemanticEOUClassification{{
		Probability: 0.01, Threshold: 0.1, GuardReason: "zh_dangling_phrase",
	}}}
	session, calls := newPhase6SemanticEOUTestSession(t, fake, 20*time.Millisecond)
	setPhase6SemanticEOUMeasuredSilence(session, 7, 600*time.Millisecond)
	started := time.Now()

	session.queuePhase6SemanticEOU(phase6FinalASRInput{
		ClientTurnID: "turn-1", UtteranceID: "utterance-1", Text: "我想",
		AudioEpoch: 7, Revision: 1,
	})

	call := receivePhase6SemanticEOUCall(t, calls)
	if call.EOUReason != "semantic_eou_hold_expired" {
		t.Fatalf("hold expiry reason = %q", call.EOUReason)
	}
	if elapsed := time.Since(started); elapsed < 15*time.Millisecond || elapsed > 300*time.Millisecond {
		t.Fatalf("hold elapsed = %s, want bounded configured window", elapsed)
	}
}

func TestPhase6SemanticEOUStaleClassifierCannotAdmitNewRevision(t *testing.T) {
	firstRelease := make(chan struct{})
	fake := &phase6SemanticEOUBlockingFirstFake{firstStarted: make(chan struct{}), firstRelease: firstRelease}
	session, calls := newPhase6SemanticEOUTestSession(t, fake, 80*time.Millisecond)
	setPhase6SemanticEOUMeasuredSilence(session, 7, 600*time.Millisecond)

	session.queuePhase6SemanticEOU(phase6FinalASRInput{
		ClientTurnID: "turn-1", UtteranceID: "utterance-1", Text: "帮我查",
		AudioEpoch: 7, Revision: 1,
	})
	<-fake.firstStarted
	session.queuePhase6SemanticEOU(phase6FinalASRInput{
		ClientTurnID: "turn-1", UtteranceID: "utterance-2", Text: "杭州天气",
		AudioEpoch: 7, Revision: 2,
	})
	call := receivePhase6SemanticEOUCall(t, calls)
	if call.Text != "帮我查杭州天气" || call.Revision != 2 {
		t.Fatalf("latest admission = %+v, want revision 2 only", call)
	}
	close(firstRelease)
	select {
	case duplicate := <-calls:
		t.Fatalf("stale classifier admitted old revision: %+v", duplicate)
	case <-time.After(60 * time.Millisecond):
	}
}

type phase6SemanticEOUBlockingFirstFake struct {
	mu           sync.Mutex
	count        int
	firstStarted chan struct{}
	firstRelease chan struct{}
}

func (f *phase6SemanticEOUBlockingFirstFake) Classify(
	_ context.Context,
	_ string,
	_ int,
	_ bool,
) (phase6SemanticEOUClassification, error) {
	f.mu.Lock()
	f.count++
	count := f.count
	if count == 1 {
		close(f.firstStarted)
	}
	f.mu.Unlock()
	if count == 1 {
		<-f.firstRelease
	}
	return phase6SemanticEOUClassification{IsComplete: true, ModelComplete: true, Probability: 0.8, Threshold: 0.1}, nil
}

func TestPhase6SemanticEOUHTTPClientUsesTurnDetectorContract(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/predict" || r.Header.Get("Authorization") != "Bearer detector-token" {
			t.Fatalf("request = %s auth=%q", r.URL.Path, r.Header.Get("Authorization"))
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(body), `"vad_silence_ms":640`) || !strings.Contains(string(body), `"text":"你好"`) {
			t.Fatalf("request body = %s", body)
		}
		_, _ = io.WriteString(w, `{"is_complete":true,"model_is_complete":true,"eou_probability":0.8,"threshold":0.1,"language":"zh","latency_ms":3.2,"guard_reason":null}`)
	}))
	defer server.Close()

	result, err := newPhase6SemanticEOUHTTPClient(server.URL, "detector-token").Classify(context.Background(), "你好", 640, false)
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsComplete || result.GuardReason != "" || result.Language != "zh" {
		t.Fatalf("classification = %+v", result)
	}
}

func TestPhase6SemanticEOUHTTPClientRejectsProviderFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "model unavailable", http.StatusServiceUnavailable)
	}))
	defer server.Close()

	_, err := newPhase6SemanticEOUHTTPClient(server.URL, "").Classify(context.Background(), "你好", 640, false)
	if err == nil || !strings.Contains(err.Error(), "HTTP 503") {
		t.Fatalf("error = %v, want provider status", err)
	}
}

func newPhase6SemanticEOUTestSession(
	t *testing.T,
	classifier phase6SemanticEOUClassifier,
	window time.Duration,
) (*Session, <-chan phase6FinalASRInput) {
	t.Helper()
	cfg := testConfig()
	cfg.Phase6Gateway = config.Phase6Gateway{
		Mode:                  config.Phase6GatewayModeCutover,
		RequestTimeout:        time.Second,
		SemanticEOUTimeout:    window,
		SemanticEOUWeakHold:   window,
		SemanticEOUStrongHold: window,
		SemanticEOUHoldMax:    5 * window,
	}
	spy := &recordingPhase6Coordinator{calls: make(chan phase6FinalASRInput, 4)}
	server := NewServerWithDependencies(cfg, observability.New(io.Discard), Dependencies{
		Phase6Factory:     func(*Session) phase6FinalTurnCoordinator { return spy },
		Phase6SemanticEOU: classifier,
	})
	t.Cleanup(func() { _ = server.Close() })
	session := newSessionWithProtocolAndAgentID(
		context.Background(), server, cfg.Binding, nil, robot.InteractionParam{}, "", "", sessionProtocolAIUI,
	)
	session.agentStateMu.Lock()
	session.agentTurnID = "turn-1"
	session.agentTurnAudioEpoch = 7
	session.audioEpoch = 7
	session.agentStateMu.Unlock()
	return session, spy.calls
}

func setPhase6SemanticEOUMeasuredSilence(session *Session, audioEpoch int64, silence time.Duration) {
	now := time.Now()
	session.audioLogMu.Lock()
	session.asrEndpointTrace = asrEndpointTrace{
		audioEpoch: audioEpoch, lastAudioAt: now,
		lastEffectiveSpeechEndAt: now.Add(-silence),
	}
	session.audioLogMu.Unlock()
}

func receivePhase6SemanticEOUCall(t *testing.T, calls <-chan phase6FinalASRInput) phase6FinalASRInput {
	t.Helper()
	select {
	case call := <-calls:
		return call
	case <-time.After(time.Second):
		t.Fatal("semantic EOU did not admit within one second")
		return phase6FinalASRInput{}
	}
}

// An acoustic refresh before a complete classifier response must only
// invalidate that response when V1's fresh human-speech evidence is present.
func TestPhase6SemanticEOUVoiceActivityRequiresV1Evidence(t *testing.T) {
	for _, name := range []string{"noise", "stale", "future", "wrong_window", "wrong_epoch", "consumed", "missing_connection", "debounced", "out_of_order", "human"} {
		t.Run(name, func(t *testing.T) {
			fake := &phase6SemanticEOUClassifierFake{results: []phase6SemanticEOUClassification{{IsComplete: true}}}
			s, calls := newPhase6SemanticEOUTestSession(t, fake, 100*time.Millisecond)
			now := time.Now()
			s.humanSpeechGateEnabled = true
			s.audioVADAudioEpoch = 7
			s.audioVADWindowID = 10
			s.audioVADConfirmed = audioVADObservation{WindowID: 10, Connection: 1, Sequence: 2, IsSpeech: true, ObservedAt: now}
			state := &s.phase6SemanticEOU
			state.clientTurnID = "turn-1"
			state.generation = 1
			state.lastActivityAt = now.Add(-time.Second)
			state.hardDeadline = now.Add(2 * time.Second)
			state.latest = phase6FinalASRInput{ClientTurnID: "turn-1", AudioEpoch: 7, Revision: 1, Text: "这啥呀"}
			state.accumulator.Merge("utterance-1", "这啥呀")
			switch name {
			case "noise":
				s.audioVADConfirmed.IsSpeech = false
			case "stale":
				s.audioVADConfirmed.ObservedAt = now.Add(-humanSpeechEvidenceMaxAge - time.Second)
			case "future":
				s.audioVADConfirmed.ObservedAt = now.Add(time.Second)
			case "wrong_window":
				s.audioVADConfirmed.WindowID = 9
			case "wrong_epoch":
				s.audioVADAudioEpoch = 6
			case "consumed":
				s.audioVADConsumedConnection = 1
				s.audioVADConsumedSequence = 2
			case "missing_connection":
				s.audioVADConfirmed.Connection = 0
			case "debounced":
				state.lastActivityAt = now.Add(-50 * time.Millisecond)
			case "out_of_order":
				state.lastActivityAt = now.Add(time.Millisecond)
			}
			s.refreshPhase6SemanticEOUVoiceActivity(now, 7)
			if name == "human" {
				s.refreshPhase6SemanticEOUVoiceActivity(now.Add(20*time.Millisecond), 7)
				state.mu.Lock()
				generation := state.generation
				state.mu.Unlock()
				if generation != 2 {
					t.Fatalf("human speech refreshed %d times, want once", generation-1)
				}
			}
			s.classifyPhase6SemanticEOU("turn-1", 1, "这啥呀", 600, true, false)
			call := receivePhase6SemanticEOUCall(t, calls)
			want := "semantic_eou_complete"
			if name == "human" {
				want = "semantic_eou_voice_activity_expired"
			}
			if call.EOUReason != want || call.Text != "这啥呀" {
				t.Fatalf("admission reason=%q text=%q, want %q and unchanged transcript", call.EOUReason, call.Text, want)
			}
		})
	}
}
