package httpapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"testing"
	"time"

	commonv1 "device-gateway/api/gen/canonical/common/v1"
	gatewayv1 "device-gateway/api/gen/canonical/gateway/v1"
	"device-gateway/internal/config"
	"device-gateway/internal/observability"
	"device-gateway/internal/phase6"
)

func TestPhase6RuntimeCursorAdvancesOnlyCompletedPrefixAndReplaysGap(t *testing.T) {
	ctx := context.Background()
	store := phase6.NewMemoryStore()
	turn := phase6.RuntimeTurn{SessionID: "session", ClientTurnID: "client-turn", RunID: "runtime-run"}
	checkpoint := func(turn phase6.RuntimeTurn, seq uint64) error {
		return store.SetRuntimeEventCursor(ctx, phase6.RuntimeEventCursor{SessionID: turn.SessionID, ClientTurnID: turn.ClientTurnID, RuntimeRunID: turn.RunID, DeliverySequence: seq})
	}
	done := func() *phase6.RuntimeDeliveryReceipt {
		r := phase6.NewRuntimeDeliveryReceipt()
		r.Complete(nil)
		return r
	}
	effect := phase6.NewRuntimeDeliveryReceipt()
	effect.Defer()
	pending := []phase6PendingRuntimeDelivery{{turn, 10, done()}, {turn, 20, effect}, {turn, 30, done()}}
	if err := flushPhase6RuntimeDeliveryPrefix(ctx, &pending, false, checkpoint); err != nil {
		t.Fatal(err)
	}
	cursor, err := store.CurrentRuntimeEventCursor(ctx, turn.SessionID, turn.ClientTurnID)
	if err != nil || cursor.DeliverySequence != 10 || len(pending) != 2 {
		t.Fatalf("pending effect cursor=%+v count=%d err=%v", cursor, len(pending), err)
	}
	// Reconstruct reception state as after process death: lastSeen starts at the
	// durable cursor, not the prior connection's last received sequence (30).
	pending = nil
	pending = append(pending, phase6PendingRuntimeDelivery{turn, 20, done()}, phase6PendingRuntimeDelivery{turn, 30, done()})
	if err := flushPhase6RuntimeDeliveryPrefix(ctx, &pending, true, checkpoint); err != nil {
		t.Fatal(err)
	}
	cursor, err = store.CurrentRuntimeEventCursor(ctx, turn.SessionID, turn.ClientTurnID)
	if err != nil || cursor.DeliverySequence != 30 || len(pending) != 0 {
		t.Fatalf("replay cursor=%+v pending=%d err=%v", cursor, len(pending), err)
	}
}

// This is a real gRPC reconnect/reopen test, not model or physical-device E2E.
func TestPhase6CanonicalRuntimeReconnectReplaysUnfinishedEffect(t *testing.T) {
	testCanonicalRuntimeReceiptReconnect(t, phase6.NewMemoryStore())
}

