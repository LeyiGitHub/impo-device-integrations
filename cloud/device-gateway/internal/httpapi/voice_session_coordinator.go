package httpapi

import (
	"context"
	"strings"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
	"device-gateway/internal/voicecoord"
)

const (
	voiceTurnDeadline         = 45 * time.Second
	voiceResponseIdleDeadline = 45 * time.Second
	voiceOutputDeadline       = 15 * time.Second
)

func (s *Session) runCoordinatorEffect(ctx context.Context, effect voicecoord.Effect, _ func(voicecoord.Event)) {
	if s == nil || effect.Kind != voicecoord.EffectScheduleDeadline ||
		effect.DeadlineID == "" || effect.DeadlineAt.IsZero() {
		return
	}
	timer := time.NewTimer(time.Until(effect.DeadlineAt))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return
	case <-timer.C:
	}
	result := s.dispatchCoordinator(voicecoord.Event{
		Kind: voicecoord.EventDeadlineExpired, DeadlineID: effect.DeadlineID,
	})
	if !result.Accepted {
		return
	}
	s.convergeExpiredCoordinatorWork(effect, result.State)
}

// convergeExpiredCoordinatorWork applies the deadline to real resources after
// the Actor has atomically fenced the logical work. It never waits for Run
// cancelled, device playback or UI feedback, and it never closes a Link.
func (s *Session) convergeExpiredCoordinatorWork(effect voicecoord.Effect, snapshot voicecoord.Snapshot) {
	if s == nil || snapshot.SessionState != voicecoord.SessionActive {
		return
	}
	reason := "COORDINATOR_DEADLINE_EXPIRED"
	turnDeadline := effect.TurnID != "" && effect.ResponseID == "" && effect.OutputID == ""
	responseDeadline := effect.ResponseID != "" && effect.OutputID == ""
	runtime := s.voiceAgentSession()
	s.agentStateMu.Lock()
	currentTurnID := strings.TrimSpace(s.agentTurnID)
	currentRunID := strings.TrimSpace(s.agentRunID)
	runGeneration := s.agentGeneration
	if effect.TurnID != "" && currentTurnID != "" && effect.TurnID != currentTurnID {
		s.agentStateMu.Unlock()
		return
	}
	if effect.ResponseID != "" && currentRunID != "" && effect.ResponseID != currentRunID {
		s.agentStateMu.Unlock()
		return
	}
	if turnDeadline && currentRunID != "" {
		s.agentTerminalRunID = currentRunID
		s.deferredAgentTerminal = nil
	}
	s.agentStateMu.Unlock()

	preserveTurnID := ""
	if !turnDeadline {
		preserveTurnID = snapshot.TurnID
	}
	generation, cancelled, pcmCancels := s.advanceLocalPlaybackGenerationPreservingTurn(reason, preserveTurnID)
	if generation > 0 {
		_ = s.sendUrgentPlaybackStop(generation, reason)
	}
	s.deliverPendingPCMStreamCancels(pcmCancels)
	for _, tts := range cancelled {
		s.sendAgentPlayback(tts, agentv1.PlaybackState_PLAYBACK_CANCELLED, reason)
	}
	if runtime != nil && currentRunID != "" && runGeneration > 0 && (turnDeadline || responseDeadline) {
		go s.cancelAgentRun(runtime, currentRunID, runGeneration, reason)
	}
	if s.server != nil {
		s.server.warn(s.Context, "device_gateway.voice_coordinator.deadline_converged", s.ID, map[string]any{
			"deadline_id": effect.DeadlineID, "turn_id": effect.TurnID,
			"response_id": effect.ResponseID, "output_id": effect.OutputID,
			"output_generation": generation, "cancelled_tts": len(cancelled),
			"cancelled_pcm_streams": len(pcmCancels),
		})
	}
	// Only the Turn deadline owns capture/legacy Turn convergence. Output and
	// Response deadlines fail their own bounded work and may cancel producers,
	// but must not clear compatibility fields while the Actor still owns a live
	// Turn; doing so recreates the split-brain admission race.
	if turnDeadline {
		s.finishOrRearmAgentAudio("coordinator_deadline_expired")
	}
}

