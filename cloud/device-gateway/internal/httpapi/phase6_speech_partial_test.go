package httpapi

import (
	speechidentityv1 "device-gateway/api/gen/speechidentity/v1"
	"testing"
	"time"
)

func TestPhase6PartialBuffersWithoutInventingFinal(t *testing.T) {
	fake := &phase6SemanticEOUClassifierFake{calls: make(chan string, 4), results: []phase6SemanticEOUClassification{{IsComplete: true}}}
	s, calls := newPhase6SemanticEOUTestSession(t, fake, 50*time.Millisecond)
	stream := &phase6SpeechIdentityStream{audioEpoch: 7}
	s.phase6Speech = stream
	s.updatePhase6SpeechPartial(stream, &speechidentityv1.RecognizeEvent{Type: "transcript_partial", SentenceId: 1, Text: "帮我查"})
	s.updatePhase6SpeechPartial(stream, &speechidentityv1.RecognizeEvent{Type: "transcript_partial", SentenceId: 1, Text: "帮我查明天天气"})
	select {
	case <-fake.calls:
		t.Fatal("partial called classifier")
	default:
	}
	select {
	case <-calls:
		t.Fatal("partial fabricated admission")
	case <-time.After(60 * time.Millisecond):
	}
	setPhase6SemanticEOUMeasuredSilence(s, 7, 600*time.Millisecond)
	s.submitPhase6SpeechIdentityFinal(stream, &speechidentityv1.RecognizeEvent{UtteranceId: "1", Text: "帮我查明天的天气", Revision: 1, ShouldSubmit: true})
	in := receivePhase6SemanticEOUCall(t, calls)
	if in.Text != "帮我查明天的天气" {
		t.Fatalf("final must replace partial: %s", in.Text)
	}
}

func TestPhase6PartialRefreshesHoldAndFencesStaleDecision(t *testing.T) {
	fake := &phase6SemanticEOUClassifierFake{calls: make(chan string, 4)}
	s, calls := newPhase6SemanticEOUTestSession(t, fake, time.Second)
	stream := &phase6SpeechIdentityStream{audioEpoch: 7}
	s.phase6Speech = stream
	st := &s.phase6SemanticEOU
	st.clientTurnID = "turn-1"
	st.generation = 1
	st.latest = phase6FinalASRInput{ClientTurnID: "turn-1", UtteranceID: "1", Text: "我想", AudioEpoch: 7, Revision: 1}
	st.accumulator.Merge("1", "我想")
	st.hardDeadline = time.Now().Add(3 * time.Second)
	s.holdPhase6SemanticEOU("turn-1", 1, time.Second, "hold")
	s.updatePhase6SpeechPartial(stream, &speechidentityv1.RecognizeEvent{Type: "transcript_partial", UtteranceId: "1", Text: "我想听故事"})
	st.mu.Lock()
	generation := st.generation
	deadline := st.holdDeadline
	window := st.holdWindow
	text := st.accumulator.Text()
	st.mu.Unlock()
	if generation != 2 || text != "我想听故事" || window != time.Second {
		t.Fatalf("state %d %q %v", generation, text, window)
	}
	s.admitPhase6SemanticEOU("turn-1", 1, "stale_model_complete")
	select {
	case <-calls:
		t.Fatal("stale decision admitted")
	default:
	}
	s.updatePhase6SpeechPartial(stream, &speechidentityv1.RecognizeEvent{Type: "transcript_partial", UtteranceId: "1", Text: "我想听故事"})
	st.mu.Lock()
	same := st.generation == generation && st.holdDeadline.Equal(deadline)
	st.mu.Unlock()
	if !same {
		t.Fatal("duplicate text extended deadline")
	}
	select {
	case <-fake.calls:
		t.Fatal("partial called classifier")
	default:
	}
	s.admitPhase6SemanticEOU("turn-1", generation, "semantic_eou_hold_expired")
	if got := receivePhase6SemanticEOUCall(t, calls); got.Text != "我想听故事" {
		t.Fatal(got.Text)
	}
}

func TestPhase6PartialCannotUseRetiredStream(t *testing.T) {
	s, _ := newPhase6SemanticEOUTestSession(t, &phase6SemanticEOUClassifierFake{}, time.Second)
	current := &phase6SpeechIdentityStream{audioEpoch: 7}
	s.phase6Speech = current
	s.updatePhase6SpeechPartial(&phase6SpeechIdentityStream{audioEpoch: 6}, &speechidentityv1.RecognizeEvent{UtteranceId: "1", Text: "旧内容"})
	if s.phase6SemanticEOU.accumulator.Text() != "" {
		t.Fatal("invalid partial altered state")
	}
}

func TestPhase6RecalledPartialRetainsEarlierFragments(t *testing.T) {
	fake := &phase6SemanticEOUClassifierFake{results: []phase6SemanticEOUClassification{{IsComplete: true}}}
	s, calls := newPhase6SemanticEOUTestSession(t, fake, time.Second)
	stream := &phase6SpeechIdentityStream{audioEpoch: 7}
	s.phase6Speech = stream
	seed := phase6SemanticEOUTranscriptAccumulator{}
	seed.Merge("1", "帮我查一下")
	seed.Merge("2", "明天天气")
	s.phase6Recall = &phase6SemanticRecall{claimed: true, audioEpoch: 7, transcript: seed}
	s.phase6SemanticEOU.admitted = true
	s.updatePhase6SpeechPartial(stream, &speechidentityv1.RecognizeEvent{Type: "transcript_partial", UtteranceId: "2", Text: seed.Text()})
	setPhase6SemanticEOUMeasuredSilence(s, 7, 600*time.Millisecond)
	s.submitPhase6SpeechIdentityFinal(stream, &speechidentityv1.RecognizeEvent{UtteranceId: "2", Text: "明天北京的天气", Revision: 2, ShouldSubmit: true})
	in := receivePhase6SemanticEOUCall(t, calls)
	if in.Text != "帮我查一下明天北京的天气" {
		t.Fatalf("lost prior fragment: %s", in.Text)
	}
}
