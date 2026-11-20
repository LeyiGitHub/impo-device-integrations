package httpapi

import (
	"context"
	"io"
	"testing"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
	"device-gateway/internal/audio"
	"device-gateway/internal/observability"
	"device-gateway/internal/robot"
	"google.golang.org/protobuf/proto"
)

func TestPCM16PlaybackDuration(t *testing.T) {
	tests := []struct {
		name       string
		bytes      int
		sampleRate uint32
		channels   uint32
		want       time.Duration
	}{
		{name: "two seconds mono", bytes: 96000, sampleRate: 24000, channels: 1, want: 2 * time.Second},
		{name: "one second stereo", bytes: 192000, sampleRate: 48000, channels: 2, want: time.Second},
		{name: "rounds up partial frame", bytes: 1, sampleRate: 24000, channels: 1, want: 20834 * time.Nanosecond},
		{name: "missing format", bytes: 16, sampleRate: 0, channels: 1, want: 0},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := pcm16PlaybackDuration(make([]byte, test.bytes), test.sampleRate, test.channels); got != test.want {
				t.Fatalf("pcm16PlaybackDuration() = %s, want %s", got, test.want)
			}
		})
	}
}

func TestSemanticEOUContinuationGapHasHardUpperBound(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	server.config.AgentRuntime.SemanticEOUContinuationGap = 30 * time.Second
	session := &Session{server: server}
	if got := session.semanticEOUContinuationGap(); got != 3*time.Second {
		t.Fatalf("semantic EOU continuation gap = %s, want 3s hard ceiling", got)
	}
}

func TestInteractionModeContinuousParsing(t *testing.T) {
	tests := []struct {
		mode       string
		continuous bool
		known      bool
	}{
		{mode: "fullduplex", continuous: true, known: true},
		{mode: "full_duplex", continuous: true, known: true},
		{mode: "half-duplex", continuous: true, known: true},
		{mode: "continuous", continuous: true, known: true},
		{mode: "oneshot", continuous: false, known: true},
		{mode: "simplex", continuous: false, known: true},
		{mode: "", continuous: false, known: false},
	}
	for _, test := range tests {
		t.Run(test.mode, func(t *testing.T) {
			continuous, known := interactionParamContinuous(test.mode)
			if continuous != test.continuous || known != test.known {
				t.Fatalf("interactionParamContinuous(%q) = (%v, %v), want (%v, %v)",
					test.mode, continuous, known, test.continuous, test.known)
			}
		})
	}
}

func TestPlaybackHumanSpeechGateOnlyAppliesToActivePlayback(t *testing.T) {
	now := time.Date(2026, 8, 18, 9, 0, 0, 0, time.UTC)
	result := &agentv1.ASRResult{ObservedUnixMs: now.UnixMilli()}
	session := &Session{}

	if session.playbackHumanSpeechGateRequired(result, "普通问题", false, now) {
		t.Fatal("ordinary dialogue unexpectedly required playback human-speech gate")
	}

	session.playbackSuppressFrom = now.Add(-time.Second)
	session.playbackSuppressUntil = now.Add(time.Second)
	if !session.playbackHumanSpeechGateRequired(result, "打断问题", false, now) {
		t.Fatal("active playback did not require playback human-speech gate")
	}

	// The ASR endpoint can still carry a timestamp from the prior playback
	// window after the device has reported completion. It is ordinary dialogue
	// at this point and must continue to the staged follow-up gate.
	session.playbackSuppressUntil = now.Add(-time.Millisecond)
	result.ObservedUnixMs = now.Add(-500 * time.Millisecond).UnixMilli()
	if session.playbackHumanSpeechGateRequired(result, "普通问题", false, now) {
		t.Fatal("completed playback still required playback human-speech gate")
	}
	if !session.playbackHumanSpeechGateRequired(result, "打断问题", true, now) {
		t.Fatal("Easy-Turn-correlated final lost its playback human-speech gate scope")
	}
}

func TestAIUIStartContinuousParsing(t *testing.T) {
	tests := []struct {
		name       string
		raw        map[string]any
		continuous bool
		known      bool
	}{
		{name: "official full duplex", raw: map[string]any{"fullduplex": "1"}, continuous: true, known: true},
		{name: "legacy oneshot", raw: map[string]any{"asr_properties": map[string]any{"oneshot": "1"}}, continuous: false, known: true},
		{name: "explicit not oneshot", raw: map[string]any{"oneshot": "0"}, continuous: true, known: true},
		{name: "unknown", raw: map[string]any{"data_type": "audio"}, continuous: false, known: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			action := robot.AIUIAction{Params: robot.AIUIParams{Raw: test.raw}}
			continuous, known := aiuiStartContinuous(action)
			if continuous != test.continuous || known != test.known {
				t.Fatalf("aiuiStartContinuous() = (%v, %v), want (%v, %v)",
					continuous, known, test.continuous, test.known)
			}
		})
	}
}

func TestStartInteractionModeRespectsDeviceOneshotWhenNotForced(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	session := &Session{
		Context:               context.Background(),
		ID:                    "session-device-oneshot-test",
		server:                server,
		interactionKnown:      true,
		interactionContinuous: true,
	}
	action := robot.AIUIAction{Params: robot.AIUIParams{Raw: map[string]any{
		"asr_properties": map[string]any{"oneshot": "1"},
	}}}

	session.mu.Lock()
	deviceContinuous, deviceKnown, forced := session.applyStartInteractionModeLocked(action)
	continuous := session.interactionKnown && session.interactionContinuous
	session.mu.Unlock()

	if !deviceKnown || deviceContinuous || forced || continuous {
		t.Fatalf("interaction = device(%v,%v) forced=%v continuous=%v, want device oneshot without forcing",
			deviceContinuous, deviceKnown, forced, continuous)
	}
}

func TestStartInteractionModeForceContinuousIgnoresDeviceOneshot(t *testing.T) {
	cfg := testConfig()
	cfg.ForceContinuousInteraction = true
	server := NewServer(cfg, observability.New(io.Discard))
	defer server.Close()
	session := &Session{
		Context:               context.Background(),
		ID:                    "session-force-continuous-test",
		server:                server,
		interactionKnown:      true,
		interactionContinuous: true,
	}
	action := robot.AIUIAction{Params: robot.AIUIParams{Raw: map[string]any{
		"asr_properties": map[string]any{"oneshot": "1"},
	}}}

	session.mu.Lock()
	deviceContinuous, deviceKnown, forced := session.applyStartInteractionModeLocked(action)
	continuous := session.interactionKnown && session.interactionContinuous
	session.mu.Unlock()

	if !deviceKnown || deviceContinuous || !forced || !continuous {
		t.Fatalf("interaction = device(%v,%v) forced=%v continuous=%v, want forced continuous",
			deviceContinuous, deviceKnown, forced, continuous)
	}
}

func TestRuntimeInteractionModeOverridesDeviceStartMode(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	session := &Session{
		Context:                      context.Background(),
		ID:                           "session-runtime-interaction-test",
		server:                       server,
		interactionKnown:             true,
		interactionContinuous:        true,
		interactionMode:              "half_duplex",
		interactionRuntimeConfigured: true,
		playbackBargeInEnabled:       false,
	}
	action := robot.AIUIAction{Params: robot.AIUIParams{Raw: map[string]any{
		"fullduplex": "1",
	}}}

	session.mu.Lock()
	deviceContinuous, deviceKnown, forced := session.applyStartInteractionModeLocked(action)
	continuous := session.interactionKnown && session.interactionContinuous
	bargeIn := session.playbackBargeInEnabled
	mode := session.interactionMode
	session.mu.Unlock()

	if !deviceKnown || !deviceContinuous || forced {
		t.Fatalf("device mode = (%v,%v) forced=%v, want observed full duplex without force",
			deviceContinuous, deviceKnown, forced)
	}
	if !continuous || bargeIn || mode != "half_duplex" {
		t.Fatalf("runtime interaction = mode=%q continuous=%v barge_in=%v, want half duplex override",
			mode, continuous, bargeIn)
	}
}

func TestContinuousRunTerminalRearmsAudio(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	session := &Session{
		Context:               context.Background(),
		ID:                    "session-continuous-test",
		server:                server,
		audioEpoch:            7,
		agentTurnID:           "turn-1",
		agentRevision:         2,
		agentRunID:            "run-1",
		agentGeneration:       3,
		deliveredTTS:          map[string]struct{}{"delivery-1": {}},
		pendingTTS:            map[string]*pendingTTSAudio{"delivery-2": {}},
		interactionKnown:      true,
		interactionContinuous: true,
		captureActive:         true,
	}

	session.deliverAgentTerminal(&agentv1.RunTerminal{
		RunId:  "run-1",
		Status: agentv1.RunStatus_RUN_COMPLETED,
	})

	session.agentStateMu.Lock()
	defer session.agentStateMu.Unlock()
	if session.audioEpoch != 8 || !session.audioAwaiting || session.audioStarted {
		t.Fatalf("audio state = epoch %d awaiting %v started %v, want epoch 8 awaiting true started false",
			session.audioEpoch, session.audioAwaiting, session.audioStarted)
	}
	if session.agentTurnID != "" || session.agentRunID != "" || session.agentGeneration != 0 || session.agentRevision != 0 {
		t.Fatalf("agent turn state was not reset: turn=%q run=%q generation=%d revision=%d",
			session.agentTurnID, session.agentRunID, session.agentGeneration, session.agentRevision)
	}
	if len(session.deliveredTTS) != 1 || len(session.pendingTTS) != 1 {
		t.Fatalf("tts state was not preserved: delivered=%d pending=%d", len(session.deliveredTTS), len(session.pendingTTS))
	}
}

func TestDroppedInterruptedTTSStillDeliversAttachedRunTerminal(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tts := playbackFeedbackTestTTS("delivery-interrupted-terminal")
	tts.Execution.RunId = "run-interrupted-terminal"
	tts.AudioEpoch = 7
	session := &Session{
		Context:                   ctx,
		ID:                        "session-interrupted-terminal",
		server:                    server,
		agentQueue:                make(chan agentDelivery, 1),
		audioEpoch:                7,
		agentTurnID:               "turn-interrupted-terminal",
		agentRunID:                "run-interrupted-terminal",
		playbackInterruptedRunID:  "run-interrupted-terminal",
		deliveredTTS:              map[string]struct{}{tts.GetDeliveryId(): {}},
		pendingTTS:                make(map[string]*pendingTTSAudio),
		interactionKnown:          true,
		interactionContinuous:     true,
		captureActive:             true,
		playbackGenerationChanged: make(chan struct{}),
	}
	go session.deliverAgentEvents()
	session.agentQueue <- agentDelivery{
		tts: tts,
		terminal: &agentv1.RunTerminal{
			RunId: "run-interrupted-terminal", TurnId: "turn-interrupted-terminal",
			Status: agentv1.RunStatus_RUN_COMPLETED,
		},
	}

	eventually(t, func() bool {
		session.agentStateMu.Lock()
		defer session.agentStateMu.Unlock()
		return session.agentRunID == "" && session.audioEpoch == 8 && session.audioAwaiting
	})
}

func TestContinuousRunTerminalKeepsLiveAudioStream(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	session := &Session{
		Context:               context.Background(),
		ID:                    "session-continuous-live-stream-test",
		server:                server,
		audioEpoch:            7,
		audioAwaiting:         true,
		audioStarted:          true,
		agentTurnID:           "turn-1",
		agentRunID:            "run-1",
		agentGeneration:       3,
		deliveredTTS:          map[string]struct{}{},
		pendingTTS:            map[string]*pendingTTSAudio{},
		interactionKnown:      true,
		interactionContinuous: true,
		captureActive:         true,
	}

	session.deliverAgentTerminal(&agentv1.RunTerminal{
		RunId:  "run-1",
		Status: agentv1.RunStatus_RUN_COMPLETED,
	})

	session.agentStateMu.Lock()
	defer session.agentStateMu.Unlock()
	if session.audioEpoch != 7 || !session.audioAwaiting || !session.audioStarted {
		t.Fatalf("audio state = epoch %d awaiting %v started %v, want live epoch 7 awaiting true started true",
			session.audioEpoch, session.audioAwaiting, session.audioStarted)
	}
}

func TestStaleRunTerminalDoesNotResetNewerRun(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	session := &Session{
		Context:               context.Background(),
		ID:                    "session-stale-terminal-test",
		server:                server,
		audioEpoch:            8,
		audioAwaiting:         true,
		audioStarted:          true,
		agentTurnID:           "turn-new",
		agentRevision:         2,
		agentRunID:            "run-new",
		agentGeneration:       6,
		interactionKnown:      true,
		interactionContinuous: true,
		captureActive:         true,
	}

	session.deliverAgentTerminal(&agentv1.RunTerminal{
		RunId:  "run-old",
		TurnId: "turn-old",
		Status: agentv1.RunStatus_RUN_COMPLETED,
	})

	session.agentStateMu.Lock()
	defer session.agentStateMu.Unlock()
	if session.agentTurnID != "turn-new" || session.agentRunID != "run-new" ||
		session.agentGeneration != 6 || session.agentRevision != 2 {
		t.Fatalf("stale terminal reset newer run: turn=%q run=%q generation=%d revision=%d",
			session.agentTurnID, session.agentRunID, session.agentGeneration, session.agentRevision)
	}
	if session.audioEpoch != 8 || !session.audioAwaiting || !session.audioStarted {
		t.Fatalf("stale terminal changed audio state: epoch=%d awaiting=%v started=%v",
			session.audioEpoch, session.audioAwaiting, session.audioStarted)
	}
}

func TestContinuousRunFailedTerminalRearmsAudio(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	session := &Session{
		Context:               context.Background(),
		ID:                    "session-continuous-failed-test",
		server:                server,
		audioEpoch:            11,
		agentTurnID:           "turn-failed",
		agentRevision:         4,
		agentRunID:            "run-failed",
		agentGeneration:       5,
		interactionKnown:      true,
		interactionContinuous: true,
		captureActive:         true,
	}

	session.deliverAgentTerminal(&agentv1.RunTerminal{
		RunId:  "run-failed",
		Status: agentv1.RunStatus_RUN_FAILED,
	})

	session.agentStateMu.Lock()
	defer session.agentStateMu.Unlock()
	if session.audioEpoch != 12 || !session.audioAwaiting || session.audioStarted {
		t.Fatalf("audio state = epoch %d awaiting %v started %v, want epoch 12 awaiting true started false",
			session.audioEpoch, session.audioAwaiting, session.audioStarted)
	}
	if session.agentTurnID != "" || session.agentRunID != "" || session.agentGeneration != 0 || session.agentRevision != 0 {
		t.Fatalf("agent turn state was not reset: turn=%q run=%q generation=%d revision=%d",
			session.agentTurnID, session.agentRunID, session.agentGeneration, session.agentRevision)
	}
}

func TestAudioStartArmsCaptureBeforeAgentIsAvailable(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	session := &Session{
		Context:      context.Background(),
		ID:           "session-delayed-agent-test",
		server:       server,
		deliveredTTS: map[string]struct{}{},
		pendingTTS:   map[string]*pendingTTSAudio{},
	}

	session.handleStart(robot.AIUIAction{
		CID: "cid-1", RID: "rid-1",
		Params: robot.AIUIParams{
			DataType: "audio", AUE: "raw",
			Raw: map[string]any{"fullduplex": true},
		},
	})

	session.agentStateMu.Lock()
	defer session.agentStateMu.Unlock()
	if !session.captureActive || !session.audioAwaiting || session.audioStarted {
		t.Fatalf("capture state = active %v awaiting %v started %v, want true true false",
			session.captureActive, session.audioAwaiting, session.audioStarted)
	}
}

func TestFreshAudioStartClearsExpiredFollowupWindow(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	session := &Session{
		Context:                      context.Background(),
		ID:                           "session-fresh-capture-expired-followup-test",
		server:                       server,
		deliveredTTS:                 map[string]struct{}{},
		pendingTTS:                   map[string]*pendingTTSAudio{},
		interactionKnown:             true,
		interactionContinuous:        true,
		interactionMode:              "full_duplex",
		interactionRuntimeConfigured: true,
		followupPlaybackCompleted:    make(map[string]followupCompletedPlayback),
		followupPlaybackInvalid:      make(map[string]time.Time),
	}
	applyFollowupTestConfig(session, 18, 60, 20, "小蓝")
	completedAt := time.Now().Add(-2 * time.Minute)
	session.noteFollowupPlaybackCompleted(followupTestTTS("expired-run"), completedAt)
	if !session.startFollowupWindowAfterRun("expired-run") {
		t.Fatal("failed to create expired follow-up window")
	}

	session.handleStart(robot.AIUIAction{
		CID: "cid-1", RID: "rid-new-wake",
		Params: robot.AIUIParams{
			DataType: "audio", AUE: "raw",
			Raw: map[string]any{"fullduplex": true},
		},
	})

	decision := session.decideFollowupGate("新唤醒后的问题", time.Now(), time.Now())
	if decision.Action != followupGateBypass {
		t.Fatalf("fresh wake was still gated by expired window: %+v", decision)
	}
	session.followupGateMu.Lock()
	window := session.followupWindow
	session.followupGateMu.Unlock()
	if window.Config.Enabled || !window.ExpiresAt.IsZero() {
		t.Fatalf("expired window was not cleared: %+v", window)
	}
}

func TestContinuousAudioRestartPreservesExpiredFollowupWindow(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	session := &Session{
		Context:                      context.Background(),
		ID:                           "session-active-capture-expired-followup-test",
		server:                       server,
		audioEpoch:                   9,
		captureActive:                true,
		audioAwaiting:                true,
		deliveredTTS:                 map[string]struct{}{},
		pendingTTS:                   map[string]*pendingTTSAudio{},
		interactionKnown:             true,
		interactionContinuous:        true,
		interactionMode:              "full_duplex",
		interactionRuntimeConfigured: true,
		followupPlaybackCompleted:    make(map[string]followupCompletedPlayback),
		followupPlaybackInvalid:      make(map[string]time.Time),
	}
	applyFollowupTestConfig(session, 18, 60, 20, "小蓝")
	completedAt := time.Now().Add(-2 * time.Minute)
	session.noteFollowupPlaybackCompleted(followupTestTTS("expired-run"), completedAt)
	if !session.startFollowupWindowAfterRun("expired-run") {
		t.Fatal("failed to create expired follow-up window")
	}

	session.handleStart(robot.AIUIAction{
		CID: "cid-1", RID: "rid-continuous-restart",
		Params: robot.AIUIParams{
			DataType: "audio", AUE: "raw",
			Raw: map[string]any{"fullduplex": true},
		},
	})

	decision := session.decideFollowupGate("连续采集中的问题", time.Now(), time.Now())
	if decision.Action != followupGateEnd || decision.Reason != "window_expired" {
		t.Fatalf("in-band restart unexpectedly cleared expired window: %+v", decision)
	}
}

func TestContinuousAudioRestartPreservesActiveAgentRun(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	session := &Session{
		Context:                      context.Background(),
		ID:                           "session-continuous-restart-active-run-test",
		server:                       server,
		audioEpoch:                   9,
		agentTurnID:                  "turn-main",
		agentRevision:                2,
		agentRunID:                   "run-main",
		agentGeneration:              4,
		playbackGeneration:           3,
		deliveredTTS:                 map[string]struct{}{"delivery-quick": {}},
		pendingTTS:                   map[string]*pendingTTSAudio{},
		interactionKnown:             true,
		interactionContinuous:        true,
		interactionMode:              "half_duplex",
		interactionRuntimeConfigured: true,
		currentCodec:                 audio.CodecPCM16,
	}

	session.handleStart(robot.AIUIAction{
		CID: "cid-1", RID: "rid-2",
		Params: robot.AIUIParams{
			DataType: "audio", AUE: "raw",
			Raw: map[string]any{"fullduplex": true},
		},
	})

	session.agentStateMu.Lock()
	defer session.agentStateMu.Unlock()
	if session.agentTurnID != "turn-main" || session.agentRunID != "run-main" ||
		session.agentGeneration != 4 || session.agentRevision != 2 {
		t.Fatalf("continuous restart changed active run: turn=%q run=%q generation=%d revision=%d",
			session.agentTurnID, session.agentRunID, session.agentGeneration, session.agentRevision)
	}
	if session.audioEpoch != 10 || !session.captureActive || !session.audioAwaiting || session.audioStarted {
		t.Fatalf("capture state = epoch %d active %v awaiting %v started %v, want epoch 10 true true false",
			session.audioEpoch, session.captureActive, session.audioAwaiting, session.audioStarted)
	}
	if session.playbackGeneration != 3 || len(session.deliveredTTS) != 1 {
		t.Fatalf("continuous restart reset playback state: generation=%d delivered=%d",
			session.playbackGeneration, len(session.deliveredTTS))
	}
}

func TestSimplexAudioRestartResetsActiveAgentRun(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	session := &Session{
		Context:               context.Background(),
		ID:                    "session-simplex-restart-active-run-test",
		server:                server,
		audioEpoch:            9,
		agentTurnID:           "turn-old",
		agentRevision:         2,
		agentRunID:            "run-old",
		agentGeneration:       4,
		deliveredTTS:          map[string]struct{}{"delivery-old": {}},
		pendingTTS:            map[string]*pendingTTSAudio{},
		interactionKnown:      true,
		interactionContinuous: false,
		currentCodec:          audio.CodecPCM16,
	}

	session.handleStart(robot.AIUIAction{
		CID: "cid-1", RID: "rid-2",
		Params: robot.AIUIParams{
			DataType: "audio", AUE: "raw",
			Raw: map[string]any{"oneshot": true},
		},
	})

	session.agentStateMu.Lock()
	defer session.agentStateMu.Unlock()
	if session.agentTurnID != "" || session.agentRunID != "" ||
		session.agentGeneration != 0 || session.agentRevision != 0 {
		t.Fatalf("simplex restart preserved old run: turn=%q run=%q generation=%d revision=%d",
			session.agentTurnID, session.agentRunID, session.agentGeneration, session.agentRevision)
	}
	if session.audioEpoch != 10 || !session.captureActive || !session.audioAwaiting || session.audioStarted {
		t.Fatalf("capture state = epoch %d active %v awaiting %v started %v, want epoch 10 true true false",
			session.audioEpoch, session.captureActive, session.audioAwaiting, session.audioStarted)
	}
}

