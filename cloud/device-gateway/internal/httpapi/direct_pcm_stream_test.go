package httpapi

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/url"
	"testing"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
	"device-gateway/internal/config"
	"google.golang.org/protobuf/proto"
)

func TestPCMStreamPrefetchIsScopedAndDoesNotDelayFirstFrame(t *testing.T) {
	for _, tc := range []struct {
		name, device   string
		rate, channels uint32
		native         bool
		want           time.Duration
	}{
		{name: "selected LS26", device: "target", rate: 24000, channels: 1, native: true, want: pcmStreamPrefetchMaxAhead},
		{name: "other device", device: "other", rate: 24000, channels: 1, native: true, want: pcmStreamMaxAhead},
		{name: "other format", device: "target", rate: 48000, channels: 2, native: true, want: pcmStreamMaxAhead},
		{name: "legacy transport", device: "target", rate: 24000, channels: 1, want: pcmStreamMaxAhead},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &Session{DeviceID: tc.device, server: &Server{config: config.Config{PCMStreamPrefetchDeviceIDs: []string{"target"}}}}
			s.param.PCMStreamPlayback = tc.native
			budget := s.pcmStreamAheadBudget(&pendingPCMStreamWrite{sampleRate: tc.rate, channels: tc.channels})
			if budget != tc.want {
				t.Fatalf("budget=%s want=%s", budget, tc.want)
			}
			ledger := pcmStreamPacingLedger{}
			if delay := ledger.delay(time.Now(), 20*time.Millisecond, budget); delay != 0 {
				t.Fatalf("first frame delayed %s", delay)
			}
		})
	}
	const deviceRingBytes = 64 * 1024
	bytes := (pcmStreamPrefetchMaxAhead + 400*time.Millisecond + 20*time.Millisecond) * 48000 / time.Second
	if bytes > deviceRingBytes {
		t.Fatalf("prefetch plus startup exceeds receive ring: %d", bytes)
	}
	now := time.Now()
	ledger := pcmStreamPacingLedger{updatedAt: now, queuedAhead: pcmStreamPrefetchMaxAhead}
	if delay := ledger.delay(now, 20*time.Millisecond, pcmStreamPrefetchMaxAhead); delay != 20*time.Millisecond {
		t.Fatalf("unbounded prefetch: next delay=%s", delay)
	}
}

func decodeTestMediaPCMEnvelope(t *testing.T, payload []byte) (uint64, uint64, uint64, []byte) {
	t.Helper()
	if len(payload) < mediaPCMHeaderSize || string(payload[:4]) != string(mediaPCMMagic[:]) ||
		binary.BigEndian.Uint16(payload[6:8]) != mediaPCMHeaderSize {
		t.Fatalf("invalid VPCM envelope: %v", payload)
	}
	return binary.BigEndian.Uint64(payload[8:16]), binary.BigEndian.Uint64(payload[16:24]),
		binary.BigEndian.Uint64(payload[24:32]), payload[mediaPCMHeaderSize:]
}

func TestPCMStreamPacingUsesTwentyMillisecondFrames(t *testing.T) {
	tests := []struct {
		rate     uint32
		channels uint32
		want     int
	}{
		{rate: 16000, channels: 1, want: 640},
		{rate: 24000, channels: 1, want: 960},
		{rate: 48000, channels: 2, want: 3840},
	}
	for _, tt := range tests {
		if got := pcmStreamFrameBytes(tt.rate, tt.channels); got != tt.want {
			t.Fatalf("pcmStreamFrameBytes(%d, %d) = %d, want %d", tt.rate, tt.channels, got, tt.want)
		}
	}
}

func TestPCMStreamPacingBoundsAudioAhead(t *testing.T) {
	if pcmStreamMaxAhead != 480*time.Millisecond {
		t.Fatalf("pcmStreamMaxAhead = %s, want 480ms", pcmStreamMaxAhead)
	}
	now := time.Now()
	if got := (pcmStreamPacingLedger{updatedAt: now, queuedAhead: 460 * time.Millisecond}).delay(
		now, 20*time.Millisecond, pcmStreamMaxAhead); got != 0 {
		t.Fatalf("delay at exact budget = %s, want 0", got)
	}
	if got := (pcmStreamPacingLedger{updatedAt: now.Add(-5 * time.Millisecond), queuedAhead: 480 * time.Millisecond}).delay(
		now, 20*time.Millisecond, pcmStreamMaxAhead); got != 15*time.Millisecond {
		t.Fatalf("delay beyond budget = %s, want 15ms", got)
	}
	if got := (pcmStreamPacingLedger{updatedAt: now.Add(-50 * time.Millisecond), queuedAhead: 400 * time.Millisecond}).delay(
		now, 20*time.Millisecond, pcmStreamMaxAhead); got != 0 {
		t.Fatalf("delay below budget = %s, want 0", got)
	}
}

func TestPCMStreamPacingLongIdleCannotMintSendCredit(t *testing.T) {
	now := time.Now()
	ledger := pcmStreamPacingLedger{
		updatedAt:   now.Add(-5 * time.Second),
		queuedAhead: 560 * time.Millisecond,
	}.rebased(now)
	if ledger.queuedAhead != 0 {
		t.Fatalf("idle ledger retained debt: %s", ledger.queuedAhead)
	}

	start := now
	const frames = 282 // 5.64 seconds, matching the failed real-device delivery.
	for i := 0; i < frames; i++ {
		if delay := ledger.delay(now, 20*time.Millisecond, pcmStreamMaxAhead); delay > 0 {
			now = now.Add(delay)
		}
		ledger = ledger.recorded(now, 20*time.Millisecond)
		if ledger.queuedAhead > pcmStreamMaxAhead {
			t.Fatalf("frame %d queued %s, max %s", i, ledger.queuedAhead, pcmStreamMaxAhead)
		}
	}
	if elapsed := now.Sub(start); elapsed < 5*time.Second {
		t.Fatalf("5.64s audio was scheduled in %s after idle gap", elapsed)
	}
}

func TestPCMStreamPacingWaitIsInterruptedByCancellation(t *testing.T) {
	tts := playbackFeedbackTestTTS("delivery-pacing-cancel")
	write := &pendingPCMStreamWrite{
		tts: tts, streamID: "stream-pacing-cancel",
	}
	session := &Session{
		Context: context.Background(),
		activePCMStream: &activePCMStream{
			pendingPCMStreamCancel: pendingPCMStreamCancel{
				streamID: write.streamID, deliveryID: tts.GetDeliveryId(),
			},
			done:                make(chan struct{}),
			cancellationStarted: make(chan struct{}),
			tts:                 tts,
			pacing: pcmStreamPacingLedger{
				updatedAt: time.Now(), queuedAhead: time.Second,
			},
		},
	}
	waitDone := make(chan bool, 1)
	go func() {
		waitDone <- session.waitForPCMStreamWriteBudget(write, 20*time.Millisecond)
	}()
	time.Sleep(10 * time.Millisecond)
	session.agentStateMu.Lock()
	session.markPCMStreamCancellingLocked(session.activePCMStream)
	session.agentStateMu.Unlock()

	select {
	case allowed := <-waitDone:
		if allowed {
			t.Fatal("pacing wait allowed PCM after cancellation")
		}
	case <-time.After(100 * time.Millisecond):
		t.Fatal("pacing wait was not interrupted promptly")
	}
}

