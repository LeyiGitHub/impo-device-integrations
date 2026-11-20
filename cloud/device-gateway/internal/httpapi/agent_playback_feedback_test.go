package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"testing"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
	"device-gateway/internal/observability"
	"device-gateway/internal/robot"
	"google.golang.org/protobuf/proto"
)

func TestDelayedPlaybackFailureKeepsFailedDeliveryAndReceiveSnapshotSeparate(t *testing.T) {
	var logs bytes.Buffer
	server := NewServer(testConfig(), observability.New(&logs, "info"))
	defer server.Close()
	failed := playbackFeedbackTestTTS("failed-quick")
	failed.Lane = agentv1.OutputLane_OUTPUT_QUICK_BRIDGE
	failed.PlaybackGeneration = 2
	current := playbackFeedbackTestTTS("current-main")
	current.Lane = agentv1.OutputLane_OUTPUT_MAIN
	current.PlaybackGeneration = 2
	session := &Session{
		Context: context.Background(), ID: "delayed-failure", server: server,
		param:         robot.InteractionParam{PlaybackFeedback: true},
		agent:         &idleVoiceSession{playback: make(chan *agentv1.Playback, 4)},
		agentPlayback: make(map[string]*agentPlaybackDelivery),
		mediaEpoch:    10, mediaWindowUpdateSeq: 9, mediaWindowAvailable: 65536,
		activePCMStream: &activePCMStream{
			pendingPCMStreamCancel: pendingPCMStreamCancel{deliveryID: "current-main", streamID: "main-stream"},
			tts:                    current,
		},
	}
	session.sendAgentPlayback(failed, agentv1.PlaybackState_PLAYBACK_ACCEPTED, "")
	session.agentStateMu.Lock()
	session.agentPlayback[failed.GetDeliveryId()].originMediaEpoch = 10
	session.agentStateMu.Unlock()
	reportedTime := time.Now().Add(-4 * time.Second).UnixMilli()
	session.handleRobotPlayback(robot.AIUIAction{
		Action: "playback", DeliveryID: failed.GetDeliveryId(), State: "failed",
		ReasonCode: "MEDIA_PACKET_QUEUE_FULL", MediaEpoch: 10, PlaybackGeneration: 2,
		OccurredUnixMS: reportedTime,
	})
	var diagnostic map[string]any
	for _, line := range bytes.Split(logs.Bytes(), []byte{'\n'}) {
		if len(line) == 0 {
			continue
		}
		var entry map[string]any
		if err := json.Unmarshal(line, &entry); err != nil {
			t.Fatal(err)
		}
		if entry["event"] == "device_gateway.playback_feedback.failed" {
			diagnostic = entry
		}
	}
	if diagnostic == nil || diagnostic["level"] != "warn" ||
		diagnostic["delivery_id"] != "failed-quick" || diagnostic["lane"] != "OUTPUT_QUICK_BRIDGE" ||
		diagnostic["receive_snapshot_active_delivery_id"] != "current-main" ||
		diagnostic["snapshot_semantics"] != "gateway_receive_time_only" ||
		diagnostic["device_reported_occurred_unix_ms"] != float64(reportedTime) ||
		diagnostic["gateway_received_unix_ms"].(float64) <= float64(reportedTime) {
		t.Fatalf("missing correlated failure at info level: %s", logs.String())
	}
	if session.activePCMStream == nil || session.activePCMStream.tts != current || session.activePCMStream.cancelling {
		t.Fatal("late failure telemetry changed current Main playback")
	}
}

func TestRobotPlaybackFeedbackExpandsAgentStateSequence(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{playback: make(chan *agentv1.Playback, 5)}
	session := &Session{
		Context:       context.Background(),
		ID:            "session-playback-feedback",
		server:        server,
		param:         robot.InteractionParam{PlaybackFeedback: true},
		agent:         voice,
		agentPlayback: make(map[string]*agentPlaybackDelivery),
	}
	tts := &agentv1.TtsText{
		UtteranceId: "utterance-1", OutputId: "output-1", SentenceSeq: 1, AudioEpoch: 2,
		DeliveryId: "delivery-1",
		Execution:  &agentv1.ExecutionRef{RunId: "run-1", TurnId: "turn-1", ExecutionId: "execution-1", Generation: 1},
	}

	session.sendAgentPlayback(tts, agentv1.PlaybackState_PLAYBACK_ACCEPTED, "")
	session.handleRobotPlayback(robot.AIUIAction{Action: "playback", DeliveryID: "delivery-1", State: "started"})
	session.handleRobotPlayback(robot.AIUIAction{Action: "playback", DeliveryID: "delivery-1", State: "completed"})

	want := []agentv1.PlaybackState{
		agentv1.PlaybackState_PLAYBACK_ACCEPTED,
		agentv1.PlaybackState_PLAYBACK_STARTED,
		agentv1.PlaybackState_PLAYBACK_SENTENCE_STARTED,
		agentv1.PlaybackState_PLAYBACK_SENTENCE_COMPLETED,
		agentv1.PlaybackState_PLAYBACK_COMPLETED,
	}
	for index, state := range want {
		got := <-voice.playback
		if got.GetState() != state || got.GetDeliverySeq() != uint64(index+1) || got.GetDeliveryId() != "delivery-1" {
			t.Fatalf("playback[%d] = state %s seq %d delivery %q, want %s seq %d",
				index, got.GetState(), got.GetDeliverySeq(), got.GetDeliveryId(), state, index+1)
		}
	}
}