// coordinateTurnCollecting is the admission fence for every external
// StartVoiceTurn side effect. A false result means the caller must not update
// the compatibility projection or contact Agent Runtime.
func (s *Session) coordinateTurnCollecting(audioEpoch int64, turnID string) bool {
	if s == nil {
		return false
	}
	// Unit-test and non-voice compatibility sessions can be constructed without
	// a Coordinator. Production voice sessions always install one in newSession.
	if s.coordinator == nil {
		return true
	}
	if audioEpoch <= 0 || strings.TrimSpace(turnID) == "" {
		return false
	}
	snapshot := s.coordinatorSnapshot()
	if audioEpoch > snapshot.AudioEpoch {
		started := s.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventAudioStarted, AudioEpoch: audioEpoch})
		if !started.Accepted || started.State.AudioEpoch != audioEpoch ||
			started.State.TurnState != voicecoord.WorkNone {
			return false
		}
	}
	collected := s.dispatchCoordinator(voicecoord.Event{
		Kind: voicecoord.EventTurnCollecting, AudioEpoch: audioEpoch, TurnID: turnID,
		DeadlineID: newID("turn_deadline"), DeadlineAt: time.Now().Add(voiceTurnDeadline),
	})
	if !collected.Accepted {
		// The compatibility projection may already have observed a correlated
		// RunTerminal while the Coordinator is still carrying the old Turn. This
		// must never strand a newly admitted ASR final. Atomically fence the stale
		// work with a new Output generation, then retry the exact Turn once.
		stale := collected.State
		if stale.SessionState != voicecoord.SessionActive || stale.AudioEpoch != audioEpoch ||
			stale.TurnID == "" || stale.TurnID == strings.TrimSpace(turnID) ||
			stale.TurnState == voicecoord.WorkNone || stale.TurnState == voicecoord.WorkTerminal ||
			stale.OutputGeneration == ^uint64(0) {
			return false
		}
		recovered := s.dispatchCoordinator(voicecoord.Event{
			Kind: voicecoord.EventInterrupt, OutputGeneration: stale.OutputGeneration + 1,
			Reason: "STALE_TURN_SUPERSEDED_BY_NEW_INPUT",
		})
		if !recovered.Accepted || recovered.State.TurnState != voicecoord.WorkTerminal {
			return false
		}
		if s.server != nil {
			s.server.warn(s.Context, "device_gateway.voice_coordinator.stale_turn_recovered", s.ID, map[string]any{
				"stale_turn_id": stale.TurnID, "new_turn_id": strings.TrimSpace(turnID),
				"audio_epoch": audioEpoch, "output_generation": recovered.State.OutputGeneration,
			})
		}
		collected = s.dispatchCoordinator(voicecoord.Event{
			Kind: voicecoord.EventTurnCollecting, AudioEpoch: audioEpoch, TurnID: turnID,
			DeadlineID: newID("turn_deadline"), DeadlineAt: time.Now().Add(voiceTurnDeadline),
		})
	}
	return collected.Accepted && collected.State.AudioEpoch == audioEpoch &&
		collected.State.TurnID == strings.TrimSpace(turnID) &&
		collected.State.TurnState == voicecoord.WorkCollecting
}

func (s *Session) coordinateTurnAdmitted(audioEpoch int64, turnID string) bool {
	if s == nil {
		return false
	}
	if s.coordinator == nil {
		return true
	}
	snapshot := s.coordinatorSnapshot()
	if snapshot.AudioEpoch == audioEpoch && snapshot.TurnID == strings.TrimSpace(turnID) {
		switch snapshot.TurnState {
		case voicecoord.WorkRunning:
			return true
		case voicecoord.WorkAdmitted:
			running := s.dispatchCoordinator(voicecoord.Event{
				Kind: voicecoord.EventTurnRunning, AudioEpoch: audioEpoch, TurnID: turnID,
			})
			return running.Accepted && running.State.AudioEpoch == audioEpoch &&
				running.State.TurnID == strings.TrimSpace(turnID) &&
				running.State.TurnState == voicecoord.WorkRunning
		}
	}
	admitted := s.dispatchCoordinator(voicecoord.Event{
		Kind: voicecoord.EventTurnAdmitted, AudioEpoch: audioEpoch, TurnID: turnID,
	})
	if !admitted.Accepted {
		return false
	}
	running := s.dispatchCoordinator(voicecoord.Event{
		Kind: voicecoord.EventTurnRunning, AudioEpoch: audioEpoch, TurnID: turnID,
	})
	return running.Accepted && running.State.AudioEpoch == audioEpoch &&
		running.State.TurnID == strings.TrimSpace(turnID) &&
		running.State.TurnState == voicecoord.WorkRunning
}

