package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
	"device-gateway/internal/observability"
	"golang.org/x/net/websocket"
)

type responseDecisionRecordingVoiceSession struct {
	*idleVoiceSession
	responseDecisions chan *agentv1.ResponseDecisionContext
}

func (s *responseDecisionRecordingVoiceSession) InputRevisionWithResponseDecision(
	ctx context.Context,
	clientTurnID string,
	audioEpoch int64,
	revision uint64,
	text string,
	isFinal bool,
	evidence *agentv1.TranscriptEvidence,
	decision *agentv1.ResponseDecisionContext,
) error {
	if s.responseDecisions != nil {
		s.responseDecisions <- decision
	}
	return s.idleVoiceSession.InputRevision(ctx, clientTurnID, audioEpoch, revision, text, isFinal, evidence)
}

func TestStreamingEasyTurnV2RepacksPCMWithoutResetForFalseDecision(t *testing.T) {
	connected := make(chan struct{}, 1)
	frames := make(chan []byte, 1)
	server := httptest.NewServer(websocket.Handler(func(connection *websocket.Conn) {
		select {
		case connected <- struct{}{}:
		default:
		}
		if err := websocket.JSON.Send(connection, map[string]any{"type": "ready"}); err != nil {
			return
		}
		var pcm []byte
		if err := websocket.Message.Receive(connection, &pcm); err != nil {
			return
		}
		select {
		case frames <- pcm:
		default:
		}
		_ = websocket.JSON.Send(connection, map[string]any{
			"type": "interrupt", "utterance_id": 7, "should_interrupt": false, "final": false,
		})
	}))
	defer server.Close()

	decisions := make(chan struct {
		windowID int64
		event    easyTurnV2WireEvent
	}, 1)
	endpoint := "ws" + strings.TrimPrefix(server.URL, "http")
	stream, err := newStreamingEasyTurnV2(context.Background(), endpoint,
		func(windowID int64, event easyTurnV2WireEvent) {
			decisions <- struct {
				windowID int64
				event    easyTurnV2WireEvent
			}{windowID: windowID, event: event}
		}, nil, nil, nil)
	if err != nil {
		t.Fatalf("newStreamingEasyTurnV2() error = %v", err)
	}
	defer stream.Close()

	if accepted, _ := stream.Enqueue(41, make([]byte, easyTurnV2FrameBytes/2)); !accepted {
		t.Fatal("half V2 frame was not accepted into the local 80 ms buffer")
	}
	select {
	case <-connected:
		t.Fatal("V2 connected before a complete playback PCM frame")
	case <-time.After(100 * time.Millisecond):
	}
	if accepted, _ := stream.Enqueue(41, make([]byte, easyTurnV2FrameBytes/2)); !accepted {
		t.Fatal("complete V2 frame was not queued")
	}

	select {
	case pcm := <-frames:
		if len(pcm) != easyTurnV2FrameBytes {
			t.Fatalf("Easy-Turn PCM bytes = %d, want %d", len(pcm), easyTurnV2FrameBytes)
		}
	case <-time.After(time.Second):
		t.Fatal("Easy-Turn did not receive the 80 ms PCM frame")
	}
	select {
	case decision := <-decisions:
		if decision.windowID != 41 || decision.event.ShouldInterrupt || decision.event.Type != "interrupt" {
			t.Fatalf("decision = %+v, want false interrupt for window 41", decision)
		}
	case <-time.After(time.Second):
		t.Fatal("Easy-Turn false decision was not delivered")
	}
}

func TestStreamingEasyTurnV2ResetsOnlyAfterInterruptionCompletes(t *testing.T) {
	firstPCM := make(chan []byte, 1)
	resetReceived := make(chan string, 1)
	secondPCM := make(chan []byte, 1)
	permitResetAck := make(chan struct{})
	server := httptest.NewServer(websocket.Handler(func(connection *websocket.Conn) {
		if err := websocket.JSON.Send(connection, map[string]any{"type": "ready"}); err != nil {
			return
		}
		var first []byte
		if err := websocket.Message.Receive(connection, &first); err != nil {
			return
		}
		firstPCM <- first
		if err := websocket.JSON.Send(connection, map[string]any{
			"type": "interrupt", "utterance_id": 7, "should_interrupt": true, "final": true,
		}); err != nil {
			return
		}
		var reset string
		if err := websocket.Message.Receive(connection, &reset); err != nil {
			return
		}
		resetReceived <- reset
		<-permitResetAck
		if err := websocket.JSON.Send(connection, map[string]any{"type": "reset"}); err != nil {
			return
		}
		var second []byte
		if err := websocket.Message.Receive(connection, &second); err == nil {
			secondPCM <- second
		}
	}))
	defer server.Close()

	decisions := make(chan easyTurnV2WireEvent, 1)
	endpoint := "ws" + strings.TrimPrefix(server.URL, "http")
	stream, err := newStreamingEasyTurnV2(context.Background(), endpoint,
		func(_ int64, event easyTurnV2WireEvent) { decisions <- event }, nil, nil, nil)
	if err != nil {
		t.Fatalf("newStreamingEasyTurnV2() error = %v", err)
	}
	defer stream.Close()

	if accepted, _ := stream.Enqueue(41, make([]byte, easyTurnV2FrameBytes)); !accepted {
		t.Fatal("first V2 frame was not accepted")
	}
	select {
	case pcm := <-firstPCM:
		if len(pcm) != easyTurnV2FrameBytes {
			t.Fatalf("first PCM bytes = %d, want %d", len(pcm), easyTurnV2FrameBytes)
		}
	case <-time.After(time.Second):
		t.Fatal("first V2 PCM was not sent")
	}
	select {
	case event := <-decisions:
		if !event.ShouldInterrupt {
			t.Fatalf("decision should_interrupt = false, want true")
		}
	case <-time.After(time.Second):
		t.Fatal("true interruption decision was not delivered")
	}

	stream.Suspend(41)
	select {
	case reset := <-resetReceived:
		t.Fatalf("Suspend sent premature reset %q", reset)
	case <-time.After(100 * time.Millisecond):
	}

	stream.ResetAfterInterruption(41)
	select {
	case reset := <-resetReceived:
		if reset != `{"type":"reset"}` {
			t.Fatalf("reset payload = %q", reset)
		}
	case <-time.After(time.Second):
		t.Fatal("completed interruption did not reset V2")
	}
	if accepted, _ := stream.Enqueue(42, make([]byte, easyTurnV2FrameBytes)); !accepted {
		t.Fatal("new playback PCM was not queued while reset awaited acknowledgement")
	}
	select {
	case pcm := <-secondPCM:
		t.Fatalf("PCM leaked before reset acknowledgement: %d bytes", len(pcm))
	case <-time.After(100 * time.Millisecond):
	}
	close(permitResetAck)
	select {
	case pcm := <-secondPCM:
		if len(pcm) != easyTurnV2FrameBytes {
			t.Fatalf("second PCM bytes = %d, want %d", len(pcm), easyTurnV2FrameBytes)
		}
	case <-time.After(time.Second):
		t.Fatal("PCM did not resume after reset acknowledgement")
	}
}

