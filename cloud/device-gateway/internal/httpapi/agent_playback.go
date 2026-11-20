package httpapi

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
	"device-gateway/internal/audio"
	"device-gateway/internal/robot"
)

const ttsPlaybackInterruptSilence = 50 * time.Millisecond
const playbackInterruptIATResultID int64 = 1
const playbackControlToolTimeout = 1500 * time.Millisecond
const playbackPCMNearBargeInCommitWindow = 8 * time.Second
const playbackPCMNearConfirmationSpacing = 100 * time.Millisecond
const playbackPCMNearCandidateTimeout = 500 * time.Millisecond
const playbackPCMNearConfirmationWindows = 2

// Stable VAD is the only acoustic gate for playback interruption. Distance is
// still measured for observability, but never decides whether speech may stop
// playback.
const playbackPCMNearBargeInReason = "stable_vad_speech"
const playbackPCMNearAgentCancelReason = "STABLE_VAD_SPEECH_BARGE_IN"

func (s *Session) handlePlaybackInterrupt(interrupt *agentv1.PlaybackInterrupt) {
	if interrupt == nil {
		return
	}
	supersedingTurnID := strings.TrimSpace(interrupt.GetSupersedingClientTurnId())
	runtimeEpoch := s.coordinatorSnapshot().Runtime.Epoch
	coordinated := s.coordinateAuthoritativeInterrupt(
		interrupt.GetPlaybackGeneration(),
		firstNonEmpty(interrupt.GetReasonCode(), "PLAYBACK_INTERRUPTED"),
		supersedingTurnID,
		runtimeEpoch,
	)
	if !coordinated.Accepted {
		if s.server != nil {
			s.server.log(s.Context, "device_gateway.agent_playback.interrupt_rejected", s.ID, map[string]any{
				"interrupt_id": interrupt.GetInterruptId(), "reason_code": interrupt.GetReasonCode(),
				"playback_generation":        interrupt.GetPlaybackGeneration(),
				"superseding_client_turn_id": supersedingTurnID, "runtime_epoch": runtimeEpoch,
			})
		}
		return
	}
	now := time.Now()
	s.agentStateMu.Lock()
	playbackActive := s.playbackActiveLocked(now)
	alreadyInterrupted := s.playbackEarlySilenced
	s.clearPlaybackPCMCandidateLocked()
	previousGeneration := s.playbackGeneration
	localInterruptPending := s.playbackLocalInterruptPending
	currentTurnID := s.agentTurnID
	currentTurnInterrupt := supersedingTurnID != "" && supersedingTurnID == currentTurnID
	// PlaybackInterrupt is only the physical-speaker fence. Agent may publish it
	// before semantic EOU admits the superseding turn, so it must not close that
	// turn's ASR revision window. TurnAccepted is the sole admission fence.
	semanticTurnAdmitted := currentTurnInterrupt && s.agentTurnAdmitted
	localActuationAlreadyIssued := localInterruptPending && currentTurnInterrupt
	generationRealigned := false
	if generation := interrupt.GetPlaybackGeneration(); generation > 0 {
		// The Coordinator already rejected stale/unrelated interrupts above. The
		// surviving Agent fence is authoritative, including a lower numeric value
		// after one or more speculative local stops or an Agent process restart.
		s.playbackGeneration = generation
		s.playbackGenerationSeen = generation
		generationRealigned = generation != previousGeneration
		if currentTurnInterrupt {
			s.playbackLocalInterruptPending = false
		}
	}
	if generationRealigned {
		s.signalPlaybackGenerationChangedLocked()
	}
	activePlaybackWindow := !s.playbackSuppressUntil.IsZero() && now.Before(s.playbackSuppressUntil) && strings.TrimSpace(s.playbackGuardText) != ""
	liveTTSActive := s.liveTTS != nil
	if playbackActive && !localActuationAlreadyIssued {
		s.playbackSuppressFrom = now
		s.playbackSuppressUntil = now.Add(ttsPlaybackDispatchGuard)
		if !alreadyInterrupted {
			s.playbackEarlySilenced = true
		}
	}
	var pcmCancels []pendingPCMStreamCancel
	var cancelled []*agentv1.TtsText
	if !localActuationAlreadyIssued {
		pcmCancels = s.pendingPCMStreamCancelsLocked(firstNonEmpty(interrupt.GetReasonCode(), "PLAYBACK_INTERRUPTED"))
		cancelled = s.cancelAndClearPendingTTSLocked()
		s.closeLiveTTSStreamLocked("")
	}
	s.agentStateMu.Unlock()
	s.deliverPendingPCMStreamCancels(pcmCancels)
	if s.protocol == sessionProtocolXiaozhi {
		_ = s.closeXiaozhiTTSSession()
	}

	s.server.log(s.Context, "device_gateway.agent_playback.interrupted", s.ID, map[string]any{
		"interrupt_id": interrupt.GetInterruptId(), "reason_code": interrupt.GetReasonCode(),
		"playback_generation": interrupt.GetPlaybackGeneration(), "superseding_client_turn_id": interrupt.GetSupersedingClientTurnId(),
		"audio_epoch": interrupt.GetAudioEpoch(), "pending_cancelled": len(cancelled),
		"previous_playback_generation": previousGeneration, "local_interrupt_pending": localInterruptPending,
		"generation_realigned": generationRealigned, "local_actuation_already_issued": localActuationAlreadyIssued,
		"superseding_current_turn": currentTurnInterrupt, "semantic_turn_admitted": semanticTurnAdmitted,
		"asr_revision_window_open": currentTurnInterrupt && !semanticTurnAdmitted,
		"admission_fence":          "turn_accepted",
	})
	for _, tts := range cancelled {
		s.sendAgentPlayback(tts, agentv1.PlaybackState_PLAYBACK_CANCELLED, firstNonEmpty(interrupt.GetReasonCode(), "PLAYBACK_INTERRUPTED"))
	}
	if localActuationAlreadyIssued {
		s.server.log(s.Context, "device_gateway.agent_playback.interrupt_signal_skipped", s.ID, map[string]any{
			"reason": "local_actuation_already_issued",
		})
		return
	}
	if !playbackActive || alreadyInterrupted {
		reason := "no_active_playback"
		if alreadyInterrupted {
			reason = "already_interrupted"
		}
		s.server.log(s.Context, "device_gateway.agent_playback.interrupt_signal_skipped", s.ID, map[string]any{"reason": reason})
		return
	}
	// Devices that advertise the standard playback-control tool must receive
	// only that control signal. Sending a synthetic silence WAV as well makes
	// the device process two independent stop paths for the same interruption.
	if s.hasMCPTool("ls.playback_control") {
		go s.stopRobotPlaybackWithTool(firstNonEmpty(interrupt.GetReasonCode(), "agent_playback_interrupt"))
		return
	}
	// PlaybackInterrupt does not carry trusted transcript text. Keep the
	// synthetic-silence fallback for legacy devices that do not advertise the
	// playback-control tool.
	if len(pcmCancels) == 0 && (localInterruptPending || len(cancelled) > 0 || liveTTSActive || activePlaybackWindow) {
		s.interruptRobotPlaybackWithSilence()
	}
}