func TestPCMStreamPacingCarriesAcrossSameGenerationDeliveries(t *testing.T) {
	startedAt := time.Now().Add(-100 * time.Millisecond)
	session := &Session{
		Context:             context.Background(),
		pcmPacingAudioEpoch: 1,
		pcmPacingGeneration: 7,
		pcmPacingLedger: pcmStreamPacingLedger{
			updatedAt: startedAt, queuedAhead: 560 * time.Millisecond,
		},
	}
	tts := playbackFeedbackTestTTS("delivery-pacing-continuation")
	tts.PlaybackGeneration = 7
	write := &pendingPCMStreamWrite{tts: tts, streamID: "stream-pacing-continuation"}

	if !session.reserveActivePCMStream(write) {
		t.Fatal("same-generation continuation was not reserved")
	}
	active := session.activePCMStream
	if active == nil {
		t.Fatal("active PCM stream is nil")
	}
	if !active.pacing.updatedAt.After(startedAt) {
		t.Fatalf("pacing update = %s, want after %s", active.pacing.updatedAt, startedAt)
	}
	if active.pacing.queuedAhead >= 560*time.Millisecond || active.pacing.queuedAhead < 400*time.Millisecond {
		t.Fatalf("rebased queued audio = %s, want approximately 460ms", active.pacing.queuedAhead)
	}
}

func TestPCMStreamPacingSameGenerationLongGapStartsWithZeroDebt(t *testing.T) {
	session := &Session{
		Context:             context.Background(),
		pcmPacingAudioEpoch: 1,
		pcmPacingGeneration: 7,
		pcmPacingLedger: pcmStreamPacingLedger{
			updatedAt: time.Now().Add(-5 * time.Second), queuedAhead: 560 * time.Millisecond,
		},
	}
	tts := playbackFeedbackTestTTS("delivery-pacing-after-idle")
	tts.PlaybackGeneration = 7
	write := &pendingPCMStreamWrite{tts: tts, streamID: "stream-pacing-after-idle"}

	if !session.reserveActivePCMStream(write) {
		t.Fatal("same-generation stream after idle was not reserved")
	}
	if got := session.activePCMStream.pacing.queuedAhead; got != 0 {
		t.Fatalf("idle gap minted or retained pacing credit: queued=%s", got)
	}
}

func TestPCMStreamPacingSameGenerationDoesNotMintFreshAheadBudget(t *testing.T) {
	session := &Session{
		Context:             context.Background(),
		pcmPacingAudioEpoch: 1,
		pcmPacingGeneration: 7,
		pcmPacingLedger: pcmStreamPacingLedger{
			updatedAt: time.Now(), queuedAhead: 600 * time.Millisecond,
		},
	}
	tts := playbackFeedbackTestTTS("delivery-pacing-no-fresh-budget")
	tts.PlaybackGeneration = 7
	write := &pendingPCMStreamWrite{tts: tts, streamID: "stream-pacing-no-fresh-budget"}
	if !session.reserveActivePCMStream(write) {
		t.Fatal("same-generation continuation was not reserved")
	}

	waitDone := make(chan bool, 1)
	go func() {
		waitDone <- session.waitForPCMStreamWriteBudget(write, 20*time.Millisecond)
	}()
	select {
	case allowed := <-waitDone:
		t.Fatalf("same-generation delivery received fresh pacing credit: allowed=%v", allowed)
	case <-time.After(15 * time.Millisecond):
	}

	session.agentStateMu.Lock()
	session.markPCMStreamCancellingLocked(session.activePCMStream)
	session.agentStateMu.Unlock()
	select {
	case allowed := <-waitDone:
		if allowed {
			t.Fatal("cancelled pacing wait allowed PCM")
		}
	case <-time.After(100 * time.Millisecond):
		t.Fatal("pacing wait did not stop after cancellation")
	}
}

func TestPCMStreamPacingResetsOnlyForNewGeneration(t *testing.T) {
	session := &Session{
		Context:             context.Background(),
		pcmPacingAudioEpoch: 1,
		pcmPacingGeneration: 7,
		pcmPacingLedger: pcmStreamPacingLedger{
			updatedAt: time.Now(), queuedAhead: 560 * time.Millisecond,
		},
	}
	tts := playbackFeedbackTestTTS("delivery-pacing-new-generation")
	tts.PlaybackGeneration = 8
	write := &pendingPCMStreamWrite{tts: tts, streamID: "stream-pacing-new-generation"}

	if !session.reserveActivePCMStream(write) {
		t.Fatal("new-generation stream was not reserved")
	}
	active := session.activePCMStream
	if active == nil {
		t.Fatal("active PCM stream is nil")
	}
	if !active.pacing.updatedAt.IsZero() || active.pacing.queuedAhead != 0 {
		t.Fatalf("new generation inherited pacing debt: updated=%s queued=%s",
			active.pacing.updatedAt, active.pacing.queuedAhead)
	}
	if session.pcmPacingAudioEpoch != 1 || session.pcmPacingGeneration != 8 || !session.pcmPacingLedger.updatedAt.IsZero() ||
		session.pcmPacingLedger.queuedAhead != 0 {
		t.Fatalf("session pacing ledger was not reset: audio_epoch=%d generation=%d updated=%s queued=%s",
			session.pcmPacingAudioEpoch, session.pcmPacingGeneration,
			session.pcmPacingLedger.updatedAt, session.pcmPacingLedger.queuedAhead)
	}
}

func TestPCMStreamPacingResetsWhenAudioEpochChanges(t *testing.T) {
	session := &Session{
		Context:             context.Background(),
		pcmPacingAudioEpoch: 1,
		pcmPacingGeneration: 7,
		pcmPacingLedger: pcmStreamPacingLedger{
			updatedAt: time.Now(), queuedAhead: 560 * time.Millisecond,
		},
	}
	tts := playbackFeedbackTestTTS("delivery-pacing-new-audio-epoch")
	tts.AudioEpoch = 2
	tts.PlaybackGeneration = 7
	write := &pendingPCMStreamWrite{tts: tts, streamID: "stream-pacing-new-audio-epoch"}

	if !session.reserveActivePCMStream(write) {
		t.Fatal("new-audio-epoch stream was not reserved")
	}
	if session.activePCMStream == nil || !session.activePCMStream.pacing.updatedAt.IsZero() ||
		session.activePCMStream.pacing.queuedAhead != 0 {
		t.Fatalf("new audio epoch inherited pacing debt: active=%+v", session.activePCMStream)
	}
	if session.pcmPacingAudioEpoch != 2 || session.pcmPacingGeneration != 7 {
		t.Fatalf("pacing identity = epoch %d generation %d, want epoch 2 generation 7",
			session.pcmPacingAudioEpoch, session.pcmPacingGeneration)
	}
}

func TestPCMStreamEgressDoesNotBlockAgentRuntimeReceiptOnPriorPlayback(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	param := base64.StdEncoding.EncodeToString([]byte(
		`{"scene":"main","playback_feedback":true,"pcm_stream_playback":true}`))
	client := dialRobotWSPath(t, httpServer.URL, issueTokenForTest(t),
		"/v1/interaction?param="+url.QueryEscape(param))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")

	session := srv.latestSession("tenant_dev", "device_dev")
	if session == nil {
		t.Fatal("expected active robot session")
	}
	defer session.shutdown()

	old := playbackFeedbackTestTTS("delivery-egress-old")
	session.agentStateMu.Lock()
	session.activePCMStream = &activePCMStream{
		pendingPCMStreamCancel: pendingPCMStreamCancel{
			streamID: "pcm-stream-egress-old", deliveryID: old.GetDeliveryId(),
		},
		done: make(chan struct{}), cancellationStarted: make(chan struct{}), tts: old,
	}
	session.agentStateMu.Unlock()

	next := playbackFeedbackTestTTS("delivery-egress-next")
	session.recordAgentTTSPlan(next)
	session.handleAgentTTSEvent(&agentv1.TtsAudioEvent{
		Body: &agentv1.TtsAudioEvent_Started{Started: &agentv1.TtsAudioStarted{
			DeliveryId: next.GetDeliveryId(), UtteranceId: next.GetUtteranceId(),
			OutputId: next.GetOutputId(), SentenceSeq: next.GetSentenceSeq(),
			AudioEpoch: next.GetAudioEpoch(), Execution: next.GetExecution(),
			Encoding: "PCM_S16LE", SampleRateHz: 24000, ChannelCount: 1,
		}},
	})

	handled := make(chan struct{})
	go func() {
		session.handleAgentTTSEvent(&agentv1.TtsAudioEvent{
			Body: &agentv1.TtsAudioEvent_Audio{Audio: &agentv1.TtsAudioChunk{
				DeliveryId: next.GetDeliveryId(), ChunkSeq: 1, Pcm: []byte{1, 0, 2, 0},
			}},
		})
		close(handled)
	}()

	select {
	case <-handled:
		// The egress worker is allowed to wait for the old physical player; the
		// Agent Runtime receive callback is not.
	case <-time.After(150 * time.Millisecond):
		t.Fatal("Agent Runtime receipt was blocked by preceding PCM playback")
	}
}