func TestEasyTurnV2DecisionOnlyTrueStopsActivePlayback(t *testing.T) {
	cfg := testConfig()
	cfg.EasyTurnV2URL = "wss://easy-turn.example/v2/realtime"
	server := NewServer(cfg, observability.New(io.Discard))
	defer server.Close()
	session := &Session{
		Context:                   context.Background(),
		ID:                        "easy-turn-decision-test",
		server:                    server,
		easyTurnV2WindowID:        19,
		playbackSuppressUntil:     time.Now().Add(time.Minute),
		playbackGuardText:         "正在播放",
		playbackGenerationChanged: make(chan struct{}),
	}
	session.handleEasyTurnV2Decision(19, easyTurnV2WireEvent{
		Type: "interrupt", UtteranceID: 3, ShouldInterrupt: false,
	})
	session.agentStateMu.Lock()
	falseGeneration := session.playbackGeneration
	falseSilenced := session.playbackEarlySilenced
	session.agentStateMu.Unlock()
	if falseGeneration != 0 || falseSilenced {
		t.Fatalf("false decision changed playback: generation=%d silenced=%v", falseGeneration, falseSilenced)
	}

	session.handleEasyTurnV2Decision(19, easyTurnV2WireEvent{
		Type: "result", UtteranceID: 3, ShouldInterrupt: true, Final: true,
	})
	session.agentStateMu.Lock()
	generation := session.playbackGeneration
	silenced := session.playbackEarlySilenced
	pending := session.playbackLocalInterruptPending
	marked := !session.easyTurnV2BargeInUntil.IsZero()
	session.agentStateMu.Unlock()
	// advanceLocalPlaybackGeneration installs a short stop-dispatch window;
	// playbackEarlySilenced is intentionally reserved for Agent's matching
	// PlaybackInterrupt acknowledgement.
	if generation != 1 || pending != true || !marked {
		t.Fatalf("true decision did not stop active playback: generation=%d silenced=%v pending=%v marked=%v",
			generation, silenced, pending, marked)
	}
}

func TestEasyTurnV2TrueDoesNotRequireLocalVAD(t *testing.T) {
	cfg := testConfig()
	cfg.EasyTurnV2URL = "wss://easy-turn.example/v2/realtime"
	server := NewServer(cfg, observability.New(io.Discard))
	defer server.Close()
	now := time.Now()
	session := &Session{
		Context: context.Background(), ID: "easy-turn-only-test", server: server,
		audioEpoch: 4, easyTurnV2WindowID: 29, easyTurnV2WindowAudioEpoch: 4,
		easyTurnV2InputStartedAt: now.Add(-200 * time.Millisecond),
		playbackSuppressFrom:     now.Add(-time.Second), playbackSuppressUntil: now.Add(time.Minute),
		playbackGuardText: "正在播放", playbackGenerationChanged: make(chan struct{}),
		audioVAD: &streamingAudioVAD{}, audioVADAudioEpoch: 4,
		audioVADWindowID: dialogueVADWindowBase + 7,
		audioVADLatest: audioVADObservation{
			WindowID: dialogueVADWindowBase + 7, Connection: 1, Sequence: 8,
			ObservedAt: now, IsSpeech: false, SpeechProbability: 0,
		},
	}

	session.handleEasyTurnV2Decision(29, easyTurnV2WireEvent{
		Type: "interrupt", UtteranceID: 5, ShouldInterrupt: true,
	})
	session.agentStateMu.Lock()
	generation := session.playbackGeneration
	pending := session.playbackLocalInterruptPending
	marked := !session.easyTurnV2BargeInUntil.IsZero()
	session.agentStateMu.Unlock()
	if generation != 1 || !pending || !marked {
		t.Fatalf("Easy-Turn true did not stop playback without VAD: generation=%d pending=%v marked=%v",
			generation, pending, marked)
	}
}

