package httpapi

import (
	"context"
	"io"
	"testing"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
	"device-gateway/internal/observability"
	"device-gateway/internal/robot"
	"device-gateway/internal/voicecoord"
)

func TestCoordinatorKeepsLogicalOutputOpenAcrossSentenceDeliveries(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	session := newSession(
		context.Background(), server, server.config.Binding, nil,
		robot.InteractionParam{Type: "full_duplex"}, "http://gateway.test",
	)
	defer session.shutdown()

	const (
		audioEpoch = int64(21)
		turnID     = "turn-multi-sentence"
		runID      = "run-multi-sentence"
		outputID   = "output-shared"
	)
	if !session.coordinateTurnCollecting(audioEpoch, turnID) ||
		!session.coordinateTurnAdmitted(audioEpoch, turnID) {
		t.Fatal("failed to establish coordinator turn")
	}
	session.agentStateMu.Lock()
	session.audioEpoch = audioEpoch
	session.agentTurnAudioEpoch = audioEpoch
	session.agentTurnID = turnID
	session.agentRunID = runID
	session.agentStateMu.Unlock()

	first := &agentv1.TtsText{
		Text: "第一句", FinalSentence: false, AudioEpoch: audioEpoch,
		OutputId: outputID, SentenceSeq: 1, DeliveryId: "delivery-first",
		PlaybackGeneration: 1, Execution: &agentv1.ExecutionRef{RunId: runID},
	}
	if !session.coordinateOutputOpen(first) {
		t.Fatal("first segment was rejected")
	}
	session.coordinateOutputChunk(first, 1)
	session.coordinateOutputTerminal(first, false, "segment_eos_written")
	firstDone := session.coordinatorSnapshot()
	if firstDone.OutputID != outputID || firstDone.OutputState != voicecoord.OutputOpen ||
		firstDone.SegmentSeq != 1 || firstDone.SegmentState != voicecoord.SegmentClosed {
		t.Fatalf("first sentence closed the logical output: %+v", firstDone)
	}

	planClosed := session.dispatchCoordinator(voicecoord.Event{
		Kind: voicecoord.EventResponseTerminal, AudioEpoch: audioEpoch,
		TurnID: turnID, ResponseID: runID, Reason: "agent_done",
	})
	if !planClosed.Accepted || planClosed.State.ResponseState != voicecoord.ResponseStreaming {
		t.Fatalf("runtime terminal did not wait for final segment: %+v", planClosed)
	}

	second := &agentv1.TtsText{
		Text: "第二句", FinalSentence: true, AudioEpoch: audioEpoch,
		OutputId: outputID, SentenceSeq: 2, DeliveryId: "delivery-second",
		PlaybackGeneration: 1, Execution: &agentv1.ExecutionRef{RunId: runID},
	}
	if !session.coordinateOutputOpen(second) {
		t.Fatal("second segment was rejected")
	}
	secondOpen := session.coordinatorSnapshot()
	if secondOpen.OutputID != outputID || secondOpen.SegmentSeq != 2 ||
		secondOpen.SegmentState != voicecoord.SegmentOpen || secondOpen.ChunkSeq != 0 {
		t.Fatalf("second sentence did not continue the shared output: %+v", secondOpen)
	}
	session.coordinateOutputTerminal(second, false, "output_eos_written")
	completed := session.coordinatorSnapshot()
	if completed.OutputState != voicecoord.OutputClosed || completed.SegmentState != voicecoord.SegmentClosed ||
		completed.ResponseState != voicecoord.ResponseDone {
		t.Fatalf("final sentence did not close the shared output: %+v", completed)
	}
}