func TestPlaybackOutboxRetriesExactPayloadAcrossTurnReset(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	var attempts []*agentv1.Playback
	failFirst := true
	voice := &idleVoiceSession{sendPlayback: func(playback *agentv1.Playback) error {
		attempts = append(attempts, proto.Clone(playback).(*agentv1.Playback))
		if failFirst {
			failFirst = false
			return errors.New("runtime transport unavailable")
		}
		return nil
	}}
	session := &Session{
		Context: context.Background(), ID: "session-playback-outbox", server: server,
		param: robot.InteractionParam{PlaybackFeedback: true}, agent: voice,
		agentPlayback: make(map[string]*agentPlaybackDelivery),
	}
	tts := playbackFeedbackTestTTS("delivery-outbox-retry")
	tts.PlaybackGeneration = 8
	occurredAt := time.UnixMilli(1_786_000_000_123)
	if !session.sendAgentPlaybackAt(tts, agentv1.PlaybackState_PLAYBACK_ACCEPTED, "", occurredAt) {
		t.Fatal("initial playback state was not recorded")
	}
	if len(attempts) != 1 {
		t.Fatalf("initial attempts = %d, want 1", len(attempts))
	}

	// A new voice turn must not destroy or re-sequence an unacknowledged old
	// delivery. Repeating the same state is only a retry trigger.
	session.resetAgentTurnState()
	if session.sendAgentPlaybackAt(tts, agentv1.PlaybackState_PLAYBACK_ACCEPTED, "", occurredAt.Add(time.Second)) {
		t.Fatal("duplicate state created a new delivery transition")
	}
	if len(attempts) != 2 || !proto.Equal(attempts[0], attempts[1]) {
		t.Fatalf("retry changed immutable playback payload: first=%#v retry=%#v", attempts[0], attempts[1])
	}
	if attempts[1].GetDeliverySeq() != 1 || attempts[1].GetOccurredUnixMs() != occurredAt.UnixMilli() {
		t.Fatalf("retry changed sequence or timestamp: %#v", attempts[1])
	}
	session.agentStateMu.Lock()
	tracked := session.agentPlayback[tts.GetDeliveryId()]
	session.agentStateMu.Unlock()
	if tracked == nil || tracked.outboxAcked != 1 || len(tracked.outbox) != 1 {
		t.Fatalf("delivery ledger after retry = %#v", tracked)
	}
}

func TestPlaybackOnlyRunDoesNotBecomeRuntimeRecoveryBarrier(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	tts := playbackFeedbackTestTTS("delivery-playback-only-recovery")
	session := &Session{
		Context: context.Background(), ID: "session-playback-only-recovery", server: server,
		agentPlayback:       make(map[string]*agentPlaybackDelivery),
		agentRunCheckpoints: map[string]string{tts.GetExecution().GetRunId(): "event-before-disconnect"},
		agentRunID:          tts.GetExecution().GetRunId(), agentGeneration: tts.GetExecution().GetGeneration(),
	}
	session.sendAgentPlayback(tts, agentv1.PlaybackState_PLAYBACK_ACCEPTED, "")
	session.resetAgentTurnState()

	session.agentStateMu.Lock()
	targets := session.agentRecoveryTargetsLocked()
	session.agentStateMu.Unlock()
	if len(targets) != 0 {
		t.Fatalf("playback telemetry became runtime recovery barrier: %#v", targets)
	}
}

func TestPlaybackLedgerAcceptsOnlyFirstTerminal(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{playback: make(chan *agentv1.Playback, 3)}
	session := &Session{
		Context: context.Background(), ID: "session-playback-terminal", server: server,
		agent: voice, agentPlayback: make(map[string]*agentPlaybackDelivery),
	}
	tts := playbackFeedbackTestTTS("delivery-first-terminal")
	session.sendAgentPlayback(tts, agentv1.PlaybackState_PLAYBACK_ACCEPTED, "")
	if !session.sendAgentPlaybackAt(tts, agentv1.PlaybackState_PLAYBACK_CANCELLED, "USER_INTERRUPTED", time.Now()) {
		t.Fatal("first terminal state was not accepted")
	}
	if session.sendAgentPlaybackAt(tts, agentv1.PlaybackState_PLAYBACK_FAILED, "LATE_MEDIA_FAILURE", time.Now()) {
		t.Fatal("late terminal replaced the first terminal state")
	}
	if got := len(voice.playback); got != 2 {
		t.Fatalf("playback calls = %d, want accepted + first terminal", got)
	}
	session.agentStateMu.Lock()
	tracked := session.agentPlayback[tts.GetDeliveryId()]
	session.agentStateMu.Unlock()
	if tracked == nil || tracked.state != agentv1.PlaybackState_PLAYBACK_CANCELLED || tracked.seq != 2 {
		t.Fatalf("terminal ledger = %#v", tracked)
	}
}

