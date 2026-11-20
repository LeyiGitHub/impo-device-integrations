package httpapi

import (
	speechidentityv1 "device-gateway/api/gen/speechidentity/v1"
	"google.golang.org/protobuf/proto"
	"strconv"
	"strings"
	"time"
)

func (s *Session) updatePhase6SpeechPartial(stream *phase6SpeechIdentityStream, event *speechidentityv1.RecognizeEvent) {
	if s == nil {
		return
	}
	s.phase6AdmissionMu.Lock()
	defer s.phase6AdmissionMu.Unlock()
	s.updatePhase6SpeechPartialLocked(stream, event)
}

// Partial updates are hypotheses, not identity admission or model decisions.
// Before the first admitted endpoint they only accumulate. Once a final has
// established eligibility, new text refreshes the V1 HOLD and fences its model.
func (s *Session) updatePhase6SpeechPartialLocked(stream *phase6SpeechIdentityStream, event *speechidentityv1.RecognizeEvent) {
	if s.debugVoiceBlocked() {
		return
	}
	if s.server == nil || stream == nil || event == nil || strings.TrimSpace(event.GetText()) == "" {
		return
	}
	s.phase6SpeechMu.Lock()
	current := s.phase6Speech == stream
	s.phase6SpeechMu.Unlock()
	s.agentStateMu.Lock()
	current = current && s.audioEpoch == stream.audioEpoch
	inFlight := s.phase6TurnInFlight
	recalled := s.phase6Recall != nil && s.phase6Recall.claimed && !inFlight
	var recallSeed *phase6SemanticEOUTranscriptAccumulator
	if recalled && s.phase6Recall.audioEpoch == stream.audioEpoch {
		seed := s.phase6Recall.transcript
		recallSeed = &seed
	}
	s.agentStateMu.Unlock()
	if !current {
		return
	}
	event = proto.Clone(event).(*speechidentityv1.RecognizeEvent)
	if event.UtteranceId == "" && event.SentenceId > 0 {
		event.UtteranceId = strconv.FormatInt(event.SentenceId, 10)
	}
	if event.UtteranceId == "" {
		return
	}
	if !s.admitPhase6WakeQuestionLocked(stream, event) {
		return
	}
	if s.consumePhase6LimitedInput(stream.audioEpoch, event) {
		return
	}
	if !recalled && s.recallPhase6SpeechFinal(stream, event) {
		return
	}
	if inFlight {
		return
	} // A new sentence cannot replace a playing/admitted one.
	now := time.Now()
	state := &s.phase6SemanticEOU
	state.mu.Lock()
	if state.closed {
		state.mu.Unlock()
		return
	}
	if state.admitted || state.latest.AudioEpoch != stream.audioEpoch {
		state.resetLocked("")
		if recallSeed != nil {
			state.accumulator = *recallSeed
			event.Text = recallSeed.activeHypothesis
		}
	}
	if state.latest.UtteranceID == event.UtteranceId && event.GetObservedUnixMs() > 0 && !state.latest.ReceivedAt.IsZero() && event.GetObservedUnixMs() < state.latest.ReceivedAt.UnixMilli() {
		state.mu.Unlock()
		return
	}
	if state.clientTurnID == "" {
		state.latest.AudioEpoch = stream.audioEpoch
	}
	previous := state.accumulator.Text()
	merged := state.accumulator.Merge(event.UtteranceId, event.Text)
	if merged == previous {
		state.mu.Unlock()
		return
	}
	state.generation++
	generation := state.generation
	state.hardDeadline = now.Add(s.phase6SemanticEOUHoldMax())
	state.lastActivityAt = now
	state.vocativeAt = time.Time{}
	state.vocativeCancelled = false
	state.latest.KWSAudioEnd = s.phase6KWSWatermark()
	state.latest.Text = merged
	state.latest.UtteranceID = event.UtteranceId
	state.latest.AudioEpoch = stream.audioEpoch
	state.latest.Revision++
	state.latest.ReceivedAt = now
	// A previous final's attention span does not cover a new partial extension.
	state.latest.Attention = nil
	window := state.holdWindow
	if window <= 0 {
		window = s.phase6SemanticEOUStrongHold()
	}
	turnID := state.clientTurnID
	if state.timer != nil {
		state.timer.Stop()
		state.timer = nil
	}
	input := clonePhase6FinalASRInput(state.latest)
	input.ClientTurnID = turnID
	state.mu.Unlock()
	if s.checkPhase6InputLimit(input) {
		return
	}
	if turnID != "" {
		s.holdPhase6SemanticEOU(turnID, generation, window, "semantic_eou_partial_merged")
	}
	s.server.trace(s.Context, "device_gateway.phase6.semantic_eou.partial", s.ID, map[string]any{"utterance_id": event.UtteranceId, "audio_epoch": stream.audioEpoch, "client_turn_id": turnID, "text": merged, "classification_called": false, "awaiting_first_final": turnID == ""})
}