func TestCoordinatorRenewsResponseIdleDeadlineFromPCMProgress(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	session := newSession(
		context.Background(), server, server.config.Binding, nil,
		robot.InteractionParam{Type: "full_duplex"}, "http://gateway.test",
	)
	defer session.shutdown()

	const (
		audioEpoch = int64(23)
		turnID     = "turn-long-output"
		runID      = "run-long-output"
		outputID   = "output-long"
	)
	if !session.coordinateTurnCollecting(audioEpoch, turnID) ||
		!session.coordinateTurnAdmitted(audioEpoch, turnID) {
		t.Fatal("failed to establish coordinator turn")
	}
	turnDeadlineID := session.coordinatorSnapshot().TurnDeadline.ID
	session.agentStateMu.Lock()
	session.audioEpoch = audioEpoch
	session.agentTurnAudioEpoch = audioEpoch
	session.agentTurnID = turnID
	session.agentRunID = runID
	session.agentStateMu.Unlock()

	tts := &agentv1.TtsText{
		Text: "这是一段持续输出的长回复", AudioEpoch: audioEpoch,
		OutputId: outputID, SentenceSeq: 1, DeliveryId: "delivery-long",
		PlaybackGeneration: 1, Execution: &agentv1.ExecutionRef{RunId: runID},
	}
	if !session.coordinateOutputOpen(tts) {
		t.Fatal("long output was rejected")
	}
	opened := session.coordinatorSnapshot()
	if opened.TurnDeadline.ID != "" || opened.ResponseDeadline.ID == "" || opened.OutputDeadline.ID == "" {
		t.Fatalf("response/output watchdogs did not replace pre-response Turn deadline: %+v", opened)
	}
	if staleTurn := session.dispatchCoordinator(voicecoord.Event{
		Kind: voicecoord.EventDeadlineExpired, DeadlineID: turnDeadlineID,
	}); staleTurn.Accepted {
		t.Fatalf("old Turn deadline interrupted an active response: %+v", staleTurn.State)
	}

	// Move the Response deadline near expiry through the reducer, then verify
	// the production chunk path renews it instead of treating it as a total cap.
	nearExpiryID := "response-near-expiry"
	seed := session.dispatchCoordinator(voicecoord.Event{
		Kind: voicecoord.EventOutputChunkSent, AudioEpoch: audioEpoch,
		TurnID: turnID, ResponseID: runID, OutputID: outputID,
		OutputGeneration: 1, SegmentSeq: 1, ChunkSeq: 1,
		ResponseDeadlineID: nearExpiryID, ResponseDeadlineAt: time.Now().Add(time.Second),
	})
	if !seed.Accepted {
		t.Fatal("failed to seed near-expiry Response watchdog")
	}
	session.coordinateOutputChunk(tts, 2)
	renewed := session.coordinatorSnapshot()
	if renewed.ResponseDeadline.ID == "" || renewed.ResponseDeadline.ID == nearExpiryID ||
		time.Until(renewed.ResponseDeadline.At) < voiceResponseIdleDeadline/2 {
		t.Fatalf("PCM progress did not renew Response idle watchdog: %+v", renewed)
	}
	if stale := session.dispatchCoordinator(voicecoord.Event{
		Kind: voicecoord.EventDeadlineExpired, DeadlineID: nearExpiryID,
	}); stale.Accepted || stale.State.OutputState != voicecoord.OutputOpen {
		t.Fatalf("superseded Response timer stopped active PCM: %+v", stale)
	}
}