func TestFailedPlaybackFeedbackCannotMutateActiveOutput(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tts := playbackFeedbackTestTTS("delivery-cancelling-failed-terminal")
	done := make(chan struct{})
	active := &activePCMStream{
		pendingPCMStreamCancel: pendingPCMStreamCancel{
			streamID: "stream-cancelling-failed-terminal", deliveryID: tts.GetDeliveryId(),
		},
		done: done, cancellationStarted: make(chan struct{}), inputEnded: make(chan struct{}),
		tts: tts, cancelling: true,
	}
	session := &Session{
		Context: ctx, ID: "session-cancelling-failed-terminal", server: server,
		param:         robot.InteractionParam{PlaybackFeedback: true, PCMStreamPlayback: true},
		agentPlayback: make(map[string]*agentPlaybackDelivery), activePCMStream: active,
	}

	session.handleRobotPlayback(robot.AIUIAction{
		Action: "playback", DeliveryID: tts.GetDeliveryId(), State: "failed",
		ReasonCode: "ROBOT_PLAYBACK_ERROR",
	})

	session.agentStateMu.Lock()
	remaining := session.activePCMStream
	session.agentStateMu.Unlock()
	if remaining != active {
		t.Fatalf("FAILED telemetry mutated logical PCM ownership: got=%+v want=%+v", remaining, active)
	}
	select {
	case <-done:
		t.Fatal("FAILED telemetry closed the logical Output slot")
	default:
		// OutputSender, EOS, interrupt or a bounded send failure owns this slot.
	}
}

func TestPlaybackFeedbackUsesPerDeliveryURLs(t *testing.T) {
	session := &Session{
		param:  robot.InteractionParam{PlaybackFeedback: true},
		server: &Server{config: testConfig()},
	}
	if session.useSingleURLTTSStream() {
		t.Fatal("playback-feedback client must not use one URL for multiple deliveries")
	}
}

func TestPCMStreamPlaybackWindowAccumulatesAndAlignsToDeviceStart(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	tts := playbackFeedbackTestTTS("delivery-window-alignment")
	session := &Session{
		Context: context.Background(), ID: "session-window-alignment", server: server,
		param: robot.InteractionParam{PlaybackFeedback: true},
		activePCMStream: &activePCMStream{
			pendingPCMStreamCancel: pendingPCMStreamCancel{streamID: "stream-window-alignment", deliveryID: tts.GetDeliveryId()},
			done:                   make(chan struct{}),
			tts:                    tts,
		},
	}
	write := &pendingPCMStreamWrite{streamID: "stream-window-alignment", tts: tts}
	session.recordPCMStreamPlaybackAudio(write, time.Second)
	session.recordPCMStreamPlaybackAudio(write, 3*time.Second)

	session.agentStateMu.Lock()
	bufferedDuration := session.activePCMStream.playbackDuration
	preStartUntil := session.playbackSuppressUntil
	// Simulate an entire PCM upload finishing before the device starts its
	// player, which is the physical-device sequence this guards against.
	session.playbackSuppressFrom = time.Now().Add(-5 * time.Second)
	session.playbackSuppressUntil = time.Now().Add(-time.Second)
	session.agentStateMu.Unlock()
	if bufferedDuration != 4*time.Second || preStartUntil.Before(time.Now().Add(3*time.Second)) {
		t.Fatalf("buffered playback window did not accumulate: duration=%s until=%s", bufferedDuration, preStartUntil)
	}

	session.handleRobotPlayback(robot.AIUIAction{Action: "playback", DeliveryID: tts.GetDeliveryId(), State: "started"})
	result := &agentv1.ASRResult{ObservedUnixMs: time.Now().UnixMilli()}
	if active, _ := session.playbackGuardActiveForResult(result); !active {
		t.Fatal("device started feedback did not restore the playback guard")
	}
	session.agentStateMu.Lock()
	alignedUntil := session.playbackSuppressUntil
	session.agentStateMu.Unlock()
	if alignedUntil.Before(time.Now().Add(3 * time.Second)) {
		t.Fatalf("device-start playback window too short: until=%s", alignedUntil)
	}
}

