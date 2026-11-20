package httpapi

import (
	"context"
	agentv1 "device-gateway/api/gen/agent/v1"
	gatewayv1 "device-gateway/api/gen/canonical/gateway/v1"
	"device-gateway/internal/phase6"
	"errors"
	"testing"
	"time"
)

func TestPhase6SupersededLateAcceptanceCancelsOnlyOldRun(t *testing.T) {
	fake := &responseRuntimeFake{cancelled: make(chan *gatewayv1.CancelRuntimeTurnRequest, 1)}
	address := startPhase6GatewayRuntimeServer(t, fake)
	s := responseTestSession(t, "saa", "")
	s.server.config.AgentRuntime.Address = address
	s.phase6ClientTurnID = "replacement"
	s.agentRunID = "replacement-run"
	s.agentTurnID = "replacement-turn"
	s.agentTurnRuntimeGeneration = 9
	s.phase6SupersededClientTurns = map[string]string{"obsolete": "SEMANTIC_EOU_RECALL"}
	turn := phase6.RuntimeTurn{SessionID: s.ID, ClientTurnID: "obsolete", FinalTurnID: "old-final", RunID: "provisional", TurnID: "old-final", Text: "半句", TextSHA256: phase6TextHash("半句"), AudioEpoch: 1, InputRevision: 1, ConnectionEpoch: 1}
	port := phase6CanonicalRuntimePort{session: s, surfaces: phase6.NewMemoryStore()}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := port.RunFinalTurn(ctx, turn, func(e phase6.RuntimeEvent) error { return nil })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("late acceptance result=%v", err)
	}
	select {
	case req := <-fake.cancelled:
		if req.RunId != "canonical-run" || req.ExpectedGeneration != 7 {
			t.Fatalf("cancelled wrong owner: %+v", req)
		}
	default:
		t.Fatal("old canonical run not cancelled")
	}
	if s.agentRunID != "replacement-run" || s.agentTurnID != "replacement-turn" || s.agentTurnRuntimeGeneration != 9 {
		t.Fatal("old acceptance overwrote replacement ownership")
	}
}

func TestPhase6OldPlaybackCancellationCannotStopReplacement(t *testing.T) {
	s := &Session{}
	active := &activePCMStream{pendingPCMStreamCancel: pendingPCMStreamCancel{deliveryID: "new-delivery", streamID: "new-stream"}, tts: &agentv1.TtsText{Execution: &agentv1.ExecutionRef{RunId: "new-run"}}}
	s.activePCMStream = active
	err := (phase6SessionPlaybackPort{session: s}).Cancel(context.Background(), phase6.CancelRequest{Scope: phase6.Scope{RunID: "old-run"}, DeliveryID: "old-delivery"})
	if err != nil || active.cancelling || s.activePCMStream != active {
		t.Fatalf("late cancel touched replacement: %v", err)
	}
}

func TestPhase6SupersededKnownRunDoesNotCancelTwice(t *testing.T) {
	fake := &responseRuntimeFake{cancelled: make(chan *gatewayv1.CancelRuntimeTurnRequest, 1)}
	s := responseTestSession(t, "saa", "")
	s.server.config.AgentRuntime.Address = startPhase6GatewayRuntimeServer(t, fake)
	s.phase6SupersededClientTurns = map[string]string{"obsolete": "CONVERSATION_ENDED"}
	s.phase6RecalledRuns = map[string]bool{"canonical-run": true}
	turn := phase6.RuntimeTurn{SessionID: s.ID, ClientTurnID: "obsolete", FinalTurnID: "old-final", RunID: "provisional", TurnID: "old-final", Text: "old", TextSHA256: phase6TextHash("old"), AudioEpoch: 1, InputRevision: 1, ConnectionEpoch: 1}
	port := phase6CanonicalRuntimePort{session: s, surfaces: phase6.NewMemoryStore()}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := port.RunFinalTurn(ctx, turn, func(phase6.RuntimeEvent) error { t.Error("obsolete output emitted"); return nil }); !errors.Is(err, context.Canceled) {
		t.Fatalf("result=%v", err)
	}
	select {
	case req := <-fake.cancelled:
		t.Fatalf("duplicate cancellation: %+v", req)
	default:
	}
}