func TestEasyTurnV2TrueStopsWithoutWaitingForLocalVAD(t *testing.T) {
	cfg := testConfig()
	cfg.EasyTurnV2URL = "wss://easy-turn.example/v2/realtime"
	server := NewServer(cfg, observability.New(io.Discard))
	defer server.Close()
	now := time.Now()
	const (
		audioEpoch = int64(12)
		windowID   = int64(37)
	)
	session := &Session{
		Context: context.Background(), ID: "easy-turn-immediate-stop-test", server: server,
		audioEpoch: audioEpoch, easyTurnV2WindowID: windowID, easyTurnV2WindowAudioEpoch: audioEpoch,
		easyTurnV2InputStartedAt: now.Add(-200 * time.Millisecond),
		playbackSuppressFrom:     now.Add(-time.Second), playbackSuppressUntil: now.Add(time.Minute),
		playbackGuardText: "正在播放", playbackGenerationChanged: make(chan struct{}),
		audioVAD: &streamingAudioVAD{}, audioVADAudioEpoch: audioEpoch,
		audioVADWindowID: dialogueVADWindowBase + 12,
	}

	startedAt := time.Now()
	session.handleEasyTurnV2Decision(windowID, easyTurnV2WireEvent{
		Type: "interrupt", UtteranceID: 9, ShouldInterrupt: true,
	})
	if elapsed := time.Since(startedAt); elapsed >= 100*time.Millisecond {
		t.Fatalf("Easy-Turn decision took %v, want immediate stop without VAD wait", elapsed)
	}
	session.agentStateMu.Lock()
	generation := session.playbackGeneration
	pending := session.playbackLocalInterruptPending
	marked := !session.easyTurnV2BargeInUntil.IsZero()
	session.agentStateMu.Unlock()
	if generation != 1 || !pending || !marked {
		t.Fatalf("Easy-Turn true did not immediately stop playback: generation=%d pending=%v marked=%v",
			generation, pending, marked)
	}
}

