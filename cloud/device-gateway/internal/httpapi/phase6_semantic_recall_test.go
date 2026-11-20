package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	speechidentityv1 "device-gateway/api/gen/speechidentity/v1"
	"device-gateway/internal/phase6"
)

type recallCoordinator struct {
	session *Session
	calls   chan phase6FinalASRInput
	cancels chan string
}

func (c *recallCoordinator) ProcessFinalASR(ctx context.Context, in phase6FinalASRInput) (phase6.ProcessResult, error) {
	c.session.agentStateMu.Lock()
	c.session.agentRunID = "run-" + in.ClientTurnID
	c.session.agentTurnID = "canonical-" + in.ClientTurnID
	c.session.agentStateMu.Unlock()
	c.calls <- in
	<-ctx.Done()
	return phase6.ProcessResult{}, ctx.Err()
}
func (c *recallCoordinator) CancelActive(_ context.Context, reason string) ([]phase6.TerminalRecord, error) {
	c.cancels <- reason
	return nil, nil
}

func TestPhase6RecallCorrectionAndRepeatedReplacement(t *testing.T) {
	classifier := &phase6SemanticEOUClassifierFake{results: []phase6SemanticEOUClassification{{IsComplete: true}, {IsComplete: true}, {IsComplete: true}}}
	s, _ := newPhase6SemanticEOUTestSession(t, classifier, 50*time.Millisecond)
	defer func() {
		s.agentStateMu.Lock()
		if s.phase6Recall != nil && s.phase6Recall.cancel != nil {
			s.phase6Recall.cancel()
		}
		s.agentStateMu.Unlock()
	}()
	s.server.config.Phase6Gateway.RequestTimeout = 5 * time.Second
	setPhase6SemanticEOUMeasuredSilence(s, 7, 600*time.Millisecond)
	stream := &phase6SpeechIdentityStream{audioEpoch: 7}
	s.phase6Speech = stream
	c := &recallCoordinator{session: s, calls: make(chan phase6FinalASRInput, 5), cancels: make(chan string, 5)}
	s.phase6 = c
	s.submitPhase6SpeechIdentityFinal(stream, &speechidentityv1.RecognizeEvent{Type: "utterance_committed", UtteranceId: "1", Text: "你帮我查一下", Revision: 1, ShouldSubmit: true})
	first := receivePhase6SemanticEOUCall(t, c.calls)
	s.correctPhase6SpeechIdentityFinal(stream, &speechidentityv1.RecognizeEvent{Type: "utterance_correction", UtteranceId: "1", Text: "你帮我查一下明天北京的天气", Revision: 2})
	second := receivePhase6SemanticEOUCall(t, c.calls)
	if second.ClientTurnID == first.ClientTurnID || second.Text != "你帮我查一下明天北京的天气" {
		t.Fatalf("replacement=%+v", second)
	}
	s.submitPhase6SpeechIdentityFinal(stream, &speechidentityv1.RecognizeEvent{Type: "utterance_committed", UtteranceId: "2", Text: "还有上海的", Revision: 1, ShouldSubmit: true})
	third := receivePhase6SemanticEOUCall(t, c.calls)
	if third.Text != "你帮我查一下明天北京的天气还有上海的" {
		t.Fatalf("continuation=%q", third.Text)
	}
	s.agentStateMu.Lock()
	root := s.phase6Recall.rootClientTurnID
	blocked := !s.commitPhase6RecallOutputLocked("run-"+first.ClientTurnID) && !s.commitPhase6RecallOutputLocked("run-"+second.ClientTurnID)
	s.agentStateMu.Unlock()
	if root != first.ClientTurnID || !blocked {
		t.Fatalf("root=%q blocked=%v", root, blocked)
	}
	for i := 0; i < 2; i++ {
		select {
		case <-c.cancels:
		case <-time.After(time.Second):
			t.Fatal("missing cancellation")
		}
	}
}