func TestPCMDeviceStartAlignmentPreservesPlaybackEvidenceWindow(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	tts := playbackFeedbackTestTTS("delivery-evidence-window")
	session := &Session{
		Context: context.Background(), ID: "session-evidence-window", server: server,
		activePCMStream: &activePCMStream{
			pendingPCMStreamCancel: pendingPCMStreamCancel{
				streamID: "stream-evidence-window", deliveryID: tts.GetDeliveryId(),
			},
			done: make(chan struct{}), tts: tts, playbackDuration: 2 * time.Second,
		},
	}
	session.markPlaybackAudioWindow(2*time.Second, "第一句")
	session.agentStateMu.Lock()
	before := session.playbackBargeInWindowID
	session.agentStateMu.Unlock()

	session.alignPCMStreamPlaybackWindowAtDeviceStart(tts.GetDeliveryId())

	session.agentStateMu.Lock()
	after := session.playbackBargeInWindowID
	session.agentStateMu.Unlock()
	if before <= 0 || after != before {
		t.Fatalf("device start alignment rotated evidence window: before=%d after=%d", before, after)
	}
}

func TestPCMTerminalFeedbackPreservesAgentPlaybackEvidenceWindow(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	tts := playbackFeedbackTestTTS("delivery-terminal-window")
	session := &Session{
		Context: context.Background(), ID: "session-terminal-window", server: server,
		param: robot.InteractionParam{PlaybackFeedback: true},
		activePCMStream: &activePCMStream{
			pendingPCMStreamCancel: pendingPCMStreamCancel{
				streamID: "stream-terminal-window", deliveryID: tts.GetDeliveryId(),
			},
			done: make(chan struct{}), tts: tts,
		},
	}
	session.markPlaybackAudioWindow(30*time.Second, "正在播放")
	session.agentStateMu.Lock()
	before := session.playbackBargeInWindowID
	session.agentStateMu.Unlock()

	session.handleRobotPlayback(robot.AIUIAction{
		Action: "playback", DeliveryID: tts.GetDeliveryId(), State: "completed",
	})

	session.agentStateMu.Lock()
	after := session.playbackBargeInWindowID
	active := session.playbackActiveLocked(time.Now())
	stream := session.activePCMStream
	session.agentStateMu.Unlock()
	if !active || stream == nil || stream.deliveryID != tts.GetDeliveryId() || after != before {
		t.Fatalf("sentence terminal did not preserve Agent playback evidence: active=%v stream=%+v window=%d->%d",
			active, stream, before, after)
	}
}

func TestStaleTerminalFeedbackDoesNotCloseCurrentPlaybackWindow(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	oldTTS := playbackFeedbackTestTTS("delivery-old")
	currentTTS := playbackFeedbackTestTTS("delivery-current")
	session := &Session{
		Context: context.Background(), ID: "session-stale-terminal", server: server,
		param: robot.InteractionParam{PlaybackFeedback: true},
		agentPlayback: map[string]*agentPlaybackDelivery{
			oldTTS.GetDeliveryId(): {tts: oldTTS},
		},
		activePCMStream: &activePCMStream{
			pendingPCMStreamCancel: pendingPCMStreamCancel{
				streamID: "stream-current", deliveryID: currentTTS.GetDeliveryId(),
			},
			done: make(chan struct{}), tts: currentTTS,
		},
	}
	session.markPlaybackAudioWindow(30*time.Second, "当前播放")
	session.agentStateMu.Lock()
	before := session.playbackBargeInWindowID
	session.agentStateMu.Unlock()

	session.handleRobotPlayback(robot.AIUIAction{
		Action: "playback", DeliveryID: oldTTS.GetDeliveryId(), State: "completed",
	})

	session.agentStateMu.Lock()
	after := session.playbackBargeInWindowID
	active := session.playbackActiveLocked(time.Now())
	stream := session.activePCMStream
	session.agentStateMu.Unlock()
	if !active || stream == nil || stream.deliveryID != currentTTS.GetDeliveryId() || after != before {
		t.Fatalf("stale terminal disturbed current playback: active=%v stream=%+v window=%d->%d",
			active, stream, before, after)
	}
}

