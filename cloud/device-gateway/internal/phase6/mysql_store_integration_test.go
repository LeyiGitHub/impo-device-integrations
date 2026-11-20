package phase6

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"
)

func TestMySQLStorePersistsTerminalFenceCommandAndSurfaceAcrossReopen(t *testing.T) {
	dsn := os.Getenv("DEVICE_GATEWAY_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("DEVICE_GATEWAY_TEST_MYSQL_DSN is not configured")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	store, err := OpenMySQLStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	suffix := fmt.Sprint(time.Now().UTC().UnixNano())
	scope := Scope{
		RequestID: "request-" + suffix, TraceID: "trace-" + suffix,
		DeviceID: "device-" + suffix, SessionID: "session-" + suffix,
		RunID: "run-" + suffix, TurnID: "turn-" + suffix,
		IdempotencyKey: "idem-" + suffix, ConnectionEpoch: 7,
	}
	if err := store.SetConnectionEpoch(ctx, scope.SessionID, scope.ConnectionEpoch); err != nil {
		t.Fatal(err)
	}
	for index, runID := range []string{"agent-run-a-" + suffix, "agent-run-b-" + suffix} {
		agentScope := scope
		agentScope.RunID = runID
		agentScope.TurnID = fmt.Sprintf("agent-turn-%d-%s", index+1, suffix)
		agentTerminal := TerminalRecord{
			Kind: TerminalKindAgent, Status: TerminalStatusCompleted,
			ReasonCode: "runtime_completed", ActionID: "agent_run", Generation: 1,
		}.WithScope(agentScope)
		if _, duplicate, err := store.Record(ctx, agentTerminal); err != nil || duplicate {
			t.Fatalf("Record(agent run %s) duplicate=%v error=%v", runID, duplicate, err)
		}
	}
	accepted := TerminalRecord{
		Kind: TerminalKindPlayback, Status: TerminalStatusAccepted, ReasonCode: "device_queue_accepted",
		DeliveryID: "delivery-" + suffix, PlaybackID: "playback-" + suffix,
		Generation: 3, ConnectionEpoch: scope.ConnectionEpoch, StartedUnixMS: time.Now().UTC().UnixMilli(),
	}.WithScope(scope)
	if _, duplicate, err := store.Record(ctx, accepted); err != nil || duplicate {
		t.Fatalf("Record(accepted) duplicate=%v error=%v", duplicate, err)
	}
	command := DeviceCommand{
		CommandID: "command-" + suffix, SessionID: scope.SessionID,
		IdempotencyKey: "command-idem-" + suffix, ProductAdapter: "test.adapter",
		CapabilitySnapshotID: "caps-" + suffix, EffectKind: "screen_expression",
		SemanticValue: "happy", Generation: 3, ConnectionEpoch: scope.ConnectionEpoch,
	}
	if _, duplicate, err := store.ReserveCommand(ctx, command); err != nil || duplicate {
		t.Fatalf("ReserveCommand(first) duplicate=%v error=%v", duplicate, err)
	}
	firstSurface, err := store.Append(ctx, SurfaceEvent{
		Type: SurfaceEventOutput, SessionID: scope.SessionID, RunID: scope.RunID,
		TurnID: scope.TurnID, Text: "first",
	})
	if err != nil || firstSurface.Revision != 1 {
		t.Fatalf("Append(first) event=%+v error=%v", firstSurface, err)
	}
	if err := store.SetRuntimeRevision(ctx, scope.SessionID, 9); err != nil {
		t.Fatal(err)
	}
	if err := store.SetRuntimeEventCursor(ctx, RuntimeEventCursor{
		SessionID: scope.SessionID, ClientTurnID: scope.TurnID,
		RuntimeRunID: scope.RunID, DeliverySequence: 513,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenMySQLStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()
	if revision, err := reopened.CurrentRuntimeRevision(ctx, scope.SessionID); err != nil || revision != 9 {
		t.Fatalf("CurrentRuntimeRevision() revision=%d error=%v", revision, err)
	}
	if cursor, err := reopened.CurrentRuntimeEventCursor(ctx, scope.SessionID, scope.TurnID); err != nil ||
		cursor.RuntimeRunID != scope.RunID || cursor.DeliverySequence != 513 {
		t.Fatalf("CurrentRuntimeEventCursor() cursor=%+v error=%v", cursor, err)
	}
	completed := accepted
	completed.Status = TerminalStatusCompleted
	completed.ReasonCode = "device_playback_completed"
	completed.CompletedUnixMS = time.Now().UTC().UnixMilli()
	if _, duplicate, err := reopened.Record(ctx, completed); err != nil || duplicate {
		t.Fatalf("Record(completed) duplicate=%v error=%v", duplicate, err)
	}
	pending, err := reopened.PendingRuntimeTerminals(ctx, 500)
	if err != nil {
		t.Fatal(err)
	}
	if !containsRuntimeTerminal(pending, completed) {
		t.Fatalf("PendingRuntimeTerminals() does not contain playback %q", completed.PlaybackID)
	}
	if err := reopened.MarkRuntimeTerminalAttempt(ctx, completed, "runtime temporarily unavailable", time.Now().UTC().Add(-time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err = OpenMySQLStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	pending, err = reopened.PendingRuntimeTerminals(ctx, 500)
	if err != nil || !containsRuntimeTerminal(pending, completed) {
		t.Fatalf("PendingRuntimeTerminals(after attempt) contains=%v error=%v", containsRuntimeTerminal(pending, completed), err)
	}
	claims, err := reopened.ClaimRuntimeTerminals(ctx, NewRuntimeTerminalOwner("integration"), time.Minute, 500)
	if err != nil || len(claims) != 1 || !containsRuntimeTerminalClaim(claims, completed) {
		t.Fatalf("ClaimRuntimeTerminals() claims=%+v error=%v", claims, err)
	}
	if err := reopened.MarkClaimedRuntimeTerminalSubmitted(ctx, claims[0]); err != nil {
		t.Fatal(err)
	}
	if err := reopened.MarkClaimedRuntimeTerminalSubmitted(ctx, claims[0]); err != nil {
		t.Fatalf("MarkClaimedRuntimeTerminalSubmitted(idempotent retry): %v", err)
	}
	pending, err = reopened.PendingRuntimeTerminals(ctx, 500)
	if err != nil || containsRuntimeTerminal(pending, completed) {
		t.Fatalf("PendingRuntimeTerminals(after submit) contains=%v error=%v", containsRuntimeTerminal(pending, completed), err)
	}
	deadLetter := completed
	deadLetter.DeliveryID = "delivery-dead-letter-" + suffix
	deadLetter.PlaybackID = "playback-dead-letter-" + suffix
	if _, duplicate, err := reopened.Record(ctx, deadLetter); err != nil || duplicate {
		t.Fatalf("Record(dead letter candidate) duplicate=%v error=%v", duplicate, err)
	}
	if err := reopened.MarkRuntimeTerminalDeadLetter(ctx, deadLetter, "idempotency conflict"); err != nil {
		t.Fatal(err)
	}
	if err := reopened.MarkRuntimeTerminalDeadLetter(ctx, deadLetter, "idempotency conflict"); err != nil {
		t.Fatalf("MarkRuntimeTerminalDeadLetter(idempotent retry): %v", err)
	}
	pending, err = reopened.PendingRuntimeTerminals(ctx, 500)
	if err != nil || containsRuntimeTerminal(pending, deadLetter) {
		t.Fatalf("PendingRuntimeTerminals(after dead letter) contains=%v error=%v", containsRuntimeTerminal(pending, deadLetter), err)
	}
	var deliveryStatus, lastError string
	var attemptCount uint64
	if err := reopened.db.QueryRowContext(ctx, `
SELECT delivery_status, attempt_count, last_error
FROM device_gateway_phase6_runtime_terminal_outbox
WHERE terminal_key_sha256 = ?`, stableHash(terminalKey(deadLetter))).Scan(&deliveryStatus, &attemptCount, &lastError); err != nil {
		t.Fatal(err)
	}
	if deliveryStatus != "DEAD_LETTER" || attemptCount != 1 || lastError != "idempotency conflict" {
		t.Fatalf("dead letter state = status=%q attempts=%d error=%q", deliveryStatus, attemptCount, lastError)
	}
	found, ok, err := reopened.FindTerminal(ctx, TerminalLookup{
		Kind: TerminalKindPlayback, SessionID: scope.SessionID,
		DeliveryID: accepted.DeliveryID, Generation: accepted.Generation,
	})
	if err != nil || !ok || found.Status != TerminalStatusCompleted {
		t.Fatalf("FindTerminal() found=%v terminal=%+v error=%v", ok, found, err)
	}
	if _, duplicate, err := reopened.Record(ctx, completed); err != nil || !duplicate {
		t.Fatalf("Record(duplicate final) duplicate=%v error=%v", duplicate, err)
	}
	if _, duplicate, err := reopened.ReserveCommand(ctx, command); err != nil || !duplicate {
		t.Fatalf("ReserveCommand(duplicate) duplicate=%v error=%v", duplicate, err)
	}
	secondSurface, err := reopened.Append(ctx, SurfaceEvent{
		Type: SurfaceEventTerminal, SessionID: scope.SessionID, RunID: scope.RunID,
		TurnID: scope.TurnID, Terminal: &completed,
	})
	if err != nil || secondSurface.Revision != 2 {
		t.Fatalf("Append(second) event=%+v error=%v", secondSurface, err)
	}
	events, err := reopened.Resume(ctx, scope.SessionID, 0)
	if err != nil || len(events) != 2 || events[0].Revision != 1 || events[1].Revision != 2 {
		t.Fatalf("Resume() events=%+v error=%v", events, err)
	}
	if err := reopened.SetConnectionEpoch(ctx, scope.SessionID, scope.ConnectionEpoch+1); err != nil {
		t.Fatal(err)
	}
	stale := TerminalRecord{
		Kind: TerminalKindTTS, Status: TerminalStatusCompleted, ReasonCode: "late_tts",
		DeliveryID: "stale-" + suffix, Generation: 1, ConnectionEpoch: scope.ConnectionEpoch,
	}.WithScope(scope)
	if _, _, err := reopened.Record(ctx, stale); !errors.Is(err, ErrStaleConnectionEpoch) {
		t.Fatalf("Record(stale) error=%v, want ErrStaleConnectionEpoch", err)
	}
}

func TestMySQLStoreRuntimeTerminalClaimIsAtomicAndRecoversExpiredLease(t *testing.T) {
	dsn := os.Getenv("DEVICE_GATEWAY_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("DEVICE_GATEWAY_TEST_MYSQL_DSN is not configured")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	first, err := OpenMySQLStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Close() }()
	second, err := OpenMySQLStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = second.Close() }()
	first.SetRuntimeTerminalSynchronousLease(20 * time.Millisecond)
	suffix := fmt.Sprint(time.Now().UTC().UnixNano())
	terminal := TerminalRecord{
		Kind: TerminalKindPlayback, Status: TerminalStatusCompleted, ReasonCode: "device_playback_completed",
		DeliveryID: "delivery-claim-" + suffix, PlaybackID: "playback-claim-" + suffix, Generation: 1,
	}.WithScope(Scope{
		RequestID: "request-" + suffix, TraceID: "trace-" + suffix,
		DeviceID: "device-" + suffix, SessionID: "session-" + suffix,
		RunID: "run-" + suffix, TurnID: "turn-" + suffix,
		IdempotencyKey: "idem-" + suffix, ConnectionEpoch: 1,
	})
	if _, _, err := first.Record(ctx, terminal); err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Millisecond)

	type claimResult struct {
		claims []RuntimeTerminalClaim
		err    error
	}
	results := make(chan claimResult, 2)
	var workers sync.WaitGroup
	for index, store := range []*MySQLStore{first, second} {
		owner := NewRuntimeTerminalOwner(fmt.Sprintf("mysql-worker-%d", index))
		workers.Add(1)
		go func(store *MySQLStore) {
			defer workers.Done()
			claims, err := store.ClaimRuntimeTerminals(ctx, owner, 50*time.Millisecond, 1)
			results <- claimResult{claims: claims, err: err}
		}(store)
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
		t.Fatalf("concurrent MySQL workers claimed %d rows, want 1", claimed)
	}
	time.Sleep(70 * time.Millisecond)
	reclaimed, err := second.ClaimRuntimeTerminals(ctx, NewRuntimeTerminalOwner("mysql-recovery"), time.Minute, 1)
	if err != nil || len(reclaimed) != 1 {
		t.Fatalf("reclaim expired MySQL lease = %+v, error=%v", reclaimed, err)
	}
	if reclaimed[0].Token == firstClaim.Token {
		t.Fatal("reclaimed MySQL terminal reused the expired fencing token")
	}
	if err := first.MarkClaimedRuntimeTerminalSubmitted(ctx, firstClaim); !errors.Is(err, ErrRuntimeTerminalLeaseLost) {
		t.Fatalf("stale MySQL claim submit error = %v, want ErrRuntimeTerminalLeaseLost", err)
	}
	if err := second.MarkClaimedRuntimeTerminalSubmitted(ctx, reclaimed[0]); err != nil {
		t.Fatal(err)
	}
}

func containsRuntimeTerminal(terminals []TerminalRecord, expected TerminalRecord) bool {
	for _, terminal := range terminals {
		if terminal.Kind == expected.Kind && terminal.SessionID == expected.SessionID &&
			terminalIdentity(terminal) == terminalIdentity(expected) && terminal.Generation == expected.Generation {
			return true
		}
	}
	return false
}

func containsRuntimeTerminalClaim(claims []RuntimeTerminalClaim, expected TerminalRecord) bool {
	terminals := make([]TerminalRecord, 0, len(claims))
	for _, claim := range claims {
		terminals = append(terminals, claim.Terminal)
	}
	return containsRuntimeTerminal(terminals, expected)
}
