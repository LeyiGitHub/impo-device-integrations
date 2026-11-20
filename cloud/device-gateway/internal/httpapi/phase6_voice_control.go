package httpapi

import (
	agentv1 "device-gateway/api/gen/agent/v1"
	speechidentityv1 "device-gateway/api/gen/speechidentity/v1"
	"time"
)

// Called under phase6AdmissionMu before queueing or creating a Runtime turn.
// Keep V1's strict command matcher and Easy-Turn safety gate; control commands
// must not reach SAA/FastDecide or be turned into a spoken acknowledgement.
func (s *Session) consumePhase6VoiceControl(event *speechidentityv1.RecognizeEvent) bool {
	s.followupGateMu.Lock()
	wakeWords := append([]string(nil), s.followupLatest.WakeWords...)
	wakeWords = append(wakeWords, s.followupLatest.ResponseDecisionTargetSpeaker)
	wakeWords = append(wakeWords, s.followupLatest.ResponseDecisionTargetAliases...)
	s.followupGateMu.Unlock()
	s.agentStateMu.Lock()
	playing := s.followupStopPlaybackContextLocked(time.Now())
	s.agentStateMu.Unlock()
	end := explicitFollowupEnd(event.GetText(), wakeWords)
	// Passing false excludes temporary playback controls such as 等一下.
	explicitSilence := explicitFollowupStop(event.GetText(), wakeWords, false)
	wakeRequired := s.phase6WakeRequired()
	// A completed cloud Run can still have audio queued on the device. For
	// wake-required devices, a whole-utterance stop remains a control command
	// even when the legacy playback window has already closed.
	stop := explicitFollowupStop(event.GetText(), wakeWords, playing || wakeRequired)
	if !end && !stop {
		return false
	}
	result := &agentv1.ASRResult{UtteranceId: event.GetUtteranceId(), Revision: event.GetRevision(), ObservedUnixMs: event.GetObservedUnixMs()}
	decision := s.decideFollowupGateWithEasyTurn(event.GetText(), resultObservedTime(result), time.Now(), s.hasEasyTurnV2BargeInFinal(result))
	// The scoped conversation owns its end command even when the legacy
	// Followup gate is disabled. End is a control action, never a new query.
	if s.phase6ContinuousDialogueEnabled() && end {
		decision = followupGateDecision{Action: followupGateEnd, Reason: "continuous_dialogue_explicit_end", Phase: "ENDED"}
	}
	if wakeRequired && stop && !end && decision.Action != followupGateSilent {
		decision = followupGateDecision{Action: followupGateEscalate, Reason: "wake_required_stop_response", Phase: "ACTIVE"}
	}
	// An explicit silence request is idempotent, never a second stop/end.
	// Preserve the existing confirmed-human interruption gate during playback.
	if explicitSilence && decision.Action != followupGateSilent {
		decision = followupGateDecision{Action: followupGateEscalate, Reason: "acknowledged_silence_requested", Phase: "SILENT"}
	}
	switch decision.Action {
	case followupGateEscalate, followupGateEnd, followupGateSilent:
	default:
		return false
	}
	s.logFollowupGateDecision(decision, event.GetUtteranceId())
	if s.phase6WakeRequired() {
		s.phase6WakeQuestion = phase6WakeQuestion{connectionEpoch: s.currentControlEpoch(), asrWakes: s.phase6WakeQuestion.asrWakes}
		s.phase6Response.mu.Lock()
		s.phase6Response.wake.expiresAt = time.Time{}
		s.phase6Response.mu.Unlock()
	}
	if decision.Action == followupGateSilent {
		return true
	}
	s.agentStateMu.Lock()
	s.phase6SuppressedClientTurnID = firstNonEmpty(s.phase6ClientTurnID, s.agentTurnID)
	if s.agentRunID != "" {
		s.playbackInterruptedRunID = s.agentRunID
	}
	s.agentStateMu.Unlock()
	s.phase6SemanticEOU.mu.Lock()
	s.phase6SemanticEOU.resetLocked("")
	s.phase6SemanticEOU.mu.Unlock()
	// Physical fencing happens first; canonical cancellation supplements V1's
	// legacy cancellation, which cannot cancel a V2 Run.
	if decision.Action == followupGateEscalate {
		s.escalateFollowupToGuarded("voice_command", event.GetUtteranceId())
		s.cancelPhase6Active("FOLLOWUP_ESCALATED_TO_GUARDED")
	} else {
		s.cancelPhase6Active("CONVERSATION_ENDED")
		s.endContinuousConversation("voice_command", event.GetUtteranceId())
	}
	s.agentStateMu.Lock()
	if !s.phase6TurnInFlight {
		s.clearSettledAgentTurnLocked()
		s.phase6TurnCompleted = true
	}
	s.agentStateMu.Unlock()
	if explicitSilence {
		s.recordPhase6QuietControl(event.GetText(), event.GetUtteranceId())
		s.presentPhase6QuietListening(event.GetUtteranceId())
	}
	return true
}