func TestFullDuplexFinalTranscriptReusesPlaybackBargeInAudioStream(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{
		started:          make(chan int64, 1),
		audio:            make(chan []byte, 1),
		stopped:          make(chan string, 1),
		voiceTurnStarted: make(chan string, 1),
		inputRevisions:   make(chan *agentv1.InputRevision, 1),
	}
	session := &Session{
		Context:                      context.Background(),
		ID:                           "session-full-duplex-rearm-after-final-test",
		server:                       server,
		agent:                        voice,
		audioEpoch:                   4,
		audioAwaiting:                true,
		audioStarted:                 true,
		deliveredTTS:                 map[string]struct{}{},
		pendingTTS:                   map[string]*pendingTTSAudio{},
		interactionKnown:             true,
		interactionContinuous:        true,
		interactionMode:              "full_duplex",
		interactionRuntimeConfigured: true,
		playbackBargeInEnabled:       true,
		currentCodec:                 audio.CodecPCM16,
	}

	session.handleAgentAudioEvent(asrCommitted("讲一个特别长的故事", 2, true))

	select {
	case reason := <-voice.stopped:
		t.Fatalf("continuous audio stream was stopped after committed transcript: %s", reason)
	default:
	}
	select {
	case revision := <-voice.inputRevisions:
		if revision.GetAudioEpoch() != 4 || !revision.GetIsFinal() || revision.GetText() != "讲一个特别长的故事" {
			t.Fatalf("unexpected input revision: %+v", revision)
		}
	case <-time.After(time.Second):
		t.Fatal("final transcript was not submitted")
	}

	session.agentStateMu.Lock()
	activeTurnID := session.agentTurnID
	audioEpoch, awaiting, started := session.audioEpoch, session.audioAwaiting, session.audioStarted
	session.agentStateMu.Unlock()
	if activeTurnID == "" || audioEpoch != 4 || !awaiting || !started {
		t.Fatalf("audio state after final = turn %q epoch %d awaiting %v started %v, want active turn epoch 4 awaiting true started true",
			activeTurnID, audioEpoch, awaiting, started)
	}

	session.handleBinary(make([]byte, 320))
	select {
	case startedEpoch := <-voice.started:
		t.Fatalf("next playback barge-in frame restarted stream epoch %d", startedEpoch)
	default:
	}
	select {
	case pcm := <-voice.audio:
		if len(pcm) != 320 {
			t.Fatalf("forwarded PCM bytes=%d, want 320", len(pcm))
		}
	case <-time.After(time.Second):
		t.Fatal("next playback barge-in frame was not forwarded on the live stream")
	}
}

func TestGroupCueWithoutRunReleasesMatchingPendingVoiceTurn(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	session := &Session{
		Context:         context.Background(),
		ID:              "session-group-cue-release-test",
		server:          server,
		agentTurnID:     "turn-group-context",
		agentRunID:      "run-must-not-survive",
		agentGeneration: 7,
		audioAwaiting:   true,
		audioStarted:    true,
	}

	session.handleAgentEvent(&agentv1.AgentRuntimeEvent{
		Body: &agentv1.AgentRuntimeEvent_GroupCueDecision{GroupCueDecision: &agentv1.GroupCueDecision{
			ClientTurnId: "turn-group-context", Action: "IGNORE", ReasonCode: "no_wake_word", StartNormalRun: false,
		}},
	})

	session.agentStateMu.Lock()
	turnID, runID, generation := session.agentTurnID, session.agentRunID, session.agentGeneration
	awaiting, started := session.audioAwaiting, session.audioStarted
	session.agentStateMu.Unlock()
	if turnID != "" || runID != "" || generation != 0 {
		t.Fatalf("pending group-context turn was not released: turn=%q run=%q generation=%d", turnID, runID, generation)
	}
	if !awaiting || !started {
		t.Fatalf("releasing a group-only turn stopped continuous audio: awaiting=%v started=%v", awaiting, started)
	}
}

func TestGroupCueDoesNotReleaseDifferentOrAnsweringVoiceTurn(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	session := &Session{
		Context:         context.Background(),
		ID:              "session-group-cue-release-scope-test",
		server:          server,
		agentTurnID:     "turn-active",
		agentRunID:      "run-active",
		agentGeneration: 3,
	}

	for _, cue := range []*agentv1.GroupCueDecision{
		{ClientTurnId: "turn-other", Action: "IGNORE", StartNormalRun: false},
		{ClientTurnId: "turn-active", Action: "ANSWER", StartNormalRun: true},
	} {
		session.handleAgentEvent(&agentv1.AgentRuntimeEvent{
			Body: &agentv1.AgentRuntimeEvent_GroupCueDecision{GroupCueDecision: cue},
		})
	}

	session.agentStateMu.Lock()
	turnID, runID, generation := session.agentTurnID, session.agentRunID, session.agentGeneration
	session.agentStateMu.Unlock()
	if turnID != "turn-active" || runID != "run-active" || generation != 3 {
		t.Fatalf("unrelated or answering Cue cleared active turn: turn=%q run=%q generation=%d", turnID, runID, generation)
	}
}

func TestSingleTurnFinalTranscriptStopsAudioStream(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{
		stopped:          make(chan string, 1),
		voiceTurnStarted: make(chan string, 1),
		inputRevisions:   make(chan *agentv1.InputRevision, 1),
	}
	session := &Session{
		Context:               context.Background(),
		ID:                    "session-single-turn-stop-after-final-test",
		server:                server,
		agent:                 voice,
		audioEpoch:            5,
		audioAwaiting:         true,
		audioStarted:          true,
		deliveredTTS:          map[string]struct{}{},
		pendingTTS:            map[string]*pendingTTSAudio{},
		interactionKnown:      true,
		interactionContinuous: false,
		currentCodec:          audio.CodecPCM16,
	}

	session.handleAgentAudioEvent(asrCommitted("今天天气怎么样", 1, true))

	select {
	case reason := <-voice.stopped:
		if reason != "GATEWAY_UTTERANCE_COMMITTED" {
			t.Fatalf("audio stop reason=%q, want committed", reason)
		}
	case <-time.After(time.Second):
		t.Fatal("single-turn audio stream was not stopped")
	}
}

func TestContinuousFinalTranscriptKeepsStreamListeningUntilAgentDecision(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{
		stopped:          make(chan string, 1),
		voiceTurnStarted: make(chan string, 1),
		inputRevisions:   make(chan *agentv1.InputRevision, 1),
	}
	session := &Session{
		Context:                      context.Background(),
		ID:                           "session-half-duplex-no-barge-rearm-test",
		server:                       server,
		agent:                        voice,
		audioEpoch:                   6,
		audioAwaiting:                true,
		audioStarted:                 true,
		deliveredTTS:                 map[string]struct{}{},
		pendingTTS:                   map[string]*pendingTTSAudio{},
		interactionKnown:             true,
		interactionContinuous:        true,
		interactionMode:              "half_duplex",
		interactionRuntimeConfigured: true,
		playbackBargeInEnabled:       false,
	}

	session.handleAgentAudioEvent(asrCommitted("讲一个特别长的故事", 2, true))

	select {
	case reason := <-voice.stopped:
		t.Fatalf("continuous half-duplex stream was stopped after committed transcript: %s", reason)
	default:
	}
	select {
	case <-voice.inputRevisions:
	case <-time.After(time.Second):
		t.Fatal("final transcript was not submitted")
	}
	session.agentStateMu.Lock()
	defer session.agentStateMu.Unlock()
	if session.audioEpoch != 6 || !session.audioAwaiting || !session.audioStarted {
		t.Fatalf("audio state after continuous final = epoch %d awaiting %v started %v, want epoch 6 listening on live stream",
			session.audioEpoch, session.audioAwaiting, session.audioStarted)
	}
}

func TestFullDuplexASRCompletedDuringActiveTurnRearmsPlaybackBargeInAudio(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{
		started: make(chan int64, 1),
	}
	session := &Session{
		Context:                      context.Background(),
		ID:                           "session-full-duplex-completed-active-rearm-test",
		server:                       server,
		agent:                        voice,
		audioEpoch:                   14,
		audioAwaiting:                true,
		audioStarted:                 true,
		agentTurnID:                  "turn-long-story",
		agentRunID:                   "run-long-story",
		interactionKnown:             true,
		interactionContinuous:        true,
		interactionMode:              "full_duplex",
		interactionRuntimeConfigured: true,
		playbackBargeInEnabled:       true,
		currentCodec:                 audio.CodecPCM16,
	}

	session.handleAgentAudioEvent(asrCompleted())

	session.agentStateMu.Lock()
	audioEpoch, awaiting, started, activeTurn := session.audioEpoch, session.audioAwaiting, session.audioStarted, session.agentTurnID
	session.agentStateMu.Unlock()
	if activeTurn != "turn-long-story" || audioEpoch != 15 || !awaiting || started {
		t.Fatalf("audio state after active completed = turn %q epoch %d awaiting %v started %v, want active turn epoch 15 awaiting true started false",
			activeTurn, audioEpoch, awaiting, started)
	}

	session.handleBinary(make([]byte, 320))
	select {
	case startedEpoch := <-voice.started:
		if startedEpoch != 15 {
			t.Fatalf("rearmed barge-in stream epoch=%d, want 15", startedEpoch)
		}
	case <-time.After(time.Second):
		t.Fatal("rearmed playback barge-in stream was not started")
	}
}

func TestASRCompletedDuringPendingSemanticTurnRearmsSameEpoch(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{started: make(chan int64, 1), audio: make(chan []byte, 1)}
	session := &Session{
		Context:                      context.Background(),
		ID:                           "session-semantic-hold-completed-rearm-test",
		server:                       server,
		agent:                        voice,
		audioEpoch:                   17,
		audioAwaiting:                false, // Reproduce a stale continuation state defensively.
		audioStarted:                 true,
		captureActive:                true,
		agentTurnID:                  "turn-semantic-hold",
		agentTurnAudioEpoch:          17,
		agentTurnLastFinalAt:         time.Now(),
		interactionKnown:             true,
		interactionContinuous:        true,
		interactionMode:              "full_duplex",
		interactionRuntimeConfigured: true,
		playbackBargeInEnabled:       true,
		currentCodec:                 audio.CodecPCM16,
	}

	session.handleAgentAudioEvent(asrCompleted())

	session.agentStateMu.Lock()
	audioEpoch, awaiting, started, turnEpoch := session.audioEpoch, session.audioAwaiting, session.audioStarted, session.agentTurnAudioEpoch
	session.agentStateMu.Unlock()
	if audioEpoch != 17 || turnEpoch != 17 || !awaiting || started {
		t.Fatalf("semantic hold completion state = audio epoch %d turn epoch %d awaiting %v started %v, want same epoch rearmed listener",
			audioEpoch, turnEpoch, awaiting, started)
	}

	session.handleBinary(make([]byte, 320))
	select {
	case startedEpoch := <-voice.started:
		if startedEpoch != 17 {
			t.Fatalf("semantic hold ASR rearmed on epoch %d, want 17", startedEpoch)
		}
	case <-time.After(time.Second):
		t.Fatal("semantic hold ASR was not rearmed on the next PCM frame")
	}
}

func TestHalfDuplexASRCompletedDuringActiveTurnDoesNotRearmPlaybackBargeInAudio(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	session := &Session{
		Context:                      context.Background(),
		ID:                           "session-half-duplex-completed-active-no-rearm-test",
		server:                       server,
		audioEpoch:                   16,
		audioAwaiting:                true,
		audioStarted:                 true,
		agentTurnID:                  "turn-half-duplex",
		agentRunID:                   "run-half-duplex",
		interactionKnown:             true,
		interactionContinuous:        true,
		interactionMode:              "half_duplex",
		interactionRuntimeConfigured: true,
		playbackBargeInEnabled:       false,
	}

	session.handleAgentAudioEvent(asrCompleted())

	session.agentStateMu.Lock()
	defer session.agentStateMu.Unlock()
	if session.audioEpoch != 16 || session.audioAwaiting || session.audioStarted || session.agentTurnID != "turn-half-duplex" {
		t.Fatalf("audio state after half-duplex active completed = turn %q epoch %d awaiting %v started %v, want active turn epoch 16 stopped",
			session.agentTurnID, session.audioEpoch, session.audioAwaiting, session.audioStarted)
	}
}

func TestDeviceCancelDoesNotCancelActiveTurnBeforeAgentOutput(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{
		stopped: make(chan string, 1),
		cancels: make(chan string, 1),
	}
	session := &Session{
		Context:         context.Background(),
		ID:              "session-device-cancel-before-output-test",
		server:          server,
		agent:           voice,
		audioEpoch:      13,
		audioAwaiting:   true,
		audioStarted:    true,
		agentTurnID:     "turn-pending",
		agentRunID:      "run-pending",
		agentGeneration: 2,
		deliveredTTS:    map[string]struct{}{},
		pendingTTS:      map[string]*pendingTTSAudio{},
	}

	session.handleText([]byte(`{"action":"cancel"}`))

	select {
	case reason := <-voice.stopped:
		if reason != "DEVICE_CANCELLED" {
			t.Fatalf("stop reason=%q, want DEVICE_CANCELLED", reason)
		}
	case <-time.After(time.Second):
		t.Fatal("device cancel did not stop audio capture")
	}
	select {
	case reason := <-voice.cancels:
		t.Fatalf("agent turn was cancelled before output: %s", reason)
	default:
	}
	session.agentStateMu.Lock()
	defer session.agentStateMu.Unlock()
	if session.agentTurnID != "turn-pending" || session.agentRunID != "run-pending" || session.agentGeneration != 2 {
		t.Fatalf("agent state changed: turn=%q run=%q generation=%d",
			session.agentTurnID, session.agentRunID, session.agentGeneration)
	}
}

func TestConversationEndCancelsActiveTurnBeforeAgentOutput(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{
		stopped: make(chan string, 1),
		cancels: make(chan string, 1),
	}
	session := &Session{
		Context:         context.Background(),
		ID:              "session-conversation-end-cancel-test",
		server:          server,
		agent:           voice,
		audioEpoch:      13,
		audioAwaiting:   true,
		audioStarted:    true,
		agentTurnID:     "turn-pending",
		agentRunID:      "run-pending",
		agentGeneration: 2,
		deliveredTTS:    map[string]struct{}{},
		pendingTTS:      map[string]*pendingTTSAudio{},
	}

	session.handleText([]byte(`{"action":"cancel","reason_code":"CONVERSATION_ENDED"}`))

	select {
	case reason := <-voice.stopped:
		if reason != "DEVICE_CANCELLED" {
			t.Fatalf("stop reason=%q, want DEVICE_CANCELLED", reason)
		}
	case <-time.After(time.Second):
		t.Fatal("conversation end did not stop audio capture")
	}
	select {
	case reason := <-voice.cancels:
		if reason != "CONVERSATION_ENDED" {
			t.Fatalf("cancel reason=%q, want CONVERSATION_ENDED", reason)
		}
	case <-time.After(time.Second):
		t.Fatal("conversation end did not cancel an active turn before output")
	}
}

func TestDeviceCancelCancelsActiveTurnAfterAgentOutput(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{
		stopped: make(chan string, 1),
		cancels: make(chan string, 1),
	}
	session := &Session{
		Context:         context.Background(),
		ID:              "session-device-cancel-after-output-test",
		server:          server,
		agent:           voice,
		audioEpoch:      14,
		audioAwaiting:   true,
		audioStarted:    true,
		agentTurnID:     "turn-speaking",
		agentRunID:      "run-speaking",
		agentGeneration: 3,
		deliveredTTS:    map[string]struct{}{"delivery-1": {}},
		pendingTTS:      map[string]*pendingTTSAudio{},
	}

	session.handleText([]byte(`{"action":"cancel"}`))

	select {
	case reason := <-voice.stopped:
		if reason != "DEVICE_CANCELLED" {
			t.Fatalf("stop reason=%q, want DEVICE_CANCELLED", reason)
		}
	case <-time.After(time.Second):
		t.Fatal("device cancel did not stop audio capture")
	}
	select {
	case reason := <-voice.cancels:
		if reason != "DEVICE_CANCELLED" {
			t.Fatalf("cancel reason=%q, want DEVICE_CANCELLED", reason)
		}
	case <-time.After(time.Second):
		t.Fatal("agent turn was not cancelled after output")
	}
}

func TestContinuousDeviceCancelDoesNotCancelActiveTurnAfterQuickOutput(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{
		stopped: make(chan string, 1),
		cancels: make(chan string, 1),
	}
	session := &Session{
		Context:               context.Background(),
		ID:                    "session-continuous-device-cancel-after-quick-output-test",
		server:                server,
		agent:                 voice,
		audioEpoch:            14,
		audioAwaiting:         true,
		audioStarted:          true,
		agentTurnID:           "turn-speaking",
		agentRunID:            "run-speaking",
		agentGeneration:       3,
		deliveredTTS:          map[string]struct{}{"delivery-quick": {}},
		pendingTTS:            map[string]*pendingTTSAudio{},
		interactionKnown:      true,
		interactionContinuous: true,
	}

	session.handleText([]byte(`{"action":"cancel"}`))

	select {
	case reason := <-voice.stopped:
		if reason != "DEVICE_CANCELLED" {
			t.Fatalf("stop reason=%q, want DEVICE_CANCELLED", reason)
		}
	case <-time.After(time.Second):
		t.Fatal("continuous device cancel did not rotate audio capture")
	}
	select {
	case reason := <-voice.cancels:
		t.Fatalf("continuous device cancel cancelled active Agent run: %s", reason)
	default:
	}
	session.agentStateMu.Lock()
	defer session.agentStateMu.Unlock()
	if session.agentTurnID != "turn-speaking" || session.agentRunID != "run-speaking" || session.agentGeneration != 3 {
		t.Fatalf("continuous device cancel changed active run: turn=%q run=%q generation=%d",
			session.agentTurnID, session.agentRunID, session.agentGeneration)
	}
}

func TestContinuousDeviceCancelAfterTerminalRunClosesCaptureButPreservesSession(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	session := &Session{
		Context:               context.Background(),
		ID:                    "session-continuous-device-cancel-after-terminal-test",
		server:                server,
		audioEpoch:            14,
		audioAwaiting:         true,
		captureActive:         true,
		agentTerminalRunID:    "run-completed",
		deliveredTTS:          map[string]struct{}{},
		pendingTTS:            map[string]*pendingTTSAudio{},
		interactionKnown:      true,
		interactionContinuous: true,
	}

	session.handleText([]byte(`{"action":"cancel"}`))

	session.agentStateMu.Lock()
	defer session.agentStateMu.Unlock()
	if session.captureActive || session.audioAwaiting || session.audioStarted {
		t.Fatalf("continuous capture remained active after device terminal: capture=%v awaiting=%v started=%v",
			session.captureActive, session.audioAwaiting, session.audioStarted)
	}
	if session.audioEpoch != 14 {
		t.Fatalf("audio epoch=%d, want unchanged epoch 14 after capture terminal", session.audioEpoch)
	}
}

func TestExplicitAudioEndDoesNotRearmContinuousCapture(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	session := &Session{
		Context:               context.Background(),
		ID:                    "session-explicit-end-test",
		server:                server,
		interactionKnown:      true,
		interactionContinuous: true,
		captureActive:         true,
		audioAwaiting:         true,
		deliveredTTS:          map[string]struct{}{},
		pendingTTS:            map[string]*pendingTTSAudio{},
	}

	session.handleText([]byte(`{"action":"end","cid":"cid-1","rid":"rid-1"}`))

	session.agentStateMu.Lock()
	defer session.agentStateMu.Unlock()
	if session.captureActive || session.audioAwaiting || session.audioStarted {
		t.Fatalf("capture state after end = active %v awaiting %v started %v, want all false",
			session.captureActive, session.audioAwaiting, session.audioStarted)
	}
}

func TestNewCaptureEpochDropsTTSFromEndedConversation(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	session := &Session{
		Context:      context.Background(),
		ID:           "session-stale-audio-epoch-test",
		server:       server,
		audioEpoch:   21,
		deliveredTTS: map[string]struct{}{},
		pendingTTS:   map[string]*pendingTTSAudio{},
		agentQueue:   make(chan agentDelivery, 1),
	}
	oldTTS := testTTSPlan("old", "delivery-old", 0)
	oldTTS.AudioEpoch = 21

	// Ending the conversation retires this epoch; an old Agent Runtime event may
	// still arrive while its cancellation is propagating.
	session.retireCurrentAgentAudioEpoch()
	session.resetAgentTurnState()
	if got := session.currentAudioEpoch(); got != 22 {
		t.Fatalf("audio epoch=%d, want 22", got)
	}
	session.recordAgentTTSPlan(oldTTS)

	session.agentStateMu.Lock()
	pendingCount := len(session.pendingTTS)
	session.agentStateMu.Unlock()
	if pendingCount != 0 {
		t.Fatalf("old TTS entered the new capture epoch: pending=%d", pendingCount)
	}
	select {
	case delivery := <-session.agentQueue:
		t.Fatalf("old TTS was queued for playback: %+v", delivery.tts)
	default:
	}
}

func TestPlaybackInterruptDropsOlderGenerationTTS(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	session := &Session{
		Context:            context.Background(),
		ID:                 "session-interrupt-test",
		server:             server,
		playbackGeneration: 1,
		deliveredTTS:       map[string]struct{}{},
		pendingTTS: map[string]*pendingTTSAudio{
			"delivery-old": {plan: testTTSPlan("run-old", "delivery-old", 1)},
		},
	}

	session.handlePlaybackInterrupt(&agentv1.PlaybackInterrupt{
		InterruptId: "interrupt-1", ReasonCode: "AUTHENTICATED_NEW_VOICE_TURN", PlaybackGeneration: 2,
		SupersedingClientTurnId: "client-turn-new", AudioEpoch: 2,
	})

	session.agentStateMu.Lock()
	defer session.agentStateMu.Unlock()
	if session.playbackGeneration != 2 {
		t.Fatalf("playback generation=%d, want 2", session.playbackGeneration)
	}
	if len(session.pendingTTS) != 0 {
		t.Fatalf("pending TTS was not cleared: %d", len(session.pendingTTS))
	}
	if !session.playbackSuppressUntil.IsZero() {
		t.Fatal("idle playback interrupt created a suppression window")
	}
	if session.playbackEarlySilenced {
		t.Fatal("idle playback interrupt emitted a stop signal")
	}
	if !session.isStalePlaybackGenerationLocked(1) || session.isStalePlaybackGenerationLocked(2) {
		t.Fatalf("stale generation filter mismatch")
	}
}

func TestStreamingPlaybackWindowAccumulatesBufferedAudio(t *testing.T) {
	now := time.Now()
	session := &Session{}
	session.agentStateMu.Lock()
	session.extendStreamingPlaybackWindowLocked(now, time.Second, "第一句")
	firstUntil := session.playbackSuppressUntil
	session.extendStreamingPlaybackWindowLocked(now.Add(100*time.Millisecond), 2*time.Second, "第二句")
	active := session.playbackActiveLocked(now.Add(2 * time.Second))
	guardText := session.playbackGuardText
	playbackUntil := session.playbackSuppressUntil
	session.agentStateMu.Unlock()

	if want := firstUntil.Add(2 * time.Second); !playbackUntil.Equal(want) {
		t.Fatalf("playback window = %s, want accumulated %s", playbackUntil, want)
	}
	if !active {
		t.Fatal("buffered streaming audio was not considered active")
	}
	if guardText != "第一句第二句" {
		t.Fatalf("playback guard text = %q", guardText)
	}
}