func TestStaleMediaEpochTerminalDoesNotClearMatchingActiveDelivery(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	tts := playbackFeedbackTestTTS("delivery-media-epoch")
	tts.PlaybackGeneration = 9
	session := &Session{
		Context: context.Background(), ID: "session-media-epoch", server: server,
		param: robot.InteractionParam{PlaybackFeedback: true}, mediaEpoch: 5,
		agentPlayback: make(map[string]*agentPlaybackDelivery),
	}
	session.sendAgentPlayback(tts, agentv1.PlaybackState_PLAYBACK_ACCEPTED, "")
	session.agentStateMu.Lock()
	session.activePCMStream = &activePCMStream{
		pendingPCMStreamCancel: pendingPCMStreamCancel{streamID: "stream-media-epoch", deliveryID: tts.GetDeliveryId()},
		done:                   make(chan struct{}), tts: tts,
	}
	session.agentStateMu.Unlock()

	session.handleRobotPlayback(robot.AIUIAction{
		Action: "playback", DeliveryID: tts.GetDeliveryId(), State: "completed",
		ControlSessionID: session.ID, MediaEpoch: 4, PlaybackGeneration: 9,
	})
	session.agentStateMu.Lock()
	active := session.activePCMStream
	tracked := session.agentPlayback[tts.GetDeliveryId()]
	session.agentStateMu.Unlock()
	if active == nil || active.deliveryID != tts.GetDeliveryId() {
		t.Fatalf("stale terminal cleared active playback: %#v", active)
	}
	if tracked == nil || tracked.state != agentv1.PlaybackState_PLAYBACK_ACCEPTED || tracked.seq != 1 {
		t.Fatalf("stale terminal advanced delivery ledger: %#v", tracked)
	}
}

func TestExpiredPlaybackWindowCannotBeKeptAliveByStalePCMStream(t *testing.T) {
	tts := playbackFeedbackTestTTS("delivery-stale-active-stream")
	now := time.Now()
	session := &Session{
		activePCMStream: &activePCMStream{
			pendingPCMStreamCancel: pendingPCMStreamCancel{
				streamID: "stream-stale-active-stream", deliveryID: tts.GetDeliveryId(),
			},
			done: make(chan struct{}), tts: tts,
		},
		playbackSuppressFrom:  now.Add(-2 * time.Second),
		playbackSuppressUntil: now.Add(-time.Second),
		playbackGuardText:     "已经过期的播放",
	}
	result := &agentv1.ASRResult{ObservedUnixMs: now.UnixMilli()}

	session.agentStateMu.Lock()
	active := session.playbackActiveLocked(now)
	session.agentStateMu.Unlock()
	if active || session.suppressingPlaybackAudio() {
		t.Fatal("stale PCM stream kept the bounded playback window active")
	}
	if guarded, _ := session.playbackGuardActiveForResult(result); guarded {
		t.Fatal("ordinary ASR final was still routed through playback barge-in policy")
	}
}

func TestStartedPCMStreamRemainsPlaybackActiveUntilTerminalFeedback(t *testing.T) {
	tts := playbackFeedbackTestTTS("delivery-started-active-stream")
	now := time.Now()
	active := &activePCMStream{
		pendingPCMStreamCancel: pendingPCMStreamCancel{
			streamID: "stream-started-active", deliveryID: tts.GetDeliveryId(),
		},
		done: make(chan struct{}), cancellationStarted: make(chan struct{}),
		inputEnded: make(chan struct{}), tts: tts,
		pacing: pcmStreamPacingLedger{
			updatedAt: now.Add(-2 * time.Second), queuedAhead: 3 * time.Second,
		},
		sentFrame: true,
	}
	session := &Session{
		activePCMStream:       active,
		playbackSuppressFrom:  now.Add(-2 * time.Second),
		playbackSuppressUntil: now.Add(-time.Second),
	}

	session.agentStateMu.Lock()
	playing := session.playbackActiveLocked(now)
	active.cancelling = true
	cancelling := session.playbackActiveLocked(now)
	session.agentStateMu.Unlock()
	if !playing {
		t.Fatal("started PCM stream became inactive before device terminal feedback")
	}
	if cancelling {
		t.Fatal("cancelling PCM stream was still treated as active playback")
	}
}

func TestXiaozhiDoesNotUseLegacySingleURLTTSStream(t *testing.T) {
	cfg := testConfig()
	cfg.TTSDeliveryMode = "single_url_stream"
	session := &Session{
		protocol: sessionProtocolXiaozhi,
		server:   &Server{config: cfg},
	}
	if session.useSingleURLTTSStream() {
		t.Fatal("Xiaozhi must receive TTS state frames and binary Opus, not an AIUI URL result")
	}
}