func TestPhase6RecallCannotWinAfterFirstPCM(t *testing.T) {
	s, _ := newPhase6SemanticEOUTestSession(t, &phase6SemanticEOUClassifierFake{}, time.Second)
	s.phase6ClientTurnID = "turn"
	s.agentRunID = "run"
	s.phase6TurnInFlight = true
	s.phase6Recall = &phase6SemanticRecall{clientTurnID: "turn", rootClientTurnID: "turn", audioEpoch: 7}
	s.phase6Recall.transcript.Merge("1", "旧内容")
	s.agentStateMu.Lock()
	committed := s.commitPhase6RecallOutputLocked("run")
	s.agentStateMu.Unlock()
	if !committed {
		t.Fatal("first PCM did not commit")
	}
	if s.recallPhase6SpeechFinal(&phase6SpeechIdentityStream{audioEpoch: 7}, &speechidentityv1.RecognizeEvent{Type: "utterance_correction", UtteranceId: "1", Text: "完整内容", Revision: 2}) {
		t.Fatal("recalled audible reply")
	}
}

func TestPhase6RecallAndPCMCommitAreMutuallyExclusive(t *testing.T) {
	for i := 0; i < 20; i++ {
		s, _ := newPhase6SemanticEOUTestSession(t, &phase6SemanticEOUClassifierFake{}, time.Second)
		s.phase6ClientTurnID = "turn"
		s.agentRunID = "run"
		s.phase6TurnInFlight = true
		s.phase6Recall = &phase6SemanticRecall{clientTurnID: "turn", rootClientTurnID: "turn", audioEpoch: 7}
		s.phase6Recall.transcript.Merge("1", "半句")
		s.phase6 = &recallCoordinator{cancels: make(chan string, 1)}
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		var committed, claimed bool
		go func() {
			defer wg.Done()
			<-start
			s.agentStateMu.Lock()
			committed = s.commitPhase6RecallOutputLocked("run")
			s.agentStateMu.Unlock()
		}()
		go func() {
			defer wg.Done()
			<-start
			claimed = s.recallPhase6SpeechFinal(&phase6SpeechIdentityStream{audioEpoch: 7}, &speechidentityv1.RecognizeEvent{Type: "utterance_correction", UtteranceId: "1", Text: "完整句子", Revision: 2})
		}()
		close(start)
		wg.Wait()
		if committed == claimed {
			t.Fatalf("commit=%v recall=%v", committed, claimed)
		}
	}
}

func TestPhase6RecallRetainsOriginalResponseDecision(t *testing.T) {
	s := responseTestSession(t, "saa", "")
	old := s.beginPhase6ResponseDecision(context.Background(), phase6.RuntimeTurn{ClientTurnID: "root", Text: "半句"}, nil)
	if _, err := old.await(context.Background()); err != nil {
		t.Fatal(err)
	}
	s.phase6Recall = &phase6SemanticRecall{clientTurnID: "replacement", rootClientTurnID: "root"}
	next := s.beginPhase6ResponseDecision(context.Background(), phase6.RuntimeTurn{ClientTurnID: "replacement", Text: "完整句子"}, nil)
	if old != next {
		t.Fatal("recall changed original response policy")
	}
	s.phase6Response.mu.Lock()
	defer s.phase6Response.mu.Unlock()
	if len(s.phase6Response.history) != 1 || s.phase6Response.history[0].Text != "完整句子" {
		t.Fatalf("history duplicated: %+v", s.phase6Response.history)
	}
}

func TestPhase6RecallSeedPreservesEarlierFragmentDuringHold(t *testing.T) {
	classifier := &phase6SemanticEOUClassifierFake{calls: make(chan string, 4), wait: true}
	s, _ := newPhase6SemanticEOUTestSession(t, classifier, time.Second)
	stream := &phase6SpeechIdentityStream{audioEpoch: 7}
	s.phase6Speech = stream
	seed := phase6SemanticEOUTranscriptAccumulator{}
	seed.Merge("1", "查一下天气")
	seed.Merge("2", "还有上海")
	s.phase6Recall = &phase6SemanticRecall{clientTurnID: "old", rootClientTurnID: "old", audioEpoch: 7, claimed: true, transcript: seed}
	s.queuePhase6SemanticEOU(phase6FinalASRInput{ClientTurnID: "turn-1", UtteranceID: "2", Text: seed.Text(), AudioEpoch: 7, Revision: 1, SpeechIdentityFinal: &speechidentityv1.RecognizeEvent{UtteranceId: "2", Revision: 1}})
	<-classifier.calls
	s.correctPhase6SpeechIdentityFinal(stream, &speechidentityv1.RecognizeEvent{Type: "utterance_correction", UtteranceId: "2", Text: "还有上海后天的天气", Revision: 2})
	if got := <-classifier.calls; got != "查一下天气还有上海后天的天气" {
		t.Fatalf("lost earlier fragment: %q", got)
	}
}

