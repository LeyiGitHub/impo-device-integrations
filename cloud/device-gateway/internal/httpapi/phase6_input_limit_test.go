package httpapi

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	speechidentityv1 "device-gateway/api/gen/speechidentity/v1"
	"device-gateway/internal/phase6"
)

func inputLimitTestSession(t *testing.T) (*Session, *phase6SpeechIdentityStream, <-chan phase6FinalASRInput, *phase6SemanticEOUClassifierFake) {
	t.Helper()
	f := &phase6SemanticEOUClassifierFake{calls: make(chan string, 16), results: []phase6SemanticEOUClassification{{IsComplete: true}, {IsComplete: true}, {IsComplete: true}}}
	s, calls := newPhase6SemanticEOUTestSession(t, f, 20*time.Millisecond)
	stream := &phase6SpeechIdentityStream{audioEpoch: 7}
	s.phase6Speech = stream
	setPhase6SemanticEOUMeasuredSilence(s, 7, 600*time.Millisecond)
	t.Cleanup(s.closePhase6InputBudget)
	return s, stream, calls, f
}

func TestPhase6InputLimitCharacterBoundary(t *testing.T) {
	for _, n := range []int{299, 300, 301} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			s, stream, calls, f := inputLimitTestSession(t)
			text := strings.Repeat("中", n-5) + "A1，好。"
			s.submitPhase6SpeechIdentityFinal(stream, &speechidentityv1.RecognizeEvent{UtteranceId: "1", Text: text, ShouldSubmit: true})
			if n <= 300 {
				if got := receivePhase6SemanticEOUCall(t, calls).Text; got != text {
					t.Fatalf("changed input %q", got)
				}
			} else {
				select {
				case got := <-f.calls:
					t.Fatalf("overlong input reached EOU: %q", got)
				default:
				}
				select {
				case <-calls:
					t.Fatal("overlong input reached runtime")
				default:
				}
				s.phase6InputBudget.mu.Lock()
				blocked := s.phase6InputBudget.blocked
				s.phase6InputBudget.mu.Unlock()
				if !blocked {
					t.Fatal("missing limit state")
				}
				if s.phase6Speech != stream || s.audioEpoch != 7 {
					t.Fatal("capture/ASR was reset")
				}
			}
		})
	}
}

func TestPhase6InputLimitRevisionReplacesAndContinuationAdds(t *testing.T) {
	s, stream, calls, f := inputLimitTestSession(t)
	s.updatePhase6SpeechPartial(stream, &speechidentityv1.RecognizeEvent{Type: "transcript_partial", UtteranceId: "1", Text: strings.Repeat("甲", 200)})
	s.updatePhase6SpeechPartial(stream, &speechidentityv1.RecognizeEvent{Type: "transcript_partial", UtteranceId: "1", Text: strings.Repeat("乙", 299)})
	s.submitPhase6SpeechIdentityFinal(stream, &speechidentityv1.RecognizeEvent{UtteranceId: "1", Text: strings.Repeat("乙", 300), ShouldSubmit: true})
	if got := receivePhase6SemanticEOUCall(t, calls).Text; got != strings.Repeat("乙", 300) {
		t.Fatalf("revisions accumulated: %q", got)
	}
	<-f.calls
	// New test session: continuation exceeds the cap even though each piece fits.
	s, stream, calls, f = inputLimitTestSession(t)
	s.updatePhase6SpeechPartial(stream, &speechidentityv1.RecognizeEvent{Type: "transcript_partial", UtteranceId: "1", Text: strings.Repeat("甲", 180)})
	s.updatePhase6SpeechPartial(stream, &speechidentityv1.RecognizeEvent{Type: "transcript_partial", UtteranceId: "2", Text: strings.Repeat("乙", 121)})
	s.submitPhase6SpeechIdentityFinal(stream, &speechidentityv1.RecognizeEvent{UtteranceId: "2", Text: strings.Repeat("乙", 121), ShouldSubmit: true})
	select {
	case <-f.calls:
		t.Fatal("merged overflow reached classifier")
	default:
	}
	select {
	case <-calls:
		t.Fatal("merged overflow submitted")
	default:
	}
}

