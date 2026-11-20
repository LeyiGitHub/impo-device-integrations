package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"sync/atomic"
	"testing"
	"time"

	"device-gateway/internal/observability"
	"device-gateway/internal/phase6"
	"device-gateway/internal/robot"
	"device-gateway/internal/ws"
)

type blockedSentenceReceiptStore struct {
	*phase6.MemoryStore
	entered chan phase6.SentenceReceiptScope
	release chan struct{}
	calls   atomic.Int32
}

func (s *blockedSentenceReceiptStore) ClaimSentenceCommand(context.Context, phase6.FrozenSentenceCommand) (bool, error) {
	return false, nil
}
func (s *blockedSentenceReceiptStore) RecordSentenceExecution(ctx context.Context, scope phase6.SentenceReceiptScope, _ phase6.SentenceDeviceExecution) (bool, error) {
	s.calls.Add(1)
	select {
	case s.entered <- scope:
	default:
	}
	select {
	case <-ctx.Done():
		return false, ctx.Err()
	case <-s.release:
		return false, nil
	}
}

func TestSentenceReceiptInboxBoundedAndNeverRetargetsACK(t *testing.T) {
	store := &blockedSentenceReceiptStore{MemoryStore: phase6.NewMemoryStore(), entered: make(chan phase6.SentenceReceiptScope, 1), release: make(chan struct{})}
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	server.phase6Store = store
	s := newSession(context.Background(), server, server.config.Binding, nil, robot.InteractionParam{Presentation: expressiveAdvertisement(t)}, "http://gateway.test")
	defer s.shutdown()
	// No writable socket on purpose: after takeover the old worker MUST NOT
	// attempt any ACK. Using a current-session writer here would panic the test.
	original, replacement := &ws.Conn{}, &ws.Conn{}
	s.controlMu.Lock()
	s.conn = original
	s.controlEpoch = 7
	s.controlMu.Unlock()
	accept, stop := s.sentenceExecutionInbox(original, 7)
	defer stop()
	e := phase6.SentenceDeviceExecution{Action: "presentation", Event: "execution", SchemaVersion: 4, CommandID: "cmd", PlanID: "plan", DeviceBootID: "boot-1",
		CapabilityRevision: robot.ExpressiveIntentCapabilityRevision, ContentVersion: "content", CueID: "cue", EventSeq: 1, State: "STARTED", Phase: "INITIAL", Modality: "MOTION", DeviceMonotonicMS: 1,
		Owner: phase6.SentenceOwner{LogicalSessionID: "logical", SessionGeneration: 1, CoordinatorEpoch: 2, PlaybackGeneration: 3, TurnID: "turn", DeliveryID: "delivery", OutputID: "output", SentenceSeq: 1, SegmentOrder: 1}}
	raw, _ := json.Marshal(e)
	if !accept(raw) {
		t.Fatal("execution not routed")
	}
	select {
	case scope := <-store.entered:
		if scope.TenantID != s.TenantID || scope.DeviceID != s.DeviceID || scope.SessionID != s.ID {
			t.Fatal("unauthenticated scope", scope)
		}
	case <-time.After(time.Second):
		t.Fatal("worker not started")
	}
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		for i := 0; i < 100; i++ {
			accept(raw)
		}
	}()
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("Control reader blocked by receipt storage")
	}
	if accept([]byte(`{"action":"cancel","reason_code":"CONVERSATION_ENDED"}`)) {
		t.Fatal("interruption consumed as receipt")
	}
	s.controlMu.Lock()
	s.conn = replacement
	s.controlEpoch = 8
	s.controlMu.Unlock()
	close(store.release)
	stop()
	if store.calls.Load() != 1 {
		t.Fatal("old connection drained queue after replacement", store.calls.Load())
	}
}
