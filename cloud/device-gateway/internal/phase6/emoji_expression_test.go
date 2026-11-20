package phase6

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func emojiFixture(t *testing.T) (FinalTurn, CapabilitySnapshot, RuntimeEvent, *MemoryStore) {
	t.Helper()
	r, _, _ := sentenceBindingFixture(t)
	turn := FinalTurn{Scope: r.Scope, Revision: r.Generation, AudioEpoch: r.AudioEpoch, Text: "我找到心仪的工作了"}
	card := SentenceExpressionCapabilityCard()
	card.SupportedOperations = append(card.SupportedOperations, "intent:THANK", "intent:COMFORT", "intent:CELEBRATE")
	cap := FixtureCapability(turn.Scope, DeviceClassReachy)
	cap.CapabilityCards = []DeviceCapabilityCard{card, *EmojiCapabilityCard(card)}
	cap.SupportedScreenEffects = []string{"HAPPY", "SAD", "NEUTRAL"}
	until := time.Now().Add(time.Minute).UnixMilli()
	event := RuntimeEvent{Type: RuntimeEventOutput, RunID: turn.Scope.RunID, TurnID: turn.Scope.TurnID, Output: TextOutput{OutputID: "out", OutputSegmentID: "out:2", OutputLane: "SPEECH_OUTPUT_LANE_MAIN", Text: "恭喜你！", Final: true}, Presentation: &PresentationIntent{ScreenExpression: "SAD", Confidence: .9, VoiceStyle: "VOICE_STYLE_SOFT", ValidUntilUnixMS: until, MotionCue: "MOTION_CUE_NOD", SentenceExpression: &SentenceExpression{ContractVersion: SentenceExpressionVersion, Intent: "INTENT_AFFIRM", ActionConstraint: "ACTION_CONSTRAINT_NOD", ValidUntilUnixMS: until}}, Emoji: &EmojiExpression{ContractVersion: EmojiExpressionVersion, ParserVersion: EmojiParserVersion, MappingVersion: EmojiMappingVersion, MarkerID: "marker1", Emoji: "🎉", SourceEventSeq: 5, SourceTextSHA256: stableHash("恭喜你！🎉"), ValidUntilUnixMS: until}}
	store := NewMemoryStore()
	if err := store.SetConnectionEpoch(context.Background(), turn.Scope.SessionID, turn.Scope.ConnectionEpoch); err != nil {
		t.Fatal(err)
	}
	return turn, cap, event, store
}

func TestEmojiGatewayMappingBudgetAndNewRun(t *testing.T) {
	turn, cap, event, store := emojiFixture(t)
	ctx := context.Background()
	c := NewCoordinator(Coordinator{Terminals: store})
	first := event
	first.Emoji = nil
	first.Output.OutputSegmentID = "out:1"
	if err := c.admitEmoji(ctx, turn, cap, &first); err != nil || first.Presentation.SentenceExpression.Intent != "INTENT_NONE" || len(store.emojiClaims) != 0 {
		t.Fatal(first, err)
	}
	if err := c.admitEmoji(ctx, turn, cap, &event); err != nil {
		t.Fatal(err)
	}
	if event.Presentation.SentenceExpression.Intent != "INTENT_CELEBRATE" || event.Presentation.SentenceExpression.ActionConstraint != "ACTION_CONSTRAINT_UNSPECIFIED" || event.Presentation.ScreenExpression != "SAD" || event.Presentation.VoiceStyle != "VOICE_STYLE_SOFT" {
		t.Fatal(event.Presentation)
	}
	// Replay is the same candidate, not a second slot. Device dispatch claims
	// still decide whether the original command can be sent.
	if err := c.admitEmoji(ctx, turn, cap, &event); err != nil || event.Presentation.SentenceExpression.Intent != "INTENT_CELEBRATE" || len(store.emojiClaims) != 1 {
		t.Fatal(event, err)
	}
	next := event
	nextMarker := *event.Emoji
	nextMarker.MarkerID = "marker2"
	next.Emoji = &nextMarker
	next.Output.OutputID = "tool-continuation"
	next.Output.OutputSegmentID = "later"
	if err := c.admitEmoji(ctx, turn, cap, &next); err != nil || next.Presentation.SentenceExpression.Intent != "INTENT_NONE" {
		t.Fatal(next, err)
	}
	turn.Scope.RunID = "new-run-after-wake"
	if err := c.admitEmoji(ctx, turn, cap, &next); err != nil || next.Presentation.SentenceExpression.Intent != "INTENT_CELEBRATE" || len(store.emojiClaims) != 2 {
		t.Fatal(next, err)
	}
}

