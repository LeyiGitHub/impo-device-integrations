package httpapi

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	commonv1 "device-gateway/api/gen/canonical/common/v1"
	gatewayv1 "device-gateway/api/gen/canonical/gateway/v1"
	"device-gateway/internal/phase6"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type cancellationRuntimeFake struct {
	responseRuntimeFake
	calls        atomic.Int32
	cancel       func(context.Context, *gatewayv1.CancelRuntimeTurnRequest) (*commonv1.Ack, error)
	streamError  error
	noAcceptance bool
}

func (f *cancellationRuntimeFake) OpenRuntimeTurn(stream gatewayv1.GatewayRuntimeService_OpenRuntimeTurnServer) error {
	if f.noAcceptance {
		return nil
	}
	if err := f.responseRuntimeFake.OpenRuntimeTurn(stream); err != nil {
		return err
	}
	return f.streamError
}

func (f *cancellationRuntimeFake) CancelRuntimeTurn(ctx context.Context, request *gatewayv1.CancelRuntimeTurnRequest) (*commonv1.Ack, error) {
	f.calls.Add(1)
	if f.cancel != nil {
		return f.cancel(ctx, request)
	}
	return &commonv1.Ack{Accepted: true, Version: 99}, nil // Version is not a generation.
}

func cancellationTestPort(t *testing.T, fake *cancellationRuntimeFake) phase6CanonicalRuntimePort {
	t.Helper()
	s := responseTestSession(t, "disabled", "")
	s.server.config.AgentRuntime.Address = startPhase6GatewayRuntimeServer(t, fake)
	return phase6CanonicalRuntimePort{session: s, surfaces: phase6.NewMemoryStore()}
}