func TestCoordinatorDoesNotReopenFailedRunAfterMediaRecovery(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	session := newSession(
		context.Background(), server, server.config.Binding, nil,
		robot.InteractionParam{Type: "full_duplex"}, "http://gateway.test",
	)
	defer session.shutdown()

	const (
		audioEpoch = int64(22)
		turnID     = "turn-media-recovery"
		runID      = "run-media-recovery"
		outputID   = "output-media-recovery"
	)
	if !session.coordinateTurnCollecting(audioEpoch, turnID) ||
		!session.coordinateTurnAdmitted(audioEpoch, turnID) {
		t.Fatal("failed to establish coordinator turn")
	}
	session.agentStateMu.Lock()
	session.audioEpoch = audioEpoch
	session.agentTurnAudioEpoch = audioEpoch
	session.agentTurnID = turnID
	session.agentRunID = runID
	session.agentStateMu.Unlock()
	session.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventMediaConnected, LinkEpoch: 7})

	first := &agentv1.TtsText{
		Text: "断线时的句子", AudioEpoch: audioEpoch, OutputId: outputID,
		SentenceSeq: 1, DeliveryId: "delivery-failed", PlaybackGeneration: 1,
		Execution: &agentv1.ExecutionRef{RunId: runID},
	}
	if !session.coordinateOutputOpen(first) {
		t.Fatal("failed delivery was not opened")
	}
	session.dispatchCoordinator(voicecoord.Event{
		Kind: voicecoord.EventMediaDisconnected, LinkEpoch: 7, Reason: "peer_closed",
	})
	session.coordinateTurnTerminal(audioEpoch, turnID, "RUN_COMPLETED")
	planClosed := session.dispatchCoordinator(voicecoord.Event{
		Kind: voicecoord.EventResponseTerminal, AudioEpoch: audioEpoch,
		TurnID: turnID, ResponseID: runID, Reason: "RUN_COMPLETED",
	})
	if !planClosed.Accepted || planClosed.State.ResponseState != voicecoord.ResponseFailed ||
		!planClosed.State.ResponsePlanClosed {
		t.Fatalf("failed delivery did not preserve the closed response plan: %+v", planClosed.State)
	}

	second := &agentv1.TtsText{
		Text: "重连后继续的句子", FinalSentence: true, AudioEpoch: audioEpoch,
		OutputId: outputID, SentenceSeq: 2, DeliveryId: "delivery-recovered",
		PlaybackGeneration: 1, Execution: &agentv1.ExecutionRef{RunId: runID},
	}
	if session.coordinateOutputOpen(second) {
		t.Fatal("terminal failed Run reopened after Media recovery")
	}
	unchanged := session.coordinatorSnapshot()
	if unchanged.OutputState != voicecoord.OutputFailedToSend ||
		unchanged.ResponseState != voicecoord.ResponseFailed || !unchanged.ResponsePlanClosed {
		t.Fatalf("failed response ownership changed after late TTS: %+v", unchanged)
	}
}

func TestRuntimeTerminalClosesTurnBeforeDeferredTTSEgress(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	session := newSession(
		context.Background(), server, server.config.Binding, nil,
		robot.InteractionParam{Type: "full_duplex"}, "http://gateway.test",
	)
	defer session.shutdown()

	const (
		audioEpoch = int64(9)
		turnID     = "turn-terminal-before-egress"
		runID      = "run-terminal-before-egress"
		deliveryID = "delivery-still-egressing"
	)
	if !session.coordinateTurnCollecting(audioEpoch, turnID) ||
		!session.coordinateTurnAdmitted(audioEpoch, turnID) {
		t.Fatal("failed to establish coordinator turn")
	}
	created := session.dispatchCoordinator(voicecoord.Event{
		Kind: voicecoord.EventResponseCreating, AudioEpoch: audioEpoch,
		TurnID: turnID, ResponseID: runID,
	})
	if !created.Accepted {
		t.Fatal("failed to establish coordinator response")
	}
	streaming := session.dispatchCoordinator(voicecoord.Event{
		Kind: voicecoord.EventResponseStreaming, AudioEpoch: audioEpoch,
		TurnID: turnID, ResponseID: runID,
	})
	if !streaming.Accepted {
		t.Fatal("failed to stream coordinator response")
	}

	session.agentStateMu.Lock()
	session.audioEpoch = audioEpoch
	session.agentTurnAudioEpoch = audioEpoch
	session.agentTurnID = turnID
	session.agentTurnAdmitted = true
	session.agentRunID = runID
	session.agentGeneration = 3
	session.pendingTTS[deliveryID] = &pendingTTSAudio{plan: &agentv1.TtsText{
		DeliveryId: deliveryID,
		Execution:  &agentv1.ExecutionRef{RunId: runID, Generation: 3},
	}}
	session.agentStateMu.Unlock()

	session.handleAgentEvent(&agentv1.AgentRuntimeEvent{
		Body: &agentv1.AgentRuntimeEvent_Terminal{Terminal: &agentv1.RunTerminal{
			RunId: runID, TurnId: "agent-side-turn", Status: agentv1.RunStatus_RUN_COMPLETED,
			Execution: &agentv1.ExecutionRef{RunId: runID, Generation: 3},
		}},
	})

	snapshot := session.coordinatorSnapshot()
	if snapshot.TurnID != turnID || snapshot.TurnState != voicecoord.WorkTerminal {
		t.Fatalf("Agent terminal remained blocked behind TTS egress: %+v", snapshot)
	}
	if snapshot.ResponseID != runID || snapshot.ResponseState != voicecoord.ResponseStreaming {
		t.Fatalf("Response drain did not remain independent from Turn terminal: %+v", snapshot)
	}
	session.agentStateMu.Lock()
	deferred := session.deferredAgentTerminal
	session.agentStateMu.Unlock()
	if deferred == nil || deferred.GetRunId() != runID {
		t.Fatal("test did not keep the physical TTS egress pending")
	}

	if !session.coordinateTurnCollecting(audioEpoch, "turn-next") {
		t.Fatal("next Turn waited for deferred TTS or RunCancelled acknowledgement")
	}
}

