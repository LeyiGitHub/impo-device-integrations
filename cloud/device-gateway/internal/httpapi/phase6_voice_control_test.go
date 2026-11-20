package httpapi

import (
	"context"
	gatewayv1 "device-gateway/api/gen/canonical/gateway/v1"
	speechidentityv1 "device-gateway/api/gen/speechidentity/v1"
	"device-gateway/internal/phase6"
	"errors"
	"testing"
	"time"
)

type controlCoordinator struct {
	calls   chan phase6FinalASRInput
	cancels []string
}

func (c *controlCoordinator) ProcessFinalASR(_ context.Context, in phase6FinalASRInput) (phase6.ProcessResult, error) {
	c.calls <- in
	return phase6.ProcessResult{}, nil
}
func (c *controlCoordinator) CancelActive(_ context.Context, reason string) ([]phase6.TerminalRecord, error) {
	c.cancels = append(c.cancels, reason)
	return nil, nil
}

func TestPhase6StopConsumesCommandAndInvalidatesPendingHold(t *testing.T) {
	classifier := &phase6SemanticEOUClassifierFake{calls: make(chan string, 4), wait: true}
	s, _ := newPhase6SemanticEOUTestSession(t, classifier, 100*time.Millisecond)
	s.interactionKnown = true
	s.interactionContinuous = true
	s.interactionMode = "full_duplex"
	applyFollowupTestConfig(s, 18, 60, 20, "小蓝")
	s.noteFollowupPlaybackCompleted(followupTestTTS("prior"), time.Now())
	if !s.startFollowupWindowAfterRun("prior") {
		t.Fatal("no window")
	}
	stream := &phase6SpeechIdentityStream{audioEpoch: 7}
	s.phase6Speech = stream
	c := &controlCoordinator{calls: make(chan phase6FinalASRInput, 4)}
	s.phase6 = c
	s.submitPhase6SpeechIdentityFinal(stream, &speechidentityv1.RecognizeEvent{UtteranceId: "1", Text: "帮我讲个故事", Revision: 1, ShouldSubmit: true})
	<-classifier.calls
	s.followupGateMu.Lock()
	expiry := s.followupWindow.ExpiresAt
	s.followupGateMu.Unlock()
	s.submitPhase6SpeechIdentityFinal(stream, &speechidentityv1.RecognizeEvent{UtteranceId: "2", Text: "别说了。", Revision: 1, ShouldSubmit: true})
	if len(c.cancels) != 1 || c.cancels[0] != "FOLLOWUP_ESCALATED_TO_GUARDED" {
		t.Fatalf("cancellation=%v", c.cancels)
	}
	s.followupGateMu.Lock()
	guarded := s.followupWindow.ForcedGuarded
	gotExpiry := s.followupWindow.ExpiresAt
	s.followupGateMu.Unlock()
	if !guarded || !expiry.Equal(gotExpiry) {
		t.Fatal("stop reset the followup window")
	}
	select {
	case in := <-c.calls:
		t.Fatalf("stop or stale HOLD submitted: %+v", in)
	case <-time.After(200 * time.Millisecond):
	}
	// A stopped, not-yet-submitted turn must not poison the next user turn.
	s.submitPhase6SpeechIdentityFinal(stream, &speechidentityv1.RecognizeEvent{UtteranceId: "3", Text: "小蓝，继续", Revision: 1, ShouldSubmit: true})
	in := receivePhase6SemanticEOUCall(t, c.calls)
	if in.Text != "小蓝，继续" || in.ClientTurnID == s.phase6SuppressedClientTurnID {
		t.Fatalf("next turn was suppressed: %+v", in)
	}
}

func TestPhase6ControlUsesV1WholeUtteranceMatcher(t *testing.T) {
	s, _ := newPhase6SemanticEOUTestSession(t, &phase6SemanticEOUClassifierFake{}, time.Second)
	for _, text := range []string{"别说了，继续讲故事", "为什么会说别说了", "不要停下来"} {
		if s.consumePhase6VoiceControl(&speechidentityv1.RecognizeEvent{Text: text}) {
			t.Fatalf("ordinary request consumed: %q", text)
		}
	}
}

func TestPhase6StoppedTurnCannotStartRuntimeAfterAdmissionRace(t *testing.T) {
	s, calls := newPhase6SemanticEOUTestSession(t, &phase6SemanticEOUClassifierFake{}, time.Second)
	s.phase6SuppressedClientTurnID = "stopped"
	s.processPhase6FinalASR(context.Background(), phase6FinalASRInput{ClientTurnID: "stopped", Text: "旧文本"})
	select {
	case in := <-calls:
		t.Fatalf("stopped turn reached Runtime: %+v", in)
	default:
	}
}