func TestDevConsoleTTSUsesDirectPCMStream(t *testing.T) {
	cfg := testConfig()
	cfg.TTSDeliveryMode = "single_url_stream"
	srv, httpServer := newTestHTTPServerWithConfig(t, cfg)
	client := dialRobotWS(t, httpServer.URL, issueTokenForTest(t))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")

	session := srv.latestSession("tenant_dev", "device_dev")
	if session == nil {
		t.Fatal("expected active session")
	}
	session.devConsoleSessionID = "dev-console-test"
	session.param.PlaybackFeedback = true
	session.param.PCMStreamPlayback = true
	if session.useSingleURLTTSStream() {
		t.Fatal("PCM-capable dev-console client must not use an open shared TTS stream")
	}
	if !session.useWebSocketPCMStream() {
		t.Fatal("dev-console client must use direct PCM streaming")
	}

	deliveriesDone := make(chan struct{})
	go func() {
		session.deliverAgentEvents()
		close(deliveriesDone)
	}()
	t.Cleanup(func() {
		session.shutdown()
		select {
		case <-deliveriesDone:
		case <-time.After(time.Second):
			t.Error("agent delivery worker did not stop")
		}
	})

	tts := playbackFeedbackTestTTS("delivery-dev-console")
	session.recordAgentTTSPlan(tts)
	session.handleAgentTTSEvent(&agentv1.TtsAudioEvent{Body: &agentv1.TtsAudioEvent_Started{Started: &agentv1.TtsAudioStarted{
		DeliveryId: tts.GetDeliveryId(), UtteranceId: tts.GetUtteranceId(), OutputId: tts.GetOutputId(),
		SentenceSeq: tts.GetSentenceSeq(), AudioEpoch: tts.GetAudioEpoch(), Execution: tts.GetExecution(),
		Encoding: "PCM_S16LE", SampleRateHz: 24000, ChannelCount: 1,
	}}})
	session.handleAgentTTSEvent(&agentv1.TtsAudioEvent{Body: &agentv1.TtsAudioEvent_Audio{Audio: &agentv1.TtsAudioChunk{
		DeliveryId: tts.GetDeliveryId(), ChunkSeq: 1, Pcm: []byte{1, 0, 2, 0},
	}}})
	session.handleAgentTTSEvent(&agentv1.TtsAudioEvent{Body: &agentv1.TtsAudioEvent_Terminal{Terminal: &agentv1.TtsAudioTerminal{
		DeliveryId: tts.GetDeliveryId(), State: agentv1.TtsAudioTerminalState_TTS_AUDIO_COMPLETED, TotalChunks: 1,
	}}})

	start := client.readJSON(t)
	expectAction(t, start, "pcm_stream")
	if start["event"] != "start" || start["delivery_id"] != tts.GetDeliveryId() {
		t.Fatalf("unexpected dev-console PCM start: %+v", start)
	}
	opcode, pcm := client.readFrame(t)
	mediaEpoch, generation, chunkSeq, framedPCM := decodeTestMediaPCMEnvelope(t, pcm)
	if opcode != 2 || mediaEpoch != 1 || generation != tts.GetPlaybackGeneration() || chunkSeq != 1 ||
		string(framedPCM) != string([]byte{1, 0, 2, 0}) {
		t.Fatalf("dev-console PCM frame opcode=%d epoch=%d generation=%d chunk=%d payload=%v", opcode, mediaEpoch, generation, chunkSeq, framedPCM)
	}
	end := client.readJSON(t)
	expectAction(t, end, "pcm_stream")
	if end["event"] != "end" || end["stream_id"] != start["stream_id"] || end["delivery_id"] != tts.GetDeliveryId() {
		t.Fatalf("unexpected dev-console PCM end: %+v", end)
	}
	session.agentStateMu.Lock()
	active := session.activePCMStream
	session.agentStateMu.Unlock()
	if active != nil {
		t.Fatalf("dev-console logical output retained after EOS: %+v", active)
	}
}

func TestRunTerminalDefersUntilPendingTTSBecomesDeliverable(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	tts := playbackFeedbackTestTTS("delivery-terminal-deferred")
	terminal := &agentv1.RunTerminal{
		RunId: tts.GetExecution().GetRunId(), TurnId: tts.GetExecution().GetTurnId(),
		Status: agentv1.RunStatus_RUN_COMPLETED,
	}
	session := &Session{
		Context: context.Background(), ID: "session-terminal-deferred", server: server,
		agentQueue: make(chan agentDelivery, 1),
		pendingTTS: map[string]*pendingTTSAudio{
			tts.GetDeliveryId(): {plan: tts},
		},
	}

	session.enqueueOrDeferAgentTerminal(terminal)
	if len(session.agentQueue) != 0 {
		t.Fatal("terminal was queued while TTS for the same run was still pending")
	}
	session.agentStateMu.Lock()
	delete(session.pendingTTS, tts.GetDeliveryId())
	delivery := session.attachDeferredAgentTerminalIfReadyLocked(tts.GetExecution().GetRunId(), &agentDelivery{tts: tts})
	deferred := session.deferredAgentTerminal
	session.agentStateMu.Unlock()
	if delivery == nil || delivery.terminal != terminal || deferred != nil {
		t.Fatalf("deferred terminal was not attached to the final TTS delivery: delivery=%+v deferred=%+v", delivery, deferred)
	}
}