func (s *Session) interruptRobotPlaybackWithSilence() {
	if s == nil || s.server == nil {
		return
	}
	bytesPerMS := chatAudioSampleRateHz * chatAudioChannelCount * 2 / 1000
	pcm := make([]byte, int(ttsPlaybackInterruptSilence/time.Millisecond)*bytesPerMS)
	wav, err := audio.PCM16WAV(pcm, chatAudioSampleRateHz, chatAudioChannelCount)
	if err != nil {
		return
	}
	if _, err := s.server.SendTTSResult(s.ID, "", wav, "audio/wav"); err != nil {
		s.server.warn(s.Context, "device_gateway.agent_playback.interrupt_silence_failed", s.ID, map[string]any{"error": err.Error()})
	}
}

func (s *Session) interruptRobotPlayback(text, reason string) {
	if s == nil || s.server == nil {
		return
	}
	generation, cancelled, pcmCancels := s.advanceLocalPlaybackGeneration(reason)
	s.dispatchPlaybackInterruption(text, reason, generation, cancelled, pcmCancels, false)
}

// All ownership changes and cancellation targets are captured under agentStateMu
// before doing network I/O. A newer reply uses a higher device fence.
func (s *Session) dispatchPlaybackInterruption(text, reason string, generation uint64, cancelled []*agentv1.TtsText, pcmCancels []pendingPCMStreamCancel, identityScoped bool) {
	if !identityScoped && s.protocol == sessionProtocolXiaozhi {
		_ = s.closeXiaozhiTTSSession()
	}
	s.server.log(s.Context, "device_gateway.agent_playback.local_interrupt", s.ID, map[string]any{
		"reason": reason, "playback_generation": generation, "pending_cancelled": len(cancelled),
	})
	for _, tts := range cancelled {
		s.sendAgentPlayback(tts, agentv1.PlaybackState_PLAYBACK_CANCELLED, firstNonEmpty(reason, "LOCAL_PLAYBACK_INTERRUPTED"))
	}

	// The control-plane interrupt is intentionally written before media
	// cleanup. It uses a different WebSocket and cannot sit behind already
	// queued PCM frames. Firmware fences the request by generation, so a late
	// duplicate cannot stop the superseding reply.
	stopSignalled := s.sendUrgentPlaybackStop(generation, reason)
	if !identityScoped && !stopSignalled && s.hasMCPTool("ls.playback_control") {
		go s.stopRobotPlaybackWithTool(reason)
		stopSignalled = true
		s.server.log(s.Context, "device_gateway.agent_playback.local_interrupt_stop_tool", s.ID, map[string]any{
			"reason": reason, "playback_generation": generation,
		})
	}
	s.deliverPendingPCMStreamCancels(pcmCancels)
	if len(pcmCancels) > 0 {
		s.server.log(s.Context, "device_gateway.agent_playback.local_interrupt_pcm_cancelled", s.ID, map[string]any{
			"reason": reason, "playback_generation": generation,
		})
	}
	// Phase6 admits the next question without waiting for these writes. A
	// generic MCP STOP, IAT stop, or synthetic silence has no Run/device fence
	// and could stop that replacement after it has already started speaking.
	if identityScoped {
		if !stopSignalled && len(pcmCancels) == 0 {
			s.server.warn(s.Context, "device_gateway.agent_playback.scoped_stop_unavailable", s.ID, map[string]any{
				"reason": reason, "playback_generation": generation,
			})
		}
		return
	}
	if stopSignalled {
		return
	}
	iatSent := s.interruptRobotPlaybackWithIAT(text, reason)
	if len(pcmCancels) == 0 {
		s.interruptRobotPlaybackWithSilence()
	}
	if iatSent {
		s.server.log(s.Context, "device_gateway.agent_playback.local_interrupt_stop_after_iat", s.ID, map[string]any{
			"reason": reason, "playback_generation": generation,
		})
	}
}

