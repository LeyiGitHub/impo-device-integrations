package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	speechidentityv1 "device-gateway/api/gen/speechidentity/v1"
	"device-gateway/internal/observability"
	"device-gateway/internal/phase6"
)

type continuousTurnCoordinator struct {
	session      *Session
	calls        chan phase6FinalASRInput
	releaseFirst <-chan struct{}
}

func (c *continuousTurnCoordinator) ProcessFinalASR(_ context.Context, input phase6FinalASRInput) (phase6.ProcessResult, error) {
	c.session.agentStateMu.Lock()
	// Reproduce the real canonical adapter replacing the client identifiers.
	c.session.agentTurnID = "runtime-" + input.ClientTurnID
	c.session.agentRunID = "run-" + input.ClientTurnID
	// This fixture represents a response whose playback already began.
	c.session.commitPhase6RecallOutputLocked(c.session.agentRunID)
	c.session.agentStateMu.Unlock()
	c.calls <- input
	if c.releaseFirst != nil && input.UtteranceID == "1" {
		<-c.releaseFirst
	}
	return phase6.ProcessResult{}, nil
}

func (*continuousTurnCoordinator) CancelActive(context.Context, string) ([]phase6.TerminalRecord, error) {
	return nil, nil
}

func TestPhase6ContinuousSpeechAfterCanonicalTurnCompleted(t *testing.T) {
	classifier := &phase6SemanticEOUClassifierFake{results: []phase6SemanticEOUClassification{
		{IsComplete: true}, {IsComplete: true},
	}}
	session, _ := newPhase6SemanticEOUTestSession(t, classifier, 50*time.Millisecond)
	setPhase6SemanticEOUMeasuredSilence(session, 7, 600*time.Millisecond)
	stream := &phase6SpeechIdentityStream{audioEpoch: 7}
	session.phase6Speech = stream
	coordinator := &continuousTurnCoordinator{session: session, calls: make(chan phase6FinalASRInput, 4)}
	session.phase6 = coordinator
	submit := func(id, text string) {
		session.submitPhase6SpeechIdentityFinal(stream, &speechidentityv1.RecognizeEvent{
			Type: "utterance_committed", UtteranceId: id, Text: text, ShouldSubmit: true, Revision: 1,
		})
	}
	waitCompleted := func() {
		t.Helper()
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			session.agentStateMu.Lock()
			done := session.phase6TurnCompleted
			session.agentStateMu.Unlock()
			if done {
				return
			}
			time.Sleep(time.Millisecond)
		}
		t.Fatal("canonical turn did not complete")
	}
	submit("1", "你好")
	first := receivePhase6SemanticEOUCall(t, coordinator.calls)
	waitCompleted()
	submit("1", "你好") // A repeated final must not create another reply.
	submit("2", "再给我讲一句")
	second := receivePhase6SemanticEOUCall(t, coordinator.calls)
	waitCompleted()
	if second.ClientTurnID == first.ClientTurnID || second.Text != "再给我讲一句" || second.AudioEpoch != first.AudioEpoch {
		t.Fatalf("continuous turn reused state: first=%+v second=%+v", first, second)
	}
	select {
	case extra := <-coordinator.calls:
		t.Fatalf("duplicate final admitted: %+v", extra)
	case <-time.After(60 * time.Millisecond):
	}
}

func TestPhase6OverlappingFinalSupersedesWithoutWaitingForPreviousRuntime(t *testing.T) {
	classifier := &phase6SemanticEOUClassifierFake{results: []phase6SemanticEOUClassification{{IsComplete: true}, {IsComplete: true}}}
	session, _ := newPhase6SemanticEOUTestSession(t, classifier, 50*time.Millisecond)
	setPhase6SemanticEOUMeasuredSilence(session, 7, 600*time.Millisecond)
	stream := &phase6SpeechIdentityStream{audioEpoch: 7}
	session.phase6Speech = stream
	release := make(chan struct{})
	coordinator := &continuousTurnCoordinator{session: session, calls: make(chan phase6FinalASRInput, 4), releaseFirst: release}
	session.phase6 = coordinator
	send := func(id, text string) {
		session.submitPhase6SpeechIdentityFinal(stream, &speechidentityv1.RecognizeEvent{Type: "utterance_committed", UtteranceId: id, Text: text, ShouldSubmit: true, Revision: 1})
	}
	send("1", "第一句话")
	first := receivePhase6SemanticEOUCall(t, coordinator.calls)
	defer close(release)
	send("2", "第二句话")
	second := receivePhase6SemanticEOUCall(t, coordinator.calls)
	if second.ClientTurnID == first.ClientTurnID || second.Text != "第二句话" {
		t.Fatalf("overlapping input lost or merged with dispatched reply: %+v", second)
	}
	session.agentStateMu.Lock()
	current := session.phase6ClientTurnID
	session.agentStateMu.Unlock()
	session.finishPhase6Turn(first)
	session.agentStateMu.Lock()
	defer session.agentStateMu.Unlock()
	if session.phase6ClientTurnID != current {
		t.Fatal("late completion changed replacement")
	}

}