func TestPCMStreamControlFallbackFencesActiveDeliveryAcrossReconnect(t *testing.T) {
	cfg := testConfig()
	cfg.WebSocketResumeGrace = 500 * time.Millisecond
	srv, httpServer := newTestHTTPServerWithConfig(t, cfg)
	param := base64.StdEncoding.EncodeToString([]byte(
		`{"scene":"main","playback_feedback":true,"pcm_stream_playback":true}`))
	path := "/v1/interaction?param=" + url.QueryEscape(param)
	token := issueTokenForTest(t)
	first := dialRobotWSPath(t, httpServer.URL, token, path)
	connected := first.readJSON(t)
	expectAction(t, connected, "connected")
	sessionID, _ := connected["control_session_id"].(string)
	session := srv.sessionByID(sessionID)
	if session == nil {
		t.Fatal("expected active logical session")
	}

	interrupted := playbackFeedbackTestTTS("delivery-before-control-reconnect")
	session.recordAgentTTSPlan(interrupted)
	session.handleAgentTTSEvent(&agentv1.TtsAudioEvent{
		Body: &agentv1.TtsAudioEvent_Started{Started: &agentv1.TtsAudioStarted{
			DeliveryId: interrupted.GetDeliveryId(), UtteranceId: interrupted.GetUtteranceId(),
			OutputId: interrupted.GetOutputId(), SentenceSeq: interrupted.GetSentenceSeq(),
			AudioEpoch: interrupted.GetAudioEpoch(), Execution: interrupted.GetExecution(),
			Encoding: "PCM_S16LE", SampleRateHz: 24000, ChannelCount: 1,
		}},
	})
	session.handleAgentTTSEvent(&agentv1.TtsAudioEvent{
		Body: &agentv1.TtsAudioEvent_Audio{Audio: &agentv1.TtsAudioChunk{
			DeliveryId: interrupted.GetDeliveryId(), ChunkSeq: 1, Pcm: []byte{1, 0, 2, 0},
		}},
	})
	start := first.readJSON(t)
	expectAction(t, start, "pcm_stream")
	if start["event"] != "start" {
		t.Fatalf("unexpected first PCM frame: %+v", start)
	}
	first.readFrame(t)
	session.agentStateMu.Lock()
	session.agentRunID = interrupted.GetExecution().GetRunId()
	session.agentStateMu.Unlock()
	session.rememberDevConsoleRuntimeSnapshot("terminal", map[string]any{
		"kind": "terminal", "run_id": interrupted.GetExecution().GetRunId(), "status": "COMPLETED",
	})
	session.rememberDevConsoleRuntimeSnapshot("turn_settled", map[string]any{
		"kind": "turn_settled", "run_id": interrupted.GetExecution().GetRunId(), "status": "COMPLETED", "playback_terminals": 1,
	})
	first.close()
	eventually(t, func() bool { return session.controlConnection() == nil })
	// Runtime may continue producing while the control transport is inside its
	// resume grace. This write must wait for the ownership decision rather than
	// clearing the active stream as a permanent transport failure.
	session.handleAgentTTSEvent(&agentv1.TtsAudioEvent{
		Body: &agentv1.TtsAudioEvent_Audio{Audio: &agentv1.TtsAudioChunk{
			DeliveryId: interrupted.GetDeliveryId(), ChunkSeq: 2, Pcm: []byte{5, 0, 6, 0},
		}},
	})

	second := dialRobotWSPath(t, httpServer.URL, token, path)
	defer second.close()
	resumed := second.readJSON(t)
	expectAction(t, resumed, "connected")
	if resumed["resumed"] != true || resumed["control_session_id"] != sessionID {
		t.Fatalf("logical session was not resumed: %+v", resumed)
	}
	cancel := second.readJSON(t)
	expectAction(t, cancel, "pcm_stream")
	if cancel["event"] != "cancel" || cancel["stream_id"] != start["stream_id"] ||
		cancel["delivery_id"] != interrupted.GetDeliveryId() ||
		cancel["reason_code"] != "CONTROL_TRANSPORT_REPLACED" {
		t.Fatalf("replacement did not cancel the retired PCM stream: %+v", cancel)
	}
	terminal := second.readJSON(t)
	expectAction(t, terminal, "debug")
	terminalData, _ := terminal["data"].(map[string]any)
	if terminalData["kind"] != "terminal" || terminalData["run_id"] != interrupted.GetExecution().GetRunId() {
		t.Fatalf("replacement did not replay the current Run terminal: %+v", terminal)
	}
	settled := second.readJSON(t)
	expectAction(t, settled, "debug")
	settledData, _ := settled["data"].(map[string]any)
	if settledData["kind"] != "turn_settled" || settledData["run_id"] != interrupted.GetExecution().GetRunId() {
		t.Fatalf("replacement did not replay the current Run settlement: %+v", settled)
	}
	eventually(t, func() bool {
		session.agentStateMu.Lock()
		defer session.agentStateMu.Unlock()
		return session.activePCMStream == nil
	})

	next := proto.Clone(interrupted).(*agentv1.TtsText)
	next.Execution.RunId = "run-after-control-reconnect"
	next.DeliveryId = "delivery-after-control-reconnect"
	next.OutputId = "output-after-control-reconnect"
	session.recordAgentTTSPlan(next)
	session.handleAgentTTSEvent(&agentv1.TtsAudioEvent{
		Body: &agentv1.TtsAudioEvent_Started{Started: &agentv1.TtsAudioStarted{
			DeliveryId: next.GetDeliveryId(), UtteranceId: next.GetUtteranceId(),
			OutputId: next.GetOutputId(), SentenceSeq: next.GetSentenceSeq(),
			AudioEpoch: next.GetAudioEpoch(), Execution: next.GetExecution(),
			Encoding: "PCM_S16LE", SampleRateHz: 24000, ChannelCount: 1,
		}},
	})
	session.handleAgentTTSEvent(&agentv1.TtsAudioEvent{
		Body: &agentv1.TtsAudioEvent_Audio{Audio: &agentv1.TtsAudioChunk{
			DeliveryId: next.GetDeliveryId(), ChunkSeq: 1, Pcm: []byte{3, 0, 4, 0},
		}},
	})
	nextStart := second.readJSON(t)
	expectAction(t, nextStart, "pcm_stream")
	if nextStart["event"] != "start" || nextStart["delivery_id"] != next.GetDeliveryId() {
		t.Fatalf("new delivery did not start on replacement control: %+v", nextStart)
	}
	second.readFrame(t)
	session.handleAgentTTSEvent(&agentv1.TtsAudioEvent{
		Body: &agentv1.TtsAudioEvent_Terminal{Terminal: &agentv1.TtsAudioTerminal{
			DeliveryId: next.GetDeliveryId(), State: agentv1.TtsAudioTerminalState_TTS_AUDIO_COMPLETED,
			TotalChunks: 1,
		}},
	})
	nextEnd := second.readJSON(t)
	expectAction(t, nextEnd, "pcm_stream")
	if nextEnd["event"] != "end" || nextEnd["stream_id"] != nextStart["stream_id"] ||
		nextEnd["delivery_id"] != next.GetDeliveryId() {
		t.Fatalf("new delivery did not end on replacement control: %+v", nextEnd)
	}
}