func TestNewTurnRecoversStaleRunningCoordinatorProjection(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	session := newSession(
		context.Background(), server, server.config.Binding, nil,
		robot.InteractionParam{Type: "full_duplex"}, "http://gateway.test",
	)
	defer session.shutdown()

	const audioEpoch = int64(17)
	if !session.coordinateTurnCollecting(audioEpoch, "turn-stale") ||
		!session.coordinateTurnAdmitted(audioEpoch, "turn-stale") {
		t.Fatal("failed to establish stale running turn")
	}
	created := session.dispatchCoordinator(voicecoord.Event{
		Kind: voicecoord.EventResponseCreating, AudioEpoch: audioEpoch,
		TurnID: "turn-stale", ResponseID: "run-stale",
	})
	if !created.Accepted {
		t.Fatal("failed to establish stale response")
	}
	session.dispatchCoordinator(voicecoord.Event{
		Kind: voicecoord.EventResponseStreaming, AudioEpoch: audioEpoch,
		TurnID: "turn-stale", ResponseID: "run-stale",
	})
	session.dispatchCoordinator(voicecoord.Event{
		Kind: voicecoord.EventOutputOpened, AudioEpoch: audioEpoch,
		TurnID: "turn-stale", ResponseID: "run-stale", OutputID: "output-stale",
		OutputGeneration: 1, SegmentSeq: 1,
	})

	if !session.coordinateTurnCollecting(audioEpoch, "turn-new") {
		t.Fatal("new Turn remained blocked behind stale running projection")
	}
	snapshot := session.coordinatorSnapshot()
	if snapshot.TurnID != "turn-new" || snapshot.TurnState != voicecoord.WorkCollecting ||
		snapshot.ResponseState != voicecoord.ResponseNone || snapshot.OutputState != voicecoord.OutputNone ||
		snapshot.OutputGeneration != 2 {
		t.Fatalf("stale projection did not converge before new Turn: %+v", snapshot)
	}
	if session.coordinateTurnTerminal(audioEpoch, "turn-stale", "late_terminal") {
		t.Fatal("late terminal from stale Turn mutated the new Turn")
	}
	if after := session.coordinatorSnapshot(); after.TurnID != "turn-new" || after.TurnState != voicecoord.WorkCollecting {
		t.Fatalf("late stale terminal damaged new Turn: %+v", after)
	}
}

