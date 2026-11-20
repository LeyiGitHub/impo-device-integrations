package phase6

import (
	"context"
	"testing"
)

type preparedPlayback struct {
	fakeStreamingPlayback
	request *PlaybackRequest
}

func (p *preparedPlayback) PrepareSentence(_ context.Context, r PlaybackRequest) { p.request = &r }

type preparationSynthesis struct {
	fakeSynthesis
	check func(SpeechIntent)
}

func (s *preparationSynthesis) Synthesize(ctx context.Context, i SpeechIntent, emit func(PCMFrame) error) (TerminalRecord, error) {
	s.check(i)
	return s.fakeSynthesis.Synthesize(ctx, i, emit)
}

func TestSentencePreparationPrecedesSynthesisAndDoesNotAuthorizeAudio(t *testing.T) {
	for _, empty := range []bool{false, true} {
		turn, cap, event, store := directEmojiFixture(t)
		p := &preparedPlayback{}
		syn := &preparationSynthesis{check: func(i SpeechIntent) {
			if p.request == nil || p.request.DeliveryID != i.DeliveryID || p.request.SentenceExpression.Emoji != event.Emoji.Emoji || p.beginCalls != 0 {
				t.Fatal("preparation missing, mismatched or playback started before synthesis")
			}
		}}
		if !empty {
			syn.chunks = []PCMFrame{{Seq: 1, PCM: []byte{1, 0}, SampleRate: 24000, Channels: 1, Codec: "pcm_s16le"}}
		}
		c := NewCoordinator(Coordinator{Terminals: store, Surfaces: store, Playback: p, Synthesis: syn})
		if err := c.admitEmoji(context.Background(), turn, cap, &event); err != nil {
			t.Fatal(err)
		}
		var result ProcessResult
		_ = c.synthesizeAndPlay(context.Background(), &result, turn, event.Output, event.Presentation, nil)
		if empty && p.beginCalls != 0 {
			t.Fatal("empty TTS authorized playback")
		}
		if !empty && p.beginCalls != 1 {
			t.Fatal("normal playback not retained")
		}
		b := SentenceAudioBinding{TenantID: turn.Scope.TenantID, DeviceID: turn.Scope.DeviceID, SessionID: turn.Scope.SessionID, RunID: turn.Scope.RunID, OutputSegmentID: event.Output.OutputSegmentID}
		if SentencePreparationCueID(*p.request) != "motion_"+b.key() {
			t.Fatal("selection identity drift")
		}
	}
}