func TestPCMStreamCapabilityDeliversAgentChunksDirectlyOverWebSocket(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	param := base64.StdEncoding.EncodeToString([]byte(
		`{"scene":"main","playback_feedback":true,"playback_feedback_control":true,"pcm_stream_playback":true,"pcm_stream_output_lane":true,"media_websocket":true}`))
	token := issueTokenForTest(t)
	client := dialRobotWSPath(t, httpServer.URL, token,
		"/v1/interaction?param="+url.QueryEscape(param))
	defer client.close()
	connected := client.readJSON(t)
	expectAction(t, connected, "connected")
	media := dialBoundMediaWS(t, httpServer.URL, token, connected, 1)
	defer media.close()

	session := srv.latestSession("tenant_dev", "device_dev")
	if session == nil {
		t.Fatal("expected active robot session")
	}
	if !session.useWebSocketPCMStream() {
		t.Fatal("PCM stream capability was not enabled")
	}

	tts := playbackFeedbackTestTTS("delivery-pcm-stream")
	tts.Text = "你好，这是随当前音频发送的中文滚动字幕。"
	tts.Lane = agentv1.OutputLane_OUTPUT_MAIN
	session.recordAgentTTSPlan(tts)
	session.handleAgentTTSEvent(&agentv1.TtsAudioEvent{
		Body: &agentv1.TtsAudioEvent_Started{Started: &agentv1.TtsAudioStarted{
			DeliveryId: tts.GetDeliveryId(), UtteranceId: tts.GetUtteranceId(),
			OutputId: tts.GetOutputId(), SentenceSeq: tts.GetSentenceSeq(),
			AudioEpoch: tts.GetAudioEpoch(), Execution: tts.GetExecution(),
			Encoding: "PCM_S16LE", SampleRateHz: 24000, ChannelCount: 1,
		}},
	})
	pcm := []byte{1, 0, 2, 0, 3, 0, 4, 0}
	session.handleAgentTTSEvent(&agentv1.TtsAudioEvent{
		Body: &agentv1.TtsAudioEvent_Audio{Audio: &agentv1.TtsAudioChunk{
			DeliveryId: tts.GetDeliveryId(), ChunkSeq: 1, Pcm: pcm,
		}},
	})

	start := media.readJSON(t)
	expectAction(t, start, "pcm_stream")
	if start["event"] != "start" || start["delivery_id"] != tts.GetDeliveryId() ||
		start["final_sentence"] != false || start["output_lane"] != float64(agentv1.OutputLane_OUTPUT_MAIN) {
		t.Fatalf("unexpected PCM start: %+v", start)
	}
	if start["caption_text"] != tts.Text {
		t.Fatalf("caption must belong to the admitted audio delivery: %+v", start)
	}
	format := start["format"].(map[string]any)
	if format["encoding"] != "PCM_S16LE" || format["sample_rate_hz"] != float64(24000) ||
		format["channel_count"] != float64(1) || format["bits_per_sample"] != float64(16) {
		t.Fatalf("unexpected PCM format: %+v", format)
	}
	opcode, payload := media.readFrame(t)
	mediaEpoch, generation, chunkSeq, framedPCM := decodeTestMediaPCMEnvelope(t, payload)
	if opcode != 2 || mediaEpoch != 1 || generation != tts.GetPlaybackGeneration() || chunkSeq != 1 || string(framedPCM) != string(pcm) {
		t.Fatalf("PCM frame opcode=%d epoch=%d generation=%d chunk=%d payload=%v, want %v", opcode, mediaEpoch, generation, chunkSeq, framedPCM, pcm)
	}
	finalMarker := proto.Clone(tts).(*agentv1.TtsText)
	finalMarker.Text = ""
	finalMarker.FinalSentence = true
	session.recordAgentTTSPlan(finalMarker)

	session.handleAgentTTSEvent(&agentv1.TtsAudioEvent{
		Body: &agentv1.TtsAudioEvent_Terminal{Terminal: &agentv1.TtsAudioTerminal{
			DeliveryId:  tts.GetDeliveryId(),
			State:       agentv1.TtsAudioTerminalState_TTS_AUDIO_COMPLETED,
			TotalChunks: 1,
		}},
	})
	end := media.readJSON(t)
	expectAction(t, end, "pcm_stream")
	if end["event"] != "end" || end["stream_id"] != start["stream_id"] ||
		end["delivery_id"] != tts.GetDeliveryId() || end["final_sentence"] != true {
		t.Fatalf("unexpected PCM end: %+v", end)
	}
	// EOS is authoritative: neither Media nor Control playback feedback is
	// required to release the logical output slot.
	session.agentStateMu.Lock()
	activeAfterMediaFeedback := session.activePCMStream
	session.agentStateMu.Unlock()
	if activeAfterMediaFeedback != nil {
		t.Fatalf("logical output slot retained after EOS: %+v", activeAfterMediaFeedback)
	}
}

func TestPCMStreamLongIdleStillPacesMediaEgress(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	param := base64.StdEncoding.EncodeToString([]byte(
		`{"scene":"main","playback_feedback":true,"pcm_stream_playback":true,"media_websocket":true}`))
	token := issueTokenForTest(t)
	control := dialRobotWSPath(t, httpServer.URL, token,
		"/v1/interaction?param="+url.QueryEscape(param))
	defer control.close()
	connected := control.readJSON(t)
	expectAction(t, connected, "connected")
	media := dialBoundMediaWS(t, httpServer.URL, token, connected, 1)
	defer media.close()

	session := srv.latestSession("tenant_dev", "device_dev")
	if session == nil {
		t.Fatal("expected active robot session")
	}
	tts := playbackFeedbackTestTTS("delivery-pacing-after-real-idle")
	tts.FinalSentence = true
	session.agentStateMu.Lock()
	session.pcmPacingAudioEpoch = tts.GetAudioEpoch()
	session.pcmPacingGeneration = tts.GetPlaybackGeneration()
	session.pcmPacingLedger = pcmStreamPacingLedger{
		updatedAt: time.Now().Add(-5 * time.Second), queuedAhead: 560 * time.Millisecond,
	}
	session.agentStateMu.Unlock()

	session.recordAgentTTSPlan(tts)
	session.handleAgentTTSEvent(&agentv1.TtsAudioEvent{
		Body: &agentv1.TtsAudioEvent_Started{Started: &agentv1.TtsAudioStarted{
			DeliveryId: tts.GetDeliveryId(), UtteranceId: tts.GetUtteranceId(),
			OutputId: tts.GetOutputId(), SentenceSeq: tts.GetSentenceSeq(),
			AudioEpoch: tts.GetAudioEpoch(), Execution: tts.GetExecution(),
			Encoding: "PCM_S16LE", SampleRateHz: 24000, ChannelCount: 1,
		}},
	})
	// One second of 24 kHz mono PCM becomes fifty 20 ms Media frames. At most
	// 480 ms may leave immediately; the remainder must take real wall time even
	// though this generation's prior delivery has been idle for five seconds.
	pcm := make([]byte, 24000*2)
	session.handleAgentTTSEvent(&agentv1.TtsAudioEvent{
		Body: &agentv1.TtsAudioEvent_Audio{Audio: &agentv1.TtsAudioChunk{
			DeliveryId: tts.GetDeliveryId(), ChunkSeq: 1, Pcm: pcm,
		}},
	})
	start := media.readJSON(t)
	expectAction(t, start, "pcm_stream")

	var firstFrameAt time.Time
	for wantSeq := uint64(1); wantSeq <= 50; wantSeq++ {
		opcode, payload := media.readFrame(t)
		_, generation, chunkSeq, framedPCM := decodeTestMediaPCMEnvelope(t, payload)
		if opcode != 2 || generation != tts.GetPlaybackGeneration() || chunkSeq != wantSeq || len(framedPCM) != 960 {
			t.Fatalf("frame %d opcode=%d generation=%d seq=%d bytes=%d", wantSeq, opcode, generation, chunkSeq, len(framedPCM))
		}
		if wantSeq == 1 {
			firstFrameAt = time.Now()
		}
	}
	if elapsed := time.Since(firstFrameAt); elapsed < 450*time.Millisecond {
		t.Fatalf("one second of PCM burst through Media in %s after a five-second idle gap", elapsed)
	}

	finalMarker := proto.Clone(tts).(*agentv1.TtsText)
	finalMarker.Text = ""
	finalMarker.FinalSentence = true
	session.recordAgentTTSPlan(finalMarker)
	session.handleAgentTTSEvent(&agentv1.TtsAudioEvent{
		Body: &agentv1.TtsAudioEvent_Terminal{Terminal: &agentv1.TtsAudioTerminal{
			DeliveryId: tts.GetDeliveryId(), State: agentv1.TtsAudioTerminalState_TTS_AUDIO_COMPLETED,
			TotalChunks: 1,
		}},
	})
	end := media.readJSON(t)
	expectAction(t, end, "pcm_stream")
	if end["event"] != "end" {
		t.Fatalf("unexpected PCM terminal: %+v", end)
	}
}