func TestPhase6InputLimitRecallCancelsOldRunAndHistory(t *testing.T) {
	s, stream, _, f := inputLimitTestSession(t)
	s.server.config.Phase6Gateway.RequestTimeout = 5 * time.Second
	c := &recallCoordinator{session: s, calls: make(chan phase6FinalASRInput, 4), cancels: make(chan string, 4)}
	s.phase6 = c
	s.submitPhase6SpeechIdentityFinal(stream, &speechidentityv1.RecognizeEvent{UtteranceId: "1", Text: strings.Repeat("甲", 180), ShouldSubmit: true})
	first := receivePhase6SemanticEOUCall(t, c.calls)
	<-f.calls
	s.phase6Response.mu.Lock()
	s.phase6Response.history = []phase6ResponseTurn{{key: first.ClientTurnID, Text: first.Text}, {key: "previous", Text: "前一轮"}}
	s.phase6Response.mu.Unlock()
	s.submitPhase6SpeechIdentityFinal(stream, &speechidentityv1.RecognizeEvent{UtteranceId: "2", Text: strings.Repeat("乙", 121), ShouldSubmit: true})
	select {
	case <-c.cancels:
	case <-time.After(time.Second):
		t.Fatal("old execution not canceled")
	}
	s.agentStateMu.Lock()
	allowed := s.commitPhase6RecallOutputLocked("run-" + first.ClientTurnID)
	s.agentStateMu.Unlock()
	if allowed {
		t.Fatal("stale audio committed")
	}
	select {
	case <-f.calls:
		t.Fatal("recalled overflow classified")
	default:
	}
	select {
	case <-c.calls:
		t.Fatal("recalled overflow submitted")
	default:
	}
	s.phase6Response.mu.Lock()
	defer s.phase6Response.mu.Unlock()
	if len(s.phase6Response.history) != 1 || s.phase6Response.history[0].key != "previous" {
		t.Fatalf("stale history %v", s.phase6Response.history)
	}
}

func TestPhase6InputLimitRootAgeSurvivesRecallAndSilent(t *testing.T) {
	s, stream, _, _ := inputLimitTestSession(t)
	s.phase6AdmissionMu.Lock()
	first := phase6FinalASRInput{ClientTurnID: "root", UtteranceID: "1", AudioEpoch: 7, Text: "在花果山时"}
	if s.checkPhase6InputLimit(first) {
		t.Fatal("short input rejected")
	}
	b := &s.phase6InputBudget
	b.mu.Lock()
	b.startedAt = time.Now().Add(-59 * time.Second)
	started := b.startedAt
	b.mu.Unlock()
	s.agentStateMu.Lock()
	s.phase6Recall = &phase6SemanticRecall{clientTurnID: "replacement", rootClientTurnID: "root", audioEpoch: 7, claimed: true}
	s.agentStateMu.Unlock()
	first.ClientTurnID = "replacement"
	first.Text = "在花果山时你每天做什么"
	if s.checkPhase6InputLimit(first) {
		t.Fatal("recall below age limit rejected")
	}
	b.mu.Lock()
	same := b.startedAt.Equal(started)
	b.startedAt = time.Now().Add(-61 * time.Second)
	b.mu.Unlock()
	if !same {
		t.Fatal("recall reset age")
	}
	if !s.checkPhase6InputLimit(first) {
		t.Fatal("elapsed limit bypassed")
	}
	s.phase6AdmissionMu.Unlock()
	if s.phase6Speech != stream {
		t.Fatal("closed speech stream")
	}
}

func TestPhase6InputLimitDrainQuietAndNextTurn(t *testing.T) {
	s, stream, calls, _ := inputLimitTestSession(t)
	s.phase6Quiet.active = true
	s.submitPhase6SpeechIdentityFinal(stream, &speechidentityv1.RecognizeEvent{UtteranceId: "old", Text: strings.Repeat("字", 301), ShouldSubmit: true})
	// More audio/text is consumed rather than re-submitted or rolling-truncated.
	s.updatePhase6SpeechPartial(stream, &speechidentityv1.RecognizeEvent{Type: "transcript_partial", UtteranceId: "tail", Text: "不要调整音量"})
	b := &s.phase6InputBudget
	b.mu.Lock()
	b.lastActivity = time.Now().Add(-2 * time.Second)
	gen, epoch := b.generation, b.epoch
	b.mu.Unlock()
	s.settlePhase6LimitedInput(gen, epoch)
	s.repairPromptMu.Lock()
	prompt := s.repairPromptActive
	s.repairPromptMu.Unlock()
	if prompt != nil {
		t.Fatal("quiet overflow woke device")
	}
	s.correctPhase6SpeechIdentityFinal(stream, &speechidentityv1.RecognizeEvent{Type: "utterance_correction", UtteranceId: "old", Text: "调大音量", Revision: 2})
	s.submitPhase6SpeechIdentityFinal(stream, &speechidentityv1.RecognizeEvent{UtteranceId: "tail", Text: "调大音量", ShouldSubmit: true})
	select {
	case <-calls:
		t.Fatal("late final/correction resurrected rejected input")
	default:
	}
	// A legitimate wake still admits the next utterance on the same stream.
	s.phase6Quiet.mu.Lock()
	s.phase6Quiet.active = false
	s.phase6Quiet.mu.Unlock()
	s.submitPhase6SpeechIdentityFinal(stream, &speechidentityv1.RecognizeEvent{UtteranceId: "new", Text: "今天天气怎么样", ShouldSubmit: true})
	if got := receivePhase6SemanticEOUCall(t, calls).Text; got != "今天天气怎么样" {
		t.Fatal(got)
	}
	if s.phase6Speech != stream {
		t.Fatal("ASR stream replaced")
	}
}

