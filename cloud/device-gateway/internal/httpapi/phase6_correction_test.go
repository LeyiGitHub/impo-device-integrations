package httpapi

import (
	speechidentityv1 "device-gateway/api/gen/speechidentity/v1"
	"testing"
	"time"
)

func TestPhase6CorrectionDuringHoldSubmitsFullTranscript(t *testing.T) {
	classifier := &phase6SemanticEOUClassifierFake{calls: make(chan string, 4)}
	session, calls := newPhase6SemanticEOUTestSession(t, classifier, 150*time.Millisecond)
	stream := &phase6SpeechIdentityStream{audioEpoch: 7}
	session.phase6Speech = stream
	session.submitPhase6SpeechIdentityFinal(stream, &speechidentityv1.RecognizeEvent{
		Type: "utterance_committed", UtteranceId: "1", Text: "你帮我查一下", Revision: 1, ShouldSubmit: true,
	})
	<-classifier.calls
	session.phase6SemanticEOU.mu.Lock()
	oldGeneration := session.phase6SemanticEOU.generation
	session.phase6SemanticEOU.mu.Unlock()
	session.correctPhase6SpeechIdentityFinal(stream, &speechidentityv1.RecognizeEvent{
		Type: "utterance_correction", UtteranceId: "1", Text: "你帮我查一下，明天北京的天气。", Revision: 2,
	})
	<-classifier.calls
	// Simulate the old timer already having fired when correction arrived.
	session.admitPhase6SemanticEOU("turn-1", oldGeneration, "stale_timer")
	call := receivePhase6SemanticEOUCall(t, calls)
	if call.Text != "你帮我查一下，明天北京的天气。" {
		t.Fatalf("lost corrected transcript: %q", call.Text)
	}
	select {
	case extra := <-calls:
		t.Fatalf("duplicate admission: %+v", extra)
	case <-time.After(200 * time.Millisecond):
	}
}

func TestPhase6CorrectionRejectsStaleOrUnownedSnapshot(t *testing.T) {
	for _, reason := range []string{"old_revision", "other_utterance", "old_stream", "old_epoch", "admitted"} {
		t.Run(reason, func(t *testing.T) {
			classifier := &phase6SemanticEOUClassifierFake{calls: make(chan string, 4), wait: true}
			session, _ := newPhase6SemanticEOUTestSession(t, classifier, time.Second)
			stream := &phase6SpeechIdentityStream{audioEpoch: 7}
			session.phase6Speech = stream
			session.submitPhase6SpeechIdentityFinal(stream, &speechidentityv1.RecognizeEvent{Type: "utterance_committed", UtteranceId: "1", Text: "原文", Revision: 2, ShouldSubmit: true})
			<-classifier.calls
			event := &speechidentityv1.RecognizeEvent{Type: "utterance_correction", UtteranceId: "1", Text: "不可替换", Revision: 3}
			switch reason {
			case "old_revision":
				event.Revision = 1
			case "other_utterance":
				event.UtteranceId = "2"
			case "old_stream":
				stream = &phase6SpeechIdentityStream{audioEpoch: 7}
			case "old_epoch":
				session.agentStateMu.Lock()
				session.audioEpoch = 8
				session.agentStateMu.Unlock()
			case "admitted":
				session.agentStateMu.Lock()
				session.phase6TurnInFlight = true
				session.agentStateMu.Unlock()
				session.phase6SemanticEOU.mu.Lock()
				session.phase6SemanticEOU.admitted = true
				session.phase6SemanticEOU.mu.Unlock()
			}
			session.correctPhase6SpeechIdentityFinal(stream, event)
			session.phase6SemanticEOU.mu.Lock()
			got := session.phase6SemanticEOU.accumulator.Text()
			session.phase6SemanticEOU.mu.Unlock()
			if got != "原文" {
				t.Fatalf("stale correction applied: %q", got)
			}
		})
	}
}