func TestFirstLocalInterruptAdvancesFromCoordinatorGeneration(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	session := newSession(
		context.Background(), server, server.config.Binding, nil,
		robot.InteractionParam{Type: "full_duplex"}, "http://gateway.test",
	)
	defer session.shutdown()

	if !session.coordinateTurnCollecting(1, "turn-old") ||
		!session.coordinateTurnAdmitted(1, "turn-old") {
		t.Fatal("failed to establish active turn")
	}
	if got := session.coordinatorSnapshot().OutputGeneration; got != 1 {
		t.Fatalf("initial Coordinator generation = %d, want 1", got)
	}

	generation, _, _ := session.advanceLocalPlaybackGeneration("test_interrupt")
	if generation != 2 {
		t.Fatalf("first local interrupt generation = %d, want 2", generation)
	}
	snapshot := session.coordinatorSnapshot()
	if snapshot.OutputGeneration != 2 || snapshot.TurnState != voicecoord.WorkTerminal {
		t.Fatalf("first interrupt did not fence active work: %+v", snapshot)
	}
}

func TestAuthenticatedNewTurnInterruptDoesNotTerminateNewCollectingTurn(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	session := newSession(
		context.Background(), server, server.config.Binding, nil,
		robot.InteractionParam{Type: "full_duplex"}, "http://gateway.test",
	)
	defer session.shutdown()

	const audioEpoch = int64(12)
	if !session.coordinateTurnCollecting(audioEpoch, "turn-old") ||
		!session.coordinateTurnAdmitted(audioEpoch, "turn-old") ||
		!session.coordinateTurnTerminal(audioEpoch, "turn-old", "RUN_COMPLETED") ||
		!session.coordinateTurnCollecting(audioEpoch, "turn-new") {
		t.Fatal("failed to establish superseding collecting turn")
	}
	session.agentStateMu.Lock()
	session.audioEpoch = audioEpoch
	session.agentTurnAudioEpoch = audioEpoch
	session.agentTurnID = "turn-new"
	session.agentStateMu.Unlock()

	session.handlePlaybackInterrupt(&agentv1.PlaybackInterrupt{
		InterruptId:             "interrupt-new-turn",
		PlaybackGeneration:      2,
		ReasonCode:              "AUTHENTICATED_NEW_VOICE_TURN",
		SupersedingClientTurnId: "turn-new",
	})
	if snapshot := session.coordinatorSnapshot(); snapshot.TurnID != "turn-new" || snapshot.TurnState != voicecoord.WorkCollecting ||
		snapshot.OutputGeneration != 2 {
		t.Fatalf("playback interrupt damaged superseding turn: %+v", snapshot)
	}

	session.handleAgentEvent(&agentv1.AgentRuntimeEvent{
		Body: &agentv1.AgentRuntimeEvent_TurnAccepted{TurnAccepted: &agentv1.StartTurnAccepted{
			ClientTurnId: "turn-new", RunId: "run-new",
			Execution: &agentv1.ExecutionRef{RunId: "run-new", Generation: 1},
		}},
	})
	if snapshot := session.coordinatorSnapshot(); snapshot.TurnID != "turn-new" || snapshot.TurnState != voicecoord.WorkRunning {
		t.Fatalf("superseding turn was not admitted after interrupt: %+v", snapshot)
	}
}