func (s *Session) coordinateOutputOpen(tts *agentv1.TtsText) bool {
	if s == nil || tts == nil || tts.GetExecution() == nil {
		return false
	}
	if isExternalSpeechRun(tts.GetExecution().GetRunId()) {
		return s.coordinateExternalSpeechOutput(tts)
	}
	if s.coordinatorSnapshot().ExternalOwnerID != "" {
		return false
	}
	if s.coordinator == nil || isGroupModeAnnouncementRun(tts.GetExecution().GetRunId()) {
		return true
	}
	snapshot := s.coordinatorSnapshot()
	if snapshot.TurnState == voicecoord.WorkNone && snapshot.TurnID == "" {
		// Direct developer-console playback is not an Agent dialogue Turn. Keep it
		// outside the Coordinator; once any real Turn has owned the Session, a late
		// or uncorrelated Agent output can no longer use this bootstrap exception.
		return true
	}
	s.agentStateMu.Lock()
	turnID := s.agentTurnID
	audioEpoch := s.agentTurnAudioEpoch
	if audioEpoch == 0 {
		audioEpoch = tts.GetAudioEpoch()
	}
	s.agentStateMu.Unlock()
	responseID := strings.TrimSpace(tts.GetExecution().GetRunId())
	outputID := logicalTTSOutputID(tts)
	segmentSeq := tts.GetSentenceSeq()
	if turnID == "" || responseID == "" || outputID == "" || segmentSeq == 0 {
		return false
	}
	responseTerminal := snapshot.ResponseState == voicecoord.ResponseNone ||
		snapshot.ResponseState == voicecoord.ResponseDone ||
		snapshot.ResponseState == voicecoord.ResponseCancelled ||
		snapshot.ResponseState == voicecoord.ResponseFailed
	// A terminal Response is never reopened by late TTS. Media replacement is
	// reserved for future Runs; replaying old audio after reconnect would cross
	// the output ownership fence and confuse the user.
	if snapshot.ResponseID == responseID && responseTerminal {
		return false
	}
	if snapshot.ResponseID != responseID {
		now := time.Now()
		created := s.dispatchCoordinator(voicecoord.Event{
			Kind: voicecoord.EventResponseCreating, AudioEpoch: audioEpoch,
			TurnID: turnID, ResponseID: responseID,
			DeadlineID: newID("response_idle_deadline"), DeadlineAt: now.Add(voiceResponseIdleDeadline),
		})
		if !created.Accepted {
			return false
		}
		streaming := s.dispatchCoordinator(voicecoord.Event{
			Kind: voicecoord.EventResponseStreaming, AudioEpoch: audioEpoch,
			TurnID: turnID, ResponseID: responseID,
		})
		if !streaming.Accepted {
			return false
		}
		snapshot = streaming.State
	}
	kind := voicecoord.EventOutputOpened
	if snapshot.ResponseID == responseID && snapshot.OutputID == outputID &&
		snapshot.OutputState == voicecoord.OutputOpen &&
		snapshot.OutputGeneration == tts.GetPlaybackGeneration() {
		kind = voicecoord.EventOutputSegmentOpened
	}
	now := time.Now()
	event := voicecoord.Event{
		Kind: kind, AudioEpoch: audioEpoch,
		TurnID: turnID, ResponseID: responseID, OutputID: outputID,
		OutputGeneration: tts.GetPlaybackGeneration(), SegmentSeq: segmentSeq,
		DeadlineID: newID("output_deadline"), DeadlineAt: now.Add(voiceOutputDeadline),
	}
	if !snapshot.ResponsePlanClosed {
		event.ResponseDeadlineID = newID("response_idle_deadline")
		event.ResponseDeadlineAt = now.Add(voiceResponseIdleDeadline)
	}
	opened := s.dispatchCoordinator(event)
	return opened.Accepted && opened.State.TurnID == turnID &&
		opened.State.ResponseID == responseID && opened.State.OutputID == outputID &&
		opened.State.OutputState == voicecoord.OutputOpen
}

