package httpapi

import "device-gateway/internal/robot"

// A physical attention request grants the same one-turn exemption as an
// explicit persona address. The conversation history and capture stay intact.
func (s *Session) acceptTouchAttention(a robot.AIUIAction) bool {
	accepted, _ := s.acceptTouchAttentionReason(a)
	return accepted
}

func (s *Session) acceptTouchAttentionReason(a robot.AIUIAction) (bool, string) {
	if a.ID == "" || len(a.ID) > 128 || a.ControlSessionID != s.ID ||
		(a.Event != "antenna" && a.Event != "head") || !s.currentInteractionContinuous() || s.currentGroupModeActive() {
		return false, "invalid_event_or_interaction_mode"
	}
	s.agentStateMu.Lock()
	defer s.agentStateMu.Unlock()
	if !s.captureActive {
		return false, "capture_inactive"
	}
	if a.CID == "" || a.CID != s.currentCID {
		return false, "capture_id_mismatch"
	}
	if s.voiceConversationContextID == "" {
		return false, "conversation_context_missing"
	}
	key := a.CID + ":" + a.ID
	if _, ok := s.touchAttentionIDs[key]; ok {
		return true, "duplicate_already_accepted"
	}
	// Bound session memory; do not evict IDs and accidentally re-arm a replay.
	if len(s.touchAttentionIDs) >= 256 {
		return false, "event_limit_reached"
	}
	if s.touchAttentionIDs == nil {
		s.touchAttentionIDs = make(map[string]struct{})
	}
	s.touchAttentionIDs[key] = struct{}{}
	s.voiceConversationTurnCount = 0
	s.phase6TouchPending = true
	s.phase6TouchContext = s.voiceConversationContextID
	return true, "next_turn_force_speak"
}