func TestAgentTTSReadyRebasesPlaybackAndDropsPreviousRuntimeCallbacks(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	session := newSession(
		context.Background(), server, server.config.Binding, nil,
		robot.InteractionParam{Type: "full_duplex"}, "http://gateway.test",
	)
	defer session.shutdown()

	session.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventRuntimeConnecting, LinkEpoch: 1})
	session.handleAgentTTSEventForRuntime(1, &agentv1.TtsAudioEvent{
		Body: &agentv1.TtsAudioEvent_Ready{Ready: &agentv1.TtsAudioReady{PlaybackGeneration: 6}},
	})
	session.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventRuntimeConnected, LinkEpoch: 1})
	session.agentStateMu.Lock()
	session.pendingTTS["old-delivery"] = &pendingTTSAudio{plan: &agentv1.TtsText{
		DeliveryId: "old-delivery", PlaybackGeneration: 6,
		Execution: &agentv1.ExecutionRef{RunId: "old-run", Generation: 1},
	}}
	session.agentStateMu.Unlock()

	session.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventRuntimeDisconnected, LinkEpoch: 1, Reason: "restart"})
	session.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventRuntimeConnecting, LinkEpoch: 2})
	session.handleAgentTTSEventForRuntime(2, &agentv1.TtsAudioEvent{
		Body: &agentv1.TtsAudioEvent_Ready{Ready: &agentv1.TtsAudioReady{PlaybackGeneration: 1}},
	})

	snapshot := session.coordinatorSnapshot()
	session.agentStateMu.Lock()
	legacyGeneration := session.playbackGeneration
	pendingCount := len(session.pendingTTS)
	session.agentStateMu.Unlock()
	if snapshot.PlaybackEpoch != 2 || snapshot.OutputGeneration != 1 || legacyGeneration != 1 || pendingCount != 0 {
		t.Fatalf("fresh TTS epoch did not replace old playback: snapshot=%+v legacy=%d pending=%d",
			snapshot, legacyGeneration, pendingCount)
	}

	// The old stream can still drain a buffered callback while closing. Its
	// runtime epoch must fence it before it can recreate pending TTS state.
	session.handleAgentTTSEventForRuntime(1, &agentv1.TtsAudioEvent{
		Body: &agentv1.TtsAudioEvent_Started{Started: &agentv1.TtsAudioStarted{DeliveryId: "late-old"}},
	})
	session.agentStateMu.Lock()
	_, lateAccepted := session.pendingTTS["late-old"]
	session.agentStateMu.Unlock()
	if lateAccepted {
		t.Fatal("callback from replaced Runtime epoch mutated current TTS state")
	}
}

func TestAuthoritativePlaybackInterruptRealignsSpeculativeLocalGeneration(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	session := newSession(
		context.Background(), server, server.config.Binding, nil,
		robot.InteractionParam{Type: "full_duplex"}, "http://gateway.test",
	)
	defer session.shutdown()

	session.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventRuntimeConnecting, LinkEpoch: 1})
	session.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventRuntimeConnected, LinkEpoch: 1})
	if !session.coordinateTurnCollecting(20, "turn-new") {
		t.Fatal("failed to establish collecting turn")
	}
	session.coordinateInterruptPreservingTurn(7, "local_barge_in", "turn-new")
	session.agentStateMu.Lock()
	session.audioEpoch = 20
	session.agentTurnAudioEpoch = 20
	session.agentTurnID = "turn-new"
	session.playbackGeneration = 7
	session.playbackGenerationSeen = 7
	session.playbackLocalInterruptPending = true
	session.agentStateMu.Unlock()

	session.handlePlaybackInterrupt(&agentv1.PlaybackInterrupt{
		InterruptId: "agent-authoritative", PlaybackGeneration: 2,
		ReasonCode: "AUTHENTICATED_NEW_VOICE_TURN", SupersedingClientTurnId: "turn-new",
	})
	snapshot := session.coordinatorSnapshot()
	session.agentStateMu.Lock()
	legacyGeneration := session.playbackGeneration
	localPending := session.playbackLocalInterruptPending
	session.agentStateMu.Unlock()
	if snapshot.OutputGeneration != 2 || legacyGeneration != 2 || localPending ||
		snapshot.TurnID != "turn-new" || snapshot.TurnState != voicecoord.WorkCollecting {
		t.Fatalf("Agent fence did not realign local generation: snapshot=%+v legacy=%d pending=%t",
			snapshot, legacyGeneration, localPending)
	}
}