// interruptPlaybackFromDevice invalidates playback already generated for the
// current run without sending another stop signal back to the device. The
// device has already stopped its decoder before reporting the abort.
func (s *Session) interruptPlaybackFromDevice(reason string) {
	if s == nil || s.server == nil {
		return
	}
	reason = firstNonEmpty(strings.TrimSpace(reason), "DEVICE_CANCELLED")
	generation, cancelled, pcmCancels := s.advanceLocalPlaybackGeneration(reason)
	if s.protocol == sessionProtocolXiaozhi {
		_ = s.closeXiaozhiTTSSession()
	}
	s.deliverPendingPCMStreamCancels(pcmCancels)
	s.server.log(s.Context, "device_gateway.agent_playback.device_interrupt", s.ID, map[string]any{
		"reason": reason, "playback_generation": generation,
		"pending_cancelled": len(cancelled), "direct_pcm_cancelled": len(pcmCancels) > 0,
		"direct_pcm_cancel_count": len(pcmCancels),
	})
	for _, tts := range cancelled {
		s.sendAgentPlayback(tts, agentv1.PlaybackState_PLAYBACK_CANCELLED, reason)
	}
}

// maybeInterruptPlaybackOnPCMNear is the legacy name for the latency-critical
// stable-speech path. Interruption currently does not distinguish near/far
// field: two independent VAD windows are the evidence, while distance is kept
// only as diagnostic telemetry.
func (s *Session) maybeInterruptPlaybackOnPCMNear(summary pcmLevelSummary) {
	if s.easyTurnV2PlaybackInterruptEnabled() {
		return
	}
	if s == nil || s.server == nil || !s.currentPlaybackBargeInEnabled() || summary.durationMS <= 0 {
		return
	}
	now := time.Now()
	s.agentStateMu.Lock()
	runID := strings.TrimSpace(s.agentRunID)
	if !s.playbackActiveLocked(now) || s.playbackEarlySilenced || s.playbackLocalInterruptPending ||
		s.isInterruptedPlaybackRunLocked(runID) {
		s.agentStateMu.Unlock()
		return
	}
	if s.playbackPCMCandidateID != "" {
		if now.Sub(s.playbackPCMCandidateLastAt) < playbackPCMNearConfirmationSpacing {
			s.agentStateMu.Unlock()
			return
		}
		s.playbackPCMCandidateLastAt = now
		s.playbackPCMCandidateWindows++
		windows := s.playbackPCMCandidateWindows
		candidateID := s.playbackPCMCandidateID
		startedAt := s.playbackPCMCandidateStartedAt
		if windows < playbackPCMNearConfirmationWindows {
			if s.playbackPCMCandidateTimer != nil {
				s.playbackPCMCandidateTimer.Stop()
			}
			s.playbackPCMCandidateTimer = time.AfterFunc(playbackPCMNearCandidateTimeout, func() {
				s.rollbackPlaybackPCMCandidate(candidateID, "confirmation_timeout")
			})
			s.agentStateMu.Unlock()
			return
		}
		runID = s.playbackPCMCandidateRunID
		runGeneration := s.playbackPCMCandidateRunGen
		s.clearPlaybackPCMCandidateLocked()
		s.agentStateMu.Unlock()
		s.server.log(s.Context, "device_gateway.agent_audio.playback_barge_in_pcm_confirmed", s.ID, map[string]any{
			"candidate_id": candidateID, "confirmation": "independent_stable_vad_windows",
			"vad_windows": windows, "confirmation_ms": now.Sub(startedAt).Milliseconds(),
			"window_ms": summary.durationMS, "interrupt_before_asr_committed": true,
		})
		s.server.latency(s.Context, "barge_in", "near_candidate_confirmed", s.ID, map[string]any{
			"candidate_id": candidateID, "confirmation": "independent_stable_vad_windows",
			"vad_windows": windows, "confirmation_ms": durationMS(now.Sub(startedAt)),
			"interrupted_run_id": runID,
		})
		s.commitConfirmedPlaybackBargeIn("", runID, runGeneration, s.currentAudioEpoch(), "", "independent_stable_vad_windows")
		return
	}

	runGeneration := s.agentGeneration
	targetGeneration := s.playbackGeneration
	if !s.param.UrgentPlaybackDuck || targetGeneration == 0 {
		s.agentStateMu.Unlock()
		s.logPCMNearCandidateSummary("device_gateway.agent_audio.playback_barge_in_pcm_stop_deferred",
			"", summary, runID, runGeneration, map[string]any{
				"reason": "duck_not_supported", "stop_deferred_until": "asr_text_evidence",
			})
		return
	}

	candidateID := newID("playback_candidate")
	s.playbackPCMCandidateID = candidateID
	s.playbackPCMCandidateStartedAt = now
	s.playbackPCMCandidateLastAt = now
	s.playbackPCMCandidateWindows = 1
	s.playbackPCMCandidateTargetGen = targetGeneration
	s.playbackPCMCandidateRunID = runID
	s.playbackPCMCandidateRunGen = runGeneration
	s.agentStateMu.Unlock()

	s.logPCMNearCandidateSummary("device_gateway.agent_audio.playback_barge_in_pcm_candidate_started",
		candidateID, summary, runID, runGeneration, map[string]any{
			"target_playback_generation": targetGeneration,
			"confirmation_timeout_ms":    playbackPCMNearCandidateTimeout.Milliseconds(),
		})
	if s.sendUrgentPlaybackDuck(candidateID, targetGeneration, true, playbackPCMNearBargeInReason) {
		s.agentStateMu.Lock()
		if s.playbackPCMCandidateID == candidateID {
			s.playbackPCMCandidateTimer = time.AfterFunc(playbackPCMNearCandidateTimeout, func() {
				s.rollbackPlaybackPCMCandidate(candidateID, "confirmation_timeout")
			})
		}
		s.agentStateMu.Unlock()
		return
	}

	s.agentStateMu.Lock()
	if s.playbackPCMCandidateID == candidateID {
		s.clearPlaybackPCMCandidateLocked()
	}
	s.agentStateMu.Unlock()
	s.logPCMNearCandidateSummary("device_gateway.agent_audio.playback_barge_in_pcm_stop_deferred",
		candidateID, summary, runID, runGeneration, map[string]any{
			"reason": "duck_signal_failed", "stop_deferred_until": "asr_text_evidence",
		})
}