func TestPhase6CanonicalRuntimeReconnectReplaysUnfinishedEffectMySQL(t *testing.T) {
	dsn := os.Getenv("DEVICE_GATEWAY_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("DEVICE_GATEWAY_TEST_MYSQL_DSN is not configured")
	}
	store, err := phase6.OpenMySQLStore(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	testCanonicalRuntimeReceiptReconnect(t, store, func() phase6.DurableStore {
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
		store, err = phase6.OpenMySQLStore(context.Background(), dsn)
		if err != nil {
			t.Fatal(err)
		}
		return store
	})
}

func testCanonicalRuntimeReceiptReconnect(t *testing.T, store phase6.DurableStore, reopen ...func() phase6.DurableStore) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	runtime := &phase6ReceiptRuntimeFake{resumes: make(chan uint64, 3)}
	address := startPhase6GatewayRuntimeServer(t, runtime)
	cfg := testConfig()
	cfg.AgentRuntime.Enabled, cfg.AgentRuntime.Address = true, address
	cfg.AgentRuntime.WorkloadID = config.DefaultAgentWorkloadID
	server := NewServerWithDependencies(cfg, observability.New(io.Discard), Dependencies{})
	defer server.Close()
	session := &Session{Context: ctx, ID: fmt.Sprintf("receipt-%d", time.Now().UnixNano()), server: server}
	port := phase6CanonicalRuntimePort{session: session, surfaces: store}
	turn := phase6.RuntimeTurn{SessionID: session.ID, ClientTurnID: "client-turn", FinalTurnID: "final-turn", RunID: "runtime-run", TurnID: "final-turn", Text: "final input", TextSHA256: phase6TextHash("final input"), AudioEpoch: 1, InputRevision: 1, ConnectionEpoch: 1}
	interrupted := errors.New("connection lost after later Main output")
	var unfinished *phase6.RuntimeDeliveryReceipt
	err := port.RunFinalTurn(ctx, turn, func(event phase6.RuntimeEvent) error {
		if event.Type == phase6.RuntimeEventPresentation {
			unfinished = event.Delivery
			unfinished.Defer()
		}
		if event.Type == phase6.RuntimeEventSurface && event.Surface.SurfaceEventID == "surface-30" {
			return interrupted
		}
		return nil
	})
	if !errors.Is(err, interrupted) || unfinished == nil {
		t.Fatalf("first connection err=%v unfinished=%v", err, unfinished != nil)
	}
	if resume := <-runtime.resumes; resume != 0 {
		t.Fatalf("first resume=%d", resume)
	}
	cursor, err := store.CurrentRuntimeEventCursor(ctx, turn.SessionID, turn.ClientTurnID)
	if err != nil || cursor.DeliverySequence != 10 {
		t.Fatalf("unsettled cursor=%+v err=%v", cursor, err)
	}
	// Lose the prior owner's receipt; a fresh port starts lastSeen at the durable
	// cursor, so 20 is accepted even though the old stream had received 30.
	if len(reopen) > 0 {
		store = reopen[0]()
	}
	port = phase6CanonicalRuntimePort{session: session, surfaces: store}
	var replayed, agentTerminals int
	err = port.RunFinalTurn(ctx, turn, func(event phase6.RuntimeEvent) error {
		if event.Type == phase6.RuntimeEventPresentation {
			replayed++
			event.Delivery.Defer()
			terminal := phase6.TerminalRecord{Kind: phase6.TerminalKindDeviceEffect, Status: phase6.TerminalStatusSkipped, ReasonCode: "presentation_expired", CommandID: "effect-command", EffectID: "effect-command", Generation: 1}.WithScope(phase6.Scope{SessionID: turn.SessionID, RunID: turn.RunID, TurnID: turn.TurnID, ConnectionEpoch: 1})
			if _, _, err := store.Record(ctx, terminal); err != nil {
				return err
			}
			if _, err := store.Append(ctx, phase6.SurfaceEvent{Type: phase6.SurfaceEventTerminal, SessionID: turn.SessionID, RunID: turn.RunID, TurnID: turn.TurnID}); err != nil {
				return err
			}
			event.Delivery.Complete(nil)
		}
		if event.Type == phase6.RuntimeEventAgentTerminal {
			agentTerminals++
		}
		return nil
	})
	if err != nil || replayed != 1 || agentTerminals != 1 {
		t.Fatalf("reconnect err=%v effects=%d agents=%d", err, replayed, agentTerminals)
	}
	if resume := <-runtime.resumes; resume != 10 {
		t.Fatalf("reconnect resume=%d, want durable prefix 10", resume)
	}
	cursor, err = store.CurrentRuntimeEventCursor(ctx, turn.SessionID, turn.ClientTurnID)
	if err != nil || cursor.DeliverySequence != 30 {
		t.Fatalf("settled cursor=%+v err=%v", cursor, err)
	}
	if ready, _ := unfinished.Result(ctx, false); ready {
		t.Fatal("fresh connection must not require or complete the lost owner's receipt")
	}
}

type phase6ReceiptRuntimeFake struct {
	phase6RuntimeContractFake
	resumes chan uint64
}

func (s *phase6ReceiptRuntimeFake) OpenRuntimeTurn(stream gatewayv1.GatewayRuntimeService_OpenRuntimeTurnServer) error {
	command, err := stream.Recv()
	if err != nil {
		return err
	}
	resume := command.GetTurn().GetResumeAfterDeliverySeq()
	s.resumes <- resume
	for _, seq := range []uint64{10, 20, 30} {
		if seq <= resume {
			continue
		}
		event := &gatewayv1.GatewayRuntimeEvent{Context: &commonv1.RequestContext{RunId: "runtime-run", TurnId: "final-turn"}, DeliverySeq: seq, EventId: fmt.Sprintf("event-%d", seq), RuntimeSeq: seq}
		if seq == 20 {
			event.Body = &gatewayv1.GatewayRuntimeEvent_DeviceEffectCommand{DeviceEffectCommand: &gatewayv1.DeviceEffectCommand{EffectId: "effect-20", OutputSegmentId: "segment-20"}}
		} else {
			event.Body = &gatewayv1.GatewayRuntimeEvent_SurfaceEvent{SurfaceEvent: &gatewayv1.SurfaceEvent{SurfaceEventId: fmt.Sprintf("surface-%d", seq)}}
		}
		if err := stream.Send(event); err != nil {
			return err
		}
	}
	return nil
}

func TestPhase6RuntimeCursorDoesNotAcknowledgeFailedReceiptOrCheckpoint(t *testing.T) {
	for _, failure := range []string{"receipt", "checkpoint", "cancel"} {
		t.Run(failure, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			receipt := phase6.NewRuntimeDeliveryReceipt()
			want := errors.New("persistence failed")
			if failure == "receipt" {
				receipt.Complete(want)
			} else if failure == "checkpoint" {
				receipt.Complete(nil)
			} else {
				cancel()
				want = context.Canceled
			}
			pending := []phase6PendingRuntimeDelivery{{sequence: 7, receipt: receipt}}
			err := flushPhase6RuntimeDeliveryPrefix(ctx, &pending, true, func(phase6.RuntimeTurn, uint64) error { return want })
			if !errors.Is(err, want) || len(pending) != 1 {
				t.Fatalf("failed cursor err=%v pending=%d", err, len(pending))
			}
		})
	}
}