func TestPhase6ExplicitStopDoesNotBecomeRecall(t *testing.T) {
	s, _ := newPhase6SemanticEOUTestSession(t, &phase6SemanticEOUClassifierFake{}, time.Second)
	s.phase6ClientTurnID = "turn"
	s.phase6SuppressedClientTurnID = "turn"
	s.phase6TurnInFlight = true
	s.phase6Recall = &phase6SemanticRecall{clientTurnID: "turn", rootClientTurnID: "turn", audioEpoch: 7}
	s.phase6Recall.transcript.Merge("1", "旧请求")
	if s.recallPhase6SpeechFinal(&phase6SpeechIdentityStream{audioEpoch: 7}, &speechidentityv1.RecognizeEvent{Type: "utterance_correction", UtteranceId: "1", Text: "旧请求修正", Revision: 2}) {
		t.Fatal("stopped request revived")
	}
}

func TestPhase6CorrectionFencesAdmissionBeforeRuntimeStarts(t *testing.T) {
	classifier := &phase6SemanticEOUClassifierFake{calls: make(chan string, 4), wait: true}
	s, calls := newPhase6SemanticEOUTestSession(t, classifier, time.Second)
	stream := &phase6SpeechIdentityStream{audioEpoch: 7}
	s.phase6Speech = stream
	s.submitPhase6SpeechIdentityFinal(stream, &speechidentityv1.RecognizeEvent{Type: "utterance_committed", UtteranceId: "1", Text: "半句", Revision: 1, ShouldSubmit: true})
	<-classifier.calls
	s.phase6SemanticEOU.mu.Lock()
	old := s.phase6SemanticEOU.latest
	old.SemanticEOUAdmitted = true
	s.phase6SemanticEOU.admitted = true
	s.phase6SemanticEOU.mu.Unlock()
	s.correctPhase6SpeechIdentityFinal(stream, &speechidentityv1.RecognizeEvent{Type: "utterance_correction", UtteranceId: "1", Text: "完整句子", Revision: 2})
	<-classifier.calls
	s.processPhase6FinalASR(context.Background(), old)
	select {
	case in := <-calls:
		t.Fatalf("obsolete admission started Runtime: %+v", in)
	default:
	}
}

func TestPhase6RecallIgnoresOnlyTerminalPeriodCorrection(t *testing.T) {
	for _, text := range []string{"你接着说。", "你接着说.", "你接着说．"} {
		t.Run(text, func(t *testing.T) {
			s, _ := newPhase6SemanticEOUTestSession(t, &phase6SemanticEOUClassifierFake{}, time.Second)
			stream := &phase6SpeechIdentityStream{audioEpoch: 7}
			s.phase6Speech = stream
			s.phase6ClientTurnID = "turn"
			s.agentRunID = "run"
			s.phase6TurnInFlight = true
			s.phase6Recall = &phase6SemanticRecall{clientTurnID: "turn", rootClientTurnID: "turn", audioEpoch: 7, revision: 1}
			s.phase6Recall.transcript.Merge("1", "你接着说")
			handled := s.recallPhase6SpeechFinal(stream, &speechidentityv1.RecognizeEvent{Type: "utterance_correction", UtteranceId: "1", Text: text, Revision: 2})
			if !handled || s.phase6Recall.claimed {
				t.Fatal("period-only correction cancelled the active request")
			}
		})
	}
}

// A provider may ignore context cancellation while it flushes output. Neither
// that flush nor a slow cancellation RPC may hold up the replacement input.
type slowRecallCoordinator struct {
	session *Session
	calls   chan phase6FinalASRInput
	release chan struct{}
}