func TestPhase6ASRFinalTraceIncludesRejectedTranscription(t *testing.T) {
	var buffer bytes.Buffer
	session := &Session{Context: context.Background(), ID: "session-trace", DeviceID: "device-trace", server: &Server{logger: observability.New(&buffer)}}
	stream := &phase6SpeechIdentityStream{streamID: "stream-trace", audioEpoch: 3}
	session.tracePhase6ASRFinal(stream, &speechidentityv1.RecognizeEvent{Type: "utterance_committed", Text: "你好", ShouldSubmit: false, UtteranceId: "1", QualityReason: "short_fragment"})
	session.tracePhase6ASRFinal(stream, &speechidentityv1.RecognizeEvent{Type: "partial", Text: "不可计入final"})
	lines := bytes.Split(bytes.TrimSpace(buffer.Bytes()), []byte("\n"))
	if len(lines) != 1 {
		t.Fatalf("trace lines=%d", len(lines))
	}
	var row map[string]any
	if err := json.Unmarshal(lines[0], &row); err != nil {
		t.Fatal(err)
	}
	if row["keyword"] != "ASR_FINAL_TRACE" || row["text"] != "你好" || row["should_submit"] != false || row["device_id"] != "device-trace" {
		t.Fatalf("missing transcription evidence: %+v", row)
	}
}

// V1 clears settled Turn/Run state when continuous capture is rearmed. A new
// Speech stream may restart utterance numbering, even when the old Run finished
// after the microphone epoch changed.
func TestPhase6NewAudioEpochReleasesOldRuntimeTurn(t *testing.T) {
	for _, completed := range []bool{true, false} {
		t.Run(fmt.Sprintf("completed_%v", completed), func(t *testing.T) {
			classifier := &phase6SemanticEOUClassifierFake{results: []phase6SemanticEOUClassification{{IsComplete: true}}}
			s, _ := newPhase6SemanticEOUTestSession(t, classifier, 50*time.Millisecond)
			setPhase6SemanticEOUMeasuredSilence(s, 7, 600*time.Millisecond)
			oldStream := &phase6SpeechIdentityStream{audioEpoch: 6}
			stream := &phase6SpeechIdentityStream{audioEpoch: 7}
			s.phase6Speech = stream
			s.agentTurnID = "final_turn_old"
			s.agentRunID = "run_old"
			s.agentTurnUtteranceID = "1"
			s.agentTurnAdmitted = true
			s.agentTurnAudioEpoch = 6
			s.phase6ClientTurnID = "client_old"
			s.phase6TurnCompleted = completed
			coordinator := &continuousTurnCoordinator{session: s, calls: make(chan phase6FinalASRInput, 4)}
			s.phase6 = coordinator
			event := &speechidentityv1.RecognizeEvent{Type: "utterance_committed", UtteranceId: "1", Text: "你叫什么名字？", ShouldSubmit: true, Revision: 1}
			s.submitPhase6SpeechIdentityFinal(oldStream, event)
			s.submitPhase6SpeechIdentityFinal(stream, event)
			got := receivePhase6SemanticEOUCall(t, coordinator.calls)
			if got.ClientTurnID == "final_turn_old" || got.ClientTurnID == "client_old" || got.AudioEpoch != 7 || got.Text != event.Text {
				t.Fatalf("stale turn reused: %+v", got)
			}
		})
	}
}