func (s *Session) logPCMNearCandidateSummary(event, candidateID string, summary pcmLevelSummary, runID string, runGeneration uint64, extra map[string]any) {
	fields := map[string]any{
		"candidate_id": candidateID, "reason": playbackPCMNearBargeInReason,
		"window_ms": summary.durationMS, "playback_distance_hint": summary.relativeDistanceHint,
		"estimated_speech_level_dbfs": roundAudioMetric(summary.estimatedSpeechDBFS),
		"peak_dbfs":                   roundAudioMetric(summary.peakDBFS),
		"active_frame_ratio":          roundAudioMetric(summary.activeFrameRatio),
		"playback_distance_policy":    playbackNearFieldPolicyVersion,
		"cancelled_run_id_present":    runID != "", "cancelled_run_generation": runGeneration,
		"playback_duck_before_asr": true,
	}
	for key, value := range extra {
		fields[key] = value
	}
	s.server.log(s.Context, event, s.ID, fields)
}

func (s *Session) rollbackPlaybackPCMCandidate(candidateID, reason string) {
	if s == nil || s.server == nil {
		return
	}
	s.agentStateMu.Lock()
	if s.playbackPCMCandidateID != candidateID {
		s.agentStateMu.Unlock()
		return
	}
	targetGeneration := s.playbackPCMCandidateTargetGen
	startedAt := s.playbackPCMCandidateStartedAt
	windows := s.playbackPCMCandidateWindows
	s.clearPlaybackPCMCandidateLocked()
	s.agentStateMu.Unlock()
	restored := s.sendUrgentPlaybackDuck(candidateID, targetGeneration, false, reason)
	s.server.log(s.Context, "device_gateway.agent_audio.playback_barge_in_pcm_candidate_rolled_back", s.ID, map[string]any{
		"candidate_id": candidateID, "reason": reason, "near_windows": windows,
		"candidate_age_ms":           time.Since(startedAt).Milliseconds(),
		"target_playback_generation": targetGeneration, "restore_sent": restored,
	})
}