func TestDevicePlaybackStateAlignsAndClosesPlaybackWindow(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	session := &Session{
		Context: context.Background(),
		ID:      "session-device-playback-state-test",
		server:  server,
	}

	startedAt := time.Now()
	session.handleDevicePlaybackState(robot.AIUIAction{Params: robot.AIUIParams{Raw: map[string]any{
		"state": "playing", "remaining_ms": 4500,
	}}})

	session.agentStateMu.Lock()
	active := session.playbackActiveLocked(time.Now())
	until := session.playbackSuppressUntil
	session.agentStateMu.Unlock()
	if !active {
		t.Fatal("browser playback acknowledgement did not open the playback window")
	}
	minimum := startedAt.Add(4500 * time.Millisecond)
	if until.Before(minimum) {
		t.Fatalf("playback window ends at %s, want at or after %s", until, minimum)
	}

	for _, state := range []string{"ended", "stopped", "failed"} {
		session.handleDevicePlaybackState(robot.AIUIAction{Params: robot.AIUIParams{Raw: map[string]any{"state": state}}})
		session.agentStateMu.Lock()
		active = session.playbackActiveLocked(time.Now().Add(time.Millisecond))
		session.agentStateMu.Unlock()
		if active {
			t.Fatalf("device playback state %q left the playback window active", state)
		}
	}
}

func TestPlaybackGuardStillForwardsAudioToASR(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{
		started: make(chan int64, 1),
		audio:   make(chan []byte, 1),
	}
	session := &Session{
		Context:          context.Background(),
		ID:               "session-playback-forward-test",
		server:           server,
		agent:            voice,
		currentCodec:     "raw",
		audioEpoch:       4,
		audioAwaiting:    true,
		audioIdleTimeout: time.Second,
	}
	defer session.disarmAgentAudioIdle()
	session.markPlaybackAudioWindow(time.Second, "这是一段正在播放的回复")

	session.handleBinary([]byte{1, 0, 2, 0})
	select {
	case <-voice.started:
	case <-time.After(time.Second):
		t.Fatal("playback-guarded audio did not start Agent ASR stream")
	}
	select {
	case pcm := <-voice.audio:
		if len(pcm) != 4 {
			t.Fatalf("PCM bytes = %d", len(pcm))
		}
	case <-time.After(time.Second):
		t.Fatal("playback-guarded audio was not forwarded to Agent ASR")
	}
}

func TestPlaybackBargeInGateFiltersTTSEcho(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{
		inputRevisions: make(chan *agentv1.InputRevision, 1),
	}
	session := &Session{
		Context:       context.Background(),
		ID:            "session-barge-echo-test",
		server:        server,
		agent:         voice,
		audioEpoch:    5,
		audioAwaiting: true,
		audioStarted:  true,
	}
	session.markPlaybackAudioWindow(3*time.Second, "今天天气热的话，先多喝温水，别贪凉。")
	primeNearPlaybackDistance(session)

	session.handleAgentAudioEvent(asrCommitted("多喝温水", 1, true))

	select {
	case revision := <-voice.inputRevisions:
		t.Fatalf("echo-like ASR was submitted to Agent: %+v", revision)
	default:
	}
}

func TestTranscriptEchoesPlaybackRecognizesShortEnglishToken(t *testing.T) {
	if !transcriptEchoesPlayback("the", "I said the word already") {
		t.Fatal("short English token from the active playback was not recognized as echo")
	}
	if transcriptEchoesPlayback("我", "我正在播报一段内容") {
		t.Fatal("single Han character must not be treated as a playback echo")
	}
}

func TestSingleTheTranscriptArtifactFilter(t *testing.T) {
	for _, test := range []struct {
		text string
		want bool
	}{
		{text: "the", want: true},
		{text: "the.", want: true},
		{text: " THE ", want: true},
		{text: "\nThe.\t", want: true},
		{text: "the!", want: false},
		{text: "the story", want: false},
		{text: "there", want: false},
	} {
		if got := isIgnoredSingleTheTranscript(test.text); got != test.want {
			t.Fatalf("isIgnoredSingleTheTranscript(%q)=%v, want %v", test.text, got, test.want)
		}
	}
}

func TestIsolateLeadingStandaloneStoryCommand(t *testing.T) {
	for _, test := range []struct {
		name    string
		text    string
		want    string
		changed bool
	}{
		{
			name:    "physical device merged room conversation",
			text:    "讲个故事。哎但是一个啊，如按这东西可以啊可以对啊",
			want:    "讲个故事。",
			changed: true,
		},
		{
			name:    "long command prefix",
			text:    "给我讲一个故事！旁边的人继续讲话",
			want:    "给我讲一个故事。",
			changed: true,
		},
		{
			name: "already isolated",
			text: "讲个故事。",
			want: "讲个故事。",
		},
		{
			name: "unfinished command",
			text: "讲个故事然后解释寓意",
			want: "讲个故事然后解释寓意",
		},
		{
			name: "not a leading command",
			text: "我们在讨论讲个故事。然后继续",
			want: "我们在讨论讲个故事。然后继续",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, changed := isolateLeadingStandaloneStoryCommand(test.text)
			if got != test.want || changed != test.changed {
				t.Fatalf("isolateLeadingStandaloneStoryCommand(%q)=(%q,%v), want (%q,%v)",
					test.text, got, changed, test.want, test.changed)
			}
		})
	}
}

func TestCommittedMergedStoryCommandSubmitsOnlyStandaloneRequest(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{
		voiceTurnStarted: make(chan string, 1),
		inputRevisions:   make(chan *agentv1.InputRevision, 1),
	}
	session := &Session{
		Context:       context.Background(),
		ID:            "session-merged-story-command-test",
		server:        server,
		agent:         voice,
		audioEpoch:    1,
		audioAwaiting: true,
		audioStarted:  true,
	}

	session.handleAgentAudioEvent(asrCommitted(
		"讲个故事。哎但是一个啊，如按这东西可以啊可以对啊，我按键那个土鳖的按键就可以了",
		1,
		true,
	))

	select {
	case revision := <-voice.inputRevisions:
		if revision.GetText() != "讲个故事。" || !revision.GetIsFinal() {
			t.Fatalf("unexpected isolated story revision: %+v", revision)
		}
	case <-time.After(time.Second):
		t.Fatal("isolated story command was not submitted")
	}
}

func TestCommittedSingleTheTranscriptIsNotSubmittedToAgent(t *testing.T) {
	for _, text := range []string{"the", "the."} {
		t.Run(text, func(t *testing.T) {
			server := NewServer(testConfig(), observability.New(io.Discard))
			defer server.Close()
			voice := &idleVoiceSession{
				voiceTurnStarted: make(chan string, 1),
				inputRevisions:   make(chan *agentv1.InputRevision, 1),
			}
			session := &Session{
				Context:       context.Background(),
				ID:            "session-single-the-filter-test",
				server:        server,
				agent:         voice,
				audioEpoch:    1,
				audioAwaiting: true,
				audioStarted:  true,
			}

			session.handleAgentAudioEvent(asrCommitted(text, 1, true))

			select {
			case turnID := <-voice.voiceTurnStarted:
				t.Fatalf("single-the artifact started Agent turn %q", turnID)
			default:
			}
			select {
			case revision := <-voice.inputRevisions:
				t.Fatalf("single-the artifact was submitted to Agent: %+v", revision)
			default:
			}
			session.agentStateMu.Lock()
			activeTurnID := session.agentTurnID
			session.agentStateMu.Unlock()
			if activeTurnID != "" {
				t.Fatalf("single-the artifact left active Agent turn %q", activeTurnID)
			}
		})
	}
}

func TestPlaybackBargeInGateAllowsExplicitInterrupt(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{
		stopped:          make(chan string, 1),
		voiceTurnStarted: make(chan string, 1),
		inputRevisions:   make(chan *agentv1.InputRevision, 1),
	}
	session := &Session{
		Context:       context.Background(),
		ID:            "session-barge-stop-test",
		server:        server,
		agent:         voice,
		audioEpoch:    6,
		audioAwaiting: true,
		audioStarted:  true,
	}
	session.markPlaybackAudioWindow(3*time.Second, "我正在播报一段很长的内容。")
	primeNearPlaybackDistance(session)
	triggerStablePlaybackVAD(session, 0.91)

	session.handleAgentAudioEvent(asrCommitted("停", 2, true))

	select {
	case revision := <-voice.inputRevisions:
		if revision.GetText() != "停" || !revision.GetIsFinal() {
			t.Fatalf("unexpected revision: %+v", revision)
		}
	case <-time.After(time.Second):
		t.Fatal("explicit playback interrupt was not submitted to Agent")
	}
}