func TestPhase6VoiceStopCancelsLateCanonicalAdmission(t *testing.T) {
	f := &responseRuntimeFake{cancelled: make(chan *gatewayv1.CancelRuntimeTurnRequest, 1)}
	address := startPhase6GatewayRuntimeServer(t, f)
	s := responseTestSession(t, "disabled", "")
	s.server.config.AgentRuntime.Address = address
	s.phase6SuppressedClientTurnID = "stopped"
	turn := phase6.RuntimeTurn{SessionID: s.ID, ClientTurnID: "stopped", FinalTurnID: "final", RunID: "provisional", TurnID: "final", Text: "旧内容", TextSHA256: phase6TextHash("旧内容"), AudioEpoch: 1, InputRevision: 1, ConnectionEpoch: 1}
	port := phase6CanonicalRuntimePort{session: s, surfaces: phase6.NewMemoryStore()}
	outputs := 0
	err := port.RunFinalTurn(context.Background(), turn, func(e phase6.RuntimeEvent) error {
		if e.Type == phase6.RuntimeEventOutput {
			outputs++
		}
		return nil
	})
	if !errors.Is(err, context.Canceled) || outputs != 0 {
		t.Fatalf("err=%v outputs=%d", err, outputs)
	}
	select {
	case r := <-f.cancelled:
		if r.RunId != "canonical-run" || r.ExpectedGeneration != 7 {
			t.Fatalf("wrong cancellation: %+v", r)
		}
	default:
		t.Fatal("late accepted Run survived stop")
	}
}

func TestPhase6RepeatedStopRemainsSilentWithoutReply(t *testing.T) {
	s, calls := newPhase6SemanticEOUTestSession(t, &phase6SemanticEOUClassifierFake{}, time.Second)
	s.interactionKnown = true
	s.interactionContinuous = true
	s.interactionMode = "full_duplex"
	applyFollowupTestConfig(s, 18, 60, 20, "小蓝")
	s.noteFollowupPlaybackCompleted(followupTestTTS("prior"), time.Now())
	if !s.startFollowupWindowAfterRun("prior") {
		t.Fatal("no window")
	}
	c := &controlCoordinator{calls: make(chan phase6FinalASRInput, 4)}
	s.phase6 = c
	stream := &phase6SpeechIdentityStream{audioEpoch: 7}
	s.phase6Speech = stream
	for _, id := range []string{"1", "2"} {
		s.submitPhase6SpeechIdentityFinal(stream, &speechidentityv1.RecognizeEvent{UtteranceId: id, Text: "别说了", ShouldSubmit: true})
	}
	if len(c.cancels) != 2 || c.cancels[1] != "FOLLOWUP_ESCALATED_TO_GUARDED" {
		t.Fatalf("cancel=%v", c.cancels)
	}
	if s.followupConversationEndFenced() {
		t.Fatal("repeated stop must remain silent, not end the session")
	}
	select {
	case in := <-calls:
		t.Fatalf("unexpected reply: %+v", in)
	default:
	}
	select {
	case in := <-c.calls:
		t.Fatalf("unexpected reply: %+v", in)
	default:
	}
}

func TestPhase6QuietListeningDoesNotLockSubsequentSpeech(t *testing.T) {
	for _, text := range []string{"今天天气如何", "我们出去吧", "小蓝", "继续说", "小蓝，今天天气怎么样"} {
		t.Run(text, func(t *testing.T) {
			s, _ := newPhase6SemanticEOUTestSession(t, &phase6SemanticEOUClassifierFake{}, time.Second)
			s.phase6 = &controlCoordinator{calls: make(chan phase6FinalASRInput, 4)}
			if !s.consumePhase6VoiceControl(&speechidentityv1.RecognizeEvent{Text: "闭嘴", UtteranceId: "stop"}) {
				t.Fatal("stop not consumed")
			}
			if s.consumePhase6VoiceControl(&speechidentityv1.RecognizeEvent{Text: text, UtteranceId: "next"}) {
				t.Fatal("subsequent speech was blocked before response decision")
			}
		})
	}
}

func TestPhase6DeviceOwnedSilenceAndExplicitEnd(t *testing.T) {
	s, _ := newPhase6SemanticEOUTestSession(t, &phase6SemanticEOUClassifierFake{}, time.Second)
	s.interactionKnown = true
	s.interactionContinuous = true
	s.interactionMode = "full_duplex"
	s.param.DeviceIdleWindow = true
	s.param.VoiceStateSnapshot = true
	s.phase6 = &controlCoordinator{calls: make(chan phase6FinalASRInput, 4)}
	if !s.consumePhase6VoiceControl(&speechidentityv1.RecognizeEvent{Text: "闭嘴"}) {
		t.Fatal("device owned stop did not enter silence")
	}
	if !s.consumePhase6VoiceControl(&speechidentityv1.RecognizeEvent{Text: "停止聆听"}) || !s.followupConversationEndFenced() {
		t.Fatal("explicit end must end rather than remain listening")
	}
}

func TestPhase6QuietListeningKeepsNewAdmissionOpen(t *testing.T) {
	s, calls := newPhase6SemanticEOUTestSession(t, &phase6SemanticEOUClassifierFake{}, time.Second)
	s.phase6SuppressedClientTurnID = "stopped"
	s.processPhase6FinalASR(context.Background(), phase6FinalASRInput{ClientTurnID: "new-turn", Text: "普通问题"})
	select {
	case <-calls:
	default:
		t.Fatal("new turn failed to reach normal decision path")
	}
}