func (s *Session) clearPlaybackPCMCandidateLocked() {
	if s.playbackPCMCandidateTimer != nil {
		s.playbackPCMCandidateTimer.Stop()
	}
	s.playbackPCMCandidateID = ""
	s.playbackPCMCandidateStartedAt = time.Time{}
	s.playbackPCMCandidateLastAt = time.Time{}
	s.playbackPCMCandidateWindows = 0
	s.playbackPCMCandidateTargetGen = 0
	s.playbackPCMCandidateRunID = ""
	s.playbackPCMCandidateRunGen = 0
	s.playbackPCMCandidateTimer = nil
}

func (s *Session) sendUrgentPlaybackDuck(candidateID string, targetGeneration uint64, duck bool, reason string) bool {
	if s == nil || s.server == nil || !s.param.UrgentPlaybackDuck ||
		strings.TrimSpace(candidateID) == "" || targetGeneration == 0 {
		return false
	}
	cid, rid := s.currentInteractionIDs()
	if err := s.writeJSON(robot.UrgentPlaybackDuckFrame(
		cid, rid, candidateID, reason, targetGeneration, duck)); err != nil {
		s.server.warn(s.Context, "device_gateway.agent_playback.urgent_duck_failed", s.ID, map[string]any{
			"candidate_id": candidateID, "duck": duck, "reason": reason,
			"target_playback_generation": targetGeneration, "error": err.Error(),
		})
		return false
	}
	s.server.log(s.Context, "device_gateway.agent_playback.urgent_duck_sent", s.ID, map[string]any{
		"candidate_id": candidateID, "duck": duck, "reason": reason,
		"target_playback_generation": targetGeneration,
	})
	stage := "unduck_sent"
	if duck {
		stage = "duck_sent"
	}
	s.server.latency(s.Context, "barge_in", stage, s.ID, map[string]any{
		"candidate_id": candidateID, "reason": reason,
		"target_playback_generation": targetGeneration,
	})
	return true
}

func (s *Session) commitConfirmedPlaybackBargeIn(
	text, runID string,
	runGeneration uint64,
	audioEpoch int64,
	utteranceID, confirmation string,
) {
	if !s.followupGateAllowsEarlyBargeIn(time.Now()) {
		if s.server != nil {
			s.server.log(s.Context, "device_gateway.agent_audio.playback_barge_in_deferred", s.ID, map[string]any{
				"reason": "followup_wake_word_required", "confirmation": confirmation,
			})
		}
		return
	}
	committedAt := time.Now()
	s.agentStateMu.Lock()
	s.clearPCMNearBargeInLocked()
	s.playbackPCMNearBargeInUntil = committedAt.Add(playbackPCMNearBargeInCommitWindow)
	s.playbackPCMNearAudioEpoch = audioEpoch
	s.playbackPCMNearUtteranceID = strings.TrimSpace(utteranceID)
	s.playbackPCMNearRepairPending = true
	s.agentStateMu.Unlock()
	runtime := s.voiceAgentSession()
	s.interruptRobotPlayback(text, playbackPCMNearBargeInReason)
	if runtime != nil && runID != "" && runGeneration > 0 {
		go s.cancelAgentRun(runtime, runID, runGeneration, playbackPCMNearAgentCancelReason)
	}
	s.server.log(s.Context, "device_gateway.agent_audio.playback_barge_in_pcm_committed", s.ID, map[string]any{
		"confirmation": confirmation, "cancelled_run_id_present": runID != "",
		"cancelled_run_generation": runGeneration, "audio_epoch": audioEpoch,
		"utterance_id": strings.TrimSpace(utteranceID),
	})
	s.server.latency(s.Context, "barge_in", "playback_interrupt_committed", s.ID, map[string]any{
		"confirmation":       confirmation,
		"interrupted_run_id": runID, "interrupted_run_generation": runGeneration,
		"duration_ms": durationMS(time.Since(committedAt)),
	})
}
func (s *Session) shouldInterruptRobotPlaybackOnFinalBargeIn() bool {
	if s == nil {
		return false
	}
	s.agentStateMu.Lock()
	defer s.agentStateMu.Unlock()
	return !s.playbackEarlySilenced && !s.playbackLocalInterruptPending
}

func (s *Session) advanceLocalPlaybackGeneration(reason string) (uint64, []*agentv1.TtsText, []pendingPCMStreamCancel) {
	return s.advanceLocalPlaybackGenerationPreservingTurn(reason, "")
}

func (s *Session) advanceLocalPlaybackGenerationPreservingTurn(reason, supersedingTurnID string) (uint64, []*agentv1.TtsText, []pendingPCMStreamCancel) {
	if s == nil {
		return 0, nil, nil
	}
	s.agentStateMu.Lock()
	generation, cancelled, pcmCancels := s.advanceLocalPlaybackGenerationLocked(reason, supersedingTurnID, strings.TrimSpace(s.agentRunID))
	s.agentStateMu.Unlock()
	s.logLocalPlaybackGeneration(reason, generation, len(cancelled))
	s.cancelSentenceSchedules(generation)
	return generation, cancelled, pcmCancels
}

