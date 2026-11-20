package httpapi

import (
	agentv1 "device-gateway/api/gen/agent/v1"
	speechidentityv1 "device-gateway/api/gen/speechidentity/v1"
	"strings"
)

func phase6LegacyASRResult(event *speechidentityv1.RecognizeEvent) *agentv1.ASRResult {
	return &agentv1.ASRResult{Type: event.GetType(), Text: event.GetText(), UtteranceId: event.GetUtteranceId(), Revision: event.GetRevision(), ObservedUnixMs: event.GetObservedUnixMs(), ShouldSubmit: event.GetShouldSubmit(), Identity: event.GetIdentity(), QualityStatus: event.GetQualityStatus(), QualityReason: event.GetQualityReason(), DecisionReason: event.GetDecisionReason()}
}

// Port V1's quality-only continuation exception. Identity and echo rejection
// never become submission permission just because a playback interruption exists.
func (s *Session) admitPhase6SpeechEndpoint(stream *phase6SpeechIdentityStream, event *speechidentityv1.RecognizeEvent) {
	if event == nil || stream == nil || strings.TrimSpace(event.GetText()) == "" {
		return
	}
	if event.GetShouldSubmit() {
		s.submitPhase6SpeechIdentityFinal(stream, event)
		return
	}
	result := phase6LegacyASRResult(event)
	if !isRejectedQualitySemanticActivity(result) {
		return
	}
	s.phase6AdmissionMu.Lock()
	defer s.phase6AdmissionMu.Unlock()
	s.phase6SpeechMu.Lock()
	current := s.phase6Speech == stream
	s.phase6SpeechMu.Unlock()
	s.agentStateMu.Lock()
	current = current && s.audioEpoch == stream.audioEpoch
	client := s.agentTurnID
	pending := !s.phase6TurnInFlight && !s.agentTurnAdmitted && s.agentRunID == ""
	s.agentStateMu.Unlock()
	if !current {
		return
	}
	confirmed := s.hasEasyTurnV2BargeInFinal(result)
	state := &s.phase6SemanticEOU
	state.mu.Lock()
	held := pending && !state.closed && !state.admitted && state.clientTurnID == client && state.latest.AudioEpoch == stream.audioEpoch && state.accumulator.Text() != ""
	state.mu.Unlock()
	if !confirmed && !held {
		return
	}
	s.submitPhase6SpeechIdentityFinalLocked(stream, event)
	s.server.trace(s.Context, "device_gateway.phase6.speech_identity.quality_continuation", s.ID, map[string]any{"utterance_id": event.GetUtteranceId(), "audio_epoch": stream.audioEpoch, "confirmed_interruption": confirmed, "pending_semantic_turn": held})
}