func TestEmojiNegativeDoesNotConsumeOrFallBack(t *testing.T) {
	for _, kind := range []string{"quick", "prohibited", "expired", "unknown", "version", "parser", "mapping", "unsupported", "absent"} {
		t.Run(kind, func(t *testing.T) {
			turn, cap, event, store := emojiFixture(t)
			switch kind {
			case "quick":
				event.Output.OutputLane = "SPEECH_OUTPUT_LANE_QUICK_BRIDGE"
			case "prohibited":
				turn.Text = "不要做任何动作"
			case "expired":
				event.Emoji.ValidUntilUnixMS = 1
			case "unknown":
				event.Emoji.Emoji = "💥"
			case "version":
				event.Emoji.ContractVersion = "v99"
			case "parser":
				event.Emoji.ParserVersion = "v99"
			case "mapping":
				event.Emoji.MappingVersion = "v99"
			case "unsupported":
				cap.CapabilityCards = cap.CapabilityCards[:1]
			case "absent":
				event.Emoji = nil
			}
			c := NewCoordinator(Coordinator{Terminals: store})
			if err := c.admitEmoji(context.Background(), turn, cap, &event); err != nil {
				t.Fatal(err)
			}
			if len(store.emojiClaims) != 0 || event.Presentation.MotionCue != "MOTION_CUE_NONE" || event.Presentation.SentenceExpression.Intent != "INTENT_NONE" || event.Output.Text != "恭喜你！" {
				t.Fatal(event.Presentation)
			}
		})
	}
}

func emojiClaimFixture(t *testing.T) (EmojiClaim, *MemoryStore) {
	turn, _, event, store := emojiFixture(t)
	return EmojiClaim{TenantID: turn.Scope.TenantID, DeviceID: turn.Scope.DeviceID, SessionID: turn.Scope.SessionID, RunID: turn.Scope.RunID, OutputID: event.Output.OutputID, SegmentID: event.Output.OutputSegmentID, TextSHA256: stableHash(event.Output.Text), ConnectionEpoch: turn.Scope.ConnectionEpoch, Generation: turn.Revision, AudioEpoch: turn.AudioEpoch, Marker: *event.Emoji}, store
}

func TestEmojiClaimConcurrentIdentityAndFences(t *testing.T) {
	claim, store := emojiClaimFixture(t)
	ctx := context.Background()
	var successes atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			v := claim
			v.Marker.MarkerID = fmt.Sprintf("m%d", i)
			ok, err := store.ClaimEmoji(ctx, v)
			if err != nil {
				t.Error(err)
			}
			if ok {
				successes.Add(1)
			}
		}(i)
	}
	wg.Wait()
	if successes.Load() != 1 {
		t.Fatal("multiple Run claims", successes.Load())
	}
	claim, store = emojiClaimFixture(t)
	if ok, err := store.ClaimEmoji(ctx, claim); err != nil || !ok {
		t.Fatal(err)
	}
	for _, modify := range []func(*EmojiClaim){func(c *EmojiClaim) { c.Generation++ }, func(c *EmojiClaim) { c.AudioEpoch++ }, func(c *EmojiClaim) { c.TextSHA256 = stableHash("changed") }, func(c *EmojiClaim) { c.Marker.ValidUntilUnixMS++ }, func(c *EmojiClaim) { c.Marker.MappingVersion = "future" }} {
		next := claim
		modify(&next)
		if _, err := store.ClaimEmoji(ctx, next); !errors.Is(err, ErrSentenceBindingConflict) {
			t.Fatal("changed identity accepted", err)
		}
	}
	other := claim
	other.TenantID = "another-tenant"
	if ok, err := store.ClaimEmoji(ctx, other); err != nil || !ok {
		t.Fatal("tenant isolation", err)
	}
	store.SetConnectionEpoch(ctx, claim.SessionID, claim.ConnectionEpoch+1)
	if _, err := store.ClaimEmoji(ctx, claim); !errors.Is(err, ErrStaleConnectionEpoch) {
		t.Fatal(err)
	}
	claim.ConnectionEpoch++
	if _, err := store.ClaimEmoji(ctx, claim); !errors.Is(err, ErrSentenceBindingConflict) {
		t.Fatal("reconnect relabelled", err)
	}
}

type failingEmojiStore struct{ *MemoryStore }

func (failingEmojiStore) ClaimEmoji(context.Context, EmojiClaim) (bool, error) {
	return false, errors.New("database unavailable")
}
func TestEmojiPersistenceFailureDegradesOnlyAction(t *testing.T) {
	turn, cap, event, store := emojiFixture(t)
	c := NewCoordinator(Coordinator{Terminals: failingEmojiStore{store}})
	if err := c.admitEmoji(context.Background(), turn, cap, &event); err != nil || event.Presentation.SentenceExpression.Intent != "INTENT_NONE" || event.Output.Text != "恭喜你！" {
		t.Fatal(event, err)
	}
}