// The caller validates the event's owner and retires its output in one critical
// section. Never resolve the interrupted Run again after releasing this lock.
func (s *Session) advanceLocalPlaybackGenerationLocked(reason, supersedingTurnID, interruptedRunID string) (uint64, []*agentv1.TtsText, []pendingPCMStreamCancel) {
	now := time.Now()
	nextGeneration := s.playbackGeneration + 1
	if s.playbackGenerationSeen >= nextGeneration {
		nextGeneration = s.playbackGenerationSeen + 1
	}
	// Coordinator generation is authoritative during takeover. A freshly
	// created Session starts at generation 1 while the legacy projection starts
	// at zero; deriving only from the latter would dispatch generation 1 again,
	// have the Actor reject the interrupt, and leave the old Output unfenced.
	if coordinatorGeneration := s.coordinatorSnapshot().OutputGeneration; coordinatorGeneration >= nextGeneration {
		nextGeneration = coordinatorGeneration + 1
	}
	// Coordinator advances the output fence synchronously. The legacy field is
	// now only a protocol projection of that single-writer decision.
	coordinated := s.coordinateInterruptPreservingTurn(nextGeneration, reason, supersedingTurnID)
	if coordinated.OutputGeneration > nextGeneration {
		nextGeneration = coordinated.OutputGeneration
	}
	s.playbackGeneration = nextGeneration
	generation := s.playbackGeneration
	s.playbackGenerationSeen = generation
	s.signalPlaybackGenerationChangedLocked()
	s.playbackLocalInterruptPending = true
	s.clearPlaybackPCMCandidateLocked()
	s.advancePlaybackBargeInWindowLocked()
	// Invalidate Easy-Turn's active playback window without clearing its
	// one-shot ASR-final handoff marker. That marker is consumed only to keep
	// the already-authorized final on the normal dialogue path.
	s.advanceEasyTurnV2PlaybackWindowForInterruptionLocked()
	if interruptedRunID != "" {
		s.playbackInterruptedRunID = interruptedRunID
	}
	s.playbackSuppressFrom = now
	s.playbackSuppressUntil = now.Add(ttsPlaybackDispatchGuard)
	pcmCancels := s.pendingPCMStreamCancelsLocked(firstNonEmpty(reason, "LOCAL_PLAYBACK_INTERRUPTED"))
	cancelled := s.cancelAndClearPendingTTSLocked()
	s.closeLiveTTSStreamLocked("")
	return generation, cancelled, pcmCancels
}

func (s *Session) logLocalPlaybackGeneration(reason string, generation uint64, cancelled int) {
	s.server.log(s.Context, "device_gateway.agent_playback.local_generation_advanced", s.ID, map[string]any{
		"reason": reason, "playback_generation": generation, "pending_cancelled": cancelled,
	})
}

func (s *Session) sendUrgentPlaybackStop(generation uint64, reason string) bool {
	if s == nil || s.server == nil || !s.param.UrgentPlaybackStop {
		return false
	}
	interruptID := newID("playback_interrupt")
	cid, rid := s.currentInteractionIDs()
	if err := s.writeJSON(robot.UrgentPlaybackStopFrame(
		cid, rid, interruptID, reason, generation)); err != nil {
		s.server.warn(s.Context, "device_gateway.agent_playback.urgent_stop_failed", s.ID, map[string]any{
			"interrupt_id": interruptID, "reason": reason,
			"playback_generation": generation, "error": err.Error(),
		})
		return false
	}
	s.server.log(s.Context, "device_gateway.agent_playback.urgent_stop_sent", s.ID, map[string]any{
		"interrupt_id": interruptID, "reason": reason,
		"playback_generation": generation,
	})
	s.server.latency(s.Context, "barge_in", "urgent_stop_sent", s.ID, map[string]any{
		"interrupt_id": interruptID, "reason": reason,
		"playback_generation": generation,
	})
	return true
}

func (s *Session) interruptRobotPlaybackWithIAT(text, reason string) bool {
	text = strings.TrimSpace(text)
	if text == "" {
		return false
	}
	now := time.Now()
	s.agentStateMu.Lock()
	if s.playbackEarlySilenced {
		s.agentStateMu.Unlock()
		return true
	}
	if !s.playbackActiveLocked(now) {
		s.agentStateMu.Unlock()
		return false
	}
	s.playbackEarlySilenced = true
	s.playbackSuppressFrom = now
	s.playbackSuppressUntil = now.Add(ttsPlaybackDispatchGuard)
	s.closeLiveTTSStreamLocked("")
	s.agentStateMu.Unlock()

	cid, rid := s.currentInteractionIDs()
	if err := s.writeJSON(robot.IATResultFrame(cid, rid, text, playbackInterruptIATResultID)); err != nil {
		s.server.warn(s.Context, "device_gateway.agent_playback.iat_interrupt_failed", s.ID, map[string]any{
			"reason": reason, "error": err.Error(),
		})
		return false
	}
	s.server.log(s.Context, "device_gateway.agent_playback.iat_interrupt_sent", s.ID, map[string]any{
		"reason": reason, "text_bytes": len(text), "result_id": playbackInterruptIATResultID,
	})
	return true
}