func TestPCMStreamQuickBridgeKeepsPhysicalPlayerOpenForMain(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	param := base64.StdEncoding.EncodeToString([]byte(
		`{"scene":"main","playback_feedback":true,"pcm_stream_playback":true,"pcm_stream_output_lane":true,"media_websocket":true}`))
	token := issueTokenForTest(t)
	control := dialRobotWSPath(t, httpServer.URL, token,
		"/v1/interaction?param="+url.QueryEscape(param))
	defer control.close()
	connected := control.readJSON(t)
	expectAction(t, connected, "connected")
	media := dialBoundMediaWS(t, httpServer.URL, token, connected, 1)
	defer media.close()

	session := srv.latestSession("tenant_dev", "device_dev")
	if session == nil {
		t.Fatal("expected active robot session")
	}
	tts := playbackFeedbackTestTTS("delivery-quick-bridge")
	tts.Lane = agentv1.OutputLane_OUTPUT_QUICK_BRIDGE
	tts.FinalSentence = true
	session.recordAgentTTSPlan(tts)
	session.handleAgentTTSEvent(&agentv1.TtsAudioEvent{
		Body: &agentv1.TtsAudioEvent_Started{Started: &agentv1.TtsAudioStarted{
			DeliveryId: tts.GetDeliveryId(), UtteranceId: tts.GetUtteranceId(),
			OutputId: tts.GetOutputId(), SentenceSeq: tts.GetSentenceSeq(),
			AudioEpoch: tts.GetAudioEpoch(), Execution: tts.GetExecution(),
			Encoding: "PCM_S16LE", SampleRateHz: 24000, ChannelCount: 1,
		}},
	})
	session.handleAgentTTSEvent(&agentv1.TtsAudioEvent{
		Body: &agentv1.TtsAudioEvent_Audio{Audio: &agentv1.TtsAudioChunk{
			DeliveryId: tts.GetDeliveryId(), ChunkSeq: 1, Pcm: []byte{1, 0, 2, 0},
		}},
	})

	start := media.readJSON(t)
	expectAction(t, start, "pcm_stream")
	if start["event"] != "start" || start["final_sentence"] != false {
		t.Fatalf("Quick bridge physically finalized at START: %+v", start)
	}
	media.readFrame(t)
	session.handleAgentTTSEvent(&agentv1.TtsAudioEvent{
		Body: &agentv1.TtsAudioEvent_Terminal{Terminal: &agentv1.TtsAudioTerminal{
			DeliveryId: tts.GetDeliveryId(), State: agentv1.TtsAudioTerminalState_TTS_AUDIO_COMPLETED,
			TotalChunks: 1,
		}},
	})
	end := media.readJSON(t)
	expectAction(t, end, "pcm_stream")
	if end["event"] != "end" || end["final_sentence"] != false {
		t.Fatalf("Quick bridge physically finalized at END: %+v", end)
	}

	main := playbackFeedbackTestTTS("delivery-main-continuation")
	main.Lane = agentv1.OutputLane_OUTPUT_MAIN
	main.FinalSentence = true
	session.recordAgentTTSPlan(main)
	session.handleAgentTTSEvent(&agentv1.TtsAudioEvent{
		Body: &agentv1.TtsAudioEvent_Started{Started: &agentv1.TtsAudioStarted{
			DeliveryId: main.GetDeliveryId(), UtteranceId: main.GetUtteranceId(),
			OutputId: main.GetOutputId(), SentenceSeq: main.GetSentenceSeq(),
			AudioEpoch: main.GetAudioEpoch(), Execution: main.GetExecution(),
			Encoding: "PCM_S16LE", SampleRateHz: 24000, ChannelCount: 1,
		}},
	})
	session.handleAgentTTSEvent(&agentv1.TtsAudioEvent{
		Body: &agentv1.TtsAudioEvent_Audio{Audio: &agentv1.TtsAudioChunk{
			DeliveryId: main.GetDeliveryId(), ChunkSeq: 1, Pcm: []byte{3, 0, 4, 0},
		}},
	})
	mainStart := media.readJSON(t)
	expectAction(t, mainStart, "pcm_stream")
	if mainStart["event"] != "start" || mainStart["final_sentence"] != true ||
		mainStart["playback_generation"] != start["playback_generation"] {
		t.Fatalf("Main did not continue the same physical generation: quick=%+v main=%+v", start, mainStart)
	}
	media.readFrame(t)
	session.handleAgentTTSEvent(&agentv1.TtsAudioEvent{
		Body: &agentv1.TtsAudioEvent_Terminal{Terminal: &agentv1.TtsAudioTerminal{
			DeliveryId: main.GetDeliveryId(), State: agentv1.TtsAudioTerminalState_TTS_AUDIO_COMPLETED,
			TotalChunks: 1,
		}},
	})
	mainEnd := media.readJSON(t)
	expectAction(t, mainEnd, "pcm_stream")
	if mainEnd["event"] != "end" || mainEnd["final_sentence"] != true {
		t.Fatalf("Main did not close the physical stream: %+v", mainEnd)
	}
}