func (s *Session) coordinateOutputTerminal(tts *agentv1.TtsText, failed bool, reason string) {
	if s == nil || tts == nil || tts.GetExecution() == nil {
		return
	}
	if isExternalSpeechRun(tts.GetExecution().GetRunId()) {
		s.externalSpeechLocalTerminal(tts, failed, reason)
		return
	}
	snapshot := s.coordinatorSnapshot()
	kind := voicecoord.EventOutputSegmentClosed
	if failed {
		kind = voicecoord.EventOutputFailed
	} else if tts.GetFinalSentence() {
		kind = voicecoord.EventOutputClosed
	}
	event := voicecoord.Event{
		Kind: kind, AudioEpoch: snapshot.AudioEpoch, TurnID: snapshot.TurnID,
		ResponseID:       strings.TrimSpace(tts.GetExecution().GetRunId()),
		OutputID:         logicalTTSOutputID(tts),
		OutputGeneration: tts.GetPlaybackGeneration(), SegmentSeq: tts.GetSentenceSeq(), Reason: reason,
	}
	if kind == voicecoord.EventOutputSegmentClosed {
		event.DeadlineID = newID("output_continuation_deadline")
		event.DeadlineAt = time.Now().Add(voiceOutputDeadline)
	}
	// Every locally terminal sentence/output is Response progress. If the
	// runtime plan is still open, restart the idle gap while waiting for its
	// next Output or RunTerminal. A closed plan relies only on the Output drain.
	if !snapshot.ResponsePlanClosed {
		event.ResponseDeadlineID = newID("response_idle_deadline")
		event.ResponseDeadlineAt = time.Now().Add(voiceResponseIdleDeadline)
	}
	s.dispatchCoordinator(event)
}

func (s *Session) coordinateOutputChunk(tts *agentv1.TtsText, chunkSeq uint64) {
	if s == nil || tts == nil || tts.GetExecution() == nil || chunkSeq == 0 {
		return
	}
	if isExternalSpeechRun(tts.GetExecution().GetRunId()) {
		return
	}
	snapshot := s.coordinatorSnapshot()
	event := voicecoord.Event{
		Kind: voicecoord.EventOutputChunkSent, AudioEpoch: snapshot.AudioEpoch,
		TurnID: snapshot.TurnID, ResponseID: strings.TrimSpace(tts.GetExecution().GetRunId()),
		OutputID:         logicalTTSOutputID(tts),
		OutputGeneration: tts.GetPlaybackGeneration(), SegmentSeq: tts.GetSentenceSeq(), ChunkSeq: chunkSeq,
	}
	// Renew at half-life instead of once per PCM frame. This keeps the Output
	// deadline progress-based without accumulating hundreds of timer goroutines
	// during a long response; superseded timers are rejected by DeadlineID.
	if snapshot.OutputDeadline.At.IsZero() || time.Until(snapshot.OutputDeadline.At) <= voiceOutputDeadline/2 {
		event.DeadlineID = newID("output_idle_deadline")
		event.DeadlineAt = time.Now().Add(voiceOutputDeadline)
	}
	// Response is a sliding inactivity watchdog, not a maximum reply length.
	// Renew it at half-life while PCM is making progress; this adds at most one
	// Response timer per 22.5 seconds rather than one timer per 20 ms frame.
	if !snapshot.ResponsePlanClosed && (snapshot.ResponseDeadline.At.IsZero() ||
		time.Until(snapshot.ResponseDeadline.At) <= voiceResponseIdleDeadline/2) {
		event.ResponseDeadlineID = newID("response_idle_deadline")
		event.ResponseDeadlineAt = time.Now().Add(voiceResponseIdleDeadline)
	}
	s.dispatchCoordinator(event)
}

// logicalTTSOutputID returns the identity of the complete spoken output. One
// output may contain multiple independently synthesized sentence deliveries.
// delivery_id remains a per-sentence idempotency key and must not be promoted
// to the logical Output identity. The fallback is only for legacy plans that
// predate output_id.
func logicalTTSOutputID(tts *agentv1.TtsText) string {
	if tts == nil {
		return ""
	}
	if outputID := strings.TrimSpace(tts.GetOutputId()); outputID != "" {
		return outputID
	}
	return strings.TrimSpace(tts.GetDeliveryId())
}

