package httpapi

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"device-gateway/internal/phase6"
	"device-gateway/internal/robot"
	"device-gateway/internal/ws"
)

func TestSentenceCapabilityCardOnlyOffersAdvertisedSentenceExtensions(t *testing.T) {
	s, store, _, _, _, _ := sentenceEgressFixture(t)
	s.server.phase6Store = &sentenceCloseoutTestStore{sentenceEgressTestStore: store}
	for _, revision := range []string{robot.ExpressiveIntentCapabilityRevision, robot.ExtendedIntentCapabilityRevision} {
		caps, _ := fullSentenceAdvertisement(t).Snapshot()
		caps.CapabilityRevision = revision
		caps.SemanticTokens["MOTION"] = append(caps.SemanticTokens["MOTION"], "COMFORT", "LISTEN", "THINK")
		raw, _ := json.Marshal(caps)
		if err := json.Unmarshal(raw, &s.param.Presentation); err != nil {
			t.Fatal(err)
		}
		card, _ := s.sentenceCapabilityCard(7)
		if card == nil {
			t.Fatal("missing card")
		}
		if slices.Contains(card.SupportedOperations, "intent:COMFORT") != (revision == robot.ExtendedIntentCapabilityRevision) {
			t.Fatal("extension revision gate lost", card)
		}
		for _, forbidden := range []string{"intent:LISTEN", "intent:THINK", "intent:THANK", "intent:CELEBRATE"} {
			if slices.Contains(card.SupportedOperations, forbidden) {
				t.Fatal("not an advertised sentence intent", forbidden)
			}
		}
	}
}

func TestDirectEmojiCardDoesNotAdvertiseIntentOrConstraint(t *testing.T) {
	// Capability construction only inspects connection presence, not IO.
	// Keep this unit test independent of listening sockets and live services.
	s := &Session{protocol: sessionProtocolAIUI, conn: &ws.Conn{}, mediaConn: &ws.Conn{}, controlEpoch: 7, mediaEpoch: 9,
		param: robot.InteractionParam{VoiceStateSnapshot: true, MediaWebSocket: true, PCMStreamPlayback: true},
		server: &Server{sentenceEgressEnabled: true, phase6Store: &sentenceCloseoutTestStore{
			sentenceEgressTestStore: &sentenceEgressTestStore{MemoryStore: phase6.NewMemoryStore()},
		}}}
	caps, _ := fullSentenceAdvertisement(t).Snapshot()
	caps.CapabilityRevision = robot.LocalEmojiCapabilityRevision
	delete(caps.SemanticTokens, "MOTION")
	delete(caps.SemanticTokens, "EXPRESSION")
	raw, _ := json.Marshal(caps)
	if err := json.Unmarshal(raw, &s.param.Presentation); err != nil {
		t.Fatal(err)
	}
	card, screens := s.sentenceCapabilityCard(7)
	if len(screens) != 0 {
		t.Fatal("screenless device must not get emotion poses", screens)
	}
	if card == nil || len(card.SupportedOperations) != 1 || card.SupportedOperations[0] != "emoji_direct:"+robot.DirectEmojiMappingVersion {
		t.Fatal(card)
	}
	emoji := phase6.EmojiCapabilityCard(*card)
	if emoji == nil || !slices.Contains(emoji.SupportedOperations, "mapping:"+robot.DirectEmojiMappingVersion) {
		t.Fatal(emoji)
	}
	s.server.config.Phase6Gateway.EmojiExpressionEnabled = true
	snapshot, err := (phase6SessionCapabilities{session: s}).Resolve(context.Background(), phase6.Scope{DeviceID: "device", SessionID: "session", ConnectionEpoch: 7})
	if err != nil || !snapshot.SupportsMotion || len(snapshot.SupportedMotionEffects) != 0 {
		t.Fatal("local rendering snapshot must not carry motion vocabulary", snapshot, err)
	}
	if snapshot.SupportsScreen || len(snapshot.SupportedScreenEffects) != 0 {
		t.Fatal("screenless emoji device must not enable emotion expressions", snapshot)
	}
	for _, capability := range snapshot.CapabilityCards {
		for _, op := range capability.SupportedOperations {
			if strings.HasPrefix(op, "emoji:") {
				t.Fatal("per-device emoji leaked into snapshot", op)
			}
		}
	}
}