func TestPCMStreamDoesNotReplayFailedRunAfterMediaReconnect(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	param := base64.StdEncoding.EncodeToString([]byte(
		`{"scene":"main","playback_feedback":true,"pcm_stream_playback":true,"media_websocket":true}`))
	token := issueTokenForTest(t)
	control := dialRobotWSPath(t, httpServer.URL, token,
		"/v1/interaction?param="+url.QueryEscape(param))
	defer control.close()
	connected := control.readJSON(t)
	expectAction(t, connected, "connected")

	session := srv.latestSession("tenant_dev", "device_dev")
	if session == nil {
		t.Fatal("expected active robot session")
	}
	tts := playbackFeedbackTestTTS("delivery-media-reconnect")
	session.recordAgentTTSPlan(tts)
	session.handleAgentTTSEvent(&agentv1.TtsAudioEvent{
		Body: &agentv1.TtsAudioEvent_Started{Started: &agentv1.TtsAudioStarted{
			DeliveryId: tts.GetDeliveryId(), UtteranceId: tts.GetUtteranceId(),
			OutputId: tts.GetOutputId(), SentenceSeq: tts.GetSentenceSeq(),
			AudioEpoch: tts.GetAudioEpoch(), Execution: tts.GetExecution(),
			Encoding: "PCM_S16LE", SampleRateHz: 24000, ChannelCount: 1,
		}},
	})
	pcm := []byte{1, 0, 2, 0, 3, 0, 4, 0}
	session.handleAgentTTSEvent(&agentv1.TtsAudioEvent{
		Body: &agentv1.TtsAudioEvent_Audio{Audio: &agentv1.TtsAudioChunk{
			DeliveryId: tts.GetDeliveryId(), ChunkSeq: 1, Pcm: pcm,
		}},
	})

	eventually(t, func() bool {
		session.agentStateMu.Lock()
		defer session.agentStateMu.Unlock()
		return session.outputFailedRuns[tts.GetExecution().GetRunId()] != "" &&
			len(session.pendingTTS) == 0
	})
	media := dialBoundMediaWS(t, httpServer.URL, token, connected, 1)
	defer media.close()
	late := proto.Clone(tts).(*agentv1.TtsText)
	late.DeliveryId = "delivery-late-from-failed-run"
	late.SentenceSeq++
	session.recordAgentTTSPlan(late)
	session.handleAgentTTSEvent(&agentv1.TtsAudioEvent{
		Body: &agentv1.TtsAudioEvent_Started{Started: &agentv1.TtsAudioStarted{
			DeliveryId: late.GetDeliveryId(), UtteranceId: late.GetUtteranceId(),
			OutputId: late.GetOutputId(), SentenceSeq: late.GetSentenceSeq(),
			AudioEpoch: late.GetAudioEpoch(), Execution: late.GetExecution(),
			Encoding: "PCM_S16LE", SampleRateHz: 24000, ChannelCount: 1,
		}},
	})
	session.handleAgentTTSEvent(&agentv1.TtsAudioEvent{
		Body: &agentv1.TtsAudioEvent_Audio{Audio: &agentv1.TtsAudioChunk{
			DeliveryId: late.GetDeliveryId(), ChunkSeq: 1, Pcm: pcm,
		}},
	})
	if err := media.conn.SetReadDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	_, err := media.reader.ReadByte()
	_ = media.conn.SetReadDeadline(time.Time{})
	var networkErr net.Error
	if !errors.As(err, &networkErr) || !networkErr.Timeout() {
		t.Fatalf("failed Run replayed data after Media reconnect: %v", err)
	}

	next := proto.Clone(tts).(*agentv1.TtsText)
	next.Execution.RunId = "run-after-media-recovery"
	next.DeliveryId = "delivery-after-media-recovery"
	next.OutputId = "output-after-media-recovery"
	next.FinalSentence = true
	session.recordAgentTTSPlan(next)
	session.handleAgentTTSEvent(&agentv1.TtsAudioEvent{
		Body: &agentv1.TtsAudioEvent_Started{Started: &agentv1.TtsAudioStarted{
			DeliveryId: next.GetDeliveryId(), UtteranceId: next.GetUtteranceId(),
			OutputId: next.GetOutputId(), SentenceSeq: next.GetSentenceSeq(),
			AudioEpoch: next.GetAudioEpoch(), Execution: next.GetExecution(),
			Encoding: "PCM_S16LE", SampleRateHz: 24000, ChannelCount: 1,
		}},
	})
	session.handleAgentTTSEvent(&agentv1.TtsAudioEvent{
		Body: &agentv1.TtsAudioEvent_Audio{Audio: &agentv1.TtsAudioChunk{
			DeliveryId: next.GetDeliveryId(), ChunkSeq: 1, Pcm: pcm,
		}},
	})
	start := media.readJSON(t)
	expectAction(t, start, "pcm_stream")
	if start["event"] != "start" || start["delivery_id"] != next.GetDeliveryId() {
		t.Fatalf("future Run did not use recovered Media: %+v", start)
	}
}

func TestPCMStreamPrewarmDoesNotReservePlaybackDelivery(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	param := base64.StdEncoding.EncodeToString([]byte(
		`{"scene":"main","playback_feedback":true,"pcm_stream_playback":true,"media_websocket":true}`))
	token := issueTokenForTest(t)
	control := dialRobotWSPath(t, httpServer.URL, token,
		"/v1/interaction?param="+url.QueryEscape(param))
	defer control.close()
	connected := control.readJSON(t)
	expectAction(t, connected, "connected")
	media := dialBoundMediaWS(t, httpServer.URL, token, connected, 1)
	defer media.close()

	session := srv.latestSession("tenant_dev", "device_dev")
	if session == nil {
		t.Fatal("expected active robot session")
	}
	session.prewarmDirectPCMPlayback("test_first_turn")
	prewarm := media.readJSON(t)
	expectAction(t, prewarm, "pcm_stream")
	if prewarm["event"] != "prewarm" {
		t.Fatalf("unexpected prewarm frame: %+v", prewarm)
	}
	if _, exists := prewarm["stream_id"]; exists {
		t.Fatalf("prewarm reserved a stream: %+v", prewarm)
	}
	if _, exists := prewarm["delivery_id"]; exists {
		t.Fatalf("prewarm reserved a delivery: %+v", prewarm)
	}
	format := prewarm["format"].(map[string]any)
	if format["sample_rate_hz"] != float64(24000) || format["channel_count"] != float64(1) {
		t.Fatalf("unexpected prewarm format: %+v", format)
	}
	session.agentStateMu.Lock()
	active := session.activePCMStream
	session.agentStateMu.Unlock()
	if active != nil {
		t.Fatalf("prewarm must not reserve active PCM state: %+v", active)
	}
}

func TestMediaDisconnectDoesNotCloseControlSession(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	param := base64.StdEncoding.EncodeToString([]byte(
		`{"scene":"main","type":"full_duplex","playback_feedback":true,"pcm_stream_playback":true,"media_websocket":true}`))
	token := issueTokenForTest(t)
	control := dialRobotWSPath(t, httpServer.URL, token,
		"/v1/interaction?param="+url.QueryEscape(param))
	defer control.close()
	connected := control.readJSON(t)
	expectAction(t, connected, "connected")
	media := dialBoundMediaWS(t, httpServer.URL, token, connected, 1)

	session := srv.latestSession("tenant_dev", "device_dev")
	if session == nil {
		t.Fatal("expected active control session")
	}
	session.agentStateMu.Lock()
	session.audioEpoch = 7
	session.captureActive = true
	session.audioAwaiting = true
	session.agentStateMu.Unlock()
	eventually(t, func() bool {
		session.mediaMu.RLock()
		defer session.mediaMu.RUnlock()
		return session.mediaConn != nil
	})

	media.close()
	eventually(t, func() bool {
		session.mediaMu.RLock()
		defer session.mediaMu.RUnlock()
		return session.mediaConn == nil
	})
	if srv.sessionByID(session.ID) != session {
		t.Fatal("media disconnect removed the control session")
	}
	select {
	case <-session.Context.Done():
		t.Fatal("media disconnect cancelled the control session")
	default:
	}
	eventually(t, func() bool {
		session.agentStateMu.Lock()
		defer session.agentStateMu.Unlock()
		return session.mediaCaptureSuspended && !session.captureActive &&
			!session.audioAwaiting && session.retiredAudioEpoch == 7
	})
	if err := control.conn.SetReadDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if _, err := control.reader.ReadByte(); err == nil {
		t.Fatal("continuous Media recovery unexpectedly sent a control frame; finish would terminate device capture")
	} else if timeout, ok := err.(net.Error); !ok || !timeout.Timeout() {
		t.Fatalf("control read after Media disconnect = %v, want timeout with no finish frame", err)
	}
	if err := control.conn.SetReadDeadline(time.Time{}); err != nil {
		t.Fatal(err)
	}
}

func TestMediaWriteFailureRetiresOnlyMediaAndPreservesControlSession(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	param := base64.StdEncoding.EncodeToString([]byte(
		`{"scene":"main","playback_feedback":true,"pcm_stream_playback":true,"media_websocket":true}`))
	token := issueTokenForTest(t)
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
		t.Fatal("expected active control session")
	}
	session.mediaMu.RLock()
	failedConn := session.mediaConn
	session.mediaMu.RUnlock()
	if failedConn == nil {
		t.Fatal("expected attached media transport")
	}

	session.invalidateMediaAfterWriteFailure(failedConn, errors.New("test write timeout"))
	eventually(t, func() bool {
		session.mediaMu.RLock()
		defer session.mediaMu.RUnlock()
		return session.mediaConn == nil
	})
	if srv.sessionByID(controlSessionID) != session {
		t.Fatal("media write failure replaced the control session")
	}
	select {
	case <-session.Context.Done():
		t.Fatal("media write failure cancelled the control session")
	default:
	}

	replacement := dialBoundMediaWS(t, httpServer.URL, token, connected, 2)
	defer replacement.close()
	if srv.sessionByID(controlSessionID) != session || session.currentMediaEpoch() != 2 {
		t.Fatalf("replacement Media did not preserve Session: session=%p current=%p epoch=%d",
			session, srv.sessionByID(controlSessionID), session.currentMediaEpoch())
	}
}