// coordinateTurnTerminal closes Agent work as soon as RunTerminal arrives.
// Response/Output may continue their already-buffered local drain and converge
// independently; the next Turn never waits for that drain.
func (s *Session) coordinateTurnTerminal(audioEpoch int64, turnID, reason string) bool {
	if s == nil {
		return false
	}
	if s.coordinator == nil {
		return true
	}
	if audioEpoch <= 0 || strings.TrimSpace(turnID) == "" {
		return false
	}
	snapshot := s.coordinatorSnapshot()
	if snapshot.AudioEpoch == audioEpoch && snapshot.TurnID == strings.TrimSpace(turnID) &&
		snapshot.TurnState == voicecoord.WorkTerminal {
		return true
	}
	terminal := s.dispatchCoordinator(voicecoord.Event{
		Kind: voicecoord.EventTurnTerminal, AudioEpoch: audioEpoch,
		TurnID: turnID, Reason: reason,
	})
	return terminal.Accepted && terminal.State.AudioEpoch == audioEpoch &&
		terminal.State.TurnID == strings.TrimSpace(turnID) &&
		terminal.State.TurnState == voicecoord.WorkTerminal

}

// coordinateResponseTerminal closes the Response plan only after Gateway has
// received the runtime terminal in the ordered TTS delivery path. It uses the
// exact correlated Response in the Actor, never a legacy current-run guess.
func (s *Session) coordinateResponseTerminal(runID, reason string) bool {
	if s == nil || strings.TrimSpace(runID) == "" {
		return false
	}
	if s.coordinator == nil {
		return true
	}
	snapshot := s.coordinatorSnapshot()
	if snapshot.ResponseID != strings.TrimSpace(runID) || snapshot.TurnID == "" || snapshot.AudioEpoch <= 0 {
		return false
	}
	if snapshot.ResponseState == voicecoord.ResponseDone || snapshot.ResponseState == voicecoord.ResponseCancelled ||
		snapshot.ResponseState == voicecoord.ResponseFailed {
		return true
	}
	terminal := s.dispatchCoordinator(voicecoord.Event{
		Kind: voicecoord.EventResponseTerminal, AudioEpoch: snapshot.AudioEpoch,
		TurnID: snapshot.TurnID, ResponseID: runID, Reason: reason,
	})
	return terminal.Accepted && terminal.State.ResponseID == strings.TrimSpace(runID) &&
		(terminal.State.ResponsePlanClosed || terminal.State.ResponseState == voicecoord.ResponseDone)
}

func (s *Session) coordinateInterrupt(generation uint64, reason string) voicecoord.Snapshot {
	return s.coordinateInterruptPreservingTurn(generation, reason, "")
}

func (s *Session) coordinateInterruptPreservingTurn(generation uint64, reason, supersedingTurnID string) voicecoord.Snapshot {
	result := s.dispatchCoordinator(voicecoord.Event{
		Kind: voicecoord.EventInterrupt, OutputGeneration: generation, Reason: reason,
		SupersedingTurnID: strings.TrimSpace(supersedingTurnID),
	})
	if result.State.SessionState == voicecoord.SessionInactive {
		return s.coordinatorSnapshot()
	}
	return result.State
}

// coordinateAuthoritativeInterrupt applies the Agent's explicit speaker fence.
// A matching superseding Turn may rebase a speculative Gateway-local generation;
// Playback callbacks can never use this path.
func (s *Session) coordinateAuthoritativeInterrupt(
	generation uint64,
	reason, supersedingTurnID string,
	runtimeEpoch uint64,
) voicecoord.Reduction {
	if s == nil {
		return voicecoord.Reduction{}
	}
	if s.coordinator == nil {
		return voicecoord.Reduction{State: s.coordinatorSnapshot(), Accepted: true}
	}
	return s.dispatchCoordinator(voicecoord.Event{
		Kind: voicecoord.EventInterrupt, OutputGeneration: generation, Reason: reason,
		SupersedingTurnID: strings.TrimSpace(supersedingTurnID),
		LinkEpoch:         runtimeEpoch, Authoritative: true,
	})
}

func (s *Session) coordinatePlaybackEpochReady(runtimeEpoch, generation uint64) voicecoord.Reduction {
	if s == nil {
		return voicecoord.Reduction{}
	}
	if s.coordinator == nil {
		return voicecoord.Reduction{State: s.coordinatorSnapshot(), Accepted: true}
	}
	return s.dispatchCoordinator(voicecoord.Event{
		Kind: voicecoord.EventPlaybackEpochReady, LinkEpoch: runtimeEpoch,
		OutputGeneration: generation, Reason: "tts_subscription_ready",
	})
}