func (c *slowRecallCoordinator) ProcessFinalASR(ctx context.Context, in phase6FinalASRInput) (phase6.ProcessResult, error) {
	c.session.agentStateMu.Lock()
	c.session.agentRunID = "run-" + in.ClientTurnID
	c.session.agentTurnID = "canonical-" + in.ClientTurnID
	c.session.agentStateMu.Unlock()
	c.calls <- in
	<-c.release
	return phase6.ProcessResult{}, nil
}
func (c *slowRecallCoordinator) CancelActive(ctx context.Context, reason string) ([]phase6.TerminalRecord, error) {
	select {
	case <-c.release:
	case <-ctx.Done():
	}
	return nil, nil
}
func TestPhase6RecallDoesNotWaitForCancellationOrOldCompletion(t *testing.T) {
	classifier := &phase6SemanticEOUClassifierFake{results: []phase6SemanticEOUClassification{{IsComplete: true}, {IsComplete: true}, {IsComplete: true}}}
	s, _ := newPhase6SemanticEOUTestSession(t, classifier, 50*time.Millisecond)
	setPhase6SemanticEOUMeasuredSilence(s, 7, 600*time.Millisecond)
	stream := &phase6SpeechIdentityStream{audioEpoch: 7}
	s.phase6Speech = stream
	c := &slowRecallCoordinator{session: s, calls: make(chan phase6FinalASRInput, 4), release: make(chan struct{})}
	s.phase6 = c
	defer close(c.release)
	send := func(id, text string, revision uint64) {
		s.submitPhase6SpeechIdentityFinal(stream, &speechidentityv1.RecognizeEvent{Type: "utterance_committed", UtteranceId: id, Text: text, Revision: revision, ShouldSubmit: true})
	}
	send("1", "查北京天气", 1)
	first := receivePhase6SemanticEOUCall(t, c.calls)
	send("2", "还有上海", 1)
	second := receivePhase6SemanticEOUCall(t, c.calls)
	if second.Text != "查北京天气还有上海" {
		t.Fatalf("merged=%q", second.Text)
	}
	s.correctPhase6SpeechIdentityFinal(stream, &speechidentityv1.RecognizeEvent{Type: "utterance_correction", UtteranceId: "2", Text: "还有上海明天的", Revision: 2})
	third := receivePhase6SemanticEOUCall(t, c.calls)
	if third.Text != "查北京天气还有上海明天的" {
		t.Fatalf("correction duplicated fragment: %q", third.Text)
	}
	s.finishPhase6Turn(first)
	s.finishPhase6Turn(second)
	s.agentStateMu.Lock()
	defer s.agentStateMu.Unlock()
	if !s.phase6TurnInFlight || s.phase6ClientTurnID != third.ClientTurnID {
		t.Fatal("old completion settled replacement")
	}
	if s.commitPhase6RecallOutputLocked("run-"+first.ClientTurnID) || s.commitPhase6RecallOutputLocked("run-"+second.ClientTurnID) {
		t.Fatal("old TTS escaped replacement fence")
	}
}

func TestPhase6NewPartialRecallsWithoutSubmittingUntilFinal(t *testing.T) {
	classifier := &phase6SemanticEOUClassifierFake{results: []phase6SemanticEOUClassification{{IsComplete: true}, {IsComplete: true}}}
	s, _ := newPhase6SemanticEOUTestSession(t, classifier, 50*time.Millisecond)
	setPhase6SemanticEOUMeasuredSilence(s, 7, 600*time.Millisecond)
	stream := &phase6SpeechIdentityStream{audioEpoch: 7}
	s.phase6Speech = stream
	c := &slowRecallCoordinator{session: s, calls: make(chan phase6FinalASRInput, 4), release: make(chan struct{})}
	s.phase6 = c
	defer close(c.release)
	s.submitPhase6SpeechIdentityFinal(stream, &speechidentityv1.RecognizeEvent{Type: "utterance_committed", UtteranceId: "1", Text: "查北京天气", Revision: 1, ShouldSubmit: true})
	first := receivePhase6SemanticEOUCall(t, c.calls)
	s.updatePhase6SpeechPartial(stream, &speechidentityv1.RecognizeEvent{Type: "transcript_partial", UtteranceId: "2", Text: "还有上", Revision: 1})
	s.agentStateMu.Lock()
	blocked := s.phase6RecalledRuns["run-"+first.ClientTurnID]
	s.agentStateMu.Unlock()
	if !blocked {
		t.Fatal("new partial did not fence obsolete execution")
	}
	select {
	case <-c.calls:
		t.Fatal("partial submitted a model turn")
	default:
	}
	s.submitPhase6SpeechIdentityFinal(stream, &speechidentityv1.RecognizeEvent{Type: "utterance_committed", UtteranceId: "2", Text: "还有上海", Revision: 2, ShouldSubmit: true})
	second := receivePhase6SemanticEOUCall(t, c.calls)
	if second.Text != "查北京天气还有上海" {
		t.Fatalf("partial appended twice or lost prefix: %q", second.Text)
	}
}