func TestStaleMediaWriteFailureCannotRetireReplacement(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	param := base64.StdEncoding.EncodeToString([]byte(
		`{"scene":"main","playback_feedback":true,"pcm_stream_playback":true,"media_websocket":true}`))
	token := issueTokenForTest(t)
	control := dialRobotWSPath(t, httpServer.URL, token,
		"/v1/interaction?param="+url.QueryEscape(param))
	defer control.close()
	connected := control.readJSON(t)
	expectAction(t, connected, "connected")
	first := dialBoundMediaWS(t, httpServer.URL, token, connected, 1)
	defer first.close()

	controlSessionID, _ := connected["control_session_id"].(string)
	session := srv.sessionByID(controlSessionID)
	if session == nil {
		t.Fatal("expected active control session")
	}
	session.mediaMu.RLock()
	staleConn := session.mediaConn
	session.mediaMu.RUnlock()

	second := dialBoundMediaWS(t, httpServer.URL, token, connected, 2)
	defer second.close()
	session.mediaMu.RLock()
	replacementConn := session.mediaConn
	session.mediaMu.RUnlock()
	if staleConn == nil || replacementConn == nil || staleConn == replacementConn {
		t.Fatal("expected distinct old and replacement Media transports")
	}

	session.invalidateMediaAfterWriteFailure(staleConn, errors.New("late old-epoch timeout"))
	session.mediaMu.RLock()
	current := session.mediaConn
	session.mediaMu.RUnlock()
	if current != replacementConn || session.currentMediaEpoch() != 2 {
		t.Fatal("stale Media failure retired the replacement transport")
	}
	if srv.sessionByID(controlSessionID) != session {
		t.Fatal("stale Media failure replaced the control session")
	}
}

func TestPlayerHealthTelemetryKeepsMediaTransportAttached(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	param := base64.StdEncoding.EncodeToString([]byte(
		`{"scene":"main","playback_feedback":true,"pcm_stream_playback":true,"media_websocket":true}`))
	token := issueTokenForTest(t)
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
		t.Fatal("expected active control session")
	}
	session.mediaMu.RLock()
	before := session.mediaConn
	session.mediaMu.RUnlock()
	if before == nil {
		t.Fatal("expected attached media transport")
	}

	media.writeText(t, fmt.Sprintf(
		`{"action":"player_health","control_session_id":%q,"media_epoch":1,"player_state":"recovering"}`,
		controlSessionID))
	eventually(t, func() bool {
		session.mediaMu.RLock()
		defer session.mediaMu.RUnlock()
		return session.mediaConn == before
	})
}

func TestMediaEpochHandoverDoesNotClosePriorTransport(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	param := base64.StdEncoding.EncodeToString([]byte(
		`{"scene":"main","playback_feedback":true,"pcm_stream_playback":true,"media_websocket":true}`))
	token := issueTokenForTest(t)
	control := dialRobotWSPath(t, httpServer.URL, token,
		"/v1/interaction?param="+url.QueryEscape(param))
	defer control.close()
	connected := control.readJSON(t)
	expectAction(t, connected, "connected")
	first := dialBoundMediaWS(t, httpServer.URL, token, connected, 1)
	defer first.close()
	second := dialBoundMediaWS(t, httpServer.URL, token, connected, 2)
	defer second.close()

	controlSessionID, _ := connected["control_session_id"].(string)
	session := srv.sessionByID(controlSessionID)
	if session == nil || session.currentMediaEpoch() != 2 {
		t.Fatalf("media handover did not advance epoch: session=%+v", session)
	}
	if err := first.conn.SetReadDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	_, err := first.reader.ReadByte()
	_ = first.conn.SetReadDeadline(time.Time{})
	var networkErr net.Error
	if !errors.As(err, &networkErr) || !networkErr.Timeout() {
		t.Fatalf("prior media transport was actively closed, read error = %v", err)
	}
}

func TestLegacyRobotKeepsURLPlayback(t *testing.T) {
	session := &Session{}
	if session.useWebSocketPCMStream() {
		t.Fatal("legacy robot without pcm_stream_playback must keep URL playback")
	}
	session.param.PCMStreamPlayback = true
	if session.useWebSocketPCMStream() {
		t.Fatal("PCM streaming without playback feedback cannot safely serialize playback")
	}
}

func TestFailedPCMStreamCompletionUsesCancel(t *testing.T) {
	tts := playbackFeedbackTestTTS("delivery-pcm-failed")
	pending := &pendingTTSAudio{
		plan: tts,
		started: &agentv1.TtsAudioStarted{
			DeliveryId: tts.GetDeliveryId(), SampleRateHz: 24000, ChannelCount: 1,
		},
		terminal: &agentv1.TtsAudioTerminal{
			DeliveryId: tts.GetDeliveryId(),
			State:      agentv1.TtsAudioTerminalState_TTS_AUDIO_FAILED,
			ReasonCode: "UPSTREAM_TTS_FAILED",
		},
		nextChunk:   1,
		pcmStreamID: "pcm-stream-failed",
	}
	activeDone := make(chan struct{})
	session := &Session{
		pendingTTS: map[string]*pendingTTSAudio{tts.GetDeliveryId(): pending},
		activePCMStream: &activePCMStream{
			pendingPCMStreamCancel: pendingPCMStreamCancel{
				streamID: pending.pcmStreamID, deliveryID: tts.GetDeliveryId(),
			},
			done: activeDone,
			tts:  tts,
		},
	}

	end, delivery := session.completePendingPCMStreamLocked(tts.GetDeliveryId(), pending)
	if end == nil || !end.cancel || end.reasonCode != "AGENT_TTS_DELIVERY_FAILED" {
		t.Fatalf("unexpected failed PCM completion: end=%+v", end)
	}
	if delivery == nil || delivery.ttsFailure != "AGENT_TTS_DELIVERY_FAILED" {
		t.Fatalf("unexpected failed PCM delivery: %+v", delivery)
	}
	if session.activePCMStream == nil || !session.activePCMStream.cancelling {
		t.Fatal("failed PCM stream was not held for an ordered cancel")
	}
	select {
	case <-activeDone:
		t.Fatal("failed PCM stream released before its cancel frame")
	default:
	}
}

func TestCancelledPendingPCMStreamCannotClaimReleasedPlaybackSlot(t *testing.T) {
	tts := playbackFeedbackTestTTS("delivery-pcm-cancelled")
	pending := &pendingTTSAudio{
		plan:        tts,
		pcmStreamID: "pcm-stream-cancelled",
	}
	write := &pendingPCMStreamWrite{
		tts:      tts,
		streamID: pending.pcmStreamID,
		pcm:      []byte{1, 0},
		start:    true,
		pending:  pending,
	}
	session := &Session{
		pendingTTS: map[string]*pendingTTSAudio{tts.GetDeliveryId(): pending},
		activePCMStream: &activePCMStream{
			pendingPCMStreamCancel: pendingPCMStreamCancel{
				streamID: "pcm-stream-active", deliveryID: "delivery-active",
			},
			done: make(chan struct{}),
		},
	}

	session.agentStateMu.Lock()
	cancelled := session.cancelAndClearPendingTTSLocked()
	session.clearActivePCMStreamLocked("delivery-active", "pcm-stream-active")
	session.agentStateMu.Unlock()

	if len(cancelled) != 1 || cancelled[0] != tts {
		t.Fatalf("unexpected cancelled plans: %+v", cancelled)
	}
	if session.reserveActivePCMStream(write) {
		t.Fatal("cancelled PCM stream claimed the released playback slot")
	}
	if session.activePCMStream != nil {
		t.Fatal("cancelled PCM stream became active")
	}
}

