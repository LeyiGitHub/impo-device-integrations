package phase6

import (
	"context"
	"testing"
)

// Exercises the real Coordinator -> synthesis -> audio identity -> frozen
// binding path. Playback/actuators are doubles, not physical-device evidence.
func TestEmojiPipelineBindsSecondSentenceNotFirstOrContinuation(t *testing.T) {
	turn, cap, second, store := emojiFixture(t)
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
	if len(result.PlaybackTerminals) != 2 || len(result.DeliveryErrors) != 0 || adapter.exec.SentenceBinding == nil {
		t.Fatalf("pipeline=%+v exec=%+v", result, adapter.exec)
	}
	b := adapter.exec.SentenceBinding
	if b.OutputSegmentID != second.Output.OutputSegmentID || b.Expression.Intent != "INTENT_CELEBRATE" || b.TextSHA256 != stableHash(second.Output.Text) || b.DevicePlaybackGeneration != 42 || b.RuntimeGeneration != turn.Revision {
		t.Fatalf("wrong segment or mixed generations: %+v", b)
	}
	next := second
	nextMarker := *second.Emoji
	nextMarker.MarkerID = "continuation"
	next.Emoji = &nextMarker
	next.Output.OutputID = "tool-continuation"
	next.Output.OutputSegmentID = "third"
	if err := c.handleRuntimeEvent(context.Background(), &result, turn, cap, next); err != nil {
		t.Fatal(err)
	}
	if playback.stream.request.SentenceExpression.Intent != "INTENT_NONE" || len(store.emojiClaims) != 1 || len(result.PlaybackTerminals) != 3 {
		t.Fatalf("continuation consumed twice: %+v", result)
	}
}
