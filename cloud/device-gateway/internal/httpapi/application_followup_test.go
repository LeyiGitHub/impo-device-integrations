package httpapi

import (
	"context"
	"errors"
	"testing"
	"time"

	speechidentityv1 "device-gateway/api/gen/speechidentity/v1"
	"device-gateway/internal/phase6"
)

type applicationFollowupCoordinator struct {
	*continuousTurnCoordinator
	eventErr error
	replace  bool
}

func (c *applicationFollowupCoordinator) ProcessApplicationEvent(_ context.Context, _, _ string) (phase6.ProcessResult, error) {
	c.session.agentStateMu.Lock()
	c.session.agentTurnID = "canonical-application-turn"
	c.session.agentRunID = "canonical-application-run"
	if c.replace {
		c.session.phase6ClientTurnID = "replacement-client"
		c.session.phase6TurnInFlight = true
	}
	c.session.agentStateMu.Unlock()
	return phase6.ProcessResult{SurfaceRevision: 1, AgentTerminals: []phase6.TerminalRecord{{Status: phase6.TerminalStatusCompleted}}}, c.eventErr
}

func TestApplicationAnnouncementFollowupStartsFreshSpeechTurn(t *testing.T) {
	for _, failed := range []bool{false, true} {
		name := "completed"
		if failed {
			name = "failed"
		}
		t.Run(name, func(t *testing.T) {
			classifier := &phase6SemanticEOUClassifierFake{results: []phase6SemanticEOUClassification{{IsComplete: true}, {IsComplete: true}}}
			s, _ := newPhase6SemanticEOUTestSession(t, classifier, 50*time.Millisecond)
			setPhase6SemanticEOUMeasuredSilence(s, 7, 600*time.Millisecond)
			stream := &phase6SpeechIdentityStream{audioEpoch: 7}
			s.phase6Speech = stream
			c := &applicationFollowupCoordinator{continuousTurnCoordinator: &continuousTurnCoordinator{session: s, calls: make(chan phase6FinalASRInput, 4)}}
			if failed {
				c.eventErr = errors.New("delivery failed")
			}
			s.phase6 = c
			for i, text := range []string{"你刚才怎么走的？", "每走一步说一句。"} {
				_ = s.processPhase6ApplicationAnnouncement(t.Context(), applicationAnnouncement{EventID: name + string(rune('a'+i)), Instruction: "落子解说"})
				s.agentStateMu.Lock()
				settled := s.phase6TurnCompleted
				s.agentStateMu.Unlock()
				if !settled {
					t.Fatal("application terminal did not settle its owned turn")
				}
				s.submitPhase6SpeechIdentityFinal(stream, &speechidentityv1.RecognizeEvent{Type: "utterance_committed", UtteranceId: string(rune('1' + i)), Text: text, ShouldSubmit: true, Revision: 1})
				got := receivePhase6SemanticEOUCall(t, c.calls)
				if got.ClientTurnID == "canonical-application-turn" || got.Text != text {
					t.Fatalf("followup reused application: %+v", got)
				}
				// Settle deterministically before simulating the next independent event.
				s.finishPhase6Turn(got)
			}
		})
	}
}

func TestApplicationAnnouncementLateFinishCannotSettleReplacement(t *testing.T) {
	s, _ := newPhase6SemanticEOUTestSession(t, &phase6SemanticEOUClassifierFake{}, time.Second)
	c := &applicationFollowupCoordinator{continuousTurnCoordinator: &continuousTurnCoordinator{session: s, calls: make(chan phase6FinalASRInput, 1)}, replace: true}
	s.phase6 = c
	_ = s.processPhase6ApplicationAnnouncement(t.Context(), applicationAnnouncement{EventID: "late", Instruction: "move"})
	s.agentStateMu.Lock()
	defer s.agentStateMu.Unlock()
	if s.phase6ClientTurnID != "replacement-client" || !s.phase6TurnInFlight || s.phase6TurnCompleted {
		t.Fatal("old application completion changed replacement")
	}
}

func TestApplicationEventAdmissionPreservesCaptureEpoch(t *testing.T) {
	for _, epoch := range []uint64{2, 7, 19} {
		admission := phase6ApplicationEventAdmission{input: phase6FinalASRInput{AudioEpoch: int64(epoch), Text: "move", UtteranceID: "event"}}
		final, err := admission.FinalTurn(t.Context(), phase6.SpeechRequest{AudioEpoch: epoch})
		if err != nil || final.AudioEpoch != epoch || final.Modality != phase6.RuntimeInputModalityEvent {
			t.Fatalf("final epoch=%d want=%d err=%v", final.AudioEpoch, epoch, err)
		}
	}
	for _, tc := range []struct {
		captured  int64
		requested uint64
	}{{0, 0}, {7, 1}, {-1, 7}} {
		_, err := (phase6ApplicationEventAdmission{input: phase6FinalASRInput{AudioEpoch: tc.captured, Text: "move"}}).FinalTurn(t.Context(), phase6.SpeechRequest{AudioEpoch: tc.requested})
		if err == nil {
			t.Fatalf("accepted missing or mismatched capture epoch: %+v", tc)
		}
	}
}