func TestStaleGenerationQueuedPCMStreamCannotClaimPlaybackSlot(t *testing.T) {
	tts := playbackFeedbackTestTTS("delivery-pcm-stale-generation")
	tts.Execution.RunId = "run-current"
	tts.AudioEpoch = 3
	tts.PlaybackGeneration = 4
	write := &pendingPCMStreamWrite{
		tts: tts, streamID: "pcm-stream-stale-generation", pcm: []byte{1, 0}, start: true,
		pending:    &pendingTTSAudio{plan: tts},
		ownerRunID: "run-current", ownerAudioEpoch: 3, ownerPlaybackGeneration: 4,
	}
	session := &Session{
		Context: context.Background(), agentRunID: "run-current", audioEpoch: 3,
		playbackGeneration: 5,
	}
	if session.reserveActivePCMStream(write) {
		t.Fatal("stale-generation PCM write claimed playback slot")
	}
	if session.activePCMStream != nil {
		t.Fatalf("stale-generation PCM write became active: %+v", session.activePCMStream)
	}
}

func TestCompletedRunKeepsSameGenerationPCMEligibleForEgress(t *testing.T) {
	tts := playbackFeedbackTestTTS("delivery-pcm-completed-run")
	tts.Execution.RunId = "run-completed"
	tts.AudioEpoch = 7
	tts.PlaybackGeneration = 11
	write := &pendingPCMStreamWrite{
		tts: tts, streamID: "pcm-stream-completed-run", pcm: []byte{1, 0}, start: true,
		pending:    &pendingTTSAudio{plan: tts},
		ownerRunID: "run-completed", ownerAudioEpoch: 7, ownerPlaybackGeneration: 11,
	}
	session := &Session{
		Context: context.Background(),
		// RunTerminal has already cleared the mutable producer ownership. The
		// accepted PCM still belongs to the current immutable playback fence.
		agentRunID: "", agentTerminalRunID: "run-completed", audioEpoch: 7,
		playbackGeneration: 11,
	}
	if !session.reserveActivePCMStream(write) {
		t.Fatal("completed Run incorrectly invalidated same-generation PCM")
	}
	if session.activePCMStream == nil || session.activePCMStream.deliveryID != tts.GetDeliveryId() {
		t.Fatalf("same-generation PCM did not claim playback slot: %+v", session.activePCMStream)
	}
}

func TestInterruptedRunRejectsLatePCMAfterMutableRunOwnershipClears(t *testing.T) {
	tts := playbackFeedbackTestTTS("delivery-pcm-late-interrupted-run")
	tts.Execution.RunId = "run-interrupted"
	tts.AudioEpoch = 9
	tts.PlaybackGeneration = 13
	write := &pendingPCMStreamWrite{
		tts: tts, streamID: "pcm-stream-late-interrupted-run", pcm: []byte{1, 0}, start: true,
		pending: &pendingTTSAudio{plan: tts}, ownerRunID: "run-interrupted",
		ownerAudioEpoch: 9, ownerPlaybackGeneration: 13,
	}
	session := &Session{
		Context: context.Background(), agentRunID: "", audioEpoch: 9,
		playbackGeneration: 13, playbackInterruptedRunID: "run-interrupted",
	}
	if session.reserveActivePCMStream(write) {
		t.Fatal("late PCM from interrupted Run claimed playback slot")
	}
	if session.activePCMStream != nil {
		t.Fatalf("late interrupted PCM became active: %+v", session.activePCMStream)
	}
}

func TestPCMTransportFailureFencesCurrentRunOnly(t *testing.T) {
	current := playbackFeedbackTestTTS("delivery-failed-current")
	current.Execution.RunId = "run-failed"
	current.AudioEpoch = 9
	current.PlaybackGeneration = 13
	nextSegment := proto.Clone(current).(*agentv1.TtsText)
	nextSegment.DeliveryId = "delivery-failed-next-segment"
	nextTurn := playbackFeedbackTestTTS("delivery-next-turn")
	nextTurn.Execution.RunId = "run-next"
	nextTurn.AudioEpoch = 10
	nextTurn.PlaybackGeneration = 14
	currentPending := &pendingTTSAudio{plan: current}
	nextSegmentPending := &pendingTTSAudio{plan: nextSegment}
	nextTurnPending := &pendingTTSAudio{plan: nextTurn}
	session := &Session{
		pendingTTS: map[string]*pendingTTSAudio{
			current.GetDeliveryId():     currentPending,
			nextSegment.GetDeliveryId(): nextSegmentPending,
			nextTurn.GetDeliveryId():    nextTurnPending,
		},
		playbackGenerationChanged: make(chan struct{}),
	}

	cancelled, deferred := session.fencePCMOutputRunLocked(current, currentPending, "ROBOT_PCM_STREAM_WRITE_FAILED")
	if deferred != nil {
		t.Fatalf("unexpected deferred terminal: %+v", deferred)
	}
	if session.playbackInterruptedRunID != "" {
		t.Fatalf("delivery-local failure marked the Run interrupted: %q", session.playbackInterruptedRunID)
	}
	if !currentPending.cancelled || !nextSegmentPending.cancelled || nextTurnPending.cancelled {
		t.Fatalf("unexpected cancellation fence: current=%v next_segment=%v next_turn=%v",
			currentPending.cancelled, nextSegmentPending.cancelled, nextTurnPending.cancelled)
	}
	if len(cancelled) != 1 || cancelled[0] != nextSegment {
		t.Fatalf("cancelled same-Run plans=%+v, want next segment", cancelled)
	}
	if len(session.pendingTTS) != 1 || session.pendingTTS[nextTurn.GetDeliveryId()] != nextTurnPending {
		t.Fatalf("Run fence did not preserve only the future Run: %+v", session.pendingTTS)
	}
	if session.outputFailedRuns[current.GetExecution().GetRunId()] == "" ||
		session.outputFailedDeliveries[current.GetDeliveryId()] == "" ||
		session.outputFailedDeliveries[nextSegment.GetDeliveryId()] == "" {
		t.Fatalf("failed output tombstones are incomplete: runs=%+v deliveries=%+v",
			session.outputFailedRuns, session.outputFailedDeliveries)
	}
	select {
	case <-session.playbackGenerationChanged:
		t.Fatal("delivery-local failure advanced the playback fence")
	default:
	}
}

func TestPCMDeliverySnapshotObservesLateTransportFailure(t *testing.T) {
	pending := &pendingTTSAudio{pcmStreamFailure: "ROBOT_PCM_STREAM_WRITE_FAILED"}
	delivery := &agentDelivery{pcmPending: pending}
	session := &Session{}

	session.reconcilePCMStreamDeliveryFailure(delivery)
	if delivery.ttsFailure != "ROBOT_PCM_STREAM_WRITE_FAILED" {
		t.Fatalf("delivery failure=%q, want late shared transport failure", delivery.ttsFailure)
	}
}

func TestPCMTransportFailureReleasesDeferredRunTerminal(t *testing.T) {
	tts := playbackFeedbackTestTTS("delivery-deferred-terminal")
	tts.Execution.RunId = "run-deferred-terminal"
	tts.AudioEpoch = 11
	tts.PlaybackGeneration = 15
	pending := &pendingTTSAudio{plan: tts}
	terminal := &agentv1.RunTerminal{
		RunId: "run-deferred-terminal", Status: agentv1.RunStatus_RUN_COMPLETED,
	}
	session := &Session{
		pendingTTS: map[string]*pendingTTSAudio{
			tts.GetDeliveryId(): pending,
		},
		deferredAgentTerminal:     terminal,
		playbackGenerationChanged: make(chan struct{}),
	}

	_, released := session.fencePCMOutputRunLocked(tts, pending, "ROBOT_MEDIA_DISCONNECTED")
	if released != terminal {
		t.Fatalf("released terminal=%p, want %p", released, terminal)
	}
	if session.deferredAgentTerminal != nil || len(session.pendingTTS) != 0 {
		t.Fatalf("failure fence left blocked terminal state: terminal=%+v pending=%d",
			session.deferredAgentTerminal, len(session.pendingTTS))
	}
}
