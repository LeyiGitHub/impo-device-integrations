package httpapi

import (
	"context"
	speechidentityv1 "device-gateway/api/gen/speechidentity/v1"
	"device-gateway/internal/phase6"
	"testing"
	"time"
)

func TestPhase6SemanticSnapshotReachesFinalTurnAdapter(t *testing.T) {
	for _, admitted := range []bool{false, true} {
		event := &speechidentityv1.RecognizeEvent{Text: "明天北京的天气", UtteranceId: "2", Revision: 1, ShouldSubmit: false, Identity: "OWNER_CONFIRMED"}
		in := phase6FinalASRInput{Text: "你帮我查一下明天北京的天气", Revision: 3, EOUReason: "semantic_eou_complete", SpeechIdentityFinal: event, SemanticEOUAdmitted: admitted}
		turn, err := (phase6FinalASRAdmission{input: in}).FinalTurn(context.Background(), phase6.SpeechRequest{})
		if err != nil {
			t.Fatal(err)
		}
		if admitted && (turn.Text != in.Text || turn.ContentSHA256 != phase6TextHash(in.Text) || !turn.ShouldSubmit || turn.Revision != 3) {
			t.Fatalf("admitted snapshot lost: %+v", turn)
		}
		if !admitted && (turn.ShouldSubmit || turn.Text != event.Text) {
			t.Fatalf("unadmitted provider evidence overridden: %+v", turn)
		}
		if event.ShouldSubmit || event.Text != "明天北京的天气" {
			t.Fatal("provider evidence mutated")
		}
	}
}

func TestPhase6QualityOnlyRecoveryPreservesIdentityGate(t *testing.T) {
	for _, identity := range []string{"OWNER_CONFIRMED", "IDENTITY_UNAVAILABLE", "NON_OWNER"} {
		t.Run(identity, func(t *testing.T) {
			s, calls := newPhase6SemanticEOUTestSession(t, &phase6SemanticEOUClassifierFake{results: []phase6SemanticEOUClassification{{IsComplete: true}}}, 30*time.Millisecond)
			stream := &phase6SpeechIdentityStream{audioEpoch: 7}
			s.phase6Speech = stream
			s.easyTurnV2BargeInUntil = time.Now().Add(time.Minute)
			s.easyTurnV2BargeInStartedAt = time.Now().Add(-time.Second)
			s.easyTurnV2BargeInAudioEpoch = 7
			s.easyTurnV2BargeInWindowID = 19
			setPhase6SemanticEOUMeasuredSilence(s, 7, 600*time.Millisecond)
			s.admitPhase6SpeechEndpoint(stream, &speechidentityv1.RecognizeEvent{Type: "utterance_committed", Text: "是吗", UtteranceId: "2", Revision: 1, Identity: identity, QualityStatus: "REJECTED", DecisionReason: "transcript_quality_rejected"})
			if identity == "NON_OWNER" {
				select {
				case in := <-calls:
					t.Fatalf("identity rejection bypassed: %+v", in)
				case <-time.After(60 * time.Millisecond):
				}
				return
			}
			in := receivePhase6SemanticEOUCall(t, calls)
			turn, err := (phase6FinalASRAdmission{input: in}).FinalTurn(context.Background(), phase6.SpeechRequest{})
			if err != nil || !turn.ShouldSubmit || turn.Text != "是吗" {
				t.Fatalf("recovery lost at adapter: %+v %v", turn, err)
			}
		})
	}
}

func TestPhase6InterruptedCorrectionCanReplaceCompletedUtterance(t *testing.T) {
	s, calls := newPhase6SemanticEOUTestSession(t, &phase6SemanticEOUClassifierFake{results: []phase6SemanticEOUClassification{{IsComplete: true}}}, 30*time.Millisecond)
	stream := &phase6SpeechIdentityStream{audioEpoch: 7}
	s.phase6Speech = stream
	s.phase6TurnCompleted = true
	s.agentTurnUtteranceID = "1"
	s.easyTurnV2BargeInUntil = time.Now().Add(time.Minute)
	s.easyTurnV2BargeInStartedAt = time.Now().Add(-time.Second)
	s.easyTurnV2BargeInAudioEpoch = 7
	s.easyTurnV2BargeInWindowID = 19
	setPhase6SemanticEOUMeasuredSilence(s, 7, 600*time.Millisecond)
	s.correctPhase6SpeechIdentityFinal(stream, &speechidentityv1.RecognizeEvent{Type: "utterance_correction", Text: "别说了，给我讲个笑话", UtteranceId: "1", Revision: 2, Identity: "OWNER_CONFIRMED", QualityStatus: "ACCEPTED"})
	in := receivePhase6SemanticEOUCall(t, calls)
	if in.Text != "别说了，给我讲个笑话" || in.ClientTurnID == "turn-1" {
		t.Fatalf("interrupted correction lost: %+v", in)
	}
}