func TestPhase6InputLimitWaitsForPauseAndFencesOldTimer(t *testing.T) {
	s, stream, _, _ := inputLimitTestSession(t)
	s.submitPhase6SpeechIdentityFinal(stream, &speechidentityv1.RecognizeEvent{UtteranceId: "old", Text: strings.Repeat("字", 301), ShouldSubmit: true})
	b := &s.phase6InputBudget
	b.mu.Lock()
	gen, epoch := b.generation, b.epoch
	b.mu.Unlock()
	s.observePhase6InputVoice(time.Now(), 7)
	s.settlePhase6LimitedInput(gen, epoch)
	b.mu.Lock()
	blocked := b.blocked
	b.mu.Unlock()
	if !blocked {
		t.Fatal("settled while user speaking")
	}
	s.closePhase6InputBudget()
	s.settlePhase6LimitedInput(gen, epoch)
	s.repairPromptMu.Lock()
	defer s.repairPromptMu.Unlock()
	if s.repairPromptActive != nil {
		t.Fatal("closed timer spoke")
	}
}

func TestPhase6InputLimitFinalPortCannotBypass(t *testing.T) {
	s, _, _, _ := inputLimitTestSession(t)
	err := (phase6CanonicalRuntimePort{session: s}).RunFinalTurn(context.Background(), phase6.RuntimeTurn{Text: strings.Repeat("字", 301)}, nil)
	if err == nil || !strings.Contains(err.Error(), phase6InputLimitReason) {
		t.Fatalf("err=%v", err)
	}
	s.phase6Response.mu.Lock()
	defer s.phase6Response.mu.Unlock()
	if len(s.phase6Response.history) != 0 {
		t.Fatal("overflow leaked into FastDecide history")
	}
}

func TestPhase6InputLimitExpiredCallbackCannotCancelCommittedOutput(t *testing.T) {
	s, _, _, _ := inputLimitTestSession(t)
	s.phase6AdmissionMu.Lock()
	s.checkPhase6InputLimit(phase6FinalASRInput{ClientTurnID: "root", UtteranceID: "1", AudioEpoch: 7, Text: "你好"})
	s.phase6AdmissionMu.Unlock()
	b := &s.phase6InputBudget
	b.mu.Lock()
	old := b.generation
	b.mu.Unlock()
	s.agentStateMu.Lock()
	s.phase6ClientTurnID = "root"
	s.agentRunID = "run"
	s.phase6Recall = &phase6SemanticRecall{clientTurnID: "root", rootClientTurnID: "root", audioEpoch: 7}
	if !s.commitPhase6RecallOutputLocked("run") {
		t.Fatal("output denied")
	}
	s.agentStateMu.Unlock()
	// A callback may already have passed its first check before audio commits.
	s.phase6AdmissionMu.Lock()
	s.rejectPhase6Input(0, time.Minute, old)
	s.phase6AdmissionMu.Unlock()
	b.mu.Lock()
	blocked := b.blocked
	b.mu.Unlock()
	if blocked {
		t.Fatal("old timer canceled committed input")
	}
}

