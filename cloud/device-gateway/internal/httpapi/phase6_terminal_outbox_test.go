package httpapi

import (
	"context"
	"errors"
	"io"
	"sync"
	"testing"
	"time"

	gatewayv1 "device-gateway/api/gen/canonical/gateway/v1"
	"device-gateway/internal/config"
	"device-gateway/internal/observability"
	"device-gateway/internal/phase6"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestPhase6RuntimeTerminalOutboxDoesNotRaceSynchronousSubmission(t *testing.T) {
	runtime := &phase6RuntimeContractFake{playbackTerminals: make(chan *gatewayv1.PlaybackTerminal, 2)}
	runtimeAddress := startPhase6GatewayRuntimeServer(t, runtime)
	cfg := testConfig()
	cfg.AgentRuntime.Enabled = true
	cfg.AgentRuntime.Address = runtimeAddress
	cfg.Phase6Gateway = config.Phase6Gateway{
		Mode: config.Phase6GatewayModeShadow, GatewayInstanceID: "gateway-test", RequestTimeout: time.Second,
	}
	store := phase6.NewMemoryStore()
	server := &Server{config: cfg, logger: observability.New(io.Discard), phase6Store: store}
	terminal := phase6.TerminalRecord{
		Kind: phase6.TerminalKindPlayback, Status: phase6.TerminalStatusCompleted,
		ReasonCode: "device_playback_completed", DeliveryID: "delivery-sync-race",
		PlaybackID: "playback-sync-race", Generation: 1,
	}.WithScope(phase6.Scope{
		RequestID: "request-sync-race", TraceID: "trace-sync-race", DeviceID: "device-sync-race",
		SessionID: "session-sync-race", RunID: "run-sync-race", TurnID: "turn-sync-race",
		IdempotencyKey: "idem-sync-race", ConnectionEpoch: 1,
	})
	if _, _, err := store.Record(context.Background(), terminal); err != nil {
		t.Fatal(err)
	}

	start := make(chan struct{})
	errCh := make(chan error, 1)
	var workers sync.WaitGroup
	workers.Add(2)
	go func() {
		defer workers.Done()
		<-start
		server.flushPhase6RuntimeTerminalOutbox(context.Background())
	}()
	go func() {
		defer workers.Done()
		<-start
		errCh <- server.submitPhase6RuntimeTerminal(context.Background(), terminal)
	}()
	close(start)
	workers.Wait()
	if err := <-errCh; err != nil {
		t.Fatal(err)
	}
	if got := len(runtime.playbackTerminals); got != 1 {
		t.Fatalf("Runtime received %d terminal submissions, want 1", got)
	}
	if pending, err := store.PendingRuntimeTerminals(context.Background(), 10); err != nil || len(pending) != 0 {
		t.Fatalf("pending after synchronous submit = %+v, error=%v", pending, err)
	}
}

func TestPhase6RuntimeTerminalOutboxSubmitsClaimedRetry(t *testing.T) {
	runtime := &phase6RuntimeContractFake{playbackTerminals: make(chan *gatewayv1.PlaybackTerminal, 1)}
	runtimeAddress := startPhase6GatewayRuntimeServer(t, runtime)
	cfg := testConfig()
	cfg.AgentRuntime.Enabled = true
	cfg.AgentRuntime.Address = runtimeAddress
	cfg.Phase6Gateway = config.Phase6Gateway{
		Mode: config.Phase6GatewayModeShadow, GatewayInstanceID: "gateway-test", RequestTimeout: time.Second,
	}
	store := phase6.NewMemoryStore()
	server := &Server{config: cfg, logger: observability.New(io.Discard), phase6Store: store}
	terminal := phase6.TerminalRecord{
		Kind: phase6.TerminalKindPlayback, Status: phase6.TerminalStatusCompleted,
		ReasonCode: "device_playback_completed", DeliveryID: "delivery-retry",
		PlaybackID: "playback-retry", Generation: 1,
	}.WithScope(phase6.Scope{
		RequestID: "request-retry", TraceID: "trace-retry", DeviceID: "device-retry",
		SessionID: "session-retry", RunID: "run-retry", TurnID: "turn-retry",
		IdempotencyKey: "idem-retry", ConnectionEpoch: 1,
	})
	if _, _, err := store.Record(context.Background(), terminal); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkRuntimeTerminalAttempt(context.Background(), terminal, "unavailable", time.Now().Add(-time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	server.flushPhase6RuntimeTerminalOutbox(context.Background())
	if got := len(runtime.playbackTerminals); got != 1 {
		t.Fatalf("Runtime received %d claimed retry submissions, want 1", got)
	}
	if pending, err := store.PendingRuntimeTerminals(context.Background(), 10); err != nil || len(pending) != 0 {
		t.Fatalf("pending after claimed retry = %+v, error=%v", pending, err)
	}
}

func TestPhase6RuntimeTerminalFenceRejectionMovesOutboxToDeadLetter(t *testing.T) {
	runtime := &phase6RuntimeContractFake{
		playbackTerminalErr: status.Error(codes.FailedPrecondition, "terminal fence mismatch"),
	}
	runtimeAddress := startPhase6GatewayRuntimeServer(t, runtime)
	cfg := testConfig()
	cfg.AgentRuntime.Enabled = true
	cfg.AgentRuntime.Address = runtimeAddress
	cfg.Phase6Gateway = config.Phase6Gateway{
		Mode: config.Phase6GatewayModeShadow, GatewayInstanceID: "gateway-test", RequestTimeout: time.Second,
	}
	store := phase6.NewMemoryStore()
	server := &Server{config: cfg, logger: observability.New(io.Discard), phase6Store: store}
	terminal := phase6.TerminalRecord{
		Kind: phase6.TerminalKindPlayback, Status: phase6.TerminalStatusCompleted,
		ReasonCode: "device_playback_completed", DeliveryID: "delivery-fence-rejected",
		PlaybackID: "playback-fence-rejected", Generation: 1,
	}.WithScope(phase6.Scope{
		RequestID: "request-fence-rejected", TraceID: "trace-fence-rejected", DeviceID: "device-fence-rejected",
		SessionID: "session-fence-rejected", RunID: "run-fence-rejected", TurnID: "turn-fence-rejected",
		IdempotencyKey: "idem-fence-rejected", ConnectionEpoch: 1,
	})
	if _, _, err := store.Record(context.Background(), terminal); err != nil {
		t.Fatal(err)
	}

	err := server.submitPhase6RuntimeTerminal(context.Background(), terminal)
	if !errors.Is(err, errPhase6RuntimeTerminalDeadLettered) || status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("submitPhase6RuntimeTerminal() error = %v", err)
	}
	if pending, pendingErr := store.PendingRuntimeTerminals(context.Background(), 10); pendingErr != nil || len(pending) != 0 {
		t.Fatalf("pending after fence rejection = %+v, error=%v", pending, pendingErr)
	}
}

func TestPhase6RuntimeTerminalPermanentErrorClassification(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "idempotency conflict", err: status.Error(codes.AlreadyExists, "conflict"), want: true},
		{name: "terminal fence mismatch", err: status.Error(codes.FailedPrecondition, "fence mismatch"), want: true},
		{name: "runtime unavailable", err: status.Error(codes.Unavailable, "unavailable"), want: false},
		{name: "deadline exceeded", err: status.Error(codes.DeadlineExceeded, "deadline"), want: false},
		{name: "resource exhausted", err: status.Error(codes.ResourceExhausted, "overloaded"), want: false},
		{name: "transport error", err: errors.New("connection reset"), want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := phase6RuntimeTerminalPermanentError(tt.err); got != tt.want {
				t.Fatalf("phase6RuntimeTerminalPermanentError(%v) = %t, want %t", tt.err, got, tt.want)
			}
		})
	}
}
