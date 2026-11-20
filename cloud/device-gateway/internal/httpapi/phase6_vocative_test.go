package httpapi

import (
	"testing"
	"time"
)

func TestPhase6VocativeContinuationCancelsAck(t *testing.T) {
	fake := &phase6SemanticEOUClassifierFake{results: []phase6SemanticEOUClassification{{IsComplete: true, ModelComplete: true, Probability: 0.8, Threshold: 0.1}}}
	s, calls := newPhase6SemanticEOUTestSession(t, fake, 400*time.Millisecond)
	s.followupLatest.WakeWords = []string{"孙悟空", "大圣"}
	setPhase6SemanticEOUMeasuredSilence(s, 7, 600*time.Millisecond)
	s.queuePhase6SemanticEOU(phase6FinalASRInput{ClientTurnID: "turn-1", UtteranceID: "u1", Text: "大圣。", AudioEpoch: 7, Revision: 1})
	s.queuePhase6SemanticEOU(phase6FinalASRInput{ClientTurnID: "turn-1", UtteranceID: "u2", Text: "向左转", AudioEpoch: 7, Revision: 2})
	call := receivePhase6SemanticEOUCall(t, calls)
	if call.Text != "大圣向左转" {
		t.Fatalf("body lost: %+v", call)
	}
	select {
	case duplicate := <-calls:
		t.Fatalf("duplicate ack: %+v", duplicate)
	case <-time.After(1100 * time.Millisecond):
	}
}

func TestPhase6VocativeDuplicateKeepsDeadlineAndSpeechCancels(t *testing.T) {
	fake := &phase6SemanticEOUClassifierFake{calls: make(chan string, 4)}
	s, calls := newPhase6SemanticEOUTestSession(t, fake, 400*time.Millisecond)
	s.followupLatest.WakeWords = []string{"大圣"}
	input := phase6FinalASRInput{ClientTurnID: "turn-1", UtteranceID: "u1", Text: "大圣。", AudioEpoch: 7, Revision: 1}
	s.queuePhase6SemanticEOU(input)
	first := s.phase6SemanticEOU.vocativeAt
	s.queuePhase6SemanticEOU(input)
	if !s.phase6SemanticEOU.vocativeAt.Equal(first) {
		t.Fatal("duplicate extended deadline")
	}
	s.refreshPhase6SemanticEOUVoiceActivity(time.Now().Add(time.Second), 7)
	select {
	case got := <-calls:
		t.Fatalf("ack after speech: %+v", got)
	case <-time.After(1100 * time.Millisecond):
	}
	select {
	case text := <-fake.calls:
		t.Fatalf("vocative called EOU model: %q", text)
	default:
	}
}

func TestPhase6VocativeIdentityIndependentOfLegacyPolicy(t *testing.T) {
	s := &Session{}
	s.applyLatestFollowupRuntimeConfig(9, normalizedConsumerInteractionConfig{}, consumerRuntimeResolvedWakeWord{
		Enabled: true, Primary: "孙悟空", Aliases: []string{"大圣"}, ConfigRevision: 9, Source: "persona_wake_words",
	})
	if !s.phase6StandaloneVocative("哎，大圣啊") || s.phase6StandaloneVocative("大圣向左转") {
		t.Fatal("identity projection lost or request swallowed")
	}
}

func TestPhase6VocativeAdmitsOnceAfterGuard(t *testing.T) {
	fake := &phase6SemanticEOUClassifierFake{calls: make(chan string, 4)}
	s, calls := newPhase6SemanticEOUTestSession(t, fake, 400*time.Millisecond)
	s.followupLatest.WakeWords = []string{"大圣"}
	start := time.Now()
	input := phase6FinalASRInput{ClientTurnID: "turn-1", UtteranceID: "u1", Text: "大圣。", AudioEpoch: 7, Revision: 1}
	s.queuePhase6SemanticEOU(input)
	s.queuePhase6SemanticEOU(input)
	select {
	case call := <-calls:
		if time.Since(start) < 900*time.Millisecond {
			t.Fatal("guard skipped")
		}
		if call.Text != "大圣。" {
			t.Fatalf("unexpected text %q", call.Text)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no acknowledgement turn")
	}
	select {
	case duplicate := <-calls:
		t.Fatalf("duplicate: %+v", duplicate)
	case <-time.After(100 * time.Millisecond):
	}
	select {
	case text := <-fake.calls:
		t.Fatalf("model invoked: %s", text)
	default:
	}
}