func (s *Session) stopRobotPlaybackWithTool(reason string) {
	ctx, cancel := context.WithTimeout(s.Context, playbackControlToolTimeout)
	defer cancel()
	_, tool, err := s.executeFirstAvailableMCPTool(ctx, newID("playback_stop"), []string{"ls.playback_control"}, map[string]any{"intent": "STOP"})
	if err != nil {
		if !errors.Is(err, ErrMCPNotSupported) && !errors.Is(err, ErrMCPToolNotFound) && !errors.Is(err, ErrMCPDeviceNotOnline) {
			s.server.warn(s.Context, "device_gateway.agent_playback.stop_tool_failed", s.ID, map[string]any{
				"reason": reason, "error": err.Error(),
			})
		}
		return
	}
	s.server.log(s.Context, "device_gateway.agent_playback.stop_tool_sent", s.ID, map[string]any{
		"reason": reason, "tool_name": tool,
	})
}

func (s *Session) isStalePlaybackGenerationLocked(generation uint64) bool {
	return generation > 0 && s.playbackGeneration > 0 && generation < s.playbackGeneration
}

func (s *Session) isInterruptedPlaybackRunLocked(runID string) bool {
	runID = strings.TrimSpace(runID)
	return runID != "" && s.playbackInterruptedRunID != "" && runID == s.playbackInterruptedRunID
}

func (s *Session) interruptedPlaybackRun(runID string) bool {
	s.agentStateMu.Lock()
	defer s.agentStateMu.Unlock()
	return s.isInterruptedPlaybackRunLocked(runID)
}

func (s *Session) stalePlaybackGeneration(generation uint64) bool {
	s.agentStateMu.Lock()
	defer s.agentStateMu.Unlock()
	return s.isStalePlaybackGenerationLocked(generation)
}

// playbackGenerationChangeSignal returns a one-shot notification for the
// current playback generation. Interrupts replace and close this channel so a
// delivery worker that is pacing an old sentence can immediately re-evaluate
// its queued item instead of waiting for the old audio duration to elapse.
func (s *Session) playbackGenerationChangeSignal() <-chan struct{} {
	if s == nil {
		return nil
	}
	s.agentStateMu.Lock()
	defer s.agentStateMu.Unlock()
	if s.playbackGenerationChanged == nil {
		s.playbackGenerationChanged = make(chan struct{})
	}
	return s.playbackGenerationChanged
}

func (s *Session) signalPlaybackGenerationChangedLocked() {
	if s.playbackGenerationChanged != nil {
		close(s.playbackGenerationChanged)
	}
	s.playbackGenerationChanged = make(chan struct{})
}

func (s *Session) suppressingPlaybackAudio() bool {
	s.agentStateMu.Lock()
	defer s.agentStateMu.Unlock()
	return !s.playbackSuppressUntil.IsZero() && time.Now().Before(s.playbackSuppressUntil)
}

func (s *Session) playbackActiveLocked(now time.Time) bool {
	if s.liveTTS != nil && s.liveTTS.url != "" {
		return true
	}
	// Direct PCM playback is device-feedback scoped. Its duration estimate can
	// expire while firmware is still draining buffered audio, so a stream that
	// has actually emitted PCM remains physical playback until terminal feedback
	// or cancellation releases it. Merely reserving a slot is not enough: that
	// would turn a stale waiter into a false playback window.
	if active := s.activePCMStream; active != nil && !active.cancelling && active.sentFrame {
		return true
	}
	return !s.playbackSuppressUntil.IsZero() && now.Before(s.playbackSuppressUntil)
}

func (s *Session) markPlaybackAudioWindow(duration time.Duration, text string) {
	if duration <= 0 {
		return
	}
	now := time.Now()
	s.agentStateMu.Lock()
	newPlayback := s.playbackSuppressUntil.IsZero() || !now.Before(s.playbackSuppressUntil)
	if newPlayback {
		s.playbackSuppressFrom = now
		s.playbackEarlySilenced = false
	}
	// Sentence deliveries from the same Agent Run share one Easy-Turn
	// decision window, including the short physical gap between them.
	s.ensureEasyTurnV2PlaybackWindowLocked()
	s.ensurePlaybackBargeInWindowLocked()
	if normalized := normalizeSpeechText(text); normalized != "" {
		s.playbackGuardText = appendPlaybackGuardText(s.playbackGuardText, normalized)
	}
	until := now.Add(duration + ttsPlaybackDispatchGuard)
	if until.After(s.playbackSuppressUntil) {
		s.playbackSuppressUntil = until
	}
	s.agentStateMu.Unlock()
}

