package phase6

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestMemoryStoreRuntimeTerminalOutboxSeparatesPhysicalFactFromDelivery(t *testing.T) {
	store := NewMemoryStore()
	scope := Scope{
		RequestID: "request", TraceID: "trace", DeviceID: "device", SessionID: "session",
		RunID: "run", TurnID: "turn", IdempotencyKey: "idem", ConnectionEpoch: 1,
	}
	terminal := TerminalRecord{
		Kind: TerminalKindPlayback, Status: TerminalStatusCompleted, ReasonCode: "device_playback_completed",
		DeliveryID: "delivery", PlaybackID: "playback", Generation: 1, ConnectionEpoch: 1,
	}.WithScope(scope)
	if _, _, err := store.Record(context.Background(), terminal); err != nil {
		t.Fatal(err)
	}
	pending, err := store.PendingRuntimeTerminals(context.Background(), 10)
	if err != nil || len(pending) != 1 || pending[0].PlaybackID != "playback" {
		t.Fatalf("PendingRuntimeTerminals() = %+v, error=%v", pending, err)
	}
	if err := store.MarkRuntimeTerminalAttempt(context.Background(), terminal, "unavailable", time.Now().Add(-time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	claims, err := store.ClaimRuntimeTerminals(context.Background(), NewRuntimeTerminalOwner("test"), time.Minute, 10)
	if err != nil || len(claims) != 1 {
		t.Fatalf("ClaimRuntimeTerminals() = %+v, error=%v", claims, err)
	}
	if err := store.MarkClaimedRuntimeTerminalSubmitted(context.Background(), claims[0]); err != nil {
		t.Fatal(err)
	}
	pending, err = store.PendingRuntimeTerminals(context.Background(), 10)
	if err != nil || len(pending) != 0 {
		t.Fatalf("PendingRuntimeTerminals(after submit) = %+v, error=%v", pending, err)
	}
	stored, ok, err := store.FindTerminal(context.Background(), TerminalLookup{
		Kind: TerminalKindPlayback, SessionID: scope.SessionID, DeliveryID: terminal.DeliveryID, Generation: terminal.Generation,
	})
	if err != nil || !ok || stored.Status != TerminalStatusCompleted {
		t.Fatalf("FindTerminal() = %+v, found=%v, error=%v", stored, ok, err)
	}
}

func TestMemoryStoreRuntimeTerminalClaimsFenceConcurrentWorkersAndRecoverExpiredLease(t *testing.T) {
	store := NewMemoryStore()
	now := time.Date(2026, time.September, 3, 12, 0, 0, 0, time.UTC)
	store.runtimeTerminalCurrentTime = func() time.Time { return now }
	store.SetRuntimeTerminalSynchronousLease(time.Minute)
	terminal := TerminalRecord{
		Kind: TerminalKindPlayback, Status: TerminalStatusCompleted, ReasonCode: "device_playback_completed",
		DeliveryID: "delivery-lease", PlaybackID: "playback-lease", Generation: 1,
	}.WithScope(Scope{
		RequestID: "request", TraceID: "trace", DeviceID: "device", SessionID: "session",
		RunID: "run", TurnID: "turn", IdempotencyKey: "idem", ConnectionEpoch: 1,
	})
	if _, _, err := store.Record(context.Background(), terminal); err != nil {
		t.Fatal(err)
	}
	if claims, err := store.ClaimRuntimeTerminals(context.Background(), NewRuntimeTerminalOwner("blocked"), time.Minute, 10); err != nil || len(claims) != 0 {
		t.Fatalf("claim during synchronous lease = %+v, error=%v", claims, err)
	}

	now = now.Add(time.Minute)
	type claimResult struct {
		claims []RuntimeTerminalClaim
		err    error
	}
	results := make(chan claimResult, 2)
	var workers sync.WaitGroup
	for _, owner := range []string{NewRuntimeTerminalOwner("worker-a"), NewRuntimeTerminalOwner("worker-b")} {
		owner := owner
		workers.Add(1)
		go func() {
			defer workers.Done()
			claims, err := store.ClaimRuntimeTerminals(context.Background(), owner, 10*time.Second, 10)
			results <- claimResult{claims: claims, err: err}
		}()
	}
	workers.Wait()
	close(results)
	var firstClaim RuntimeTerminalClaim
	claimed := 0
	for result := range results {
		if result.err != nil {
			t.Fatal(result.err)
		}
		claimed += len(result.claims)
		if len(result.claims) == 1 {
			firstClaim = result.claims[0]
		}
	}
	if claimed != 1 {
		t.Fatalf("concurrent workers claimed %d rows, want 1", claimed)
	}

	now = now.Add(10 * time.Second)
	reclaimed, err := store.ClaimRuntimeTerminals(context.Background(), NewRuntimeTerminalOwner("recovery"), time.Minute, 10)
	if err != nil || len(reclaimed) != 1 {
		t.Fatalf("claim after lease expiry = %+v, error=%v", reclaimed, err)
	}
	if reclaimed[0].Token == firstClaim.Token {
		t.Fatal("reclaimed terminal reused the expired fencing token")
	}
	if err := store.MarkClaimedRuntimeTerminalSubmitted(context.Background(), firstClaim); !errors.Is(err, ErrRuntimeTerminalLeaseLost) {
		t.Fatalf("stale claim submit error = %v, want ErrRuntimeTerminalLeaseLost", err)
	}
	if err := store.MarkClaimedRuntimeTerminalAttempt(context.Background(), reclaimed[0], "unavailable", now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if claims, err := store.ClaimRuntimeTerminals(context.Background(), NewRuntimeTerminalOwner("too-early"), time.Minute, 10); err != nil || len(claims) != 0 {
		t.Fatalf("claim before next attempt = %+v, error=%v", claims, err)
	}
	now = now.Add(time.Minute)
	finalClaim, err := store.ClaimRuntimeTerminals(context.Background(), NewRuntimeTerminalOwner("final"), time.Minute, 10)
	if err != nil || len(finalClaim) != 1 {
		t.Fatalf("claim at next attempt = %+v, error=%v", finalClaim, err)
	}
	if err := store.MarkClaimedRuntimeTerminalSubmitted(context.Background(), finalClaim[0]); err != nil {
		t.Fatal(err)
	}
	if pending, err := store.PendingRuntimeTerminals(context.Background(), 10); err != nil || len(pending) != 0 {
		t.Fatalf("pending after claimed submit = %+v, error=%v", pending, err)
	}
}

func TestMemoryStoreRuntimeTerminalOutboxStopsRetryingDeadLetter(t *testing.T) {
	store := NewMemoryStore()
	terminal := TerminalRecord{
		Kind: TerminalKindPlayback, Status: TerminalStatusCompleted, ReasonCode: "device_playback_completed",
		DeliveryID: "delivery-dead-letter", PlaybackID: "playback-dead-letter", Generation: 1,
	}.WithScope(Scope{
		RequestID: "request", TraceID: "trace", DeviceID: "device", SessionID: "session",
		RunID: "run", TurnID: "turn", IdempotencyKey: "idem", ConnectionEpoch: 1,
	})
	if _, _, err := store.Record(context.Background(), terminal); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkRuntimeTerminalDeadLetter(context.Background(), terminal, "idempotency conflict"); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkRuntimeTerminalDeadLetter(context.Background(), terminal, "idempotency conflict"); err != nil {
		t.Fatalf("MarkRuntimeTerminalDeadLetter(idempotent retry): %v", err)
	}
	pending, err := store.PendingRuntimeTerminals(context.Background(), 10)
	if err != nil || len(pending) != 0 {
		t.Fatalf("PendingRuntimeTerminals(after dead letter) = %+v, error=%v", pending, err)
	}
}

func TestAgentTerminalIdentityIsolatedByRun(t *testing.T) {
	store := NewMemoryStore()
	base := Scope{
		RequestID: "request", TraceID: "trace", DeviceID: "device", SessionID: "session",
		IdempotencyKey: "idem", ConnectionEpoch: 1,
	}
	for _, current := range []struct {
		runID  string
		turnID string
	}{
		{runID: "run-1", turnID: "turn-1"},
		{runID: "run-2", turnID: "turn-2"},
	} {
		scope := base
		scope.RunID = current.runID
		scope.TurnID = current.turnID
		terminal := TerminalRecord{
			Kind: TerminalKindAgent, Status: TerminalStatusCompleted,
			ReasonCode: "runtime_completed", ActionID: "agent_run", Generation: 1,
		}.WithScope(scope)
		if _, duplicate, err := store.Record(context.Background(), terminal); err != nil || duplicate {
			t.Fatalf("Record(%s) duplicate=%t error=%v", current.runID, duplicate, err)
		}
	}
}