func TestPlaybackFillerCommittedKeepsPlaybackAndNormalDialogue(t *testing.T) {
	cfg := testConfig()
	cfg.EasyTurnV2URL = "wss://easy-turn.example/v2/realtime"
	server := NewServer(cfg, observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{
		voiceTurnStarted: make(chan string, 1),
		inputRevisions:   make(chan *agentv1.InputRevision, 1),
	}
	session := &Session{
		Context: context.Background(), ID: "session-barge-filler-final-test", server: server, agent: voice,
		disableVoiceprint: true, humanSpeechGateEnabled: true,
		audioEpoch: 6, audioAwaiting: true, audioStarted: true,
		audioVADAudioEpoch: 6,
		playbackGeneration: 4, playbackGenerationSeen: 4,
		pendingTTS: map[string]*pendingTTSAudio{}, deliveredTTS: map[string]struct{}{},
	}
	session.markPlaybackAudioWindow(30*time.Second, "我正在播报一段很长的内容。")
	session.setAudioVAD(closedTestAudioVAD())
	triggerStablePlaybackVAD(session, 0.92)

	filler := asrCommitted("嗯嗯", 1, true)
	filler.GetAsr().UtteranceId = "filler-1"
	filler.GetAsr().DecisionReason = "voiceprint_not_configured"
	filler.GetAsr().IdentityEvidenceMode = "voiceprint_bypass"
	session.handleAgentAudioEvent(filler)

	session.agentStateMu.Lock()
	generation := session.playbackGeneration
	localInterruptPending := session.playbackLocalInterruptPending
	waitingUntil := session.playbackVADBargeInUntil
	waitingUtteranceID := session.playbackVADBargeInUtteranceID
	session.agentStateMu.Unlock()
	if generation != 4 || localInterruptPending {
		t.Fatalf("filler-only committed transcript interrupted playback: generation=%d pending=%v", generation, localInterruptPending)
	}
	select {
	case revision := <-voice.inputRevisions:
		if revision.GetText() != "嗯嗯" || !revision.GetIsFinal() {
			t.Fatalf("filler committed transcript changed normal dialogue delivery: %+v", revision)
		}
	case <-time.After(time.Second):
		t.Fatal("filler committed transcript was not submitted to Agent")
	}
	if !waitingUntil.IsZero() || waitingUtteranceID != "" {
		t.Fatalf("filler-only committed transcript activated interruption correlation: until=%v utterance=%q", waitingUntil, waitingUtteranceID)
	}
}

func TestPlaybackBargeInGateAllowsFarExplicitInterruptWithStableVAD(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	session := &Session{
		Context: context.Background(),
		ID:      "session-barge-far-stop-test",
		server:  server,
	}
	session.markPlaybackAudioWindow(3*time.Second, "我正在播报一段很长的内容。")
	primeFarPlaybackDistance(session)
	session.setAudioVAD(closedTestAudioVAD())
	primeStablePlaybackVAD(session)
	result := asrCommitted("停", 2, true).GetAsr()
	result.DecisionReason = "voiceprint_not_configured"
	result.IdentityEvidenceMode = "voiceprint_bypass"

	allowed, reason := session.playbackBargeInAllowed(result, result.GetText())
	if !allowed || reason != "explicit_interrupt_vad" {
		t.Fatalf("far explicit interrupt = (%v, %q), want stable-VAD interrupt", allowed, reason)
	}
}

func TestGroupCloseCannotOverridePlaybackDistanceGate(t *testing.T) {
	if groupCloseCanOverridePlaybackBargeInReason("distance_not_near") {
		t.Fatal("group close command bypassed the near-field distance gate")
	}
	if !groupCloseCanOverridePlaybackBargeInReason("untrusted_playback_barge_in") {
		t.Fatal("near group close command could no longer bypass voiceprint rejection")
	}
}

func TestPlaybackBargeInGateAllowsCommittedWhenVoiceprintNotConfigured(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{
		inputRevisions: make(chan *agentv1.InputRevision, 1),
	}
	session := &Session{
		Context:       context.Background(),
		ID:            "session-barge-unverified-short-test",
		server:        server,
		agent:         voice,
		audioEpoch:    7,
		audioAwaiting: true,
		audioStarted:  true,
	}
	session.markPlaybackAudioWindow(3*time.Second, "我正在播报一段很长的内容。")
	primeNearPlaybackDistance(session)
	event := asrCommitted("就过了你了", 3, true)
	event.GetAsr().DecisionReason = "voiceprint_not_configured"
	event.GetAsr().IdentityEvidenceMode = "voiceprint_bypass"

	session.handleAgentAudioEvent(event)

	select {
	case revision := <-voice.inputRevisions:
		if revision.GetText() != "就过了你了" || !revision.GetIsFinal() {
			t.Fatalf("unexpected revision: %+v", revision)
		}
	case <-time.After(time.Second):
		t.Fatal("voiceprint-not-configured utterance was not submitted to Agent")
	}
}

func TestPlaybackBargeInGateRejectsNearSingleLatinArtifact(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{
		inputRevisions: make(chan *agentv1.InputRevision, 1),
	}
	session := &Session{
		Context:       context.Background(),
		ID:            "session-barge-short-latin-artifact-test",
		server:        server,
		agent:         voice,
		audioEpoch:    7,
		audioAwaiting: true,
		audioStarted:  true,
	}
	session.markPlaybackAudioWindow(3*time.Second, "我正在播报一段很长的内容。")
	primeNearPlaybackDistance(session)
	event := asrCommitted("Okay", 3, true)
	event.GetAsr().DecisionReason = "voiceprint_not_configured"
	event.GetAsr().IdentityEvidenceMode = "voiceprint_bypass"
	event.GetAsr().Words[0].EndTimeMs = 300

	if allowed, reason := session.playbackBargeInAllowed(event.GetAsr(), event.GetAsr().GetText()); allowed || reason != "single_latin_playback_artifact" {
		t.Fatalf("near single-Latin artifact = (%v, %q), want rejected", allowed, reason)
	}
	session.handleAgentAudioEvent(event)

	select {
	case revision := <-voice.inputRevisions:
		t.Fatalf("near single-Latin artifact was submitted to Agent: %+v", revision)
	default:
	}
}

func TestPlaybackBargeInGateAllowsShortTimedHumanPhrase(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{
		inputRevisions: make(chan *agentv1.InputRevision, 1),
	}
	session := &Session{
		Context:       context.Background(),
		ID:            "session-barge-short-human-phrase-test",
		server:        server,
		agent:         voice,
		audioEpoch:    7,
		audioAwaiting: true,
		audioStarted:  true,
	}
	session.markPlaybackAudioWindow(3*time.Second, "我正在播报一段很长的内容。")
	primeNearPlaybackDistance(session)
	event := asrCommitted("你说错了", 3, true)
	event.GetAsr().DecisionReason = "voiceprint_not_configured"
	event.GetAsr().IdentityEvidenceMode = "voiceprint_bypass"
	event.GetAsr().Words[0].EndTimeMs = 600

	session.handleAgentAudioEvent(event)

	select {
	case revision := <-voice.inputRevisions:
		if revision.GetText() != "你说错了" || !revision.GetIsFinal() {
			t.Fatalf("unexpected revision: %+v", revision)
		}
	case <-time.After(time.Second):
		t.Fatal("short timing-backed human phrase was not submitted to Agent")
	}
}

func TestPlaybackBargeInGateAllowsLongUnverifiedUtterance(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{
		stopped:          make(chan string, 1),
		voiceTurnStarted: make(chan string, 1),
		inputRevisions:   make(chan *agentv1.InputRevision, 1),
	}
	session := &Session{
		Context:       context.Background(),
		ID:            "session-barge-unverified-long-test",
		server:        server,
		agent:         voice,
		audioEpoch:    8,
		audioAwaiting: true,
		audioStarted:  true,
	}
	session.markPlaybackAudioWindow(3*time.Second, "我正在播报一段很长的内容。")
	primeNearPlaybackDistance(session)
	event := asrCommitted("今天好热怎么办啊", 4, true)
	event.GetAsr().DecisionReason = "voiceprint_not_configured"
	event.GetAsr().IdentityEvidenceMode = "voiceprint_bypass"
	event.GetAsr().Words[0].EndTimeMs = 1600

	session.handleAgentAudioEvent(event)

	select {
	case revision := <-voice.inputRevisions:
		if revision.GetText() != "今天好热怎么办啊" || !revision.GetIsFinal() {
			t.Fatalf("unexpected revision: %+v", revision)
		}
	case <-time.After(time.Second):
		t.Fatal("long unverified playback utterance was not submitted to Agent")
	}
}

func TestPlaybackStableVADBargeInSilencesBeforeOwnerEvidence(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	session := &Session{
		Context:                context.Background(),
		ID:                     "session-early-owner-test",
		server:                 server,
		agentRunID:             "run-run-old",
		playbackGenerationSeen: 1,
		pendingTTS: map[string]*pendingTTSAudio{
			"delivery-old": {plan: testTTSPlan("run-old", "delivery-old", 1)},
		},
	}
	session.consumerVoiceprintEnabled = true
	session.markPlaybackAudioWindow(3*time.Second, "我正在播报一段很长的内容。")
	primeNearPlaybackDistance(session)
	triggerStablePlaybackVAD(session, 0.91)

	session.handleAgentAudioEvent(&agentv1.AudioStreamEvent{
		Body: &agentv1.AudioStreamEvent_Asr{Asr: &agentv1.ASRResult{
			Type: "identity_evidence", Text: "等一下", Revision: 5, Identity: "OWNER_CONFIRMED",
			VoiceprintScore: 0.78, EffectiveThreshold: 0.35, QualityStatus: "ACCEPTED",
		}},
	})

	session.agentStateMu.Lock()
	if !session.playbackLocalInterruptPending {
		t.Fatal("stable VAD did not trigger local playback interruption")
	}
	if session.playbackGeneration != 2 {
		t.Fatalf("playback generation=%d, want 2", session.playbackGeneration)
	}
	if session.playbackInterruptedRunID != "run-run-old" {
		t.Fatalf("interrupted run=%q, want run-run-old", session.playbackInterruptedRunID)
	}
	if len(session.pendingTTS) != 0 {
		t.Fatalf("pending TTS was not cleared: %d", len(session.pendingTTS))
	}
	session.agentStateMu.Unlock()

	session.recordAgentTTSPlan(testTTSPlan("run-old", "delivery-late", 1))
	session.recordAgentTTSPlan(testTTSPlan("run-old", "delivery-late-zero", 0))

	session.agentStateMu.Lock()
	if len(session.pendingTTS) != 0 {
		t.Fatalf("late old-generation TTS was not dropped: %d", len(session.pendingTTS))
	}
	session.agentStateMu.Unlock()

	session.recordAgentTTSPlan(testTTSPlan("run-new", "delivery-new-zero", 0))
	session.agentStateMu.Lock()
	defer session.agentStateMu.Unlock()
	if len(session.pendingTTS) != 1 {
		t.Fatalf("new zero-generation TTS plan was dropped: pending=%d", len(session.pendingTTS))
	}
}

func TestPlaybackEarlyBargeInUsesStableVADWithoutDistanceGate(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()

	newSession := func(disableVoiceprint bool, amplitude int16) *Session {
		session := &Session{
			Context:                   context.Background(),
			ID:                        "session-early-distance-test",
			server:                    server,
			disableVoiceprint:         disableVoiceprint,
			consumerVoiceprintEnabled: true,
		}
		session.markPlaybackAudioWindow(3*time.Second, "我正在播报一段很长的内容。")
		primePlaybackDistance(session, amplitude)
		session.setAudioVAD(closedTestAudioVAD())
		primeStablePlaybackVAD(session)
		return session
	}
	partial := func(text string) *agentv1.ASRResult {
		return &agentv1.ASRResult{
			Type: "transcript_partial", Text: text, Revision: 1,
			QualityStatus: "ACCEPTED", ObservedUnixMs: time.Now().UnixMilli(),
		}
	}

	for _, test := range []struct {
		name      string
		text      string
		disable   bool
		amplitude int16
		want      bool
		reason    string
	}{
		{name: "single Han character near", text: "停", disable: true, amplitude: 8192, want: true, reason: playbackPCMNearBargeInReason},
		{name: "single Latin artifact near ASR only", text: "the.", disable: true, amplitude: 8192, want: false, reason: "single_latin_playback_artifact"},
		{name: "multiple Latin words near", text: "go ahead", disable: true, amplitude: 8192, want: true, reason: playbackPCMNearBargeInReason},
		{name: "explicit interrupt mid", text: "停", disable: true, amplitude: 2048, want: true, reason: playbackPCMNearBargeInReason},
		{name: "explicit interrupt far", text: "停", disable: true, amplitude: 512, want: true, reason: playbackPCMNearBargeInReason},
		{name: "voiceprint telemetry does not gate speech", text: "我想换一个", amplitude: 8192, want: true, reason: playbackPCMNearBargeInReason},
	} {
		t.Run(test.name, func(t *testing.T) {
			allowed, reason := newSession(test.disable, test.amplitude).playbackEarlyBargeInAllowed(partial(test.text), test.text)
			if allowed != test.want || reason != test.reason {
				t.Fatalf("playbackEarlyBargeInAllowed(%q) = (%v, %q), want (%v, %q)", test.text, allowed, reason, test.want, test.reason)
			}
		})
	}

	voiceprintSession := newSession(false, 8192)
	bypassPartial := partial("换一个吧")
	bypassPartial.IdentityEvidenceMode = "voiceprint_bypass"
	if allowed, reason := voiceprintSession.playbackEarlyBargeInAllowed(bypassPartial, bypassPartial.GetText()); !allowed || reason != playbackPCMNearBargeInReason {
		t.Fatalf("voiceprint-bypass partial result=(%t,%q), want stable-VAD interrupt", allowed, reason)
	}

	upstreamEvent := partial("")
	upstreamEvent.Type = "upstream_event"
	if allowed, reason := newSession(true, 8192).playbackEarlyBargeInAllowed(upstreamEvent, ""); allowed || reason != "missing_early_speech_evidence" {
		t.Fatalf("empty upstream event result=(%t,%q), want missing speech evidence", allowed, reason)
	}
	if singleLatinPlaybackArtifact("stop") {
		t.Fatal("explicit English stop command was classified as a playback artifact")
	}
}

func TestRejectedCommittedTranscriptDoesNotStopPlayback(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{inputRevisions: make(chan *agentv1.InputRevision, 1)}
	session := &Session{
		Context:                   context.Background(),
		ID:                        "session-rejected-committed-barge-in-test",
		server:                    server,
		agent:                     voice,
		disableVoiceprint:         true,
		consumerVoiceprintEnabled: true,
		playbackGeneration:        4,
		playbackGenerationSeen:    4,
		pendingTTS:                map[string]*pendingTTSAudio{},
		deliveredTTS:              map[string]struct{}{},
	}
	session.markPlaybackAudioWindow(3*time.Second, "我正在播报一段很长的内容。")

	event := asrCommitted("我不想听了", 1, false)
	event.GetAsr().QualityStatus = "REJECTED"
	event.GetAsr().DecisionReason = "transcript_quality_rejected"
	session.handleAgentAudioEvent(event)

	// A rejected final transcript must neither create a turn nor stop playback.
	session.agentStateMu.Lock()
	generation := session.playbackGeneration
	localInterruptPending := session.playbackLocalInterruptPending
	session.agentStateMu.Unlock()
	if generation != 4 || localInterruptPending {
		t.Fatalf("rejected committed transcript interrupted playback: generation=%d pending=%v", generation, localInterruptPending)
	}
	select {
	case revision := <-voice.inputRevisions:
		t.Fatalf("rejected committed transcript was submitted to Agent: %+v", revision)
	default:
	}
}

func TestStableVADBargeInSubmitsSameQualityRejectedFinal(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{
		voiceTurnStarted: make(chan string, 1),
		inputRevisions:   make(chan *agentv1.InputRevision, 1),
	}
	session := &Session{
		Context: context.Background(), ID: "session-vad-quality-override-test", server: server, agent: voice,
		disableVoiceprint: true, audioEpoch: 6, audioAwaiting: true, audioStarted: true,
		playbackGeneration: 3, playbackGenerationSeen: 3,
		pendingTTS: map[string]*pendingTTSAudio{}, deliveredTTS: map[string]struct{}{},
	}
	session.markPlaybackAudioWindow(3*time.Second, "我正在播报一段很长的内容。")
	session.setAudioVAD(closedTestAudioVAD())
	triggerStablePlaybackVAD(session, 0.92)

	event := asrCommitted("别说了", 2, false)
	result := event.GetAsr()
	result.UtteranceId = "interrupt-1"
	result.QualityStatus = "REJECTED"
	result.DecisionReason = "transcript_quality_rejected"
	result.Identity = "IDENTITY_UNAVAILABLE"
	session.handleAgentAudioEvent(event)

	select {
	case revision := <-voice.inputRevisions:
		if revision.GetText() != "别说了" || !revision.GetIsFinal() {
			t.Fatalf("unexpected VAD-correlated revision: %+v", revision)
		}
		if got := revision.GetEvidence().GetAttributes()[playbackBargeInReasonEvidenceKey]; got != playbackPCMNearBargeInReason {
			if got != "stable_vad_quality_override" {
				t.Fatalf("playback barge-in reason=%q", got)
			}
		}
		if got := revision.GetEvidence().GetAttributes()[playbackVADQualityOverrideEvidenceKey]; got != "true" {
			t.Fatalf("VAD quality override marker=%q", got)
		}
	case <-time.After(time.Second):
		t.Fatal("VAD-correlated quality-rejected final was not submitted to Agent")
	}
	session.agentStateMu.Lock()
	defer session.agentStateMu.Unlock()
	if session.playbackPCMNearRepairPending || !session.playbackVADBargeInUntil.IsZero() {
		t.Fatal("accepted VAD barge-in left a repair or correlation latch")
	}
}

func TestEmptyCommittedTranscriptKeepsListeningWithoutRepairPrompt(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	session := &Session{
		Context:                       context.Background(),
		ID:                            "session-confirmed-pcm-repair-test",
		server:                        server,
		disableVoiceprint:             true,
		consumerVoiceprintEnabled:     true,
		playbackGeneration:            5,
		playbackGenerationSeen:        5,
		playbackLocalInterruptPending: true,
		playbackPCMNearRepairPending:  true,
		playbackPCMNearBargeInUntil:   time.Now().Add(playbackPCMNearBargeInCommitWindow),
		pendingTTS:                    map[string]*pendingTTSAudio{},
		deliveredTTS:                  map[string]struct{}{},
	}
	event := asrCommitted("", 1, false)
	event.GetAsr().QualityStatus = "REJECTED"
	event.GetAsr().DecisionReason = "transcript_quality_rejected"
	session.handleAgentAudioEvent(event)

	session.agentStateMu.Lock()
	repairPending := session.playbackPCMNearRepairPending
	repairUntil := session.playbackPCMNearBargeInUntil
	repairTimer := session.playbackPCMNearRepairTimer
	repairSequence := session.playbackPCMNearRepairSequence
	generation := session.playbackGeneration
	session.agentStateMu.Unlock()
	if !repairPending || repairUntil.IsZero() || repairTimer != nil {
		t.Fatal("empty final did not preserve correlation without arming a repair prompt")
	}
	if generation != 5 {
		t.Fatalf("repair handling changed playback generation: %d", generation)
	}
	session.agentStateMu.Lock()
	if session.playbackPCMNearRepairTimer != nil || session.playbackPCMNearRepairSequence != repairSequence {
		session.agentStateMu.Unlock()
		t.Fatal("empty endpoint changed repair-prompt state")
	}
	session.clearPCMNearBargeInLocked()
	session.agentStateMu.Unlock()
}

func TestHumanSpeechRejectedBargeInDebouncesRepairForExactUtterance(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	session := &Session{
		Context:                      t.Context(),
		ID:                           "session-human-speech-barge-in-repair-test",
		server:                       server,
		audioEpoch:                   7,
		playbackPCMNearRepairPending: true,
		playbackPCMNearBargeInUntil:  time.Now().Add(time.Second),
		playbackPCMNearAudioEpoch:    7,
		playbackPCMNearUtteranceID:   "33",
		pendingTTS:                   map[string]*pendingTTSAudio{},
		deliveredTTS:                 map[string]struct{}{},
	}
	partial := &agentv1.ASRResult{
		Type: "transcript_partial", Text: "请继续回答", Revision: 3, UtteranceId: "33",
	}
	if !session.schedulePCMNearHumanSpeechRepairPrompt(partial, "human_speech_not_confirmed") {
		t.Fatal("matching rejected barge-in revision did not schedule repair debounce")
	}
	session.agentStateMu.Lock()
	firstTimer := session.playbackPCMNearRepairTimer
	firstSequence := session.playbackPCMNearRepairSequence
	firstUntil := session.playbackPCMNearBargeInUntil
	session.agentStateMu.Unlock()
	if firstTimer == nil {
		t.Fatal("matching rejected barge-in revision did not create a timer")
	}

	different := proto.Clone(partial).(*agentv1.ASRResult)
	different.UtteranceId = "34"
	if session.schedulePCMNearHumanSpeechRepairPrompt(different, "human_speech_not_confirmed") {
		t.Fatal("different utterance consumed the interrupted utterance repair latch")
	}
	different.ShouldSubmit = true
	different.Revision = 4
	if session.recentPCMNearBargeInFinalAllowed(different, different.GetText()) {
		t.Fatal("different utterance reused the interrupted utterance final marker")
	}
	matchingFinal := proto.Clone(partial).(*agentv1.ASRResult)
	matchingFinal.ShouldSubmit = true
	if !session.recentPCMNearBargeInFinalAllowed(matchingFinal, matchingFinal.GetText()) {
		t.Fatal("matching utterance could not reuse the interrupted utterance final marker")
	}
	session.agentStateMu.Lock()
	if session.playbackPCMNearRepairTimer != firstTimer || session.playbackPCMNearRepairSequence != firstSequence {
		session.agentStateMu.Unlock()
		t.Fatal("different utterance changed the interrupted utterance debounce")
	}
	session.agentStateMu.Unlock()

	time.Sleep(time.Millisecond)
	partial.Revision++
	if !session.schedulePCMNearHumanSpeechRepairPrompt(partial, "human_speech_not_confirmed") {
		t.Fatal("newer matching revision did not refresh repair debounce")
	}
	session.agentStateMu.Lock()
	secondTimer := session.playbackPCMNearRepairTimer
	secondSequence := session.playbackPCMNearRepairSequence
	secondUntil := session.playbackPCMNearBargeInUntil
	session.agentStateMu.Unlock()
	if secondTimer == nil || secondTimer == firstTimer || secondSequence <= firstSequence || !secondUntil.After(firstUntil) {
		t.Fatalf("debounce was not refreshed: timer_changed=%v sequence=%d->%d until=%s->%s",
			secondTimer != firstTimer, firstSequence, secondSequence, firstUntil, secondUntil)
	}

	session.cancelPCMNearHumanSpeechRepairPrompt(partial)
	session.agentStateMu.Lock()
	defer session.agentStateMu.Unlock()
	if session.playbackPCMNearRepairTimer != nil || !session.playbackPCMNearRepairPending {
		t.Fatalf("accepted evidence cancellation state: timer=%v pending=%v",
			session.playbackPCMNearRepairTimer, session.playbackPCMNearRepairPending)
	}
}

func TestAcceptedRevisionCancelsRepairAfterPCMLatchWasConsumed(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	job := &repairPromptJob{sequence: 9, audioEpoch: 7, utteranceID: "33", cancel: cancel}
	session := &Session{
		Context:            t.Context(),
		audioEpoch:         8,
		repairPromptActive: job,
	}
	result := &agentv1.ASRResult{UtteranceId: "33"}

	// firePCMNearHumanSpeechRepairPrompt clears this latch before it starts the
	// async synthesis job. Cancellation must still find that in-flight job.
	session.cancelPCMNearHumanSpeechRepairPrompt(result)

	session.repairPromptMu.Lock()
	active := session.repairPromptActive
	session.repairPromptMu.Unlock()
	if active != nil {
		t.Fatal("accepted revision left the repair prompt job active")
	}
	select {
	case <-ctx.Done():
	default:
		t.Fatal("accepted revision did not cancel repair prompt synthesis context")
	}
}

func TestRepairPromptWaitsWhileVADStillReportsSpeech(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	now := time.Now()
	session := &Session{
		Context: t.Context(), ID: "session-repair-vad-active-test", server: server,
		playbackPCMNearRepairPending: true, playbackPCMNearBargeInUntil: now.Add(5 * time.Second),
		playbackPCMNearAudioEpoch: 3, playbackPCMNearUtteranceID: "11",
		playbackPCMNearRepairSequence: 7,
		audioVADLatest:                audioVADObservation{IsSpeech: true, ObservedAt: now},
		pendingTTS:                    map[string]*pendingTTSAudio{}, deliveredTTS: map[string]struct{}{},
	}

	session.firePCMNearHumanSpeechRepairPrompt(7, 3, "11", "asr_completed_without_accepted_transcript")

	session.agentStateMu.Lock()
	if !session.playbackPCMNearRepairPending || session.playbackPCMNearRepairTimer == nil ||
		session.playbackPCMNearRepairSequence <= 7 {
		session.agentStateMu.Unlock()
		t.Fatal("active speech did not defer the repair prompt")
	}
	session.clearPCMNearBargeInLocked()
	session.agentStateMu.Unlock()
}

func TestHumanSpeechGateRejectedBargeInSchedulesTerminalRepair(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{inputRevisions: make(chan *agentv1.InputRevision, 1)}
	windowID := dialogueVADWindowBase + 33
	session := &Session{
		Context: t.Context(), ID: "session-human-speech-terminal-repair-test", server: server, agent: voice,
		audioEpoch: 5, humanSpeechGateEnabled: true, audioVAD: &streamingAudioVAD{},
		audioVADAudioEpoch: 5, audioVADWindowID: windowID, audioVADProcessedEndMS: 3000,
		playbackPCMNearRepairPending: true, playbackPCMNearBargeInUntil: time.Now().Add(time.Second),
		playbackPCMNearAudioEpoch: 5, playbackPCMNearUtteranceID: "33",
		pendingTTS: map[string]*pendingTTSAudio{}, deliveredTTS: map[string]struct{}{},
	}
	event := &agentv1.AudioStreamEvent{Body: &agentv1.AudioStreamEvent_Asr{Asr: &agentv1.ASRResult{
		Type: "utterance_committed", Text: "请继续回答", Revision: 1, UtteranceId: "33",
		ShouldSubmit: true, QualityStatus: "ACCEPTED", DecisionReason: "voiceprint_disabled",
		IdentityEvidenceMode: "voiceprint_bypass", ObservedUnixMs: time.Now().UnixMilli(),
		Words: []*agentv1.WordTiming{{StartTimeMs: 1000, EndTimeMs: 1500}},
	}}}
	session.handleAgentAudioEvent(event)

	select {
	case revision := <-voice.inputRevisions:
		t.Fatalf("human-speech-rejected barge-in was submitted: %+v", revision)
	default:
	}
	session.agentStateMu.Lock()
	timer := session.playbackPCMNearRepairTimer
	pending := session.playbackPCMNearRepairPending
	boundEpoch := session.playbackPCMNearAudioEpoch
	boundUtterance := session.playbackPCMNearUtteranceID
	session.agentStateMu.Unlock()
	if timer == nil || !pending || boundEpoch != 5 || boundUtterance != "33" {
		t.Fatalf("terminal repair state: timer=%v pending=%v epoch=%d utterance=%q",
			timer, pending, boundEpoch, boundUtterance)
	}
	session.consumePCMNearBargeInFinal()
}

func TestPlaybackEarlyBargeInUsesStableVADAtEveryDistance(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	ownerPartial := &agentv1.ASRResult{
		Type: "identity_evidence", Text: "停", Revision: 1, Identity: "OWNER_CONFIRMED",
		QualityStatus: "ACCEPTED", VoiceprintScore: 0.78, OwnerScore: 0.78,
		EffectiveThreshold: 0.35, ObservedUnixMs: time.Now().UnixMilli(),
	}
	newSession := func(amplitude int16) *Session {
		session := &Session{Context: context.Background(), ID: "session-owner-distance-test", server: server, consumerVoiceprintEnabled: true}
		session.markPlaybackAudioWindow(3*time.Second, "我正在播报一段很长的内容。")
		primePlaybackDistance(session, amplitude)
		session.setAudioVAD(closedTestAudioVAD())
		primeStablePlaybackVAD(session)
		return session
	}

	if allowed, reason := newSession(8192).playbackEarlyBargeInAllowed(ownerPartial, ownerPartial.GetText()); !allowed || reason != playbackPCMNearBargeInReason {
		t.Fatalf("stable VAD near = (%v, %q), want (true, %s)", allowed, reason, playbackPCMNearBargeInReason)
	}
	if allowed, reason := newSession(512).playbackEarlyBargeInAllowed(ownerPartial, ownerPartial.GetText()); !allowed || reason != playbackPCMNearBargeInReason {
		t.Fatalf("stable VAD far = (%v, %q), want (true, %s)", allowed, reason, playbackPCMNearBargeInReason)
	}
}

func TestFinalPlaybackBargeInStartsSupersedingTurnWhileOldTurnActive(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{
		voiceTurnStarted: make(chan string, 1),
		inputRevisions:   make(chan *agentv1.InputRevision, 1),
	}
	session := &Session{
		Context:       context.Background(),
		ID:            "session-final-supersede-test",
		server:        server,
		agent:         voice,
		audioEpoch:    4,
		audioAwaiting: true,
		audioStarted:  true,
		agentTurnID:   "turn-old",
		agentRunID:    "run-old",
		pendingTTS:    map[string]*pendingTTSAudio{},
		deliveredTTS:  map[string]struct{}{"delivery-old": {}},
	}
	session.markPlaybackAudioWindow(30*time.Second, "我正在播报一段很长的故事。")
	primeNearPlaybackDistance(session)

	event := asrCommitted("这个故事我不想听了，换一个短的。", 2, true)
	asr := event.GetAsr()
	asr.DecisionReason = "trusted_owner_word_windows"
	asr.Identity = "OWNER_CONFIRMED"
	asr.IdentityEvidenceMode = "word_windows"
	asr.OwnerText = asr.Text
	asr.VoiceprintScore = 0.72
	asr.OwnerScore = 0.72
	asr.EffectiveThreshold = 0.35
	session.handleAgentAudioEvent(event)

	var startedTurnID string
	select {
	case startedTurnID = <-voice.voiceTurnStarted:
		if startedTurnID == "turn-old" || startedTurnID == "" {
			t.Fatalf("unexpected superseding turn id: %q", startedTurnID)
		}
	case <-time.After(time.Second):
		t.Fatal("superseding voice turn was not started")
	}
	select {
	case revision := <-voice.inputRevisions:
		if revision.GetClientTurnId() != startedTurnID || revision.GetText() != asr.Text || !revision.GetIsFinal() {
			t.Fatalf("unexpected superseding revision: %+v", revision)
		}
		if revision.GetEvidence() == nil || revision.GetEvidence().GetAttributes()[playbackBargeInEvidenceKey] != "true" {
			t.Fatalf("missing playback barge-in evidence: %+v", revision.GetEvidence())
		}
	case <-time.After(time.Second):
		t.Fatal("superseding final transcript was not submitted")
	}

	session.agentStateMu.Lock()
	defer session.agentStateMu.Unlock()
	if session.agentTurnID != startedTurnID {
		t.Fatalf("agent turn id=%q, want %q", session.agentTurnID, startedTurnID)
	}
	if session.playbackInterruptedRunID != "run-old" {
		t.Fatalf("interrupted run=%q, want run-old", session.playbackInterruptedRunID)
	}
}

func TestCommittedUtteranceStartsNewTurnAfterCurrentRunSettled(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{
		voiceTurnStarted: make(chan string, 1),
		inputRevisions:   make(chan *agentv1.InputRevision, 1),
	}
	session := &Session{
		Context:            context.Background(),
		ID:                 "session-settled-run-followup-test",
		server:             server,
		agent:              voice,
		audioEpoch:         12,
		audioAwaiting:      true,
		audioStarted:       true,
		agentTurnID:        "turn-settled",
		agentRunID:         "run-settled",
		agentTerminalRunID: "run-settled",
		pendingTTS:         map[string]*pendingTTSAudio{},
		deliveredTTS:       map[string]struct{}{"delivery-settled": {}},
	}

	session.handleAgentAudioEvent(asrCommitted("继续回答下一个问题", 1, true))

	var startedTurnID string
	select {
	case startedTurnID = <-voice.voiceTurnStarted:
		if startedTurnID == "" || startedTurnID == "turn-settled" {
			t.Fatalf("unexpected follow-up turn id: %q", startedTurnID)
		}
	case <-time.After(time.Second):
		t.Fatal("settled run blocked the follow-up voice turn")
	}
	select {
	case revision := <-voice.inputRevisions:
		if revision.GetClientTurnId() != startedTurnID || revision.GetText() != "继续回答下一个问题" || !revision.GetIsFinal() {
			t.Fatalf("unexpected follow-up revision: %+v", revision)
		}
	case <-time.After(time.Second):
		t.Fatal("follow-up final transcript was not submitted")
	}

	session.agentStateMu.Lock()
	defer session.agentStateMu.Unlock()
	if session.agentTurnID != startedTurnID || session.agentRunID != "" || session.agentTerminalRunID != "" {
		t.Fatalf("follow-up state = turn %q run %q terminal %q",
			session.agentTurnID, session.agentRunID, session.agentTerminalRunID)
	}
}

func TestCommittedUtteranceContinuesPendingSemanticTurn(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{
		voiceTurnStarted: make(chan string, 1),
		inputRevisions:   make(chan *agentv1.InputRevision, 1),
	}
	session := &Session{
		Context:               context.Background(),
		ID:                    "session-semantic-continuation-test",
		server:                server,
		agent:                 voice,
		audioEpoch:            8,
		agentTurnAudioEpoch:   7,
		audioAwaiting:         false,
		audioStarted:          true,
		agentTurnID:           "turn-semantic-hold",
		agentRevision:         4,
		deliveredTTS:          map[string]struct{}{},
		pendingTTS:            map[string]*pendingTTSAudio{},
		interactionKnown:      true,
		interactionContinuous: true,
	}

	session.handleAgentAudioEvent(asrCommitted("稍微一停顿就发出去了", 1, true))

	select {
	case started := <-voice.voiceTurnStarted:
		t.Fatalf("continuation opened a new turn: %q", started)
	default:
	}
	select {
	case revision := <-voice.inputRevisions:
		if revision.GetClientTurnId() != "turn-semantic-hold" ||
			revision.GetAudioEpoch() != 7 ||
			revision.GetRevision() != 5 ||
			revision.GetText() != "稍微一停顿就发出去了" ||
			!revision.GetIsFinal() {
			t.Fatalf("unexpected continuation revision: %+v", revision)
		}
	case <-time.After(time.Second):
		t.Fatal("pending semantic turn did not receive the continuation")
	}

	session.agentStateMu.Lock()
	defer session.agentStateMu.Unlock()
	if session.agentTurnID != "turn-semantic-hold" || session.agentRunID != "" ||
		session.agentRevision != 5 || session.agentTurnAudioEpoch != 7 {
		t.Fatalf("continuation state = turn %q run %q revision %d epoch %d",
			session.agentTurnID, session.agentRunID, session.agentRevision, session.agentTurnAudioEpoch)
	}
	if session.audioAwaiting {
		t.Fatal("semantic HOLD continuation changed the continuous audio listener state")
	}
}

func TestPartialTranscriptContinuesPendingSemanticTurn(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{inputRevisions: make(chan *agentv1.InputRevision, 1)}
	session := &Session{
		Context: context.Background(), ID: "session-semantic-partial-test", server: server, agent: voice,
		audioEpoch: 8, audioAwaiting: true, audioStarted: true,
		agentTurnAudioEpoch: 8, agentTurnID: "turn-semantic-hold", agentRevision: 4,
		agentTurnLastFinalAt: time.Now(), deliveredTTS: map[string]struct{}{}, pendingTTS: map[string]*pendingTTSAudio{},
	}
	session.agentRuntimeGeneration.Store(3)
	session.agentTurnRuntimeGeneration = 3

	session.handleAgentAudioEvent(&agentv1.AudioStreamEvent{Body: &agentv1.AudioStreamEvent_Asr{Asr: &agentv1.ASRResult{
		Type: "transcript_partial", Text: "这个数学题是这样的", Revision: 0,
	}}})

	select {
	case revision := <-voice.inputRevisions:
		if revision.GetClientTurnId() != "turn-semantic-hold" || revision.GetRevision() != 5 ||
			revision.GetText() != "这个数学题是这样的" || revision.GetIsFinal() || revision.GetEvidence().GetEndOfUtterance() {
			t.Fatalf("unexpected partial continuation: %+v", revision)
		}
	case <-time.After(time.Second):
		t.Fatal("pending semantic turn did not receive partial transcript")
	}
	session.agentStateMu.Lock()
	awaiting, started := session.audioAwaiting, session.audioStarted
	session.agentStateMu.Unlock()
	if !awaiting || !started {
		t.Fatalf("partial continuation changed ASR listener state: awaiting %v started %v", awaiting, started)
	}
}

func TestUtteranceCorrectionRevisesOnlyPendingSemanticTurn(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{
		voiceTurnStarted: make(chan string, 1),
		inputRevisions:   make(chan *agentv1.InputRevision, 1),
	}
	session := &Session{
		Context: context.Background(), ID: "session-semantic-correction-test", server: server, agent: voice,
		audioEpoch: 8, audioAwaiting: true, audioStarted: true,
		agentTurnAudioEpoch: 8, agentTurnID: "turn-semantic-hold", agentRevision: 4,
		agentTurnLastFinalAt: time.Now(), deliveredTTS: map[string]struct{}{}, pendingTTS: map[string]*pendingTTSAudio{},
	}
	session.agentRuntimeGeneration.Store(3)
	session.agentTurnRuntimeGeneration = 3

	session.handleAgentAudioEvent(&agentv1.AudioStreamEvent{Body: &agentv1.AudioStreamEvent_Asr{Asr: &agentv1.ASRResult{
		Type: "utterance_correction", Text: "我想让你帮我做个数学题", Revision: 3, UtteranceId: "37",
		ShouldSubmit: true, QualityStatus: "ACCEPTED", Identity: "IDENTITY_UNAVAILABLE",
		IdentityEvidenceMode: "voiceprint_bypass",
	}}})

	select {
	case started := <-voice.voiceTurnStarted:
		t.Fatalf("correction opened a duplicate turn: %q", started)
	default:
	}
	select {
	case revision := <-voice.inputRevisions:
		if revision.GetClientTurnId() != "turn-semantic-hold" || revision.GetAudioEpoch() != 8 ||
			revision.GetRevision() != 5 || revision.GetText() != "我想让你帮我做个数学题" ||
			!revision.GetIsFinal() || !revision.GetEvidence().GetEndOfUtterance() ||
			revision.GetEvidence().GetUtteranceId() != "37" {
			t.Fatalf("unexpected correction revision: %+v", revision)
		}
	case <-time.After(time.Second):
		t.Fatal("pending semantic turn did not receive utterance correction")
	}

	session.agentStateMu.Lock()
	defer session.agentStateMu.Unlock()
	if session.agentTurnID != "turn-semantic-hold" || session.agentRunID != "" || session.agentRevision != 5 {
		t.Fatalf("correction state = turn %q run %q revision %d",
			session.agentTurnID, session.agentRunID, session.agentRevision)
	}
}

func TestUtteranceCorrectionCannotReviseAdmittedSemanticTurn(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{
		voiceTurnStarted: make(chan string, 1),
		inputRevisions:   make(chan *agentv1.InputRevision, 1),
	}
	session := &Session{
		Context: context.Background(), ID: "session-admitted-correction-test", server: server, agent: voice,
		audioEpoch: 8, audioAwaiting: true, audioStarted: true,
		agentTurnAudioEpoch: 8, agentTurnID: "turn-already-admitted", agentRevision: 4, agentTurnAdmitted: true,
		agentTurnLastFinalAt: time.Now(), deliveredTTS: map[string]struct{}{}, pendingTTS: map[string]*pendingTTSAudio{},
	}
	session.agentRuntimeGeneration.Store(3)
	session.agentTurnRuntimeGeneration = 3

	session.handleAgentAudioEvent(&agentv1.AudioStreamEvent{Body: &agentv1.AudioStreamEvent_Asr{Asr: &agentv1.ASRResult{
		Type: "utterance_correction", Text: "已经回复的句子后半段", Revision: 5, UtteranceId: "38",
		ShouldSubmit: true, QualityStatus: "ACCEPTED", Identity: "IDENTITY_UNAVAILABLE",
		IdentityEvidenceMode: "voiceprint_bypass",
	}}})

	select {
	case revision := <-voice.inputRevisions:
		t.Fatalf("correction revised an admitted turn: %+v", revision)
	default:
	}
	select {
	case started := <-voice.voiceTurnStarted:
		t.Fatalf("correction opened a new turn after admission: %q", started)
	default:
	}
	session.agentStateMu.Lock()
	defer session.agentStateMu.Unlock()
	if session.agentRevision != 4 || session.agentTurnID != "turn-already-admitted" {
		t.Fatalf("admitted turn changed: turn %q revision %d", session.agentTurnID, session.agentRevision)
	}
}

func TestHumanSpeechAcceptedCorrectionRecoversPCMNearBargeInWithoutPriorTurn(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{
		voiceTurnStarted: make(chan string, 1),
		inputRevisions:   make(chan *agentv1.InputRevision, 1),
	}
	now := time.Now()
	proof := humanSpeechProof{
		AudioEpoch: 8, UtteranceID: "10",
		Observation: audioVADObservation{
			WindowID: dialogueVADWindowBase + 1, Connection: 1, Sequence: 87,
			IsSpeech: true, SpeechProbability: 0.63, SpeechRunMS: 96,
			AudioStartMS: 14840, AudioEndMS: 20960, ObservedAt: now,
		},
	}
	session := &Session{
		Context: t.Context(), ID: "session-human-speech-correction-recovery-test", server: server, agent: voice,
		audioEpoch: 8, humanSpeechGateEnabled: true,
		playbackPCMNearRepairPending: true, playbackPCMNearBargeInUntil: now.Add(time.Second),
		playbackPCMNearAudioEpoch: 8, playbackPCMNearUtteranceID: "10",
		humanSpeechDecisions: map[string]humanSpeechDecision{
			humanSpeechDecisionKey(8, "10"): {Proof: proof, Reason: "human_speech_isolated_stable", DecidedAt: now},
		},
		deliveredTTS: map[string]struct{}{}, pendingTTS: map[string]*pendingTTSAudio{},
	}
	session.agentRuntimeGeneration.Store(3)
	result := &agentv1.ASRResult{
		Type: "utterance_correction", Text: "我是说你继续把这个问题回答完", Revision: 9, UtteranceId: "10",
		ShouldSubmit: true, QualityStatus: "ACCEPTED", Identity: "IDENTITY_UNAVAILABLE",
		IdentityEvidenceMode: "voiceprint_bypass", ObservedUnixMs: now.UnixMilli(),
	}
	session.handleAgentAudioEvent(&agentv1.AudioStreamEvent{
		Body: &agentv1.AudioStreamEvent_Asr{Asr: result},
	})

	var clientTurnID string
	select {
	case clientTurnID = <-voice.voiceTurnStarted:
		if clientTurnID == "" {
			t.Fatal("human-speech accepted correction opened an empty turn id")
		}
	case <-time.After(time.Second):
		t.Fatal("human-speech accepted correction was dropped without a prior admitted turn")
	}
	select {
	case revision := <-voice.inputRevisions:
		if revision.GetClientTurnId() != clientTurnID || revision.GetAudioEpoch() != 8 ||
			revision.GetRevision() != 9 || revision.GetText() != result.GetText() || !revision.GetIsFinal() ||
			revision.GetEvidence().GetUtteranceId() != "10" ||
			revision.GetEvidence().GetAttributes()[humanSpeechStatusEvidenceKey] != humanSpeechAcceptedEvidenceValue {
			t.Fatalf("unexpected recovered human-speech correction: %+v", revision)
		}
	case <-time.After(time.Second):
		t.Fatal("human-speech accepted correction did not reach Agent")
	}

	session.agentStateMu.Lock()
	repairPending := session.playbackPCMNearRepairPending
	repairUntil := session.playbackPCMNearBargeInUntil
	session.agentStateMu.Unlock()
	if repairPending || !repairUntil.IsZero() {
		t.Fatalf("successful correction retained repair latch: pending=%v until=%s", repairPending, repairUntil)
	}
	if session.maybeSpeakPCMNearRepairPrompt("transcript_quality_rejected") {
		t.Fatal("empty ASR endpoint could still consume a repair prompt after successful correction")
	}
}

func TestHumanSpeechAcceptedCorrectionWithoutExactPCMNearLatchRemainsIgnored(t *testing.T) {
	now := time.Now()
	proof := humanSpeechProof{
		AudioEpoch: 8, UtteranceID: "42",
		Observation: audioVADObservation{
			WindowID: dialogueVADWindowBase + 1, Connection: 1, Sequence: 88,
			IsSpeech: true, SpeechProbability: 0.72, SpeechRunMS: 112, ObservedAt: now,
		},
	}
	session := &Session{
		Context: t.Context(), audioEpoch: 8, humanSpeechGateEnabled: true,
		playbackPCMNearRepairPending: true, playbackPCMNearBargeInUntil: now.Add(time.Second),
		playbackPCMNearAudioEpoch: 8, playbackPCMNearUtteranceID: "different-utterance",
		humanSpeechDecisions: map[string]humanSpeechDecision{
			humanSpeechDecisionKey(8, "42"): {Proof: proof, Reason: "human_speech_isolated_stable", DecidedAt: now},
		},
	}
	result := &agentv1.ASRResult{
		Type: "utterance_correction", Text: "这是另一条迟到的修正", Revision: 3, UtteranceId: "42",
		ShouldSubmit: true, QualityStatus: "ACCEPTED",
	}
	if session.humanSpeechAcceptedPCMNearCorrectionAllowed(result, result.GetText()) {
		t.Fatal("a correction reused another utterance's PCM-near latch")
	}

	delete(session.humanSpeechDecisions, humanSpeechDecisionKey(8, "42"))
	session.playbackPCMNearUtteranceID = "42"
	if session.humanSpeechAcceptedPCMNearCorrectionAllowed(result, result.GetText()) {
		t.Fatal("a matching PCM-near correction recovered without stable Silero proof")
	}
}

func TestUtteranceCorrectionRecoversInterruptedEarlyFinalRun(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{
		voiceTurnStarted: make(chan string, 1),
		inputRevisions:   make(chan *agentv1.InputRevision, 1),
	}
	session := &Session{
		Context: context.Background(), ID: "session-interrupted-correction-recovery-test", server: server, agent: voice,
		audioEpoch: 8, audioAwaiting: true, audioStarted: true,
		deliveredTTS: map[string]struct{}{}, pendingTTS: map[string]*pendingTTSAudio{},
	}
	session.agentRuntimeGeneration.Store(3)

	// Speech Identity first commits a stable partial. This opens the Run whose
	// quick response is then interrupted while the same provider utterance grows.
	session.handleAgentAudioEvent(&agentv1.AudioStreamEvent{Body: &agentv1.AudioStreamEvent_Asr{Asr: &agentv1.ASRResult{
		Type: "utterance_committed", Text: "我是说让你", Revision: 1, UtteranceId: "41",
		ShouldSubmit: true, QualityStatus: "ACCEPTED", Identity: "IDENTITY_UNAVAILABLE",
		IdentityEvidenceMode: "voiceprint_bypass", ObservedUnixMs: time.Now().UnixMilli(),
	}}})
	var earlyTurnID string
	select {
	case earlyTurnID = <-voice.voiceTurnStarted:
		if earlyTurnID == "" {
			t.Fatal("stable partial did not open the initial turn")
		}
	case <-time.After(time.Second):
		t.Fatal("stable partial did not start a voice turn")
	}
	select {
	case revision := <-voice.inputRevisions:
		if revision.GetClientTurnId() != earlyTurnID || revision.GetEvidence().GetUtteranceId() != "41" {
			t.Fatalf("unexpected initial stable-partial revision: %+v", revision)
		}
	case <-time.After(time.Second):
		t.Fatal("stable partial was not submitted")
	}
	session.agentStateMu.Lock()
	initialUtteranceID := session.agentTurnUtteranceID
	if initialUtteranceID != "41" {
		session.agentStateMu.Unlock()
		t.Fatalf("initial turn utterance id = %q, want 41", initialUtteranceID)
	}
	session.agentTurnAdmitted = true
	session.agentRunID = "run-early-final"
	session.agentGeneration = 1
	session.playbackInterruptedRunID = "run-early-final"
	session.playbackPCMNearRepairPending = true
	session.playbackPCMNearBargeInUntil = time.Now().Add(-time.Second)
	session.agentStateMu.Unlock()

	session.handleAgentAudioEvent(&agentv1.AudioStreamEvent{Body: &agentv1.AudioStreamEvent_Asr{Asr: &agentv1.ASRResult{
		Type: "utterance_correction", Text: "我是说让你帮我把刚才的问题完整回答一下", Revision: 12, UtteranceId: "41",
		ShouldSubmit: true, QualityStatus: "ACCEPTED", Identity: "IDENTITY_UNAVAILABLE",
		IdentityEvidenceMode: "voiceprint_bypass", ObservedUnixMs: time.Now().UnixMilli(),
	}}})

	var recoveredTurnID string
	select {
	case recoveredTurnID = <-voice.voiceTurnStarted:
		if recoveredTurnID == "" || recoveredTurnID == earlyTurnID {
			t.Fatalf("unexpected recovered turn id: %q", recoveredTurnID)
		}
	case <-time.After(time.Second):
		t.Fatal("interrupted utterance correction did not start a recovery turn")
	}
	select {
	case revision := <-voice.inputRevisions:
		if revision.GetClientTurnId() != recoveredTurnID || revision.GetAudioEpoch() != 8 ||
			revision.GetRevision() != 12 || revision.GetText() != "我是说让你帮我把刚才的问题完整回答一下" ||
			!revision.GetIsFinal() || revision.GetEvidence().GetUtteranceId() != "41" ||
			revision.GetEvidence().GetAttributes()[interruptedUtteranceCorrectionEvidenceKey] != "true" ||
			revision.GetEvidence().GetAttributes()[playbackBargeInEvidenceKey] != "true" ||
			revision.GetEvidence().GetAttributes()[playbackBargeInReasonEvidenceKey] != "interrupted_utterance_correction" {
			t.Fatalf("unexpected recovered correction revision: %+v", revision)
		}
	case <-time.After(time.Second):
		t.Fatal("interrupted utterance correction was not submitted")
	}

	session.agentStateMu.Lock()
	defer session.agentStateMu.Unlock()
	if session.agentTurnID != recoveredTurnID || session.agentTurnUtteranceID != "41" || session.agentRunID != "" ||
		session.playbackPCMNearRepairPending || !session.playbackPCMNearBargeInUntil.IsZero() {
		t.Fatalf("recovery state = turn %q utterance %q run %q repair_pending %v repair_until %s",
			session.agentTurnID, session.agentTurnUtteranceID, session.agentRunID,
			session.playbackPCMNearRepairPending, session.playbackPCMNearBargeInUntil)
	}
}

func TestUtteranceCorrectionCannotRecoverDifferentInterruptedUtterance(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{
		voiceTurnStarted: make(chan string, 1),
		inputRevisions:   make(chan *agentv1.InputRevision, 1),
	}
	session := &Session{
		Context: context.Background(), ID: "session-interrupted-correction-mismatch-test", server: server, agent: voice,
		audioEpoch: 8, agentTurnAudioEpoch: 8, agentTurnID: "turn-early-final", agentTurnUtteranceID: "41",
		agentRevision: 1, agentTurnAdmitted: true, agentRunID: "run-early-final", agentGeneration: 1,
		playbackInterruptedRunID: "run-early-final",
		deliveredTTS:             map[string]struct{}{}, pendingTTS: map[string]*pendingTTSAudio{},
	}

	session.handleAgentAudioEvent(&agentv1.AudioStreamEvent{Body: &agentv1.AudioStreamEvent_Asr{Asr: &agentv1.ASRResult{
		Type: "utterance_correction", Text: "另一条已经结束的语音", Revision: 2, UtteranceId: "42",
		ShouldSubmit: true, QualityStatus: "ACCEPTED", Identity: "IDENTITY_UNAVAILABLE",
		IdentityEvidenceMode: "voiceprint_bypass",
	}}})

	select {
	case started := <-voice.voiceTurnStarted:
		t.Fatalf("mismatched correction opened a recovery turn: %q", started)
	default:
	}
	select {
	case revision := <-voice.inputRevisions:
		t.Fatalf("mismatched correction submitted a revision: %+v", revision)
	default:
	}
}

func TestPlaybackInterruptKeepsPendingSemanticRevisionWindowOpenUntilTurnAccepted(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{
		voiceTurnStarted: make(chan string, 1),
		inputRevisions:   make(chan *agentv1.InputRevision, 2),
	}
	session := &Session{
		Context: context.Background(), ID: "session-semantic-admission-fence-test", server: server, agent: voice,
		audioEpoch: 8, audioAwaiting: true, audioStarted: true,
		agentTurnAudioEpoch: 8, agentTurnID: "turn-semantic-held", agentTurnUtteranceID: "5", agentRevision: 1,
		playbackGeneration: 52, playbackGenerationSeen: 52, playbackLocalInterruptPending: true,
		agentTurnLastFinalAt: time.Now(), deliveredTTS: map[string]struct{}{}, pendingTTS: map[string]*pendingTTSAudio{},
	}
	session.agentRuntimeGeneration.Store(3)
	session.agentTurnRuntimeGeneration = 3

	lastFinalAt := session.agentTurnLastFinalAt
	// PlaybackInterrupt stops old speaker output immediately, but it is not a
	// semantic admission signal. Same-utterance partials and corrections must
	// continue refreshing the held turn until TurnAccepted arrives.
	session.handlePlaybackInterrupt(&agentv1.PlaybackInterrupt{
		InterruptId: "semantic-admitted", ReasonCode: "AUTHENTICATED_NEW_VOICE_TURN",
		PlaybackGeneration: 53, SupersedingClientTurnId: "turn-semantic-held", AudioEpoch: 8,
	})
	session.handleAgentAudioEvent(&agentv1.AudioStreamEvent{Body: &agentv1.AudioStreamEvent_Asr{Asr: &agentv1.ASRResult{
		Type: "transcript_partial", Text: "别说了，我想让你讲笑话", Revision: 2, UtteranceId: "5",
	}}})
	session.handleAgentAudioEvent(&agentv1.AudioStreamEvent{Body: &agentv1.AudioStreamEvent_Asr{Asr: &agentv1.ASRResult{
		Type: "utterance_correction", Text: "别说了，我想让你讲笑话，你能讲一个好听点的笑话吗？", Revision: 3, UtteranceId: "5",
		ShouldSubmit: true, QualityStatus: "ACCEPTED", Identity: "IDENTITY_UNAVAILABLE",
		IdentityEvidenceMode: "voiceprint_bypass",
	}}})

	for index, want := range []struct {
		text     string
		revision uint64
		final    bool
	}{
		{text: "别说了，我想让你讲笑话", revision: 2, final: false},
		{text: "别说了，我想让你讲笑话，你能讲一个好听点的笑话吗？", revision: 3, final: true},
	} {
		select {
		case revision := <-voice.inputRevisions:
			if revision.GetClientTurnId() != "turn-semantic-held" || revision.GetAudioEpoch() != 8 ||
				revision.GetRevision() != want.revision || revision.GetText() != want.text ||
				revision.GetIsFinal() != want.final {
				t.Fatalf("continued revision %d = %+v", index, revision)
			}
		case <-time.After(time.Second):
			t.Fatalf("continued revision %d was not sent", index)
		}
	}
	select {
	case started := <-voice.voiceTurnStarted:
		t.Fatalf("post-fence correction opened a duplicate turn: %q", started)
	default:
	}
	session.agentStateMu.Lock()
	if session.agentTurnAdmitted || session.agentRevision != 3 || session.playbackGeneration != 53 ||
		session.playbackLocalInterruptPending {
		t.Fatalf("pre-TurnAccepted state = admitted %v revision %d generation %d local_pending %v",
			session.agentTurnAdmitted, session.agentRevision, session.playbackGeneration,
			session.playbackLocalInterruptPending)
	}
	if !session.agentTurnLastFinalAt.After(lastFinalAt) {
		t.Fatalf("same-utterance activity did not refresh semantic inactivity time: before=%s after=%s",
			lastFinalAt, session.agentTurnLastFinalAt)
	}
	session.agentStateMu.Unlock()

	session.handleAgentEvent(&agentv1.AgentRuntimeEvent{
		Body: &agentv1.AgentRuntimeEvent_TurnAccepted{TurnAccepted: &agentv1.StartTurnAccepted{
			RunId: "run-admitted-after-late-correction", TurnId: "turn-server",
			ClientTurnId: "turn-semantic-held",
			Execution: &agentv1.ExecutionRef{
				RunId: "run-admitted-after-late-correction", TurnId: "turn-server", Generation: 1,
			},
		}},
	})

	session.agentStateMu.Lock()
	defer session.agentStateMu.Unlock()
	if !session.agentTurnAdmitted || session.agentRunID != "run-admitted-after-late-correction" || session.agentTurnID != "turn-semantic-held" {
		t.Fatalf("TurnAccepted was not attached after late correction: admitted %v run %q turn %q",
			session.agentTurnAdmitted, session.agentRunID, session.agentTurnID)
	}
}

func TestTurnAcceptedFencesPendingSemanticTurn(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{inputRevisions: make(chan *agentv1.InputRevision, 1)}
	session := &Session{
		Context: context.Background(), ID: "session-semantic-turn-accepted-fence-test", server: server, agent: voice,
		audioEpoch: 8, audioAwaiting: true, audioStarted: true,
		agentTurnAudioEpoch: 8, agentTurnID: "turn-semantic-admitted", agentTurnUtteranceID: "5", agentRevision: 3,
		agentTurnLastFinalAt: time.Now(), deliveredTTS: map[string]struct{}{}, pendingTTS: map[string]*pendingTTSAudio{},
	}
	session.agentRuntimeGeneration.Store(3)
	session.agentTurnRuntimeGeneration = 3

	session.handleAgentEvent(&agentv1.AgentRuntimeEvent{
		Body: &agentv1.AgentRuntimeEvent_TurnAccepted{TurnAccepted: &agentv1.StartTurnAccepted{
			RunId: "run-semantic-admitted", TurnId: "turn-server", ClientTurnId: "turn-semantic-admitted",
			Execution: &agentv1.ExecutionRef{RunId: "run-semantic-admitted", TurnId: "turn-server", Generation: 1},
		}},
	})
	session.handleAgentAudioEvent(&agentv1.AudioStreamEvent{Body: &agentv1.AudioStreamEvent_Asr{Asr: &agentv1.ASRResult{
		Type: "transcript_partial", Text: "不应再进入已提交轮次", Revision: 4, UtteranceId: "5",
	}}})
	session.handleAgentAudioEvent(&agentv1.AudioStreamEvent{Body: &agentv1.AudioStreamEvent_Asr{Asr: &agentv1.ASRResult{
		Type: "utterance_correction", Text: "不应改写已经启动的回答", Revision: 5, UtteranceId: "5",
		ShouldSubmit: true, QualityStatus: "ACCEPTED", Identity: "IDENTITY_UNAVAILABLE",
		IdentityEvidenceMode: "voiceprint_bypass",
	}}})

	select {
	case revision := <-voice.inputRevisions:
		t.Fatalf("late ASR revision changed a TurnAccepted turn: %+v", revision)
	default:
	}
	session.agentStateMu.Lock()
	defer session.agentStateMu.Unlock()
	if !session.agentTurnAdmitted || session.agentRunID != "run-semantic-admitted" || session.agentRevision != 3 {
		t.Fatalf("TurnAccepted fence state = admitted %v run %q revision %d",
			session.agentTurnAdmitted, session.agentRunID, session.agentRevision)
	}
}

func TestCommittedUtteranceStartsNewTurnAfterSemanticContinuationGap(t *testing.T) {
	cfg := testConfig()
	cfg.AgentRuntime.SemanticEOUContinuationGap = 20 * time.Millisecond
	server := NewServer(cfg, observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{
		voiceTurnStarted: make(chan string, 1),
		inputRevisions:   make(chan *agentv1.InputRevision, 2),
	}
	session := &Session{
		Context:               context.Background(),
		ID:                    "session-semantic-gap-test",
		server:                server,
		agent:                 voice,
		audioEpoch:            8,
		agentTurnAudioEpoch:   8,
		agentTurnID:           "turn-expired-semantic-hold",
		agentRevision:         4,
		agentTurnLastFinalAt:  time.Now().Add(-50 * time.Millisecond),
		deliveredTTS:          map[string]struct{}{},
		pendingTTS:            map[string]*pendingTTSAudio{},
		interactionKnown:      true,
		interactionContinuous: true,
	}
	session.agentRuntimeGeneration.Store(3)
	session.agentTurnRuntimeGeneration = 3

	session.handleAgentAudioEvent(asrCommitted("这是另一个问题", 1, true))

	var newTurnID string
	select {
	case newTurnID = <-voice.voiceTurnStarted:
		if newTurnID == "" || newTurnID == "turn-expired-semantic-hold" {
			t.Fatalf("new turn ID = %q", newTurnID)
		}
	case <-time.After(time.Second):
		t.Fatal("continuation gap did not start a fresh voice turn")
	}
	select {
	case revision := <-voice.inputRevisions:
		if revision.GetClientTurnId() != newTurnID || revision.GetText() != "这是另一个问题" || !revision.GetIsFinal() {
			t.Fatalf("new turn revision = %+v", revision)
		}
	case <-time.After(time.Second):
		t.Fatal("fresh voice turn did not submit final transcript")
	}
}

func TestRejectedQualityFinalKeepsPendingSemanticTurnAlive(t *testing.T) {
	cfg := testConfig()
	cfg.AgentRuntime.SemanticEOUContinuationGap = 300 * time.Millisecond
	server := NewServer(cfg, observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{
		voiceTurnStarted: make(chan string, 1),
		inputRevisions:   make(chan *agentv1.InputRevision, 1),
	}
	session := &Session{
		Context:               context.Background(),
		ID:                    "session-semantic-quality-activity-test",
		server:                server,
		agent:                 voice,
		audioEpoch:            8,
		agentTurnAudioEpoch:   8,
		agentTurnID:           "turn-quality-held",
		agentRevision:         4,
		agentTurnLastFinalAt:  time.Now().Add(-200 * time.Millisecond),
		deliveredTTS:          map[string]struct{}{},
		pendingTTS:            map[string]*pendingTTSAudio{},
		interactionKnown:      true,
		interactionContinuous: true,
	}
	session.agentRuntimeGeneration.Store(3)
	session.agentTurnRuntimeGeneration = 3

	session.handleAgentAudioEvent(&agentv1.AudioStreamEvent{Body: &agentv1.AudioStreamEvent_Asr{Asr: &agentv1.ASRResult{
		Type: "utterance_committed", Text: "我后面还有补充", Revision: 1,
		Identity: "IDENTITY_UNAVAILABLE", ShouldSubmit: false,
		QualityStatus: "REJECTED", DecisionReason: "transcript_quality_rejected",
	}}})
	select {
	case revision := <-voice.inputRevisions:
		if revision.GetClientTurnId() != "turn-quality-held" || revision.GetRevision() != 5 ||
			revision.GetText() != "我后面还有补充" || !revision.GetIsFinal() ||
			revision.GetEvidence().GetAttributes()[semanticEOUContinuationEvidenceKey] != "true" {
			t.Fatalf("quality-rejected final was not merged into semantic turn: %+v", revision)
		}
	case <-time.After(time.Second):
		t.Fatal("quality-rejected final did not reach the pending semantic turn")
	}
	time.Sleep(125 * time.Millisecond)
	session.handleAgentAudioEvent(asrCommitted("这才是完整的鸡兔同笼问题", 1, true))

	select {
	case started := <-voice.voiceTurnStarted:
		t.Fatalf("quality-rejected activity opened a new turn: %q", started)
	default:
	}
	select {
	case revision := <-voice.inputRevisions:
		if revision.GetClientTurnId() != "turn-quality-held" || revision.GetRevision() != 6 ||
			revision.GetText() != "这才是完整的鸡兔同笼问题" || !revision.GetIsFinal() {
			t.Fatalf("unexpected continuation revision: %+v", revision)
		}
	case <-time.After(time.Second):
		t.Fatal("quality-rejected activity did not preserve the semantic continuation")
	}
}

func TestCommittedUtteranceStartsNewTurnAfterAgentRuntimeReconnect(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{
		voiceTurnStarted: make(chan string, 1),
		inputRevisions:   make(chan *agentv1.InputRevision, 1),
	}
	session := &Session{
		Context:               context.Background(),
		ID:                    "session-semantic-reconnect-test",
		server:                server,
		agent:                 voice,
		audioEpoch:            12,
		agentTurnAudioEpoch:   12,
		agentTurnID:           "turn-before-reconnect",
		agentRevision:         6,
		agentTurnLastFinalAt:  time.Now(),
		deliveredTTS:          map[string]struct{}{},
		pendingTTS:            map[string]*pendingTTSAudio{},
		interactionKnown:      true,
		interactionContinuous: true,
	}
	session.agentRuntimeGeneration.Store(9)
	session.agentTurnRuntimeGeneration = 8

	session.handleAgentAudioEvent(asrCommitted("恢复连接后的新问题", 1, true))

	var newTurnID string
	select {
	case newTurnID = <-voice.voiceTurnStarted:
		if newTurnID == "" || newTurnID == "turn-before-reconnect" {
			t.Fatalf("new turn ID = %q", newTurnID)
		}
	case <-time.After(time.Second):
		t.Fatal("runtime reconnect did not start a fresh voice turn")
	}
	select {
	case revision := <-voice.inputRevisions:
		if revision.GetClientTurnId() != newTurnID || revision.GetText() != "恢复连接后的新问题" || !revision.GetIsFinal() {
			t.Fatalf("new turn revision = %+v", revision)
		}
	case <-time.After(time.Second):
		t.Fatal("fresh voice turn did not submit final transcript")
	}
}

func TestFinalBargeInDoesNotAdvanceAfterEarlySilence(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{
		inputRevisions: make(chan *agentv1.InputRevision, 1),
	}
	session := &Session{
		Context:                context.Background(),
		ID:                     "session-early-then-final-owner-test",
		server:                 server,
		agent:                  voice,
		audioEpoch:             8,
		audioAwaiting:          true,
		audioStarted:           true,
		playbackGeneration:     5,
		playbackGenerationSeen: 5,
		deliveredTTS:           map[string]struct{}{},
		pendingTTS:             map[string]*pendingTTSAudio{},
	}
	session.consumerVoiceprintEnabled = true
	session.markPlaybackAudioWindow(3*time.Second, "我正在播报一段很长的内容。")
	primeNearPlaybackDistance(session)
	triggerStablePlaybackVAD(session, 0.91)

	session.handleAgentAudioEvent(&agentv1.AudioStreamEvent{
		Body: &agentv1.AudioStreamEvent_Asr{Asr: &agentv1.ASRResult{
			Type: "identity_evidence", Text: "我想换一个故事", Revision: 1, Identity: "OWNER_CONFIRMED",
			VoiceprintScore: 0.78, OwnerScore: 0.78, EffectiveThreshold: 0.35, QualityStatus: "ACCEPTED",
			ObservedUnixMs: time.Now().UnixMilli(),
		}},
	})

	session.agentStateMu.Lock()
	if !session.playbackLocalInterruptPending {
		t.Fatal("stable VAD did not trigger playback interruption")
	}
	if session.playbackGeneration != 6 {
		t.Fatalf("early playback generation=%d, want 6", session.playbackGeneration)
	}
	session.agentStateMu.Unlock()

	event := asrCommitted("这个我也不喜欢听，我喜欢小红。", 2, true)
	asr := event.GetAsr()
	asr.DecisionReason = "trusted_owner_word_windows"
	asr.Identity = "OWNER_CONFIRMED"
	asr.IdentityEvidenceMode = "word_windows"
	asr.OwnerText = asr.Text
	asr.VoiceprintScore = 0.8
	asr.OwnerScore = 0.8
	asr.EffectiveThreshold = 0.35
	asr.Words[0].EndTimeMs = 4200
	session.handleAgentAudioEvent(event)

	select {
	case revision := <-voice.inputRevisions:
		if revision.GetText() != asr.Text || !revision.GetIsFinal() {
			t.Fatalf("unexpected revision: %+v", revision)
		}
	case <-time.After(time.Second):
		t.Fatal("final owner barge-in was not submitted to Agent")
	}

	session.agentStateMu.Lock()
	if session.playbackGeneration != 6 {
		t.Fatalf("final barge-in advanced generation=%d, want 6", session.playbackGeneration)
	}
	session.agentStateMu.Unlock()

	session.handlePlaybackInterrupt(&agentv1.PlaybackInterrupt{
		InterruptId: "interrupt-early-then-final", ReasonCode: "AUTHENTICATED_NEW_VOICE_TURN",
		PlaybackGeneration: 6, SupersedingClientTurnId: "client-turn-new", AudioEpoch: 9,
	})
	session.recordAgentTTSPlan(testTTSPlan("run-new", "delivery-new", 6))

	session.agentStateMu.Lock()
	defer session.agentStateMu.Unlock()
	if len(session.pendingTTS) != 1 {
		t.Fatalf("new-generation TTS plan was dropped: pending=%d", len(session.pendingTTS))
	}
}

func TestTrustedEarlyBargeInFinalSubmitsAfterPlaybackSuppressExpires(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{
		voiceTurnStarted: make(chan string, 1),
		inputRevisions:   make(chan *agentv1.InputRevision, 1),
	}
	session := &Session{
		Context:                context.Background(),
		ID:                     "session-trusted-early-final-expired-window-test",
		server:                 server,
		agent:                  voice,
		audioEpoch:             9,
		audioAwaiting:          true,
		audioStarted:           true,
		agentTurnID:            "turn-old",
		agentRunID:             "run-old",
		playbackGeneration:     3,
		playbackGenerationSeen: 3,
		deliveredTTS:           map[string]struct{}{},
		pendingTTS:             map[string]*pendingTTSAudio{},
	}
	session.consumerVoiceprintEnabled = true
	session.markPlaybackAudioWindow(5*time.Second, "我正在播报一段很长的故事。")
	primeNearPlaybackDistance(session)
	triggerStablePlaybackVAD(session, 0.91)
	session.handleAgentAudioEvent(&agentv1.AudioStreamEvent{
		Body: &agentv1.AudioStreamEvent_Asr{Asr: &agentv1.ASRResult{
			Type: "identity_evidence", Text: "这个故事不想听了", Revision: 1, Identity: "OWNER_CONFIRMED",
			VoiceprintScore: 0.78, OwnerScore: 0.78, EffectiveThreshold: 0.35, QualityStatus: "ACCEPTED",
			ObservedUnixMs: time.Now().UnixMilli(),
			Words:          []*agentv1.WordTiming{{Text: "这个故事不想听了", StartTimeMs: 0, EndTimeMs: 700}},
		}},
	})
	session.agentStateMu.Lock()
	session.playbackSuppressUntil = time.Now().Add(-time.Second)
	session.agentStateMu.Unlock()

	event := asrCommitted("这个故事不想听了，换一个短的。", 2, true)
	asr := event.GetAsr()
	asr.DecisionReason = "trusted_owner_word_windows"
	asr.Identity = "OWNER_CONFIRMED"
	asr.IdentityEvidenceMode = "word_windows"
	asr.OwnerText = asr.Text
	asr.VoiceprintScore = 0.78
	asr.OwnerScore = 0.78
	asr.EffectiveThreshold = 0.35
	session.handleAgentAudioEvent(event)

	var startedTurnID string
	select {
	case startedTurnID = <-voice.voiceTurnStarted:
		if startedTurnID == "" || startedTurnID == "turn-old" {
			t.Fatalf("unexpected superseding turn id: %q", startedTurnID)
		}
	case <-time.After(time.Second):
		t.Fatal("trusted early final did not start a superseding turn")
	}
	select {
	case revision := <-voice.inputRevisions:
		if revision.GetClientTurnId() != startedTurnID || revision.GetText() != asr.Text || !revision.GetIsFinal() {
			t.Fatalf("unexpected revision: %+v", revision)
		}
		if got := revision.GetEvidence().GetAttributes()[playbackBargeInReasonEvidenceKey]; got != playbackPCMNearBargeInReason {
			t.Fatalf("playback barge-in reason=%q", got)
		}
	case <-time.After(time.Second):
		t.Fatal("trusted early final was not submitted")
	}
}

func TestPCMNearCandidateRequiresASRTextBeforeSupersedingTurn(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{
		voiceTurnStarted: make(chan string, 1),
		inputRevisions:   make(chan *agentv1.InputRevision, 1),
	}
	session := &Session{
		Context:                context.Background(),
		ID:                     "session-pcm-near-final-expired-window-test",
		server:                 server,
		agent:                  voice,
		disableVoiceprint:      true,
		audioEpoch:             12,
		audioAwaiting:          true,
		audioStarted:           true,
		agentTurnID:            "turn-old",
		agentRunID:             "run-old",
		agentGeneration:        4,
		playbackGeneration:     6,
		playbackGenerationSeen: 6,
		deliveredTTS:           map[string]struct{}{},
		pendingTTS:             map[string]*pendingTTSAudio{},
	}
	session.markPlaybackAudioWindow(5*time.Second, "我正在播报一段很长的故事。")
	nearPCM := constantPCM16(1600, 8192)
	session.recordAcceptedAudio("pcm16", len(nearPCM), nearPCM, true)
	session.agentStateMu.Lock()
	if session.playbackLocalInterruptPending || session.playbackGeneration != 6 {
		session.agentStateMu.Unlock()
		t.Fatal("near PCM changed playback state before committed ASR")
	}
	session.agentStateMu.Unlock()
	session.setAudioVAD(closedTestAudioVAD())
	triggerStablePlaybackVAD(session, 0.91)

	partial := &agentv1.AudioStreamEvent{Body: &agentv1.AudioStreamEvent_Asr{Asr: &agentv1.ASRResult{
		Type: "transcript_partial", Text: "换一个短一点的故事", Revision: 1,
		QualityStatus: "ACCEPTED", ObservedUnixMs: time.Now().UnixMilli(),
	}}}
	session.handleAgentAudioEvent(partial)
	session.agentStateMu.Lock()
	if !session.playbackLocalInterruptPending || session.playbackGeneration != 7 {
		session.agentStateMu.Unlock()
		t.Fatal("ASR partial with local evidence did not trigger the direct STOP path")
	}
	session.playbackSuppressUntil = time.Now().Add(-time.Second)
	session.agentStateMu.Unlock()

	event := asrCommitted("换一个短一点的故事。", 2, true)
	session.handleAgentAudioEvent(event)

	var startedTurnID string
	select {
	case startedTurnID = <-voice.voiceTurnStarted:
		if startedTurnID == "" || startedTurnID == "turn-old" {
			t.Fatalf("unexpected superseding turn id: %q", startedTurnID)
		}
	case <-time.After(time.Second):
		t.Fatal("PCM-correlated final did not start a superseding turn")
	}
	select {
	case revision := <-voice.inputRevisions:
		if revision.GetClientTurnId() != startedTurnID || revision.GetText() != event.GetAsr().GetText() ||
			!revision.GetIsFinal() {
			t.Fatalf("unexpected revision: %+v", revision)
		}
		if got := revision.GetEvidence().GetAttributes()[playbackBargeInReasonEvidenceKey]; got != playbackPCMNearBargeInReason {
			t.Fatalf("ASR-confirmed barge-in reason=%q", got)
		}
	case <-time.After(time.Second):
		t.Fatal("PCM-correlated final was not submitted")
	}

	session.agentStateMu.Lock()
	defer session.agentStateMu.Unlock()
	if !session.playbackPCMNearBargeInUntil.IsZero() {
		t.Fatal("raw PCM left a final-correlation marker")
	}
	if session.playbackPCMNearRepairPending {
		t.Fatal("accepted PCM/final turn left a repair prompt pending")
	}
	if session.playbackGeneration != 7 {
		t.Fatalf("ASR-confirmed final did not preserve the local interruption generation: %d", session.playbackGeneration)
	}
}

func TestDisabledVoiceprintCannotOverrideRejectedFinal(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{
		voiceTurnStarted: make(chan string, 1),
		inputRevisions:   make(chan *agentv1.InputRevision, 1),
	}
	session := &Session{
		Context:       context.Background(),
		ID:            "session-trusted-early-final-missing-score-test",
		server:        server,
		agent:         voice,
		audioEpoch:    10,
		audioAwaiting: true,
		audioStarted:  true,
		agentTurnID:   "turn-old",
		agentRunID:    "run-old",
		deliveredTTS:  map[string]struct{}{},
		pendingTTS:    map[string]*pendingTTSAudio{},
	}
	session.consumerVoiceprintEnabled = true
	session.markPlaybackAudioWindow(5*time.Second, "我正在播报一段很长的故事。")
	primeNearPlaybackDistance(session)
	triggerStablePlaybackVAD(session, 0.91)
	session.handleAgentAudioEvent(&agentv1.AudioStreamEvent{
		Body: &agentv1.AudioStreamEvent_Asr{Asr: &agentv1.ASRResult{
			Type: "identity_evidence", Text: "换一个", Revision: 1, Identity: "OWNER_CONFIRMED",
			VoiceprintScore: 0.82, OwnerScore: 0.82, EffectiveThreshold: 0.35, QualityStatus: "ACCEPTED",
			ObservedUnixMs: time.Now().UnixMilli(),
			Words:          []*agentv1.WordTiming{{Text: "换一个", StartTimeMs: 0, EndTimeMs: 500}},
		}},
	})
	session.agentStateMu.Lock()
	session.playbackSuppressUntil = time.Now().Add(-time.Second)
	session.agentStateMu.Unlock()

	event := asrCommitted("换一个小红的故事。", 2, false)
	asr := event.GetAsr()
	asr.DecisionReason = "missing_voiceprint_score"
	asr.QualityStatus = "REJECTED"
	asr.Identity = "UNKNOWN"
	asr.VoiceprintId = "voiceprint-owner"
	asr.EffectiveThreshold = 0.26
	asr.Words[0].EndTimeMs = 1200
	session.handleAgentAudioEvent(event)

	select {
	case turnID := <-voice.voiceTurnStarted:
		t.Fatalf("disabled voiceprint admitted rejected final as turn %q", turnID)
	default:
	}
	select {
	case revision := <-voice.inputRevisions:
		t.Fatalf("disabled voiceprint forwarded rejected final: %+v", revision)
	default:
	}
}

func TestPlaybackInterruptRealignsDuplicateLocalEarlyBargeIn(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	activeTTS := testTTSPlan("run-new", "delivery-active-new", 7)
	session := &Session{
		Context:                       context.Background(),
		ID:                            "session-duplicate-local-interrupt-test",
		server:                        server,
		agentTurnID:                   "client-turn-new",
		playbackGeneration:            8,
		playbackGenerationSeen:        8,
		playbackLocalInterruptPending: true,
		deliveredTTS:                  map[string]struct{}{},
		pendingTTS:                    map[string]*pendingTTSAudio{},
		activePCMStream: &activePCMStream{
			pendingPCMStreamCancel: pendingPCMStreamCancel{
				streamID: "stream-active-new", deliveryID: activeTTS.GetDeliveryId(),
			},
			done:                make(chan struct{}),
			cancellationStarted: make(chan struct{}),
			tts:                 activeTTS,
		},
	}

	session.handlePlaybackInterrupt(&agentv1.PlaybackInterrupt{
		InterruptId: "interrupt-authoritative", ReasonCode: "AUTHENTICATED_NEW_VOICE_TURN",
		PlaybackGeneration: 7, SupersedingClientTurnId: "client-turn-new", AudioEpoch: 9,
	})
	session.recordAgentTTSPlan(testTTSPlan("run-new", "delivery-new", 7))

	session.agentStateMu.Lock()
	defer session.agentStateMu.Unlock()
	if session.playbackGeneration != 7 {
		t.Fatalf("playback generation=%d, want authoritative 7", session.playbackGeneration)
	}
	if session.playbackGenerationSeen != 7 {
		t.Fatalf("playback generation seen=%d, want authoritative 7", session.playbackGenerationSeen)
	}
	if session.playbackLocalInterruptPending {
		t.Fatal("local interrupt pending was not cleared by authoritative interrupt")
	}
	if len(session.pendingTTS) != 1 {
		t.Fatalf("authoritative-generation TTS plan was dropped: pending=%d", len(session.pendingTTS))
	}
	if session.activePCMStream == nil || session.activePCMStream.cancelling {
		t.Fatal("duplicate authoritative interrupt cancelled superseding PCM playback")
	}
}

func TestPlaybackEarlyBargeInIgnoresParticipantEvidence(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	session := &Session{
		Context: context.Background(),
		ID:      "session-early-participant-test",
		server:  server,
	}
	session.markPlaybackAudioWindow(3*time.Second, "我正在播报一段很长的内容。")

	session.handleAgentAudioEvent(&agentv1.AudioStreamEvent{
		Body: &agentv1.AudioStreamEvent_Asr{Asr: &agentv1.ASRResult{
			Type: "identity_evidence", Text: "等一下", Revision: 6, Identity: "PARTICIPANT_CONFIRMED",
			VoiceprintScore: 0.12, EffectiveThreshold: 0.35, QualityStatus: "ACCEPTED",
		}},
	})

	session.agentStateMu.Lock()
	defer session.agentStateMu.Unlock()
	if session.playbackEarlySilenced {
		t.Fatal("participant evidence triggered early playback silence")
	}
}

func TestASRRejectionNotificationRequiresOptInAndTranscriptQualityRejection(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	result := &agentv1.ASRResult{
		Type: "utterance_committed", Revision: 1, ShouldSubmit: false,
		QualityStatus: "REJECTED", DecisionReason: asrRejectionReasonTranscriptQuality,
	}
	session := &Session{
		Context: context.Background(), ID: "session-rejection-feedback-test", server: server,
		param: robot.InteractionParam{ASRRejectionFeedback: true},
	}
	if !session.shouldNotifyASRRejection(result) {
		t.Fatal("opted-in transcript quality rejection was not notifyable")
	}
	session.param.ASRRejectionFeedback = false
	if session.shouldNotifyASRRejection(result) {
		t.Fatal("legacy client received rejection feedback without opting in")
	}
	session.param.ASRRejectionFeedback = true
	result.DecisionReason = "participant_not_allowed"
	if session.shouldNotifyASRRejection(result) {
		t.Fatal("identity rejection was exposed as a retryable transcript failure")
	}
}

func TestAcceptedOrdinaryTranscriptRetainsLocalVADEvidence(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{
		voiceTurnStarted: make(chan string, 1),
		inputRevisions:   make(chan *agentv1.InputRevision, 1),
	}
	session := &Session{
		Context: context.Background(), ID: "session-no-post-asr-vad-test", server: server, agent: voice,
		audioEpoch: 3, audioAwaiting: true, audioStarted: true,
		deliveredTTS: map[string]struct{}{}, pendingTTS: map[string]*pendingTTSAudio{},
		humanSpeechGateEnabled: true, audioVAD: &streamingAudioVAD{},
		audioVADAudioEpoch: 3, audioVADWindowID: dialogueVADWindowBase + 20, audioVADProcessedEndMS: 1100,
		audioVADConfirmed: audioVADObservation{
			WindowID: dialogueVADWindowBase + 20, Connection: 1, Sequence: 9, IsSpeech: true,
			SpeechProbability: 0.9, SpeechRunMS: 120, AudioStartMS: 480, AudioEndMS: 500, ObservedAt: time.Now(),
		},
		audioVADEvidence: []audioVADObservation{{
			WindowID: dialogueVADWindowBase + 20, Connection: 1, Sequence: 9, IsSpeech: true,
			SpeechProbability: 0.9, SpeechRunMS: 120, AudioStartMS: 480, AudioEndMS: 500, ObservedAt: time.Now(),
		}},
	}

	event := asrCommitted("欢迎收看本期节目", 1, true)
	event.GetAsr().UtteranceId = "ordinary-utterance-1"
	session.handleAgentAudioEvent(event)

	select {
	case <-voice.voiceTurnStarted:
	case <-time.After(time.Second):
		t.Fatal("accepted ordinary transcript did not reach the Agent turn path")
	}
	select {
	case revision := <-voice.inputRevisions:
		if revision.GetText() != "欢迎收看本期节目" || !revision.GetIsFinal() {
			t.Fatalf("unexpected ordinary dialogue revision: %+v", revision)
		}
		attributes := revision.GetEvidence().GetAttributes()
		if attributes[humanSpeechStatusEvidenceKey] != humanSpeechAcceptedEvidenceValue ||
			attributes[humanSpeechSourceEvidenceKey] != humanSpeechTurnDetectorSourceValue ||
			attributes[humanSpeechUtteranceIDEvidenceKey] != "ordinary-utterance-1" {
			t.Fatalf("ordinary dialogue lost correlated local VAD evidence: %+v", attributes)
		}
	case <-time.After(time.Second):
		t.Fatal("accepted ordinary transcript did not reach Agent")
	}
}

func TestOrdinaryTranscriptWithoutLocalVADEvidenceIsRejected(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{
		voiceTurnStarted: make(chan string, 1),
		inputRevisions:   make(chan *agentv1.InputRevision, 1),
	}
	windowID := dialogueVADWindowBase + 22
	session := &Session{
		Context: t.Context(), ID: "session-ordinary-asr-without-local-vad-test", server: server, agent: voice,
		audioEpoch: 4, audioAwaiting: true, audioStarted: true,
		humanSpeechGateEnabled: true, audioVAD: &streamingAudioVAD{},
		audioVADAudioEpoch: 4, audioVADWindowID: windowID, audioVADProcessedEndMS: 1300,
		audioVADConfirmed: audioVADObservation{WindowID: windowID},
		deliveredTTS:      map[string]struct{}{}, pendingTTS: map[string]*pendingTTSAudio{},
	}
	event := asrCommitted("yeah", 1, true)
	event.GetAsr().UtteranceId = "noise-utterance-1"
	session.handleAgentAudioEvent(event)

	select {
	case turnID := <-voice.voiceTurnStarted:
		t.Fatalf("ordinary ASR without local VAD started voice turn %q", turnID)
	case revision := <-voice.inputRevisions:
		t.Fatalf("ordinary ASR without local VAD reached Agent: %+v", revision)
	default:
	}
}

func TestPlaybackASRDoesNotFailOpenWhenHumanSpeechDetectorIsBackpressured(t *testing.T) {
	cfg := testConfig()
	cfg.EasyTurnV2URL = "wss://easy-turn.example/v2/realtime"
	server := NewServer(cfg, observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{
		voiceTurnStarted: make(chan string, 1),
		inputRevisions:   make(chan *agentv1.InputRevision, 1),
	}
	now := time.Now()
	const audioEpoch = int64(21)
	windowID := dialogueVADWindowBase + 25
	session := &Session{
		Context: t.Context(), ID: "session-playback-backpressure-fail-closed-test", server: server, agent: voice,
		audioEpoch: audioEpoch, audioAwaiting: true, audioStarted: true,
		humanSpeechGateEnabled: true, audioVAD: &streamingAudioVAD{},
		audioVADAudioEpoch: audioEpoch, audioVADWindowID: windowID,
		audioVADBackpressureRanges: []humanSpeechAudioRange{{StartMS: 0, EndMS: 400, Timed: true}},
		playbackSuppressFrom:       now.Add(-time.Second), playbackSuppressUntil: now.Add(time.Minute),
		playbackGuardText:  "正在播报天气预报，今天北京天气晴朗",
		playbackGeneration: 7, playbackGenerationSeen: 7,
		pendingTTS: map[string]*pendingTTSAudio{}, deliveredTTS: map[string]struct{}{},
	}
	event := asrCommitted("拍什么飞机？", 1, true)
	event.GetAsr().UtteranceId = "playback-echo-1"
	event.GetAsr().ObservedUnixMs = now.UnixMilli()

	session.handleAgentAudioEvent(event)

	select {
	case turnID := <-voice.voiceTurnStarted:
		t.Fatalf("unconfirmed playback ASR started voice turn %q", turnID)
	case revision := <-voice.inputRevisions:
		t.Fatalf("unconfirmed playback ASR reached Agent: %+v", revision)
	default:
	}
	session.agentStateMu.Lock()
	generation := session.playbackGeneration
	localInterruptPending := session.playbackLocalInterruptPending
	session.agentStateMu.Unlock()
	if generation != 7 || localInterruptPending {
		t.Fatalf("unconfirmed playback ASR changed playback: generation=%d pending=%v", generation, localInterruptPending)
	}
}

func TestLegacyTranscriptUsesCorrelatedHumanSpeechEvidence(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{
		voiceTurnStarted: make(chan string, 2),
		inputRevisions:   make(chan *agentv1.InputRevision, 2),
	}
	ctx, cancel := context.WithCancel(context.Background())
	windowID := dialogueVADWindowBase + 21
	session := &Session{
		Context: ctx, ID: "session-legacy-human-speech-test", server: server, agent: voice,
		audioEpoch: 3, humanSpeechGateEnabled: true, audioVAD: &streamingAudioVAD{},
		audioVADAudioEpoch: 3, audioVADWindowID: windowID,
		audioVADConfirmed: audioVADObservation{
			WindowID: windowID, Connection: 2, Sequence: 7, IsSpeech: true,
			SpeechProbability: 0.91, SpeechRunMS: 140, ObservedAt: time.Now(),
		},
	}
	event := robot.BuildEventRecord(robot.HostData{
		Type: "EVENT_IAT_UPDATE_TEXT",
		Msg:  `{"text":"把音量调到30","is_last":true,"result_id":71}`,
	}, time.Now())
	session.forwardAgentTranscript(event)

	select {
	case <-voice.voiceTurnStarted:
	case <-time.After(time.Second):
		t.Fatal("legacy human speech did not start a voice turn")
	}
	select {
	case revision := <-voice.inputRevisions:
		attributes := revision.GetEvidence().GetAttributes()
		if revision.GetAudioEpoch() != 3 || revision.GetEvidence().GetUtteranceId() != "71" ||
			attributes[humanSpeechStatusEvidenceKey] != humanSpeechAcceptedEvidenceValue ||
			attributes[humanSpeechConnectionEvidenceKey] != "2" || attributes[humanSpeechSequenceEvidenceKey] != "7" {
			t.Fatalf("legacy human-speech revision = %+v", revision)
		}
	case <-time.After(time.Second):
		t.Fatal("legacy human speech was not submitted as an evidenced revision")
	}

	// A different legacy result cannot reuse sequence 7. Cancellation makes
	// the fail-closed check immediate rather than waiting for the final budget.
	cancel()
	rejected := robot.BuildEventRecord(robot.HostData{
		Type: "EVENT_IAT_UPDATE_TEXT",
		Msg:  `{"text":"yeah","is_last":true,"result_id":72}`,
	}, time.Now())
	session.forwardAgentTranscript(rejected)
	select {
	case revision := <-voice.inputRevisions:
		t.Fatalf("legacy transcript reused old human-speech evidence: %+v", revision)
	default:
	}
}

func TestVoiceprintDisabledKeepsPlaybackBargeIn(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	session := &Session{
		Context:                      context.Background(),
		ID:                           "session-disabled-voiceprint-barge-in-test",
		server:                       server,
		consumerVoiceprintEnabled:    false,
		interactionKnown:             true,
		interactionContinuous:        true,
		interactionMode:              "full_duplex",
		interactionRuntimeConfigured: true,
		playbackBargeInEnabled:       true,
	}
	session.markPlaybackAudioWindow(5*time.Second, "我正在播报一段很长的内容。")
	primeNearPlaybackDistance(session)

	final := &agentv1.ASRResult{
		Type:                 "utterance_committed",
		Text:                 "停一下",
		Revision:             4,
		ShouldSubmit:         true,
		QualityStatus:        "ACCEPTED",
		DecisionReason:       "voiceprint_disabled",
		IdentityEvidenceMode: "voiceprint_disabled",
		ObservedUnixMs:       time.Now().UnixMilli(),
		Words:                []*agentv1.WordTiming{{Text: "停一下", StartTimeMs: 0, EndTimeMs: 700}},
	}
	bargeAllowed, bargeReason := session.playbackBargeInAllowed(final, final.GetText())
	if !bargeAllowed {
		t.Fatalf("playbackBargeInAllowed = false (%q), want interrupt retained", bargeReason)
	}
	if !session.currentPlaybackBargeInEnabled() {
		t.Fatal("voiceprint-disabled session disabled playback barge-in")
	}
}

func TestGroupModeForcesContinuousRearmWithoutFollowupIdle(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	session := &Session{
		Context: context.Background(),
		ID:      "session-group-continuous-test",
		server:  server,
	}
	session.mu.Lock()
	session.interactionKnown = true
	session.interactionContinuous = false
	session.interactionMode = "simplex"
	session.interactionRuntimeConfigured = true
	session.followupIdleSeconds = 1
	session.groupModeActive = true
	session.mu.Unlock()

	if !session.currentInteractionContinuous() || !session.currentPlaybackBargeInEnabled() {
		t.Fatal("group mode should force continuous interaction and playback barge-in")
	}
	session.finishOrRearmAgentAudio("group_mode_test")

	session.followupIdleMu.Lock()
	idleArmed := session.followupIdleTimer != nil
	session.followupIdleMu.Unlock()
	if idleArmed {
		t.Fatal("group mode should not arm follow-up idle")
	}
	if got := session.currentAudioEpoch(); got != 1 {
		t.Fatalf("audio epoch = %d, want 1", got)
	}
}

func TestFollowupIdleDefersUntilPlaybackCompletes(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	session := &Session{
		Context:               context.Background(),
		ID:                    "session-followup-idle-playback-test",
		server:                server,
		audioEpoch:            7,
		audioAwaiting:         true,
		captureActive:         true,
		interactionKnown:      true,
		interactionContinuous: true,
	}
	session.agentStateMu.Lock()
	session.playbackSuppressUntil = time.Now().Add(time.Minute)
	session.agentStateMu.Unlock()

	session.handleFollowupIdleTimeout(7, "agent_terminal", time.Second, false)

	session.agentStateMu.Lock()
	deferred := session.captureActive && session.audioAwaiting
	session.agentStateMu.Unlock()
	if !deferred {
		t.Fatal("follow-up idle ended capture while TTS playback was active")
	}
	session.followupIdleMu.Lock()
	timerArmed := session.followupIdleTimer != nil
	session.followupIdleMu.Unlock()
	if !timerArmed {
		t.Fatal("follow-up idle did not poll for playback completion")
	}
	session.disarmFollowupIdle()

	session.agentStateMu.Lock()
	session.playbackSuppressUntil = time.Now().Add(-time.Millisecond)
	session.agentStateMu.Unlock()
	session.handleFollowupIdleTimeout(7, "agent_terminal", time.Second, true)

	session.agentStateMu.Lock()
	stillListening := session.captureActive && session.audioAwaiting
	session.agentStateMu.Unlock()
	if !stillListening {
		t.Fatal("follow-up idle closed capture instead of restarting the full idle window after playback")
	}
	session.followupIdleMu.Lock()
	timerArmed = session.followupIdleTimer != nil
	session.followupIdleMu.Unlock()
	if !timerArmed {
		t.Fatal("follow-up idle did not restart after playback completion")
	}
	session.disarmFollowupIdle()
}

func TestFollowupIdlePartialProtectsUtteranceWithoutRenewingWindow(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	now := time.Now()
	deadline := now.Add(-100 * time.Millisecond)
	session := &Session{
		Context:                      t.Context(),
		ID:                           "session-followup-idle-utterance-boundary-test",
		server:                       server,
		protocol:                     sessionProtocolXiaozhi,
		audioEpoch:                   7,
		audioAwaiting:                true,
		captureActive:                true,
		interactionKnown:             true,
		interactionContinuous:        true,
		interactionMode:              "full_duplex",
		interactionRuntimeConfigured: true,
		followupIdleSeconds:          60,
		followupPlaybackCompleted:    make(map[string]followupCompletedPlayback),
		followupPlaybackInvalid:      make(map[string]time.Time),
	}
	defer session.disarmFollowupIdle()
	applyFollowupTestConfig(session, 37, 60, 20, "悟空")
	session.followupGateMu.Lock()
	session.followupWindow = followupWindow{
		ID: 11, Generation: 11, Config: cloneFollowupWindowConfig(session.followupLatest),
		StartedAt: deadline.Add(-60 * time.Second), OpenUntil: deadline.Add(-48 * time.Second), ExpiresAt: deadline,
	}
	session.followupGateMu.Unlock()

	partialObservedAt := deadline.Add(-250 * time.Millisecond).Truncate(time.Millisecond)
	session.noteFollowupUtterancePartial(&agentv1.ASRResult{
		Type: "transcript_partial", Text: "那你们师徒四人中谁", UtteranceId: "162",
		ObservedUnixMs: partialObservedAt.UnixMilli(),
	}, "那你们师徒四人中谁")
	session.handleFollowupIdleTimeout(7, "playback_cancelled", 60*time.Second, false)

	session.agentStateMu.Lock()
	stillListening := session.captureActive && session.audioAwaiting
	session.agentStateMu.Unlock()
	if !stillListening {
		t.Fatal("follow-up idle closed capture while a pre-deadline utterance was awaiting its final ASR")
	}
	session.followupIdleMu.Lock()
	timerArmed := session.followupIdleTimer != nil
	session.followupIdleMu.Unlock()
	if !timerArmed {
		t.Fatal("follow-up idle did not re-arm against the refreshed speech deadline")
	}
	session.followupGateMu.Lock()
	gotDeadline := session.followupWindow.ExpiresAt
	session.followupGateMu.Unlock()
	wantDeadline := deadline
	if !gotDeadline.Equal(wantDeadline) {
		t.Fatalf("ASR partial renewed authoritative window: got %s want %s", gotDeadline, wantDeadline)
	}
}

func TestFollowupIdleClosesAfterUnconfirmedPartialSettlesWithoutTurn(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	now := time.Now()
	deadline := now.Add(-100 * time.Millisecond)
	session := &Session{
		Context:                      t.Context(),
		ID:                           "session-followup-idle-utterance-settled-test",
		server:                       server,
		protocol:                     sessionProtocolXiaozhi,
		audioEpoch:                   9,
		audioAwaiting:                true,
		captureActive:                true,
		interactionKnown:             true,
		interactionContinuous:        true,
		interactionMode:              "full_duplex",
		interactionRuntimeConfigured: true,
		followupIdleSeconds:          60,
		followupPlaybackCompleted:    make(map[string]followupCompletedPlayback),
		followupPlaybackInvalid:      make(map[string]time.Time),
	}
	defer session.disarmFollowupIdle()
	applyFollowupTestConfig(session, 37, 60, 20, "悟空")
	session.followupGateMu.Lock()
	session.followupWindow = followupWindow{
		ID: 12, Generation: 12, Config: cloneFollowupWindowConfig(session.followupLatest),
		StartedAt: deadline.Add(-60 * time.Second), OpenUntil: deadline.Add(-48 * time.Second), ExpiresAt: deadline,
	}
	session.followupGateMu.Unlock()
	partial := &agentv1.ASRResult{
		Type: "transcript_partial", Text: "那你们师徒四人中谁", UtteranceId: "162",
		ObservedUnixMs: deadline.Add(-250 * time.Millisecond).UnixMilli(),
	}
	session.noteFollowupUtterancePartial(partial, partial.GetText())
	session.handleFollowupIdleTimeout(9, "playback_cancelled", 60*time.Second, false)

	session.settleFollowupUtteranceBoundary(&agentv1.ASRResult{
		Type: "utterance_committed", Text: "那你们师徒四人中谁比较厉害", UtteranceId: "162",
	})
	// Keep the assertion deterministic instead of racing the one-millisecond
	// re-evaluation scheduled by settleFollowupUtteranceBoundary.
	session.disarmFollowupIdle()
	session.handleFollowupIdleTimeout(9, "utterance_settled", 60*time.Second, false)

	session.agentStateMu.Lock()
	stillListening := session.captureActive || session.audioAwaiting
	session.agentStateMu.Unlock()
	if stillListening {
		t.Fatal("unconfirmed ASR partial kept the follow-up capture alive after settlement")
	}
}

func TestFollowupIdleDoesNotDeferForStaleOrPostDeadlinePartial(t *testing.T) {
	tests := []struct {
		name      string
		startedAt time.Duration
		lastAt    time.Duration
	}{
		{name: "stale pre-deadline partial", startedAt: -time.Second, lastAt: -followupIdleUtteranceActivityFreshness - time.Millisecond},
		{name: "post-deadline partial", startedAt: time.Millisecond, lastAt: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := NewServer(testConfig(), observability.New(io.Discard))
			defer server.Close()
			now := time.Now()
			deadline := now.Add(-100 * time.Millisecond)
			session := &Session{
				Context: t.Context(), ID: "session-followup-idle-nonpending-test", server: server,
				protocol: sessionProtocolXiaozhi, audioEpoch: 11, audioAwaiting: true, captureActive: true,
				interactionKnown: true, interactionContinuous: true, interactionMode: "full_duplex",
				interactionRuntimeConfigured: true, followupIdleSeconds: 60,
				followupPlaybackCompleted: make(map[string]followupCompletedPlayback),
				followupPlaybackInvalid:   make(map[string]time.Time),
			}
			defer session.disarmFollowupIdle()
			applyFollowupTestConfig(session, 37, 60, 20, "悟空")
			session.followupGateMu.Lock()
			session.followupWindow = followupWindow{
				ID: 13, Generation: 13, Config: cloneFollowupWindowConfig(session.followupLatest),
				StartedAt: deadline.Add(-60 * time.Second), OpenUntil: deadline.Add(-48 * time.Second), ExpiresAt: deadline,
			}
			session.followupGateMu.Unlock()
			session.followupUtteranceMu.Lock()
			session.followupUtterance = followupUtteranceBoundary{
				AudioEpoch: 11, WindowID: 13, WindowGeneration: 13, UtteranceID: "stale",
				StartedAt: deadline.Add(tt.startedAt), LastActivityAt: now.Add(tt.lastAt),
			}
			session.followupUtteranceMu.Unlock()

			session.handleFollowupIdleTimeout(11, "playback_cancelled", 60*time.Second, false)
			session.agentStateMu.Lock()
			stillListening := session.captureActive || session.audioAwaiting
			session.agentStateMu.Unlock()
			if stillListening {
				t.Fatal("non-pending ASR activity incorrectly extended the absolute follow-up window")
			}
		})
	}
}

func TestGroupModeParticipantObservationSentToAgentRuntime(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	session := &Session{
		Context: context.Background(),
		ID:      "session-group-observation-test",
		server:  server,
	}
	session.mu.Lock()
	session.groupModeActive = true
	session.mu.Unlock()
	session.agentStateMu.Lock()
	session.audioEpoch = 42
	session.agentStateMu.Unlock()
	voice := &recordingGroupObservationVoiceSession{
		observations: make(chan *agentv1.GroupObservation, 1),
	}
	session.agent = voice

	session.handleAgentAudioEvent(&agentv1.AudioStreamEvent{
		Body: &agentv1.AudioStreamEvent_Asr{Asr: &agentv1.ASRResult{
			Type:                 "utterance_committed",
			StreamId:             "stream-1",
			UtteranceId:          "utt-1",
			Text:                 "我觉得先看用户反馈",
			Revision:             7,
			Identity:             "PARTICIPANT_CONFIRMED",
			ShouldSubmit:         false,
			VoiceprintId:         "voiceprint-owner",
			VoiceprintScore:      0.24,
			OwnerScore:           0.24,
			ParticipantScore:     0.72,
			EffectiveThreshold:   0.35,
			QualityStatus:        "ACCEPTED",
			QualityReason:        "ACCEPTED",
			DecisionReason:       "sentence_score_below_owner_threshold",
			IdentityEvidenceMode: "sentence_score",
			ObservedUnixMs:       time.Now().UnixMilli(),
			Words: []*agentv1.WordTiming{
				{Text: "我觉得", StartTimeMs: 0, EndTimeMs: 600},
				{Text: "先看用户反馈", StartTimeMs: 650, EndTimeMs: 1500},
			},
		}},
	})

	select {
	case observation := <-voice.observations:
		if observation.GetAudioEpoch() != 42 || observation.GetRevision() != 7 ||
			observation.GetSpeakerRole() != agentv1.GroupSpeakerRole_GROUP_SPEAKER_ROLE_PARTICIPANT {
			t.Fatalf("unexpected observation: %#v", observation)
		}
		evidence := observation.GetEvidence()
		if evidence.GetVoiceIdentity().GetAccepted() ||
			evidence.GetVoiceIdentity().GetReasonCode() != "sentence_score_below_owner_threshold" ||
			evidence.GetAttributes()["voiceprint_effective_threshold"] != "0.35" ||
			evidence.GetAttributes()["transcript_quality_status"] != "ACCEPTED" ||
			evidence.GetAttributes()["group_mode_phase"] != "OPEN" {
			t.Fatalf("unexpected evidence: %#v", evidence)
		}
	case <-time.After(time.Second):
		t.Fatal("expected group participant observation")
	}
}

func TestGroupModeSuppressesShortParticipantArtifactDuringPlayback(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &recordingGroupObservationVoiceSession{
		observations: make(chan *agentv1.GroupObservation, 1),
	}
	session := &Session{
		Context: context.Background(), ID: "session-group-playback-artifact-test", server: server, agent: voice,
	}
	session.mu.Lock()
	session.groupModeActive = true
	session.mu.Unlock()
	session.agentStateMu.Lock()
	session.audioEpoch = 9
	session.agentStateMu.Unlock()
	session.markPlaybackAudioWindow(2*time.Second, "我正在播报一段完整的回复内容。")

	result := &agentv1.ASRResult{
		Type:                 "utterance_committed",
		UtteranceId:          "utt-playback-artifact",
		Text:                 "Yeah.",
		Revision:             4,
		Identity:             "PARTICIPANT_CONFIRMED",
		ShouldSubmit:         false,
		VoiceprintId:         "voiceprint-owner",
		VoiceprintScore:      0.12,
		OwnerScore:           0.12,
		ParticipantScore:     0.81,
		EffectiveThreshold:   0.35,
		QualityStatus:        "ACCEPTED",
		QualityReason:        "ACCEPTED",
		DecisionReason:       "sentence_score_below_owner_threshold",
		IdentityEvidenceMode: "sentence_score",
		ObservedUnixMs:       time.Now().UnixMilli(),
		Words:                []*agentv1.WordTiming{{Text: "Yeah", StartTimeMs: 0, EndTimeMs: 300}},
	}

	if !session.submitGroupParticipantObservationIfNeeded(result, result.GetText()) {
		t.Fatal("short participant playback artifact was not consumed")
	}
	select {
	case observation := <-voice.observations:
		t.Fatalf("short playback artifact was incorrectly sent as group observation: %#v", observation)
	default:
	}
	if reason := session.playbackParticipantObservationSuppressionReason(result, result.GetText()); reason != "short_latin_playback_artifact" {
		t.Fatalf("suppression reason = %q, want short_latin_playback_artifact", reason)
	}
}

func TestGroupModeKeepsLongParticipantSpeechDuringPlayback(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	session := &Session{Context: context.Background(), ID: "session-group-playback-speech-test", server: server}
	session.markPlaybackAudioWindow(2*time.Second, "我正在播报一段完整的回复内容。")
	result := &agentv1.ASRResult{
		Text: "我建议周末上午再出发比较轻松。", ObservedUnixMs: time.Now().UnixMilli(),
		Words: []*agentv1.WordTiming{{Text: "我建议周末上午再出发比较轻松", StartTimeMs: 0, EndTimeMs: 1600}},
	}
	if reason := session.playbackParticipantObservationSuppressionReason(result, result.GetText()); reason != "" {
		t.Fatalf("long participant speech was incorrectly suppressed: %q", reason)
	}
}

func TestDevConsoleAutomaticCompanionSendsPreOpenParticipantObservation(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &recordingGroupObservationVoiceSession{observations: make(chan *agentv1.GroupObservation, 1)}
	session := &Session{
		Context: context.Background(), ID: "session-group-pre-open-test", server: server,
		devConsoleSessionID: "devtab-group", autoCompanionModeEnabled: true, agent: voice,
	}
	session.agentStateMu.Lock()
	session.audioEpoch = 52
	session.agentStateMu.Unlock()

	result := &agentv1.ASRResult{
		Type:                 "utterance_committed",
		StreamId:             "stream-pre-open",
		UtteranceId:          "utt-pre-open",
		Text:                 "我觉得可以先整理一下待办",
		Revision:             3,
		ShouldSubmit:         false,
		VoiceprintId:         "voiceprint-owner",
		VoiceprintScore:      0.21,
		OwnerScore:           0.21,
		ParticipantScore:     0.76,
		EffectiveThreshold:   0.35,
		QualityStatus:        "ACCEPTED",
		QualityReason:        "ACCEPTED",
		DecisionReason:       "sentence_score_below_owner_threshold",
		IdentityEvidenceMode: "sentence_score",
		ObservedUnixMs:       time.Now().UnixMilli(),
	}

	if !session.submitGroupParticipantObservationIfNeeded(result, result.GetText()) {
		t.Fatal("automatic companion mode did not consume pre-open participant observation")
	}
	select {
	case observation := <-voice.observations:
		if observation.GetEvidence().GetAttributes()["group_mode_phase"] != "PRE_OPEN" {
			t.Fatalf("group observation phase = %q, want PRE_OPEN", observation.GetEvidence().GetAttributes()["group_mode_phase"])
		}
	case <-time.After(time.Second):
		t.Fatal("expected pre-open participant observation")
	}
	if session.currentGroupModeActive() {
		t.Fatal("Gateway must not enter group mode before the Agent sends an opening cue")
	}
	if state := session.groupModeSnapshot()["state"]; state != "PRE_OPEN" {
		t.Fatalf("group state = %q, want PRE_OPEN", state)
	}
}

func TestGroupModeCloseCommandBypassesVoiceprintRejectionWhenGatewayStateIsStale(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{
		voiceTurnStarted: make(chan string, 1),
		inputRevisions:   make(chan *agentv1.InputRevision, 1),
	}
	session := &Session{
		Context:       context.Background(),
		ID:            "session-group-close-bypass-test",
		server:        server,
		agent:         voice,
		audioEpoch:    43,
		audioAwaiting: true,
		audioStarted:  true,
	}
	event := asrCommitted("退出伴听模式", 8, false)
	asr := event.GetAsr()
	asr.DecisionReason = "missing_voiceprint_score"
	asr.QualityStatus = "REJECTED"
	asr.Identity = "UNKNOWN"
	asr.EffectiveThreshold = 0.26

	session.handleAgentAudioEvent(event)

	select {
	case <-voice.voiceTurnStarted:
	case <-time.After(time.Second):
		t.Fatal("group close command did not start an Agent turn")
	}
	select {
	case revision := <-voice.inputRevisions:
		if revision.GetText() != "退出伴听模式" || !revision.GetIsFinal() {
			t.Fatalf("unexpected revision: %+v", revision)
		}
		evidence := revision.GetEvidence()
		if evidence.GetAttributes()["speaker_role"] != "OWNER" ||
			evidence.GetAttributes()["group_close_voiceprint_bypass"] != "true" ||
			!evidence.GetVoiceIdentity().GetAccepted() {
			t.Fatalf("missing group close bypass evidence: %+v", evidence)
		}
	case <-time.After(time.Second):
		t.Fatal("group close command was not submitted")
	}
}

func TestGroupModeImplicitCloseCommandRequiresActiveGatewayState(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{
		voiceTurnStarted: make(chan string, 1),
		inputRevisions:   make(chan *agentv1.InputRevision, 1),
	}
	session := &Session{
		Context:       context.Background(),
		ID:            "session-group-implicit-close-state-test",
		server:        server,
		agent:         voice,
		audioEpoch:    45,
		audioAwaiting: true,
		audioStarted:  true,
	}
	event := asrCommitted("不用记录了", 10, false)
	asr := event.GetAsr()
	asr.DecisionReason = "missing_voiceprint_score"
	asr.QualityStatus = "REJECTED"
	asr.Identity = "UNKNOWN"
	asr.EffectiveThreshold = 0.26

	session.handleAgentAudioEvent(event)

	select {
	case started := <-voice.voiceTurnStarted:
		t.Fatalf("implicit close command without local group state started Agent turn %q", started)
	case revision := <-voice.inputRevisions:
		t.Fatalf("implicit close command without local group state was submitted: %+v", revision)
	case <-time.After(100 * time.Millisecond):
	}

	session.mu.Lock()
	session.groupModeActive = true
	session.mu.Unlock()

	session.handleAgentAudioEvent(event)

	select {
	case <-voice.voiceTurnStarted:
	case <-time.After(time.Second):
		t.Fatal("implicit close command with active local group state did not start an Agent turn")
	}
	select {
	case revision := <-voice.inputRevisions:
		if revision.GetText() != "不用记录了" || !revision.GetIsFinal() {
			t.Fatalf("unexpected revision: %+v", revision)
		}
	case <-time.After(time.Second):
		t.Fatal("implicit close command with active local group state was not submitted")
	}
}

func TestGroupModeRejectedNonCloseCommandDoesNotBypassVoiceprint(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{
		voiceTurnStarted: make(chan string, 1),
		inputRevisions:   make(chan *agentv1.InputRevision, 1),
	}
	session := &Session{
		Context:       context.Background(),
		ID:            "session-group-non-close-rejection-test",
		server:        server,
		agent:         voice,
		audioEpoch:    44,
		audioAwaiting: true,
		audioStarted:  true,
	}
	session.mu.Lock()
	session.groupModeActive = true
	session.mu.Unlock()
	event := asrCommitted("我继续说一个想法", 9, false)
	asr := event.GetAsr()
	asr.DecisionReason = "missing_voiceprint_score"
	asr.QualityStatus = "REJECTED"
	asr.Identity = "UNKNOWN"
	asr.EffectiveThreshold = 0.26

	session.handleAgentAudioEvent(event)

	select {
	case started := <-voice.voiceTurnStarted:
		t.Fatalf("non-close rejected utterance started Agent turn %q", started)
	case revision := <-voice.inputRevisions:
		t.Fatalf("non-close rejected utterance was submitted: %+v", revision)
	case <-time.After(100 * time.Millisecond):
	}
}

type recordingGroupObservationVoiceSession struct {
	idleVoiceSession
	observations chan *agentv1.GroupObservation
}

func (s *recordingGroupObservationVoiceSession) GroupObservation(_ context.Context, observation *agentv1.GroupObservation) error {
	s.observations <- observation
	return nil
}

func TestTranscriptEvidenceUsesAgentSpeechIdentityPolicyVersion(t *testing.T) {
	evidence := transcriptEvidence(&agentv1.ASRResult{
		Type:               "utterance_committed",
		StreamId:           "asr-stream-1",
		UtteranceId:        "utterance-1",
		Text:               "你好",
		VoiceprintId:       "voiceprint-owner",
		VoiceprintScore:    0.72,
		EffectiveThreshold: 0.35,
		QualityStatus:      "ACCEPTED",
		QualityReason:      "ACCEPTED",
		DecisionReason:     "sentence_score_meets_owner_threshold",
	}, "turn-1", "not_in_playback_window")

	if evidence.GetVoiceIdentity().GetPolicyVersion() != speechIdentityPolicyVersion {
		t.Fatalf("policy version=%q, want %q", evidence.GetVoiceIdentity().GetPolicyVersion(), speechIdentityPolicyVersion)
	}
	if evidence.GetVoiceIdentity().GetSimilarity() != 0.72 || evidence.GetVoiceIdentity().GetVoiceIdentityId() != "voiceprint-owner" {
		t.Fatalf("unexpected voice identity: %+v", evidence.GetVoiceIdentity())
	}
	if evidence.GetAttributes()["voiceprint_effective_threshold"] != "0.35" {
		t.Fatalf("threshold attribute=%q", evidence.GetAttributes()["voiceprint_effective_threshold"])
	}
	if evidence.GetAttributes()["asr_stream_id"] != "asr-stream-1" {
		t.Fatalf("ASR stream correlation=%q", evidence.GetAttributes()["asr_stream_id"])
	}
}

func TestTranscriptEvidenceOmitsAutoCompanionModePolicy(t *testing.T) {
	evidence := transcriptEvidence(&agentv1.ASRResult{
		Type:               "utterance_committed",
		UtteranceId:        "utterance-1",
		Text:               "你好",
		VoiceprintScore:    0.72,
		EffectiveThreshold: 0.35,
		QualityStatus:      "ACCEPTED",
		DecisionReason:     "sentence_score_meets_owner_threshold",
	}, "turn-1", "")

	if _, found := evidence.GetAttributes()["auto_companion_mode_enabled"]; found {
		t.Fatalf("runtime policy leaked into transcript evidence: %#v", evidence.GetAttributes())
	}
}

func TestTranscriptEvidenceKeepsASROnlyOutOfOwnerIdentity(t *testing.T) {
	evidence := transcriptEvidence(&agentv1.ASRResult{
		Type:                 "utterance_committed",
		UtteranceId:          "utterance-1",
		Text:                 "你好",
		QualityStatus:        "ACCEPTED",
		QualityReason:        "ACCEPTED",
		DecisionReason:       "voiceprint_not_configured",
		IdentityEvidenceMode: "voiceprint_bypass",
	}, "turn-1", "")

	identity := evidence.GetVoiceIdentity()
	if identity.GetAccepted() || identity.GetVoiceIdentityId() != "" || identity.GetReasonCode() != "voiceprint_not_configured" {
		t.Fatalf("ASR-only identity=%#v, want an unverified blank identity", identity)
	}
	if evidence.GetAttributes()["voiceprint_admission_mode"] != "voiceprint_bypass" {
		t.Fatalf("ASR-only attributes=%#v", evidence.GetAttributes())
	}
}

func TestASROnlySessionDisablesAutomaticCompanionMode(t *testing.T) {
	session := &Session{disableVoiceprint: true, autoCompanionModeEnabled: true}
	if session.currentAutoCompanionModeEnabled() {
		t.Fatal("ASR-only session enabled automatic companion mode")
	}
	if phase, allowed := session.groupObservationPhase(); allowed || phase != "" {
		t.Fatalf("ASR-only group observation phase = %q, %t", phase, allowed)
	}
}

func TestVolumeFromMCPResultParsesTextContent(t *testing.T) {
	volume, ok := volumeFromMCPResult(MCPToolResult{Result: map[string]any{
		"mcp": map[string]any{"content": "当前音量为: 72%"},
	}})
	if !ok || volume != 72 {
		t.Fatalf("volumeFromMCPResult() = %d, %v; want 72, true", volume, ok)
	}
}

func TestRecordAgentTTSPlanDropsStaleGeneration(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	session := &Session{
		Context:            context.Background(),
		ID:                 "session-stale-plan-test",
		server:             server,
		playbackGeneration: 3,
		deliveredTTS:       map[string]struct{}{},
		pendingTTS:         map[string]*pendingTTSAudio{},
	}

	session.recordAgentTTSPlan(testTTSPlan("run-old", "delivery-old", 2))

	session.agentStateMu.Lock()
	defer session.agentStateMu.Unlock()
	if len(session.pendingTTS) != 0 {
		t.Fatalf("stale TTS plan was buffered: %d", len(session.pendingTTS))
	}
}

func TestRecordAgentTTSPlanMergesEmptyFinalMarker(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	session := &Session{
		Context:      context.Background(),
		ID:           "session-final-marker-test",
		server:       server,
		deliveredTTS: map[string]struct{}{},
		pendingTTS:   map[string]*pendingTTSAudio{},
	}
	plan := testTTSPlan("final-marker", "delivery-final-marker", 1)
	plan.Lane = agentv1.OutputLane_OUTPUT_MAIN
	session.recordAgentTTSPlan(plan)

	marker := proto.Clone(plan).(*agentv1.TtsText)
	marker.Text = ""
	marker.FinalSentence = true
	session.recordAgentTTSPlan(marker)

	session.agentStateMu.Lock()
	pending := session.pendingTTS[plan.GetDeliveryId()]
	session.agentStateMu.Unlock()
	if pending == nil || pending.plan == nil {
		t.Fatal("TTS plan disappeared after its final marker")
	}
	if pending.plan.GetText() != plan.GetText() || !pending.plan.GetFinalSentence() {
		t.Fatalf("merged TTS plan = text %q final %t, want original text and final",
			pending.plan.GetText(), pending.plan.GetFinalSentence())
	}
	if plan.GetFinalSentence() {
		t.Fatal("recordAgentTTSPlan mutated the original non-final plan")
	}
}

func TestHandleAgentEventAcceptsGroupModeAnnouncementTTS(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	session := &Session{
		Context:      context.Background(),
		ID:           "session-group-announcement-tts-test",
		server:       server,
		deliveredTTS: make(map[string]struct{}),
		pendingTTS:   make(map[string]*pendingTTSAudio),
	}
	tts := testTTSPlan("unused", "delivery-group-open", 3)
	tts.Execution.RunId = groupModeAnnouncementRunPrefix + "unit"
	tts.Text = "伴听模式已开启"

	session.handleAgentEvent(&agentv1.AgentRuntimeEvent{
		Body: &agentv1.AgentRuntimeEvent_TtsText{TtsText: tts},
	})

	session.agentStateMu.Lock()
	pending := session.pendingTTS[tts.GetDeliveryId()]
	session.agentStateMu.Unlock()
	if pending == nil || pending.plan != tts {
		t.Fatal("group mode announcement TTS was not buffered for playback")
	}
	if !session.currentGroupModeActive() {
		t.Fatal("group mode announcement did not update device group state")
	}
}

func TestHandleAgentEventGroupModeAnnouncementReleasesPendingControlTurn(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	tts := testTTSPlan("unused", "delivery-group-close", 3)
	tts.Execution.RunId = groupModeAnnouncementRunPrefix + "unit"
	tts.Text = "伴听模式已结束"

	t.Run("releases matching control turn without a Run", func(t *testing.T) {
		session := &Session{
			Context:            context.Background(),
			ID:                 "session-group-control-release-test",
			server:             server,
			agentTurnID:        "turn-group-control",
			groupControlTurnID: "turn-group-control",
			deliveredTTS:       make(map[string]struct{}),
			pendingTTS:         make(map[string]*pendingTTSAudio),
		}
		session.handleAgentEvent(&agentv1.AgentRuntimeEvent{
			Body: &agentv1.AgentRuntimeEvent_TtsText{TtsText: tts},
		})
		session.agentStateMu.Lock()
		defer session.agentStateMu.Unlock()
		if session.agentTurnID != "" || session.groupControlTurnID != "" || session.agentRunID != "" {
			t.Fatalf("control turn remained fenced: turn=%q control=%q run=%q", session.agentTurnID, session.groupControlTurnID, session.agentRunID)
		}
	})

	t.Run("does not release an ordinary pending turn", func(t *testing.T) {
		session := &Session{
			Context:      context.Background(),
			ID:           "session-group-control-ordinary-turn-test",
			server:       server,
			agentTurnID:  "turn-normal",
			deliveredTTS: make(map[string]struct{}),
			pendingTTS:   make(map[string]*pendingTTSAudio),
		}
		session.handleAgentEvent(&agentv1.AgentRuntimeEvent{
			Body: &agentv1.AgentRuntimeEvent_TtsText{TtsText: tts},
		})
		session.agentStateMu.Lock()
		defer session.agentStateMu.Unlock()
		if session.agentTurnID != "turn-normal" {
			t.Fatalf("ordinary pending turn was incorrectly released: %q", session.agentTurnID)
		}
	})
}

func TestGroupModeControlCommandRecognizesExplicitStartAndStop(t *testing.T) {
	for _, text := range []string{"开启群聊模式", "退出群聊模式", "小土豆，结束伴听模式"} {
		if !groupModeControlCommand(text) {
			t.Fatalf("groupModeControlCommand(%q) = false, want true", text)
		}
	}
	if groupModeControlCommand("我们继续聊露营") {
		t.Fatal("ordinary conversation was incorrectly treated as a group control command")
	}
}

func asrCommitted(text string, revision uint64, shouldSubmit bool) *agentv1.AudioStreamEvent {
	return &agentv1.AudioStreamEvent{
		Body: &agentv1.AudioStreamEvent_Asr{Asr: &agentv1.ASRResult{
			Type:           "utterance_committed",
			Text:           text,
			Revision:       revision,
			ShouldSubmit:   shouldSubmit,
			QualityStatus:  "ACCEPTED",
			ObservedUnixMs: time.Now().UnixMilli(),
			Words: []*agentv1.WordTiming{
				{Text: text, StartTimeMs: 0, EndTimeMs: 900},
			},
		}},
	}
}

func asrCompleted() *agentv1.AudioStreamEvent {
	return &agentv1.AudioStreamEvent{
		Body: &agentv1.AudioStreamEvent_Asr{Asr: &agentv1.ASRResult{
			Type: "completed",
		}},
	}
}

func testTTSPlan(runID, deliveryID string, playbackGeneration uint64) *agentv1.TtsText {
	return &agentv1.TtsText{
		UtteranceId: "utterance-" + deliveryID,
		Text:        "测试播报",
		AudioEpoch:  1,
		Execution: &agentv1.ExecutionRef{
			RunId: "run-" + runID, TurnId: "turn-" + runID, ExecutionId: "execution-" + runID, Generation: 1,
		},
		OutputId:           "output-" + deliveryID,
		SentenceSeq:        1,
		DeliveryId:         deliveryID,
		PlaybackGeneration: playbackGeneration,
	}
}