// handleDevicePlaybackState consumes optional speaker telemetry. It may refine
// echo/barge-in timing, but it never owns Output, Turn, Response, or Session
// progress and is safe to drop completely.
func (s *Session) handleDevicePlaybackState(action robot.AIUIAction) {
	state := strings.ToLower(strings.TrimSpace(robot.StringFromAny(action.Params.Raw["state"])))
	if state == "" {
		return
	}
	now := time.Now()
	remainingMS, _ := strconv.Atoi(robot.StringFromAny(action.Params.Raw["remaining_ms"]))
	if remainingMS < 0 || remainingMS > int((15*time.Minute)/time.Millisecond) {
		remainingMS = 0
	}

	s.agentStateMu.Lock()
	switch state {
	case "playing":
		newPlayback := s.playbackSuppressFrom.IsZero() || !now.Before(s.playbackSuppressUntil)
		if newPlayback {
			s.playbackSuppressFrom = now
		}
		s.ensureEasyTurnV2PlaybackWindowLocked()
		s.ensurePlaybackBargeInWindowLocked()
		remaining := time.Duration(remainingMS) * time.Millisecond
		if remaining <= 0 {
			remaining = 2 * time.Second
		}
		until := now.Add(remaining + ttsPlaybackDispatchGuard)
		if until.After(s.playbackSuppressUntil) {
			s.playbackSuppressUntil = until
		}
	case "ended", "stopped", "failed":
		s.playbackSuppressUntil = now
		s.advancePlaybackBargeInWindowLocked()
		// Do not split the Easy-Turn window at a sentence boundary. A new Run,
		// audio epoch, or playback generation advances it on the next start.
	default:
		s.agentStateMu.Unlock()
		return
	}
	s.agentStateMu.Unlock()
	s.server.log(s.Context, "device_gateway.playback.device_state", s.ID, map[string]any{
		"state": state, "remaining_ms": remainingMS,
	})
}

func (s *Session) extendStreamingPlaybackWindowLocked(now time.Time, duration time.Duration, text string) {
	if duration <= 0 {
		return
	}
	newPlayback := s.playbackSuppressUntil.IsZero() || !now.Before(s.playbackSuppressUntil)
	if newPlayback {
		s.playbackSuppressFrom = now
		s.playbackEarlySilenced = false
	}
	s.ensureEasyTurnV2PlaybackWindowLocked()
	s.ensurePlaybackBargeInWindowLocked()
	if normalized := normalizeSpeechText(text); normalized != "" {
		s.playbackGuardText = appendPlaybackGuardText(s.playbackGuardText, normalized)
	}
	until := s.playbackSuppressUntil.Add(duration)
	freshUntil := now.Add(duration + ttsPlaybackDispatchGuard)
	if freshUntil.After(until) {
		until = freshUntil
	}
	s.playbackSuppressUntil = until
}

func (s *Session) maybeInterruptPlaybackOnEarlyBargeIn(result *agentv1.ASRResult, text string) {
	if s.easyTurnV2PlaybackInterruptEnabled() {
		return
	}
	if !s.followupGateAllowsEarlyBargeIn(time.Now()) {
		return
	}
	if !playbackBargeInRealtimeTranscriptEvent(result) {
		return
	}
	s.latchTrustedIdentityForVADBargeIn(result, text)
	allowed, reason := s.playbackEarlyBargeInStaticAllowed(result, text)
	if allowed && s.observePlaybackBargeInASR(result, text, reason, time.Now()) {
		// Preserve the existing final-ASR correlation reason after the combined
		// VAD + transcript branch has committed the immediate physical stop.
		s.latchTrustedIdentityForVADBargeIn(result, text)
		return
	}
	if !allowed {
		s.discardPendingPlaybackBargeInASR(time.Now())
	}
	if allowed {
		reason = "waiting_for_stable_vad"
	}
	if playbackEarlyEventWorthLogging(result, text) {
		fields := map[string]any{
			"reason":        reason,
			"type":          result.GetType(),
			"revision":      result.GetRevision(),
			"text_bytes":    len(strings.TrimSpace(text)),
			"identity":      result.GetIdentity(),
			"identity_mode": result.GetIdentityEvidenceMode(),
		}
		s.addPlaybackDistanceLogFields(fields)
		s.addPlaybackAudioVADLogFields(fields, time.Now())
		s.server.trace(s.Context, "device_gateway.agent_audio.playback_barge_in_early_filtered", s.ID, fields)
	}
}

func playbackBargeInRealtimeTranscriptEvent(result *agentv1.ASRResult) bool {
	if result == nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(result.GetType())) {
	case "transcript_partial", "transcript_final", "identity_evidence", "identity_final":
		return true
	default:
		return false
	}
}
