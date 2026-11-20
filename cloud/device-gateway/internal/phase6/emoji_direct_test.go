package phase6

import (
	"context"
	"device-gateway/internal/robot"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func directEmojiFixture(t *testing.T) (FinalTurn, CapabilitySnapshot, RuntimeEvent, *MemoryStore) {
	turn, cap, event, store := emojiFixture(t)
	card := SentenceExpressionCapabilityCard()
	card.SupportedOperations = []string{"emoji_direct:" + robot.DirectEmojiMappingVersion}
	cap.CapabilityCards = []DeviceCapabilityCard{card, *EmojiCapabilityCard(card)}
	event.Emoji.MappingVersion = robot.DirectEmojiMappingVersion
	return turn, cap, event, store
}

func TestScreenlessDirectProfileSuppressesEmotionButPreservesVoice(t *testing.T) {
	for _, mode := range []string{"quick", "main_without_emoji", "emoji_disabled", "screen_device"} {
		t.Run(mode, func(t *testing.T) {
			turn, cap, event, store := directEmojiFixture(t)
			cap.SupportsScreen, cap.SupportedScreenEffects = false, nil
			event.Emoji = nil
			if mode == "quick" {
				event.Output.OutputLane = "SPEECH_OUTPUT_LANE_QUICK_BRIDGE"
			}
			if mode == "emoji_disabled" {
				cap.CapabilityCards = cap.CapabilityCards[:1]
			}
			if mode == "screen_device" {
				cap.SupportsScreen, cap.SupportedScreenEffects = true, []string{"SAD"}
			}
			c := NewCoordinator(Coordinator{Terminals: store})
			if err := c.admitEmoji(context.Background(), turn, cap, &event); err != nil {
				t.Fatal(err)
			}
			if (event.Presentation.ScreenExpression != "") != (mode == "screen_device") || event.Presentation.VoiceStyle != "VOICE_STYLE_SOFT" || event.Output.Text != "恭喜你！" {
				t.Fatal("emotion pose or voice regression", event)
			}
		})
	}
}

func TestDirectEmojiAllVocabularyFreezesWithoutIntents(t *testing.T) {
	if len(robot.DirectEmojiMeanings) != 41 {
		t.Fatal("vocabulary drift")
	}
	for emoji := range robot.DirectEmojiMeanings {
		t.Run(emoji, func(t *testing.T) {
			turn, cap, event, store := directEmojiFixture(t)
			event.Emoji.Emoji = emoji
			c := NewCoordinator(Coordinator{Terminals: store})
			if err := c.admitEmoji(context.Background(), turn, cap, &event); err != nil {
				t.Fatal(err)
			}
			ex := event.Presentation.SentenceExpression
			if ex.Emoji != emoji || ex.EmojiMapping != robot.DirectEmojiMappingVersion || ex.Intent != "INTENT_NONE" || event.Presentation.ScreenExpression != "" || event.Presentation.VoiceStyle != "VOICE_STYLE_SOFT" {
				t.Fatal("direct path competed with emotion or converted to intent", event.Presentation)
			}
			f, _ := sentenceDeviceFixture(t)
			f.Binding.Expression = *ex
			f.Device.CapabilityRevision = robot.LocalEmojiCapabilityRevision
			caps := robot.PresentationCapabilities{SchemaVersion: robot.SemanticCapabilitiesVersion, DeviceBootID: f.Device.DeviceBootID,
				CapabilityRevision: robot.LocalEmojiCapabilityRevision, CoordinationProtocol: "multimodal.v1", SegmentIdentity: true, UnifiedCancel: true, MaxCuesPerPlan: 2,
				SemanticTokens: map[string][]string{}}
			raw, _ := json.Marshal(caps)
			frozen, err := FreezeSentenceCommand(f.Binding, f.Device, robot.PresentationAdvertisement(raw), time.Now())
			if err != nil {
				t.Fatal(err)
			}
			if err := frozen.validate(); err != nil {
				t.Fatal(err)
			}
			// Unsupported local rendering closes only the cue, never as success.
			skipped := executionFor(frozen, false)
			skipped.State, skipped.ReasonCode = "SKIPPED", "UNSUPPORTED_EMOJI"
			skippedRaw, _ := json.Marshal(skipped)
			if _, err := DecodeSentenceExecution(skippedRaw); err != nil {
				t.Fatal("unsupported emoji receipt rejected", err)
			}
			outcome, err := SummarizeSentenceExecution(frozen, receiptScope(frozen), []SentenceDeviceExecution{skipped})
			if err != nil || !outcome.Closed || outcome.Status != TerminalStatusSkipped {
				t.Fatal("unsupported emoji must close as skipped", outcome, err)
			}
			for _, invalid := range []SentenceDeviceExecution{
				{Phase: "TERMINAL", State: "SKIPPED", ReasonCode: "UNSUPPORTED_EMOJI", Modality: "MOTION", CapabilityRevision: robot.LocalEmojiCapabilityRevision},
				{Phase: "INITIAL", State: "SKIPPED", ReasonCode: "UNSUPPORTED_EMOJI", Modality: "EXPRESSION", CapabilityRevision: robot.LocalEmojiCapabilityRevision},
				{Phase: "INITIAL", State: "SKIPPED", ReasonCode: "UNSUPPORTED_EMOJI", Modality: "MOTION", CapabilityRevision: robot.EmojiPerformanceCapabilityRevision},
			} {
				if validSentenceExecutionState(invalid) {
					t.Fatal("unsupported emoji receipt accepted outside v2 initial motion", invalid)
				}
			}
			var schedule SentenceDeviceSchedule
			json.Unmarshal([]byte(frozen.Payload), &schedule)
			if len(schedule.Cues) != 1 || schedule.Cues[0].SemanticToken != emoji || schedule.Cues[0].ActionConstraint != "" || schedule.Cues[0].Modality != "MOTION" {
				t.Fatal(schedule)
			}
			if strings.Contains(frozen.Payload, "CELEBRATE") || strings.Contains(frozen.Payload, "AFFIRM") {
				t.Fatal(frozen.Payload)
			}
			if err := c.admitEmoji(context.Background(), turn, cap, &event); err != nil || len(store.emojiClaims) != 1 {
				t.Fatal("replay", err)
			}
			event.Emoji.MarkerID = "another-marker"
			event.Output.OutputSegmentID = "next-sentence"
			if err := c.admitEmoji(context.Background(), turn, cap, &event); err != nil || event.Presentation.SentenceExpression.Emoji != "" {
				t.Fatal("Run budget", err)
			}
			// Full-body and emotion cannot be frozen as competing motor commands.
			f.Binding.ScreenExpression = "HAPPY"
			if _, err := FreezeSentenceCommand(f.Binding, f.Device, robot.PresentationAdvertisement(raw), time.Now()); err == nil {
				t.Fatal("antenna conflict accepted")
			}
		})
	}
}

func TestDirectEmojiFailClosedWithoutLegacyFallback(t *testing.T) {
	for _, kind := range []string{"old_mapping", "state", "unknown", "quick", "prohibited", "missing_card", "ambiguous", "expired"} {
		t.Run(kind, func(t *testing.T) {
			turn, cap, event, store := directEmojiFixture(t)
			switch kind {
			case "old_mapping":
				event.Emoji.MappingVersion = EmojiMappingVersion
			case "state":
				event.Emoji.Emoji = "😴"
			case "unknown":
				event.Emoji.Emoji = "💥"
			case "quick":
				event.Output.OutputLane = "SPEECH_OUTPUT_LANE_QUICK_BRIDGE"
			case "prohibited":
				turn.Text = "不要做任何动作"
			case "missing_card":
				cap.CapabilityCards = cap.CapabilityCards[:1]
			case "ambiguous":
				cap.CapabilityCards[1].SupportedOperations = append(cap.CapabilityCards[1].SupportedOperations, "mapping:"+EmojiMappingVersion)
			case "expired":
				event.Emoji.ValidUntilUnixMS = 1
			}
			c := NewCoordinator(Coordinator{Terminals: store})
			if err := c.admitEmoji(context.Background(), turn, cap, &event); err != nil {
				t.Fatal(err)
			}
			if len(store.emojiClaims) != 0 || event.Presentation.SentenceExpression.Emoji != "" || event.Presentation.SentenceExpression.Intent != "INTENT_NONE" || event.Presentation.MotionCue != "MOTION_CUE_NONE" {
				t.Fatal(event.Presentation)
			}
		})
	}
}

func TestLegacyDirectEmojiDeviceStillRequiresAdvertisedSupport(t *testing.T) {
	f, _ := sentenceDeviceFixture(t)
	f.Binding.Expression = SentenceExpression{ContractVersion: SentenceExpressionVersion,
		Intent: "INTENT_NONE", ActionConstraint: "ACTION_CONSTRAINT_UNSPECIFIED",
		Emoji: "🎉", EmojiMapping: robot.DirectEmojiMappingVersion, ValidUntilUnixMS: time.Now().Add(time.Minute).UnixMilli()}
	f.Device.CapabilityRevision = robot.EmojiPerformanceCapabilityRevision
	caps := robot.PresentationCapabilities{SchemaVersion: robot.SemanticCapabilitiesVersion, DeviceBootID: f.Device.DeviceBootID,
		CapabilityRevision: robot.EmojiPerformanceCapabilityRevision, CoordinationProtocol: "multimodal.v1",
		SegmentIdentity: true, UnifiedCancel: true, MaxCuesPerPlan: 2,
		SemanticTokens: map[string][]string{"MOTION": {"🎉"}, "EXPRESSION": {"HAPPY"}}}
	raw, _ := json.Marshal(caps)
	if _, err := FreezeSentenceCommand(f.Binding, f.Device, robot.PresentationAdvertisement(raw), time.Now()); err != nil {
		t.Fatal("legacy supported emoji rejected", err)
	}
	f.Binding.Expression.Emoji = "🙏"
	if _, err := FreezeSentenceCommand(f.Binding, f.Device, robot.PresentationAdvertisement(raw), time.Now()); err == nil {
		t.Fatal("legacy device cannot handle v2 unknown-emoji semantics")
	}
}

func TestDirectEmojiPipelineRetainsIdentityInSecondSentence(t *testing.T) {
	turn, cap, second, store := directEmojiFixture(t)
	turn.Capability = cap
	adapter := &recordingPresentationAdapter{}
	playback := &sentenceStreamPlayback{}
	c := NewCoordinator(Coordinator{Terminals: store, Surfaces: store, Adapter: adapter, Playback: playback, Synthesis: &fakeSynthesis{chunks: []PCMFrame{{Seq: 1, PCM: []byte{1, 0}, SampleRate: 24000, Channels: 1, Codec: "pcm_s16le"}}}})
	first := second
	first.Emoji = nil
	first.Output.OutputSegmentID = "first"
	first.Output.Text = "入职带上身份证。"
	first.Output.Final = false
	var result ProcessResult
	for _, event := range []RuntimeEvent{first, second} {
		if err := c.handleRuntimeEvent(context.Background(), &result, turn, cap, event); err != nil {
			t.Fatal(err)
		}
	}
	b := adapter.exec.SentenceBinding
	if b == nil || b.OutputSegmentID != second.Output.OutputSegmentID || b.Expression.Emoji != "🎉" || b.Expression.Intent != "INTENT_NONE" || b.ScreenExpression != "" || b.DevicePlaybackGeneration != 42 || b.RuntimeGeneration != turn.Revision {
		t.Fatalf("binding=%+v", b)
	}
	if !playback.stream.request.SentenceCapability.SupportsSentenceExpression() || len(result.PlaybackTerminals) != 2 || len(result.DeliveryErrors) != 0 {
		t.Fatal(result)
	}
	ops := playback.stream.request.SentenceCapability.CapabilityCards[0].SupportedOperations
	if !strings.HasPrefix(ops[0], "emoji_direct:") {
		t.Fatal("media writer lost direct capability", ops)
	}
}