func TestPhase6PartialRecallRechecksFastDecideAndReplacesHistory(t *testing.T) {
	var requests atomic.Int32
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			fmt.Fprint(w, `{"decision":"SPEAK"}`)
		} else {
			fmt.Fprint(w, `{"decision":"SILENT"}`)
		}
	}))
	defer endpoint.Close()
	classifier := &phase6SemanticEOUClassifierFake{results: []phase6SemanticEOUClassification{{IsComplete: true}, {IsComplete: true}, {IsComplete: true}}}
	s, _ := newPhase6SemanticEOUTestSession(t, classifier, 50*time.Millisecond)
	s.server.config.Phase6Gateway.ResponseProvider = "fastdecide"
	s.server.config.Phase6Gateway.FastDecideEndpoint = endpoint.URL
	setPhase6SemanticEOUMeasuredSilence(s, 7, 600*time.Millisecond)
	stream := &phase6SpeechIdentityStream{audioEpoch: 7}
	s.phase6Speech = stream
	c := &slowRecallCoordinator{session: s, calls: make(chan phase6FinalASRInput, 4), release: make(chan struct{})}
	s.phase6 = c
	defer close(c.release)
	// Consume the first-turn exemption so the original request calls FastDecide.
	warm := s.beginPhase6ResponseDecision(context.Background(), phase6.RuntimeTurn{ClientTurnID: "warm", Text: "你好"}, nil)
	if _, err := warm.await(context.Background()); err != nil {
		t.Fatal(err)
	}
	s.submitPhase6SpeechIdentityFinal(stream, &speechidentityv1.RecognizeEvent{Type: "utterance_committed", UtteranceId: "115", Text: "你给我讲个故事吧。", Revision: 1, ShouldSubmit: true})
	first := receivePhase6SemanticEOUCall(t, c.calls)
	original := s.beginPhase6ResponseDecision(context.Background(), phase6.RuntimeTurn{ClientTurnID: first.ClientTurnID, Text: first.Text}, nil)
	verdict, err := original.await(context.Background())
	if err != nil || !verdict.Speak {
		t.Fatalf("original verdict=%+v err=%v", verdict, err)
	}
	s.updatePhase6SpeechPartial(stream, &speechidentityv1.RecognizeEvent{Type: "transcript_partial", UtteranceId: "116", Text: "这", Revision: 1})
	s.updatePhase6SpeechPartial(stream, &speechidentityv1.RecognizeEvent{Type: "transcript_partial", UtteranceId: "116", Text: "这个柜儿里", Revision: 2})
	s.submitPhase6SpeechIdentityFinal(stream, &speechidentityv1.RecognizeEvent{Type: "utterance_committed", UtteranceId: "116", Text: "这个棍儿呢？", Revision: 3, ShouldSubmit: true})
	second := receivePhase6SemanticEOUCall(t, c.calls)
	replacement := s.beginPhase6ResponseDecision(context.Background(), phase6.RuntimeTurn{ClientTurnID: second.ClientTurnID, Text: second.Text}, nil)
	if replacement == original {
		t.Fatal("changed text reused stale verdict")
	}
	replacementVerdict, err := replacement.await(context.Background())
	if err != nil || replacementVerdict.Speak {
		t.Fatalf("replacement verdict=%+v err=%v", replacementVerdict, err)
	}
	s.correctPhase6SpeechIdentityFinal(stream, &speechidentityv1.RecognizeEvent{Type: "utterance_correction", UtteranceId: "116", Text: "这个棍子呢？", Revision: 4})
	third := receivePhase6SemanticEOUCall(t, c.calls)
	if third.Text != "你给我讲个故事吧这个棍子呢？" {
		t.Fatalf("correction lost fragment identity: %q", third.Text)
	}
	next := s.beginPhase6ResponseDecision(context.Background(), phase6.RuntimeTurn{ClientTurnID: third.ClientTurnID, Text: third.Text}, nil)
	if next == original || next == replacement {
		t.Fatal("correction reused stale verdict")
	}
	if v, err := next.await(context.Background()); err != nil || v.Speak {
		t.Fatalf("correction=%+v err=%v", v, err)
	}
	if requests.Load() != 3 {
		t.Fatalf("FastDecide requests=%d", requests.Load())
	}
	s.phase6Response.mu.Lock()
	defer s.phase6Response.mu.Unlock()
	if len(s.phase6Response.history) != 2 || s.phase6Response.history[1].key != first.ClientTurnID || s.phase6Response.history[1].Text != third.Text {
		t.Fatalf("history not replaced in place: %+v", s.phase6Response.history)
	}
}