func TestPhase6InputLimitQuietSpeechDoesNotStartSemanticBudget(t *testing.T) {
	s, _, _, _ := inputLimitTestSession(t)
	s.phase6AdmissionMu.Lock()
	s.checkPhase6InputLimit(phase6FinalASRInput{ClientTurnID: "root", UtteranceID: "1", AudioEpoch: 7, Text: "在花果山时"})
	s.phase6AdmissionMu.Unlock()
	b := &s.phase6InputBudget
	s.agentStateMu.Lock()
	s.phase6ClientTurnID = "root"
	s.phase6Recall = &phase6SemanticRecall{clientTurnID: "root", rootClientTurnID: "root", audioEpoch: 7}
	s.agentStateMu.Unlock()
	s.phase6Quiet.mu.Lock()
	s.phase6Quiet.active = true
	s.phase6Quiet.mu.Unlock()
	for i := 0; i < 2; i++ {
		now := time.Now()
		s.armPhase6SilentRecall("root", now)
		// Quiet audio must not create a semantic request budget.
		s.observePhase6InputVoice(now, 7)
		b.mu.Lock()
		same := b.startedAt.IsZero()
		b.mu.Unlock()
		if !same {
			t.Fatal("quiet speech started a semantic input budget")
		}
	}
}

func TestPhase6InputLimitPromptUsesV2SynthesisOnce(t *testing.T) {
	s, stream, _, _ := inputLimitTestSession(t)
	texts := make(chan string, 4)
	s.server.config.Phase6Gateway.SpeechSynthesisAddress = startPhase6SynthesisServer(t, &phase6SynthesisContractFake{texts: texts})
	s.submitPhase6SpeechIdentityFinal(stream, &speechidentityv1.RecognizeEvent{UtteranceId: "long", Text: strings.Repeat("字", 301), ShouldSubmit: true})
	b := &s.phase6InputBudget
	b.mu.Lock()
	b.lastActivity = time.Now().Add(-2 * time.Second)
	gen, epoch := b.generation, b.epoch
	b.mu.Unlock()
	s.settlePhase6LimitedInput(gen, epoch)
	select {
	case got := <-texts:
		if got != phase6InputLimitPrompt {
			t.Fatal(got)
		}
	case <-time.After(time.Second):
		t.Fatal("missing V2 prompt synthesis")
	}
	s.settlePhase6LimitedInput(gen, epoch)
	select {
	case got := <-texts:
		t.Fatalf("duplicate prompt: %q", got)
	default:
	}
}

func TestPhase6InputLimitVoiceObservationDoesNotTakeAdmission(t *testing.T) {
	s, _, _, _ := inputLimitTestSession(t)
	s.phase6AdmissionMu.Lock()
	done := make(chan struct{})
	go func() { s.observePhase6InputVoice(time.Now(), 7); close(done) }()
	select {
	case <-done:
		s.phase6AdmissionMu.Unlock()
	case <-time.After(time.Second):
		s.phase6AdmissionMu.Unlock()
		<-done
		t.Fatal("PCM observation waits for admission: quiet-entry lock inversion")
	}
}

func TestPhase6InputLimitUntranscribedVoicePauseStartsFreshBudget(t *testing.T) {
	for _, transcript := range []bool{false, true} {
		t.Run(fmt.Sprint(transcript), func(t *testing.T) {
			s, _, _, _ := inputLimitTestSession(t)
			now := time.Now()
			s.observePhase6InputVoice(now.Add(-59*time.Second), 7)
			b := &s.phase6InputBudget
			b.mu.Lock()
			started := b.startedAt
			if transcript {
				b.utterances = map[string]bool{"1": true}
			}
			b.mu.Unlock()
			s.observePhase6InputVoice(now, 7)
			b.mu.Lock()
			defer b.mu.Unlock()
			if transcript && !b.startedAt.Equal(started) {
				t.Fatal("pause reset an existing transcript budget")
			}
			if !transcript && !b.startedAt.Equal(now) {
				t.Fatal("untranscribed old voice consumed the new input budget")
			}
		})
	}
}

func TestPhase6InputLimitContinuousUntranscribedVoiceKeepsDeadline(t *testing.T) {
	s, _, _, _ := inputLimitTestSession(t)
	now := time.Now()
	s.observePhase6InputVoice(now.Add(-59*time.Second), 7)
	b := &s.phase6InputBudget
	b.mu.Lock()
	started := b.startedAt
	b.lastActivity = now.Add(-100 * time.Millisecond)
	b.mu.Unlock()
	s.observePhase6InputVoice(now, 7)
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.startedAt.Equal(started) {
		t.Fatal("continuous speech bypassed input duration limit")
	}
}
