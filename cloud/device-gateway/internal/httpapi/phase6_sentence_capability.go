package httpapi

import (
	"slices"

	"device-gateway/internal/phase6"
	"device-gateway/internal/robot"
)

func (s *Session) sentenceCapabilityCard(epoch uint64) (*phase6.DeviceCapabilityCard, []string) {
	if s == nil || s.server == nil || !s.server.sentenceEgressEnabled || !s.voiceStateSnapshotEnabled() || !s.mediaWebSocketRequired() || !s.param.PCMStreamPlayback {
		return nil, nil
	}
	if _, ok := s.server.phase6Store.(phase6.SentenceHandoffStore); !ok {
		return nil, nil
	}
	if _, ok := s.server.phase6Store.(phase6.SentenceCommandStore); !ok {
		return nil, nil
	}
	caps, ok := s.param.Presentation.Snapshot()
	if !ok || !caps.ExpressiveIntents() || caps.MaxCuesPerPlan < 2 {
		return nil, nil
	}
	// The parallel judge's mood vocabulary is fixed in the canonical profile.
	// Do not advertise a partially executable profile and substitute expressions.
	screens := []string{"NEUTRAL", "HAPPY", "SAD", "STRESS", "ANGRY", "CONFUSED", "CURIOUS", "SURPRISED"}
	if robot.DirectEmojiRevision(caps.CapabilityRevision) {
		// Emoji rendering does not require a screen or emotion-driven motors.
		// Only forward expression capabilities actually advertised by the device.
		screens = slices.Clone(caps.SemanticTokens["EXPRESSION"])
	} else {
		for _, token := range screens {
			if !slices.Contains(caps.SemanticTokens["EXPRESSION"], token) {
				return nil, nil
			}
		}
	}
	s.controlMu.RLock()
	defer s.controlMu.RUnlock()
	s.mediaMu.RLock()
	defer s.mediaMu.RUnlock()
	if s.controlClosing || s.conn == nil || s.controlEpoch != epoch || s.mediaConn == nil || s.mediaEpoch == 0 {
		return nil, nil
	}
	card := phase6.SentenceExpressionCapabilityCard()
	if robot.DirectEmojiRevision(caps.CapabilityRevision) {
		card.DisplayName = "句段 emoji 表演"
		card.SupportedOperations = []string{"emoji_direct:" + robot.DirectEmojiMappingVersion}
		return &card, screens
	}
	for _, intent := range caps.SentenceIntentExtensions() {
		card.SupportedOperations = append(card.SupportedOperations, "intent:"+intent)
	}
	return &card, screens
}