func TestPhase6RuntimeCancellationConfirmedOnlyForMatchingExecution(t *testing.T) {
	fake := &cancellationRuntimeFake{}
	p := cancellationTestPort(t, fake)
	for _, run := range []string{"old", "new"} {
		for _, generation := range []uint64{1, 2} {
			request := phase6.CancelRequest{Scope: phase6.Scope{RunID: run}, RuntimeGeneration: generation}
			for range 3 {
				if err := p.CancelRuntimeTurn(t.Context(), request); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	if fake.calls.Load() != 4 {
		t.Fatalf("RPC calls = %d, want one per execution", fake.calls.Load())
	}
}

func TestPhase6RuntimeCancellationFailureRemainsRetryable(t *testing.T) {
	for _, code := range []codes.Code{codes.Unavailable, codes.DeadlineExceeded, codes.FailedPrecondition, codes.OK} {
		t.Run(code.String(), func(t *testing.T) {
			var attempts atomic.Int32
			fake := &cancellationRuntimeFake{cancel: func(context.Context, *gatewayv1.CancelRuntimeTurnRequest) (*commonv1.Ack, error) {
				if attempts.Add(1) == 1 {
					if code == codes.OK {
						return &commonv1.Ack{Accepted: false}, nil
					}
					return nil, status.Error(code, "injected failure")
				}
				return &commonv1.Ack{Accepted: true}, nil
			}}
			p := cancellationTestPort(t, fake)
			request := phase6.CancelRequest{Scope: phase6.Scope{RunID: "run"}, RuntimeGeneration: 1}
			if err := p.CancelRuntimeTurn(t.Context(), request); err == nil {
				t.Fatal("failure was hidden")
			}
			for range 2 {
				if err := p.CancelRuntimeTurn(t.Context(), request); err != nil {
					t.Fatal(err)
				}
			}
			if fake.calls.Load() != 2 {
				t.Fatalf("calls = %d", fake.calls.Load())
			}
		})
	}
}

func TestPhase6RuntimeConcurrentCancellationDoesNotBlockNewRun(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	fake := &cancellationRuntimeFake{cancel: func(ctx context.Context, r *gatewayv1.CancelRuntimeTurnRequest) (*commonv1.Ack, error) {
		if r.RunId == "old" {
			once.Do(func() { close(entered) })
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return &commonv1.Ack{Accepted: true}, nil
	}}
	p := cancellationTestPort(t, fake)
	request := phase6.CancelRequest{Scope: phase6.Scope{RunID: "old"}, RuntimeGeneration: 7}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	results := make(chan error, 32)
	for range 32 {
		go func() { results <- p.CancelRuntimeTurn(ctx, request) }()
	}
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	// A canceled waiter must not poison the ongoing owner or cancel a new run.
	waitCtx, stop := context.WithCancel(ctx)
	stop()
	if err := p.CancelRuntimeTurn(waitCtx, request); !errors.Is(err, context.Canceled) {
		t.Fatalf("wait: %v", err)
	}
	newRequest := request
	newRequest.Scope.RunID = "new"
	if err := p.CancelRuntimeTurn(ctx, newRequest); err != nil {
		t.Fatal(err)
	}
	close(release)
	for range 32 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	if fake.calls.Load() != 2 {
		t.Fatalf("duplicate RPCs: %d", fake.calls.Load())
	}
}

func TestPhase6RuntimeGracefulCompletionSkipsRemoteCancel(t *testing.T) {
	fake := &cancellationRuntimeFake{}
	p := cancellationTestPort(t, fake)
	turn := phase6.RuntimeTurn{SessionID: p.session.ID, ClientTurnID: "client", FinalTurnID: "final", RunID: "provisional", TurnID: "final", Text: "继续讲", TextSHA256: phase6TextHash("继续讲"), AudioEpoch: 1, InputRevision: 1, ConnectionEpoch: 1}
	err := p.RunFinalTurn(t.Context(), turn, func(e phase6.RuntimeEvent) error {
		if e.AgentTerminal != nil && e.AgentTerminal.Generation != 7 {
			t.Fatalf("wrong generation: %+v", e.AgentTerminal)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.CancelRuntimeTurn(t.Context(), phase6.CancelRequest{Scope: phase6.Scope{RunID: "canonical-run"}, RuntimeGeneration: 7}); err != nil {
		t.Fatal(err)
	}
	if fake.calls.Load() != 0 {
		t.Fatal("completed remote execution cancelled again")
	}
}

func TestPhase6RuntimeCancellationHistoryIsBounded(t *testing.T) {
	var state phase6RuntimeCancellationState
	for i := range 1000 {
		state.confirm(phase6RuntimeCancelKey{runID: fmt.Sprint(i), generation: 1})
	}
	if len(state.confirmed) != 128 || len(state.order) != 128 {
		t.Fatal("unbounded terminal history")
	}
	if err := state.cancel(t.Context(), phase6RuntimeCancelKey{runID: "999", generation: 1}, func() error { return errors.New("recent confirmation evicted") }); err != nil {
		t.Fatal(err)
	}
}

func TestPhase6RuntimeStreamFailureDoesNotConfirmTermination(t *testing.T) {
	for _, tc := range []struct {
		name         string
		err          error
		noAcceptance bool
	}{
		{"connection_lost", status.Error(codes.Unavailable, "lost stream"), false},
		{"stream_timeout", status.Error(codes.DeadlineExceeded, "deadline"), false},
		{"stream_cancelled", status.Error(codes.Canceled, "cancelled"), false},
		{"eof_before_acceptance", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &cancellationRuntimeFake{streamError: tc.err, noAcceptance: tc.noAcceptance}
			p := cancellationTestPort(t, fake)
			turn := phase6.RuntimeTurn{SessionID: p.session.ID, ClientTurnID: "client", FinalTurnID: "final", RunID: "provisional", TurnID: "final", Text: "继续讲", TextSHA256: phase6TextHash("继续讲"), AudioEpoch: 1, InputRevision: 1, ConnectionEpoch: 1}
			err := p.RunFinalTurn(t.Context(), turn, func(phase6.RuntimeEvent) error { return nil })
			if tc.err != nil && err == nil {
				t.Fatal("stream error was hidden")
			}
			request := phase6.CancelRequest{Scope: phase6.Scope{RunID: "canonical-run"}, RuntimeGeneration: 7}
			if tc.noAcceptance {
				request.Scope.RunID, request.RuntimeGeneration = "provisional", 1
			}
			if err := p.CancelRuntimeTurn(t.Context(), request); err != nil {
				t.Fatal(err)
			}
			if fake.calls.Load() != 1 {
				t.Fatal("unconfirmed execution was treated as terminated")
			}
		})
	}
}