func TestPlaybackPacingWaitReturnsWhenGenerationChanges(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	session := &Session{Context: context.Background(), ID: "session-pacing-wakeup", server: server}
	generationChanged := session.playbackGenerationChangeSignal()
	done := make(chan bool, 1)
	startedAt := time.Now()
	go func() {
		done <- session.waitForEstimatedSpeakerDrain(time.Now().Add(time.Second), generationChanged)
	}()

	session.agentStateMu.Lock()
	session.playbackGeneration = 2
	session.signalPlaybackGenerationChangedLocked()
	session.agentStateMu.Unlock()

	select {
	case completed := <-done:
		if !completed {
			t.Fatal("pacing wait stopped the delivery worker")
		}
		if elapsed := time.Since(startedAt); elapsed > 200*time.Millisecond {
			t.Fatalf("pacing wait was not interrupted promptly: %s", elapsed)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("playback generation change did not wake pacing wait")
	}
}

func TestInterruptedPacingDoesNotDeliverQueuedStaleTTS(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	client := dialRobotWS(t, httpServer.URL, issueTokenForTest(t))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")

	session := srv.latestSession("tenant_dev", "device_dev")
	if session == nil {
		t.Fatal("expected active session")
	}
	session.agentStateMu.Lock()
	session.playbackGeneration = 6
	session.playbackGenerationSeen = 6
	session.agentStateMu.Unlock()

	pcm := func(marker byte, duration time.Duration) []byte {
		data := make([]byte, int(duration/time.Millisecond)*48)
		for index := range data {
			data[index] = marker
		}
		return data
	}
	plan := func(runID, deliveryID, text string, generation uint64) *agentv1.TtsText {
		return &agentv1.TtsText{
			UtteranceId: "utterance-" + deliveryID, OutputId: "output-" + deliveryID,
			SentenceSeq: 1, AudioEpoch: 1, PlaybackGeneration: generation,
			DeliveryId: deliveryID, Text: text,
			Execution: &agentv1.ExecutionRef{RunId: runID, TurnId: "turn-" + runID, ExecutionId: "execution-" + runID, Generation: 1},
		}
	}
	hasMarker := func(marker byte) bool {
		srv.tts.mu.RLock()
		defer srv.tts.mu.RUnlock()
		for _, object := range srv.tts.objects {
			if len(object.Data) > 44 && object.Data[44] == marker {
				return true
			}
		}
		return false
	}
	waitForMarker := func(marker byte, timeout time.Duration) bool {
		deadline := time.Now().Add(timeout)
		for time.Now().Before(deadline) {
			if hasMarker(marker) {
				return true
			}
			time.Sleep(5 * time.Millisecond)
		}
		return hasMarker(marker)
	}

	oldFirst := plan("run-old", "delivery-old-first", "旧回复第一句", 6)
	oldQueued := plan("run-old", "delivery-old-queued", "旧回复第二句", 6)
	quick := plan("run-quick", "delivery-quick", "当前轮快速回复", 7)
	session.enqueueAgentDelivery(agentDelivery{tts: oldFirst, pcm: pcm(1, 1200*time.Millisecond), sampleRate: 24000, channels: 1})
	if !waitForMarker(1, time.Second) {
		t.Fatal("first old TTS was not delivered")
	}

	session.enqueueAgentDelivery(agentDelivery{tts: oldQueued, pcm: pcm(2, 300*time.Millisecond), sampleRate: 24000, channels: 1})
	// Let the delivery worker enter the old sentence's pacing wait, then model a
	// new voice turn advancing playback generation.
	time.Sleep(30 * time.Millisecond)
	session.advanceLocalPlaybackGeneration("test_barge_in")
	session.enqueueAgentDelivery(agentDelivery{tts: quick, pcm: pcm(3, 40*time.Millisecond), sampleRate: 24000, channels: 1})

	if !waitForMarker(3, 700*time.Millisecond) {
		t.Fatal("quick reply remained blocked behind interrupted playback pacing")
	}
	time.Sleep(1300 * time.Millisecond)
	if hasMarker(2) {
		t.Fatal("queued stale TTS was delivered after playback interruption")
	}
}

func TestLegacyPlaybackCompletionUsesDurationEstimate(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{playback: make(chan *agentv1.Playback, 5)}
	session := &Session{
		Context: context.Background(), ID: "session-legacy-playback", server: server,
		agent: voice, agentPlayback: make(map[string]*agentPlaybackDelivery),
	}
	tts := playbackFeedbackTestTTS("delivery-legacy")

	session.sendAgentPlayback(tts, agentv1.PlaybackState_PLAYBACK_ACCEPTED, "")
	session.scheduleEstimatedPlaybackCompletion(tts, time.Millisecond)

	want := []agentv1.PlaybackState{
		agentv1.PlaybackState_PLAYBACK_ACCEPTED,
		agentv1.PlaybackState_PLAYBACK_STARTED,
		agentv1.PlaybackState_PLAYBACK_SENTENCE_STARTED,
		agentv1.PlaybackState_PLAYBACK_SENTENCE_COMPLETED,
		agentv1.PlaybackState_PLAYBACK_COMPLETED,
	}
	for index, state := range want {
		select {
		case got := <-voice.playback:
			if got.GetState() != state || got.GetDeliverySeq() != uint64(index+1) {
				t.Fatalf("playback[%d] = state %s seq %d, want %s seq %d",
					index, got.GetState(), got.GetDeliverySeq(), state, index+1)
			}
		case <-time.After(time.Second):
			t.Fatalf("timed out waiting for playback[%d] = %s", index, state)
		}
	}
}

func TestLegacyPlaybackEstimateDoesNotOverrideCancellation(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{playback: make(chan *agentv1.Playback, 5)}
	session := &Session{
		Context: context.Background(), ID: "session-legacy-cancel", server: server,
		agent: voice, agentPlayback: make(map[string]*agentPlaybackDelivery),
	}
	tts := playbackFeedbackTestTTS("delivery-cancelled")

	session.sendAgentPlayback(tts, agentv1.PlaybackState_PLAYBACK_ACCEPTED, "")
	session.sendAgentPlayback(tts, agentv1.PlaybackState_PLAYBACK_CANCELLED, "TEST_CANCELLED")
	session.scheduleEstimatedPlaybackCompletion(tts, time.Millisecond)

	for _, state := range []agentv1.PlaybackState{
		agentv1.PlaybackState_PLAYBACK_ACCEPTED,
		agentv1.PlaybackState_PLAYBACK_CANCELLED,
	} {
		select {
		case got := <-voice.playback:
			if got.GetState() != state {
				t.Fatalf("playback state = %s, want %s", got.GetState(), state)
			}
		case <-time.After(time.Second):
			t.Fatalf("timed out waiting for playback state %s", state)
		}
	}
	select {
	case got := <-voice.playback:
		t.Fatalf("unexpected playback after cancellation: %s", got.GetState())
	case <-time.After(20 * time.Millisecond):
	}
}

func TestRealPlaybackFeedbackDoesNotUseDurationEstimate(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{playback: make(chan *agentv1.Playback, 2)}
	session := &Session{
		Context: context.Background(), ID: "session-real-playback", server: server,
		param: robot.InteractionParam{PlaybackFeedback: true},
		agent: voice, agentPlayback: make(map[string]*agentPlaybackDelivery),
	}
	tts := playbackFeedbackTestTTS("delivery-real")

	session.sendAgentPlayback(tts, agentv1.PlaybackState_PLAYBACK_ACCEPTED, "")
	session.scheduleEstimatedPlaybackCompletion(tts, time.Millisecond)

	if got := <-voice.playback; got.GetState() != agentv1.PlaybackState_PLAYBACK_ACCEPTED {
		t.Fatalf("playback state = %s, want accepted", got.GetState())
	}
	select {
	case got := <-voice.playback:
		t.Fatalf("unexpected estimated playback for capable device: %s", got.GetState())
	case <-time.After(20 * time.Millisecond):
	}
}

func TestForcedPlaybackEstimateCompletesFeedbackCapableProtocolAdapter(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{playback: make(chan *agentv1.Playback, 5)}
	session := &Session{
		Context: context.Background(), ID: "session-adapter-estimate", server: server,
		param: robot.InteractionParam{PlaybackFeedback: true},
		agent: voice, agentPlayback: make(map[string]*agentPlaybackDelivery),
	}
	tts := playbackFeedbackTestTTS("delivery-adapter-estimate")

	session.sendAgentPlayback(tts, agentv1.PlaybackState_PLAYBACK_ACCEPTED, "")
	session.forceEstimatedPlaybackCompletion(tts, time.Millisecond)

	want := []agentv1.PlaybackState{
		agentv1.PlaybackState_PLAYBACK_ACCEPTED,
		agentv1.PlaybackState_PLAYBACK_STARTED,
		agentv1.PlaybackState_PLAYBACK_SENTENCE_STARTED,
		agentv1.PlaybackState_PLAYBACK_SENTENCE_COMPLETED,
		agentv1.PlaybackState_PLAYBACK_COMPLETED,
	}
	for index, state := range want {
		select {
		case got := <-voice.playback:
			if got.GetState() != state || got.GetDeliverySeq() != uint64(index+1) {
				t.Fatalf("playback[%d] = state %s seq %d, want %s seq %d",
					index, got.GetState(), got.GetDeliverySeq(), state, index+1)
			}
		case <-time.After(time.Second):
			t.Fatalf("timed out waiting for playback[%d] = %s", index, state)
		}
	}
}

func playbackFeedbackTestTTS(deliveryID string) *agentv1.TtsText {
	return &agentv1.TtsText{
		UtteranceId: "utterance-test", OutputId: "output-test", SentenceSeq: 1, AudioEpoch: 1,
		DeliveryId: deliveryID, Text: "测试回复。", PlaybackGeneration: 1,
		Execution: &agentv1.ExecutionRef{RunId: "run-test", TurnId: "turn-test", ExecutionId: "execution-test", Generation: 1},
	}
}
