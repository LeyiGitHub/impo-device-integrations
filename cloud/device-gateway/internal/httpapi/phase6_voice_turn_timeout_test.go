package httpapi

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"device-gateway/internal/config"
	"device-gateway/internal/observability"
	"device-gateway/internal/phase6"
	"device-gateway/internal/robot"
)

type voiceBudgetCoordinator struct {
	process func(context.Context, phase6FinalASRInput) error
}

func (c *voiceBudgetCoordinator) ProcessFinalASR(ctx context.Context, in phase6FinalASRInput) (phase6.ProcessResult, error) {
	return phase6.ProcessResult{}, c.process(ctx, in)
}
func (*voiceBudgetCoordinator) CancelActive(context.Context, string) ([]phase6.TerminalRecord, error) {
	return nil, nil
}

// Enter through the real semantic-EOU admission path, not debug text or the
// inner processPhase6FinalASR helper: only the voice caller had the short cap.
func startVoiceBudgetTest(t *testing.T, request, turn time.Duration, parent context.Context, work time.Duration) (*Session, context.Context, <-chan error) {
	t.Helper()
	cfg := testConfig()
	cfg.Phase6Gateway = config.Phase6Gateway{
		Mode: config.Phase6GatewayModeCutover, RequestTimeout: request, TurnTimeout: turn,
		SemanticEOUTimeout: 50 * time.Millisecond, SemanticEOUWeakHold: 50 * time.Millisecond,
		SemanticEOUStrongHold: 50 * time.Millisecond, SemanticEOUHoldMax: 250 * time.Millisecond,
	}
	server := NewServerWithDependencies(cfg, observability.New(io.Discard), Dependencies{
		Phase6SemanticEOU: &phase6SemanticEOUClassifierFake{
			results: []phase6SemanticEOUClassification{{IsComplete: true}},
		},
	})
	t.Cleanup(func() { _ = server.Close() })
	s := newSessionWithProtocolAndAgentID(context.Background(), server, cfg.Binding, nil, robot.InteractionParam{}, "", "", sessionProtocolAIUI)
	t.Cleanup(s.cancel)
	s.agentStateMu.Lock()
	s.agentTurnID = "turn-1"
	s.agentTurnAudioEpoch = 7
	s.audioEpoch = 7
	s.agentStateMu.Unlock()
	started := make(chan context.Context, 1)
	done := make(chan error, 1)
	s.phase6 = &voiceBudgetCoordinator{process: func(ctx context.Context, _ phase6FinalASRInput) error {
		s.agentStateMu.Lock()
		s.agentRunID = "accepted-budget-run"
		s.agentStateMu.Unlock()
		started <- ctx
		timer := time.NewTimer(work)
		defer timer.Stop()
		var err error
		select {
		case <-timer.C:
		case <-ctx.Done():
			err = ctx.Err()
		}
		done <- err
		return err
	}}
	setPhase6SemanticEOUMeasuredSilence(s, 7, 600*time.Millisecond)
	input := phase6FinalASRInput{
		RequestID: "voice-budget", ClientTurnID: "turn-1", UtteranceID: "utterance-1",
		Text: "请讲一个较长的故事", AudioEpoch: 7, Revision: 1,
	}
	if parent != nil {
		// Exercise explicit parent inheritance at the turn owner. Session
		// construction intentionally detaches the connection-request context.
		go s.processPhase6FinalASR(parent, input)
	} else {
		s.queuePhase6SemanticEOU(input)
	}
	select {
	case ctx := <-started:
		return s, ctx, done
	case <-time.After(time.Second):
		t.Fatal("voice admission did not reach coordinator")
	}
	return nil, nil, nil
}

func TestVoiceTurnBudgetSurvivesFiveSecondRequestLimit(t *testing.T) {
	_, _, done := startVoiceBudgetTest(t, 5*time.Second, 8*time.Second, nil, 5200*time.Millisecond)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("voice work beyond 5s was truncated: %v", err)
		}
	case <-time.After(9 * time.Second):
		t.Fatal("voice work did not finish")
	}
}

func TestVoiceTurnBudgetStillExpires(t *testing.T) {
	_, ctx, done := startVoiceBudgetTest(t, 20*time.Millisecond, 150*time.Millisecond, nil, time.Second)
	deadline, ok := ctx.Deadline()
	if !ok || time.Until(deadline) < 70*time.Millisecond {
		t.Fatal("short RPC budget still owns voice turn")
	}
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("turn not bounded: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("turn deadline did not stop work")
	}
}

func TestVoiceTurnBudgetDefaultAndParentCancellation(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, ctx, done := startVoiceBudgetTest(t, time.Second, 0, parent, time.Minute)
	deadline, ok := ctx.Deadline()
	if !ok || time.Until(deadline) < config.DefaultPhase6TurnTimeout-time.Second {
		t.Fatal("default turn budget not propagated")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("parent cancellation lost: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("parent cancellation delayed")
	}
}

func TestVoiceTurnBudgetDoesNotExtendShortParent(t *testing.T) {
	parent, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	_, ctx, done := startVoiceBudgetTest(t, 20*time.Millisecond, time.Second, parent, time.Second)
	want, _ := parent.Deadline()
	got, ok := ctx.Deadline()
	if !ok || !got.Equal(want) {
		t.Fatalf("parent deadline not preserved: got=%v want=%v", got, want)
	}
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("parent deadline lost: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("parent deadline ignored")
	}
}

func TestVoiceTurnBudgetSupersedingInputCancelsImmediately(t *testing.T) {
	s, _, done := startVoiceBudgetTest(t, time.Second, time.Minute, nil, time.Minute)
	s.phase6AdmissionMu.Lock()
	s.supersedePhase6ForNewInput()
	s.phase6AdmissionMu.Unlock()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("new speech failed to cancel old work: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("new speech waited for turn budget")
	}
}

func TestVoiceTurnBudgetLegacyTranscriptDoesNotInheritDialTimeout(t *testing.T) {
	s, _ := newPhase6SemanticEOUTestSession(t, &phase6SemanticEOUClassifierFake{}, time.Second)
	s.server.config.AgentRuntime.DialTimeout = 10 * time.Millisecond
	s.server.config.Phase6Gateway.TurnTimeout = time.Second
	called := false
	s.phase6 = &voiceBudgetCoordinator{process: func(ctx context.Context, in phase6FinalASRInput) error {
		called = true
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) < 500*time.Millisecond {
			t.Error("legacy voice adapter still applies a dial timeout to the whole turn")
		}
		return nil
	}}
	s.forwardAgentTranscript(robot.EventRecord{ReceivedAt: time.Now(), TypedPayload: map[string]any{
		"request_id": "legacy-budget", "utterance_id": "u1", "text": "你好", "is_last": true,
	}})
	if !called {
		t.Fatal("legacy transcript did not reach canonical coordinator")
	}
}