func TestLateRunStateCannotReplaceCurrentRunProjection(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	session := &Session{
		Context: context.Background(), server: server, ID: "run-state-fence",
		agentRunID: "run-current", agentGeneration: 7,
	}

	session.handleAgentEvent(&agentv1.AgentRuntimeEvent{
		Body: &agentv1.AgentRuntimeEvent_RunState{RunState: &agentv1.RunState{
			RunId: "run-old", Status: agentv1.RunStatus_RUN_RUNNING,
			Execution: &agentv1.ExecutionRef{RunId: "run-old", Generation: 6},
		}},
	})
	session.agentStateMu.Lock()
	runID, generation := session.agentRunID, session.agentGeneration
	session.agentStateMu.Unlock()
	if runID != "run-current" || generation != 7 {
		t.Fatalf("late RunState replaced current projection: run=%q generation=%d", runID, generation)
	}
}

func TestOutputDeadlineDoesNotClearLiveTurnProjection(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	session := newSession(
		context.Background(), server, server.config.Binding, nil,
		robot.InteractionParam{Type: "full_duplex"}, "http://gateway.test",
	)
	defer session.shutdown()

	const (
		audioEpoch = int64(15)
		turnID     = "turn-output-timeout"
		runID      = "run-output-timeout"
		outputID   = "output-timeout"
		deadlineID = "output-deadline"
	)
	if !session.coordinateTurnCollecting(audioEpoch, turnID) ||
		!session.coordinateTurnAdmitted(audioEpoch, turnID) {
		t.Fatal("failed to establish live turn")
	}
	session.dispatchCoordinator(voicecoord.Event{
		Kind: voicecoord.EventResponseCreating, AudioEpoch: audioEpoch,
		TurnID: turnID, ResponseID: runID,
	})
	session.dispatchCoordinator(voicecoord.Event{
		Kind: voicecoord.EventResponseStreaming, AudioEpoch: audioEpoch,
		TurnID: turnID, ResponseID: runID,
	})
	session.dispatchCoordinator(voicecoord.Event{
		Kind: voicecoord.EventOutputOpened, AudioEpoch: audioEpoch,
		TurnID: turnID, ResponseID: runID, OutputID: outputID,
		OutputGeneration: 1, SegmentSeq: 1, DeadlineID: deadlineID, DeadlineAt: time.Now().Add(time.Hour),
	})
	session.agentStateMu.Lock()
	session.audioEpoch = audioEpoch
	session.agentTurnAudioEpoch = audioEpoch
	session.agentTurnID = turnID
	session.agentRunID = runID
	session.agentGeneration = 4
	session.captureActive = true
	session.audioAwaiting = true
	session.agentStateMu.Unlock()

	result := session.dispatchCoordinator(voicecoord.Event{
		Kind: voicecoord.EventDeadlineExpired, DeadlineID: deadlineID,
	})
	if !result.Accepted {
		t.Fatal("output deadline was not accepted")
	}
	session.convergeExpiredCoordinatorWork(voicecoord.Effect{
		Kind: voicecoord.EffectScheduleDeadline, TurnID: turnID,
		ResponseID: runID, OutputID: outputID, DeadlineID: deadlineID,
		OutputGeneration: 1,
	}, result.State)

	snapshot := session.coordinatorSnapshot()
	if snapshot.TurnState != voicecoord.WorkRunning || snapshot.OutputState != voicecoord.OutputFailedToSend {
		t.Fatalf("output deadline escalated into Turn terminal: %+v", snapshot)
	}
	session.agentStateMu.Lock()
	legacyTurnID, captureActive, awaiting := session.agentTurnID, session.captureActive, session.audioAwaiting
	session.agentStateMu.Unlock()
	if legacyTurnID != turnID || !captureActive || !awaiting {
		t.Fatalf("output deadline cleared live compatibility projection: turn=%q capture=%v awaiting=%v",
			legacyTurnID, captureActive, awaiting)
	}
}