func TestEasyTurnV2DefersPlaybackASRUntilTrueDecision(t *testing.T) {
	cfg := testConfig()
	cfg.EasyTurnV2URL = "wss://easy-turn.example/v2/realtime"
	server := NewServer(cfg, observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{
		voiceTurnStarted: make(chan string, 1),
		inputRevisions:   make(chan *agentv1.InputRevision, 1),
	}
	now := time.Now()
	session := &Session{
		Context: context.Background(), ID: "easy-turn-deferred-asr-test", server: server, agent: voice,
		disableVoiceprint: true, audioEpoch: 8, audioAwaiting: true, audioStarted: true,
		easyTurnV2WindowID: 33, easyTurnV2WindowPlayGen: 7, easyTurnV2WindowAudioEpoch: 8,
		playbackGeneration: 7, playbackGenerationSeen: 7,
		playbackSuppressFrom: now.Add(-time.Second), playbackSuppressUntil: now.Add(time.Minute),
		playbackGuardText: "你说的终了是指什么，讲清楚",
		pendingTTS:        map[string]*pendingTTSAudio{}, deliveredTTS: map[string]struct{}{},
		playbackGenerationChanged: make(chan struct{}),
	}
	event := asrCommitted("停一下", 1, true)
	result := event.GetAsr()
	result.UtteranceId = "echo-like-stop"
	result.ObservedUnixMs = now.UnixMilli()
	session.handleAgentAudioEvent(event)
	select {
	case revision := <-voice.inputRevisions:
		t.Fatalf("ASR reached Agent before Easy-Turn confirmation: %+v", revision)
	default:
	}
	session.agentStateMu.Lock()
	deferred := session.easyTurnV2DeferredASR != nil
	session.agentStateMu.Unlock()
	if !deferred {
		t.Fatal("playback ASR was not deferred for Easy-Turn")
	}

	session.handleEasyTurnV2Decision(33, easyTurnV2WireEvent{Type: "interrupt", ShouldInterrupt: false})
	select {
	case revision := <-voice.inputRevisions:
		t.Fatalf("false Easy-Turn decision released ASR: %+v", revision)
	default:
	}
	session.handleEasyTurnV2Decision(33, easyTurnV2WireEvent{Type: "interrupt", ShouldInterrupt: true})
	select {
	case revision := <-voice.inputRevisions:
		if revision.GetText() != "停一下" || revision.GetEvidence().GetAttributes()["easy_turn_v2_playback_stopped"] != "true" {
			t.Fatalf("released Easy-Turn revision = %+v", revision)
		}
	case <-time.After(time.Second):
		t.Fatal("Easy-Turn true did not release the deferred ASR to Agent")
	}
	session.agentStateMu.Lock()
	generation := session.playbackGeneration
	pendingASR := session.easyTurnV2DeferredASR != nil
	session.agentStateMu.Unlock()
	if generation != 8 || pendingASR {
		t.Fatalf("post-interruption state: generation=%d pending_asr=%v", generation, pendingASR)
	}
}

func TestEasyTurnV2TrueDecisionImmediatelyStopsAndResetsGuardedFollowupWindow(t *testing.T) {
	cfg := testConfig()
	cfg.EasyTurnV2URL = "wss://easy-turn.example/v2/realtime"
	server := NewServer(cfg, observability.New(io.Discard))
	defer server.Close()
	session := followupTestSession()
	session.Context = context.Background()
	session.ID = "easy-turn-followup-reset-test"
	session.server = server
	session.easyTurnV2WindowID = 27
	session.playbackSuppressUntil = time.Now().Add(time.Minute)
	session.playbackGuardText = "正在播放"
	session.playbackGenerationChanged = make(chan struct{})
	applyFollowupTestConfig(session, 18, 60, 20, "小蓝")
	startedAt := time.Now().Add(-20 * time.Second)
	session.noteFollowupPlaybackCompleted(followupTestTTS("previous-run"), startedAt)
	if !session.startFollowupWindowAfterRun("previous-run") {
		t.Fatal("failed to start guarded follow-up window")
	}
	session.followupGateMu.Lock()
	previousWindowID := session.followupWindow.ID
	session.followupWindow.ForcedGuarded = true
	session.followupGateMu.Unlock()

	before := time.Now()
	session.handleEasyTurnV2Decision(27, easyTurnV2WireEvent{
		Type: "interrupt", UtteranceID: 9, ShouldInterrupt: true,
	})
	after := time.Now()
	session.agentStateMu.Lock()
	generation := session.playbackGeneration
	pending := session.playbackLocalInterruptPending
	session.agentStateMu.Unlock()
	session.followupGateMu.Lock()
	window := session.followupWindow
	interruption := session.followupPlaybackInterruption
	session.followupGateMu.Unlock()
	if generation != 1 || !pending {
		t.Fatalf("authoritative Easy-Turn decision did not stop playback: generation=%d pending=%v", generation, pending)
	}
	if window.ID == previousWindowID || window.StartedAt.Before(before) || window.StartedAt.After(after) {
		t.Fatalf("interrupted follow-up window = %+v", window)
	}
	if interruption.OriginPhase != "GUARDED" || interruption.EasyTurnWindowID != 27 {
		t.Fatalf("interruption correlation = %+v", interruption)
	}
}

func TestEasyTurnV2IgnoresTrueDecisionOutsideItsPlaybackWindow(t *testing.T) {
	cfg := testConfig()
	cfg.EasyTurnV2URL = "wss://easy-turn.example/v2/realtime"
	server := NewServer(cfg, observability.New(io.Discard))
	defer server.Close()
	session := &Session{
		Context:               context.Background(),
		ID:                    "easy-turn-stale-test",
		server:                server,
		easyTurnV2WindowID:    23,
		playbackSuppressUntil: time.Now().Add(time.Minute),
		playbackGuardText:     "新一轮播放",
	}

	session.handleEasyTurnV2Decision(22, easyTurnV2WireEvent{
		Type: "interrupt", UtteranceID: 8, ShouldInterrupt: true,
	})
	session.agentStateMu.Lock()
	generation := session.playbackGeneration
	silenced := session.playbackEarlySilenced
	session.agentStateMu.Unlock()
	if generation != 0 || silenced {
		t.Fatalf("stale decision changed active playback: generation=%d silenced=%v", generation, silenced)
	}
}

func TestEasyTurnV2AcceptsTrueDecisionBetweenDeliveriesOfSameRun(t *testing.T) {
	cfg := testConfig()
	cfg.EasyTurnV2URL = "wss://easy-turn.example/v2/realtime"
	server := NewServer(cfg, observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{cancels: make(chan string, 1)}
	now := time.Now()
	const (
		runID      = "run-between-deliveries"
		windowID   = int64(51)
		audioEpoch = int64(9)
		generation = uint64(7)
	)
	plan := &agentv1.TtsText{
		Execution:  &agentv1.ExecutionRef{RunId: runID, Generation: 3},
		DeliveryId: "next-sentence", AudioEpoch: audioEpoch, PlaybackGeneration: generation,
	}
	session := &Session{
		Context: context.Background(), ID: "easy-turn-between-deliveries-test", server: server, agent: voice,
		agentTurnAdmitted: true, agentRunID: runID, agentGeneration: 3,
		audioEpoch: audioEpoch, playbackGeneration: generation, playbackGenerationSeen: generation,
		easyTurnV2WindowID: windowID, easyTurnV2WindowRunID: runID,
		easyTurnV2WindowRunGen: 3, easyTurnV2WindowPlayGen: generation,
		easyTurnV2WindowAudioEpoch: audioEpoch,
		playbackSuppressFrom:       now.Add(-2 * time.Second), playbackSuppressUntil: now.Add(-time.Second),
		playbackGuardText: "上一句已经播完，下一句正在生成",
		pendingTTS: map[string]*pendingTTSAudio{
			plan.GetDeliveryId(): {plan: plan},
		},
		deliveredTTS:              map[string]struct{}{},
		playbackGenerationChanged: make(chan struct{}),
	}
	session.handleEasyTurnV2Decision(windowID, easyTurnV2WireEvent{
		Type: "interrupt", UtteranceID: 12, ShouldInterrupt: true, Final: true,
	})

	session.agentStateMu.Lock()
	gotGeneration := session.playbackGeneration
	localInterruptPending := session.playbackLocalInterruptPending
	bargeInMarked := !session.easyTurnV2BargeInUntil.IsZero()
	pendingCount := len(session.pendingTTS)
	session.agentStateMu.Unlock()
	if gotGeneration != generation+1 || !localInterruptPending || !bargeInMarked || pendingCount != 0 {
		t.Fatalf("gap interruption state: generation=%d pending=%v marked=%v pending_tts=%d",
			gotGeneration, localInterruptPending, bargeInMarked, pendingCount)
	}
	select {
	case reason := <-voice.cancels:
		if reason != "EASY_TURN_V2_SHOULD_INTERRUPT" {
			t.Fatalf("cancel reason = %q", reason)
		}
	case <-time.After(time.Second):
		t.Fatal("same-Run gap decision did not cancel the Agent Run")
	}
}

func TestEasyTurnV2PlaybackWindowPersistsAcrossSameRunDeliveryGap(t *testing.T) {
	session := &Session{
		agentRunID: "run-one", agentGeneration: 4, audioEpoch: 2,
		playbackGeneration: 6,
	}
	session.markPlaybackAudioWindow(20*time.Millisecond, "第一句")
	session.agentStateMu.Lock()
	firstWindowID := session.easyTurnV2WindowID
	session.playbackSuppressUntil = time.Now().Add(-time.Millisecond)
	session.agentStateMu.Unlock()

	session.markPlaybackAudioWindow(20*time.Millisecond, "第二句")
	session.agentStateMu.Lock()
	secondWindowID := session.easyTurnV2WindowID
	session.playbackSuppressUntil = time.Now().Add(-time.Millisecond)
	session.agentRunID = "run-two"
	session.agentGeneration = 5
	session.agentStateMu.Unlock()

	session.markPlaybackAudioWindow(20*time.Millisecond, "新一轮")
	session.agentStateMu.Lock()
	thirdWindowID := session.easyTurnV2WindowID
	session.agentStateMu.Unlock()
	if firstWindowID <= 0 || secondWindowID != firstWindowID {
		t.Fatalf("same Run windows = (%d, %d), want one stable window", firstWindowID, secondWindowID)
	}
	if thirdWindowID == secondWindowID {
		t.Fatalf("new Run reused Easy-Turn window %d", thirdWindowID)
	}
}

func TestEasyTurnV2IgnoredTrueDecisionRequestsRemoteReset(t *testing.T) {
	cfg := testConfig()
	cfg.EasyTurnV2URL = "wss://easy-turn.example/v2/realtime"
	server := NewServer(cfg, observability.New(io.Discard))
	defer server.Close()
	stream, err := newStreamingEasyTurnV2(context.Background(), "ws://127.0.0.1:1",
		nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("newStreamingEasyTurnV2() error = %v", err)
	}
	defer stream.Close()
	session := &Session{
		Context: context.Background(), ID: "easy-turn-stale-reset-test", server: server,
		easyTurnV2WindowID: 61,
	}
	session.easyTurnV2 = stream

	session.handleEasyTurnV2Decision(60, easyTurnV2WireEvent{
		Type: "interrupt", UtteranceID: 13, ShouldInterrupt: true, Final: true,
	})
	if !stream.resetGateActive() {
		t.Fatal("ignored terminal true decision did not fence PCM for remote reset")
	}
	session.agentStateMu.Lock()
	generation := session.playbackGeneration
	session.agentStateMu.Unlock()
	if generation != 0 {
		t.Fatalf("stale true decision changed playback generation to %d", generation)
	}
}

func TestEasyTurnV2TrueWithoutVADStopsPlayback(t *testing.T) {
	cfg := testConfig()
	cfg.EasyTurnV2URL = "wss://easy-turn.example/v2/realtime"
	server := NewServer(cfg, observability.New(io.Discard))
	defer server.Close()
	stream, err := newStreamingEasyTurnV2(context.Background(), "ws://127.0.0.1:1",
		nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("newStreamingEasyTurnV2() error = %v", err)
	}
	defer stream.Close()
	now := time.Now()
	session := &Session{
		Context: context.Background(), ID: "easy-turn-no-vad-stop-test", server: server,
		audioEpoch: 17, easyTurnV2WindowID: 62, easyTurnV2WindowAudioEpoch: 17,
		easyTurnV2InputStartedAt: now.Add(-time.Second),
		playbackSuppressFrom:     now.Add(-time.Second), playbackSuppressUntil: now.Add(time.Minute),
		playbackGuardText: "正在播放", playbackGenerationChanged: make(chan struct{}),
	}
	session.easyTurnV2 = stream

	session.handleEasyTurnV2Decision(62, easyTurnV2WireEvent{
		Type: "interrupt", UtteranceID: 14, ShouldInterrupt: true, Final: true,
	})
	if !stream.frameBlocked(62) {
		t.Fatal("accepted Easy-Turn decision did not suspend remote PCM")
	}
	session.agentStateMu.Lock()
	generation := session.playbackGeneration
	pending := session.playbackLocalInterruptPending
	session.agentStateMu.Unlock()
	if generation != 1 || !pending {
		t.Fatalf("Easy-Turn true did not stop playback without VAD: generation=%d pending=%v", generation, pending)
	}
}

func TestEasyTurnV2TrueWithoutActiveOutputReleasesDeferredASR(t *testing.T) {
	cfg := testConfig()
	cfg.EasyTurnV2URL = "wss://easy-turn.example/v2/realtime"
	server := NewServer(cfg, observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{
		voiceTurnStarted: make(chan string, 1),
		inputRevisions:   make(chan *agentv1.InputRevision, 1),
	}
	now := time.Now()
	event := asrCommitted("别说了", 2, true)
	event.GetAsr().UtteranceId = "deferred-after-playback"
	event.GetAsr().ObservedUnixMs = now.UnixMilli()
	session := &Session{
		Context: context.Background(), ID: "easy-turn-deferred-release-test", server: server, agent: voice,
		disableVoiceprint: true, audioEpoch: 12, audioAwaiting: true, audioStarted: true,
		easyTurnV2WindowID: 71, easyTurnV2WindowAudioEpoch: 12,
		easyTurnV2DeferredASR: event, easyTurnV2DeferredWindowID: 71,
		easyTurnV2DeferredAudioEpoch: 12, easyTurnV2DeferredAt: now,
		pendingTTS: map[string]*pendingTTSAudio{}, deliveredTTS: map[string]struct{}{},
		playbackGenerationChanged: make(chan struct{}),
	}
	session.handleEasyTurnV2Decision(71, easyTurnV2WireEvent{
		Type: "interrupt", UtteranceID: 14, ShouldInterrupt: true, Final: true,
	})
	select {
	case revision := <-voice.inputRevisions:
		if revision.GetText() != "别说了" || revision.GetEvidence().GetAttributes()["easy_turn_v2_playback_stopped"] != "true" {
			t.Fatalf("released revision = %+v", revision)
		}
	case <-time.After(time.Second):
		t.Fatal("confirmed deferred ASR remained stuck after playback settled")
	}
	session.agentStateMu.Lock()
	deferred := session.easyTurnV2DeferredASR != nil
	session.agentStateMu.Unlock()
	if deferred {
		t.Fatal("released ASR remained in Easy-Turn deferred slot")
	}
}

func TestEasyTurnV2BargeInSubmitsQualityRejectedFinalToExistingDialoguePath(t *testing.T) {
	cfg := testConfig()
	cfg.EasyTurnV2URL = "wss://easy-turn.example/v2/realtime"
	server := NewServer(cfg, observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{
		voiceTurnStarted: make(chan string, 1),
		inputRevisions:   make(chan *agentv1.InputRevision, 1),
	}
	session := &Session{
		Context: context.Background(), ID: "easy-turn-quality-final-test", server: server, agent: voice,
		disableVoiceprint: true, audioEpoch: 6, audioAwaiting: true, audioStarted: true,
		humanSpeechGateEnabled: true, audioVAD: &streamingAudioVAD{},
		audioVADAudioEpoch: 6, audioVADWindowID: dialogueVADWindowBase + 6, audioVADProcessedEndMS: 1000,
		easyTurnV2BargeInUntil: time.Now().Add(time.Minute), easyTurnV2BargeInStartedAt: time.Now().Add(-time.Second),
		easyTurnV2BargeInAudioEpoch: 6, easyTurnV2BargeInWindowID: 19,
		playbackGeneration: 4, playbackGenerationSeen: 4,
		pendingTTS: map[string]*pendingTTSAudio{}, deliveredTTS: map[string]struct{}{},
	}

	event := asrCommitted("是吗", 2, false)
	result := event.GetAsr()
	result.UtteranceId = "easy-turn-interrupt-1"
	result.QualityStatus = "REJECTED"
	result.DecisionReason = "transcript_quality_rejected"
	result.Identity = "IDENTITY_UNAVAILABLE"
	result.Words = []*agentv1.WordTiming{{StartTimeMs: 100, EndTimeMs: 200}}
	session.handleAgentAudioEvent(event)

	select {
	case revision := <-voice.inputRevisions:
		if revision.GetText() != "是吗" || !revision.GetIsFinal() {
			t.Fatalf("unexpected Easy-Turn dialogue revision: %+v", revision)
		}
		if got := revision.GetEvidence().GetAttributes()["easy_turn_v2_playback_stopped"]; got != "true" {
			t.Fatalf("Easy-Turn stop marker = %q", got)
		}
		if got := revision.GetEvidence().GetAttributes()["easy_turn_v2_quality_override"]; got != "true" {
			t.Fatalf("Easy-Turn quality override marker = %q", got)
		}
		if got := revision.GetEvidence().GetAttributes()["easy_turn_v2_human_speech_gate_bypassed"]; got != "true" {
			t.Fatalf("Easy-Turn human-speech gate bypass marker = %q", got)
		}
		attributes := revision.GetEvidence().GetAttributes()
		if attributes[humanSpeechStatusEvidenceKey] != humanSpeechAcceptedEvidenceValue ||
			attributes[humanSpeechSourceEvidenceKey] != easyTurnV2HumanSpeechSourceValue ||
			attributes[humanSpeechPolicyEvidenceKey] != easyTurnV2HumanSpeechPolicyValue ||
			attributes[humanSpeechAudioEpochEvidenceKey] != "6" ||
			attributes[humanSpeechUtteranceIDEvidenceKey] != "easy-turn-interrupt-1" {
			t.Fatalf("Easy-Turn human-speech evidence = %+v", attributes)
		}
	case <-time.After(time.Second):
		t.Fatal("Easy-Turn-confirmed quality-rejected final was not submitted to Agent")
	}
	session.agentStateMu.Lock()
	remainingLatch := !session.easyTurnV2BargeInUntil.IsZero() || session.easyTurnV2BargeInWindowID != 0
	session.agentStateMu.Unlock()
	if remainingLatch {
		t.Fatal("Easy-Turn final submission left the interruption/reset latch armed")
	}
}

func TestEasyTurnV2BargeInSubmitsAcceptedFinalWhenLocalHumanSpeechIsUnconfirmed(t *testing.T) {
	cfg := testConfig()
	cfg.EasyTurnV2URL = "wss://easy-turn.example/v2/realtime"
	server := NewServer(cfg, observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{
		voiceTurnStarted: make(chan string, 1),
		inputRevisions:   make(chan *agentv1.InputRevision, 1),
	}
	session := &Session{
		Context: context.Background(), ID: "easy-turn-unconfirmed-human-final-test", server: server, agent: voice,
		disableVoiceprint: true, audioEpoch: 7, audioAwaiting: true, audioStarted: true,
		humanSpeechGateEnabled: true, audioVAD: &streamingAudioVAD{},
		audioVADAudioEpoch: 7, audioVADWindowID: dialogueVADWindowBase + 7, audioVADProcessedEndMS: 1000,
		easyTurnV2BargeInUntil: time.Now().Add(time.Minute), easyTurnV2BargeInStartedAt: time.Now().Add(-time.Second),
		easyTurnV2BargeInAudioEpoch: 7, easyTurnV2BargeInWindowID: 20,
		playbackGeneration: 5, playbackGenerationSeen: 5,
		pendingTTS: map[string]*pendingTTSAudio{}, deliveredTTS: map[string]struct{}{},
	}

	event := asrCommitted("别说了", 1, true)
	result := event.GetAsr()
	result.UtteranceId = "easy-turn-interrupt-accepted-final"
	result.Identity = "IDENTITY_UNAVAILABLE"
	result.Words = []*agentv1.WordTiming{{StartTimeMs: 100, EndTimeMs: 200}}
	session.handleAgentAudioEvent(event)

	select {
	case revision := <-voice.inputRevisions:
		if revision.GetText() != "别说了" || !revision.GetIsFinal() {
			t.Fatalf("unexpected accepted Easy-Turn revision: %+v", revision)
		}
		attributes := revision.GetEvidence().GetAttributes()
		if attributes["easy_turn_v2_playback_stopped"] != "true" ||
			attributes["easy_turn_v2_human_speech_gate_bypassed"] != "true" {
			t.Fatalf("missing Easy-Turn handoff evidence: %+v", attributes)
		}
	case <-time.After(time.Second):
		t.Fatal("Easy-Turn-confirmed accepted final was dropped by local human-speech VAD")
	}
}

func TestEasyTurnV2CorrectionAfterCancelledRunStartsFastDecideTurn(t *testing.T) {
	cfg := testConfig()
	cfg.EasyTurnV2URL = "wss://easy-turn.example/v2/realtime"
	server := NewServer(cfg, observability.New(io.Discard))
	defer server.Close()
	baseVoice := &idleVoiceSession{
		voiceTurnStarted: make(chan string, 1),
		inputRevisions:   make(chan *agentv1.InputRevision, 1),
	}
	voice := &responseDecisionRecordingVoiceSession{
		idleVoiceSession:  baseVoice,
		responseDecisions: make(chan *agentv1.ResponseDecisionContext, 1),
	}
	interruptedAt := time.Now().Add(-time.Second)
	session := &Session{
		Context: context.Background(), ID: "easy-turn-correction-fast-decide-test", server: server, agent: voice,
		disableVoiceprint: true, audioEpoch: 7, audioAwaiting: true, audioStarted: true,
		interactionKnown: true, interactionContinuous: true, interactionMode: "full_duplex",
		voiceConversationContextID: "voice:easy-turn-correction-fast-decide-test:1",
		voiceConversationTurnCount: 1,
		followupPlaybackCompleted:  make(map[string]followupCompletedPlayback),
		followupPlaybackInvalid:    make(map[string]time.Time),
		easyTurnV2BargeInUntil:     time.Now().Add(time.Minute), easyTurnV2BargeInStartedAt: interruptedAt,
		easyTurnV2BargeInAudioEpoch: 7, easyTurnV2BargeInWindowID: 20,
		playbackGeneration: 5, playbackGenerationSeen: 5,
		pendingTTS: map[string]*pendingTTSAudio{}, deliveredTTS: map[string]struct{}{},
	}
	session.agentRuntimeGeneration.Store(1)
	session.applyLatestFollowupRuntimeConfig(21, normalizedConsumerInteractionConfig{
		Mode: "full_duplex", FollowupIdleSeconds: 60,
		FollowupPolicyMode: followupPolicyOff, FollowupOpenPercent: 75,
		ResponseDecisionMode: "ENFORCE", ResponseDecisionPolicy: "FAST_DECIDE_V1",
	}, consumerRuntimeResolvedWakeWord{
		Enabled: true, Primary: "悟空", Aliases: []string{"大圣"}, Source: "device_config", ConfigRevision: 21,
	})
	session.noteFollowupPlaybackCompleted(followupTestTTS("old-run"), interruptedAt.Add(-time.Second))
	if !session.startFollowupWindowAfterRun("old-run") {
		t.Fatal("failed to start pre-interruption follow-up window")
	}
	if !session.resetFollowupWindowAfterPlaybackInterruption(interruptedAt, 20, 7, "old-run") {
		t.Fatal("failed to correlate Easy-Turn interruption window")
	}

	event := &agentv1.AudioStreamEvent{Body: &agentv1.AudioStreamEvent_Asr{Asr: &agentv1.ASRResult{
		Type: "utterance_correction", Text: "你刚才说的是什么意思", Revision: 6, UtteranceId: "1",
		ShouldSubmit: true, QualityStatus: "ACCEPTED", Identity: "IDENTITY_UNAVAILABLE",
		IdentityEvidenceMode: "voiceprint_bypass", ObservedUnixMs: time.Now().UnixMilli(),
	}}}
	session.handleAgentAudioEvent(event)

	var clientTurnID string
	select {
	case clientTurnID = <-baseVoice.voiceTurnStarted:
		if clientTurnID == "" {
			t.Fatal("Easy-Turn correction opened an empty client turn")
		}
	case <-time.After(time.Second):
		t.Fatal("Easy-Turn correction did not create a new voice turn")
	}
	select {
	case decision := <-voice.responseDecisions:
		if decision == nil || decision.GetPolicy() != agentv1.ResponseDecisionPolicy_RESPONSE_DECISION_TURN_ADMISSION_V2 ||
			decision.GetTargetSpeaker() != "悟空" || decision.GetForceSpeakReason() != "" {
			t.Fatalf("Easy-Turn correction response decision = %+v", decision)
		}
	case <-time.After(time.Second):
		t.Fatal("Easy-Turn correction did not attach Fast Decide context")
	}
	select {
	case revision := <-baseVoice.inputRevisions:
		attributes := revision.GetEvidence().GetAttributes()
		if revision.GetClientTurnId() != clientTurnID || revision.GetText() != "你刚才说的是什么意思" ||
			!revision.GetIsFinal() || attributes[easyTurnV2PlaybackStoppedEvidenceKey] != "true" ||
			attributes[easyTurnV2CorrectionRecoveryEvidenceKey] != "true" {
			t.Fatalf("unexpected Easy-Turn correction revision: %+v", revision)
		}
	case <-time.After(time.Second):
		t.Fatal("Easy-Turn correction did not reach Agent Runtime")
	}
	session.agentStateMu.Lock()
	latchArmed := !session.easyTurnV2BargeInUntil.IsZero() || session.easyTurnV2BargeInWindowID != 0
	session.agentStateMu.Unlock()
	if latchArmed {
		t.Fatal("Easy-Turn correction left the interruption latch armed")
	}
}

func TestEasyTurnV2DoesNotConsumeDelayedASRFinalFromBeforeInterrupt(t *testing.T) {
	cfg := testConfig()
	cfg.EasyTurnV2URL = "wss://easy-turn.example/v2/realtime"
	server := NewServer(cfg, observability.New(io.Discard))
	defer server.Close()
	session := &Session{
		Context: context.Background(), ID: "easy-turn-old-final-test", server: server, audioEpoch: 9,
		easyTurnV2BargeInUntil: time.Now().Add(time.Minute), easyTurnV2BargeInStartedAt: time.Now(),
		easyTurnV2BargeInAudioEpoch: 9, easyTurnV2BargeInWindowID: 23,
	}
	oldFinal := asrCommitted("上一段延迟到达", 1, false).GetAsr()
	oldFinal.ObservedUnixMs = time.Now().Add(-time.Second).UnixMilli()
	if session.hasEasyTurnV2BargeInFinal(oldFinal) {
		t.Fatal("ASR final observed before V2 true matched the later interruption")
	}
	if session.completeEasyTurnV2BargeIn(oldFinal, "delayed_old_final") {
		t.Fatal("ASR final observed before V2 true consumed the later interruption")
	}
	session.agentStateMu.Lock()
	stillArmed := session.easyTurnV2BargeInWindowID == 23
	session.agentStateMu.Unlock()
	if !stillArmed {
		t.Fatal("delayed old ASR final cleared the current V2 interruption latch")
	}
}

func TestEasyTurnV2KeepsLatchAcrossNonTerminalASREventsBeforeCommittedFinal(t *testing.T) {
	cfg := testConfig()
	cfg.EasyTurnV2URL = "wss://easy-turn.example/v2/realtime"
	server := NewServer(cfg, observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{
		voiceTurnStarted: make(chan string, 1),
		inputRevisions:   make(chan *agentv1.InputRevision, 1),
	}
	session := &Session{
		Context: context.Background(), ID: "easy-turn-nonterminal-asr-test", server: server, agent: voice,
		disableVoiceprint: true, audioEpoch: 4, audioAwaiting: true, audioStarted: true,
		easyTurnV2BargeInUntil: time.Now().Add(time.Minute), easyTurnV2BargeInStartedAt: time.Now().Add(-time.Second),
		easyTurnV2BargeInAudioEpoch: 4, easyTurnV2BargeInWindowID: 31,
		pendingTTS: map[string]*pendingTTSAudio{}, deliveredTTS: map[string]struct{}{},
	}

	// This mirrors the real stream ordering after V2 true: partial text and an
	// upstream snapshot can arrive before Speech Identity commits the endpoint.
	session.handleAgentAudioEvent(&agentv1.AudioStreamEvent{Body: &agentv1.AudioStreamEvent_Asr{Asr: &agentv1.ASRResult{
		Type: "upstream_event", Identity: "IDENTITY_UNAVAILABLE", IdentityEvidenceMode: "voiceprint_bypass",
	}}})
	session.agentStateMu.Lock()
	latchKept := session.easyTurnV2BargeInWindowID == 31 && !session.easyTurnV2BargeInUntil.IsZero()
	session.agentStateMu.Unlock()
	if !latchKept {
		t.Fatal("non-terminal ASR event consumed Easy-Turn interruption latch")
	}

	event := asrCommitted("是吗", 1, false)
	result := event.GetAsr()
	result.UtteranceId = "easy-turn-final-after-upstream"
	result.QualityStatus = "REJECTED"
	result.DecisionReason = "transcript_quality_rejected"
	result.Identity = "IDENTITY_UNAVAILABLE"
	session.handleAgentAudioEvent(event)
	select {
	case revision := <-voice.inputRevisions:
		if revision.GetText() != "是吗" || revision.GetEvidence().GetAttributes()["easy_turn_v2_playback_stopped"] != "true" {
			t.Fatalf("committed final did not retain V2 handoff: %+v", revision)
		}
	case <-time.After(time.Second):
		t.Fatal("committed final after non-terminal events was not submitted")
	}
}

func TestEasyTurnV2DisablesLegacyASRAndPCMBargeInStops(t *testing.T) {
	cfg := testConfig()
	cfg.EasyTurnV2URL = "wss://easy-turn.example/v2/realtime"
	server := NewServer(cfg, observability.New(io.Discard))
	defer server.Close()
	session := &Session{
		Context:                   context.Background(),
		ID:                        "easy-turn-legacy-bypass-test",
		server:                    server,
		playbackBargeInEnabled:    true,
		playbackSuppressUntil:     time.Now().Add(time.Minute),
		playbackGuardText:         "正在播放",
		playbackGenerationChanged: make(chan struct{}),
	}
	result := asrCommitted("请停一下", 1, true).GetAsr()
	if allowed, reason := session.playbackBargeInAllowed(result, result.GetText()); !allowed || reason != "not_in_playback_window" {
		t.Fatalf("V2 playbackBargeInAllowed = (%v, %q), want normal dialogue pass-through", allowed, reason)
	}
	session.maybeInterruptPlaybackOnPCMNear(pcmLevelSummary{relativeDistanceHint: "near"})
	session.maybeInterruptPlaybackOnEarlyBargeIn(result, result.GetText())
	session.agentStateMu.Lock()
	generation := session.playbackGeneration
	pending := session.playbackLocalInterruptPending
	session.agentStateMu.Unlock()
	if generation != 0 || pending {
		t.Fatalf("legacy ASR/PCM path stopped V2 playback: generation=%d pending=%v", generation, pending)
	}
}

func TestEasyTurnV2EndpointAcceptsDocumentEndpoint(t *testing.T) {
	endpoint, origin, err := easyTurnV2WebSocketEndpoint("ws://8.163.55.65:19621/easy-turn/v2/realtime")
	if err != nil || endpoint != "ws://8.163.55.65:19621/easy-turn/v2/realtime" || origin != "http://8.163.55.65:19621" {
		t.Fatalf("easyTurnV2WebSocketEndpoint(document endpoint) = (%q, %q, %v)", endpoint, origin, err)
	}
	if _, _, err := easyTurnV2WebSocketEndpoint("http://8.163.55.65:19621/easy-turn/v2/realtime"); err == nil {
		t.Fatal("easyTurnV2WebSocketEndpoint accepted HTTPS instead of WebSocket")
	}
}

func TestEasyTurnV2DoesNotForwardPCMWhenPlaybackInactive(t *testing.T) {
	stream, err := newStreamingEasyTurnV2(context.Background(), "ws://127.0.0.1:1/v2/realtime", nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("newStreamingEasyTurnV2() error = %v", err)
	}
	defer stream.Close()
	cfg := testConfig()
	cfg.EasyTurnV2URL = "wss://easy-turn.example/v2/realtime"
	gateway := NewServer(cfg, observability.New(io.Discard))
	defer gateway.Close()
	session := &Session{Context: context.Background(), ID: "easy-turn-idle-test", server: gateway, easyTurnV2: stream}

	session.enqueueEasyTurnV2PCM(make([]byte, easyTurnV2FrameBytes))
	// The stream dials only after a complete PCM frame is actually queued. If
	// inactive playback reached it, this close would wait for the configured
	// dial timeout; it must return immediately here.
	started := time.Now()
	stream.Close()
	if elapsed := time.Since(started); elapsed > 100*time.Millisecond {
		t.Fatalf("inactive playback unexpectedly initiated Easy-Turn work: %s", elapsed)
	}
}

func TestEasyTurnV2ControlJSON(t *testing.T) {
	encoded, err := json.Marshal(map[string]string{"type": "reset"})
	if err != nil || string(encoded) != `{"type":"reset"}` {
		t.Fatalf("reset JSON = %q, err = %v", encoded, err)
	}
}
