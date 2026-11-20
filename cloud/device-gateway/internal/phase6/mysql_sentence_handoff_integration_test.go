package phase6

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"
)

func TestMySQLSentenceHandoffRecoveryAtomicOutboxAndHistoricalReceipt(t *testing.T) {
	dsn := os.Getenv("DEVICE_GATEWAY_SENTENCE_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("isolated MySQL not configured")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	store, err := OpenMySQLStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	f, ad := sentenceCombinedFixture(t)
	f.Binding.SessionID += "-handoff-" + fmt.Sprint(time.Now().UnixNano())
	f.Device.LogicalSessionID = f.Binding.SessionID
	f.Binding.ContentVersion = "sentence_" + stableHash(f.Binding.TenantID, f.Binding.DeviceID, f.Binding.SessionID, f.Binding.RunID, f.Binding.OutputSegmentID, f.Binding.TextSHA256)
	f, err = FreezeSentenceCommand(f.Binding, f.Device, ad, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err = store.SetConnectionEpoch(ctx, f.Binding.SessionID, f.Binding.ConnectionEpoch); err != nil {
		t.Fatal(err)
	}
	if _, _, err = store.FreezeSentenceBinding(ctx, f.Binding); err != nil {
		t.Fatal(err)
	}
	h := handoffFor(t, f)
	if err = store.RegisterSentenceHandoff(ctx, h); err != nil {
		t.Fatal(err)
	}
	replay := h
	replay.Terminal.StartedUnixMS++
	replay.DeadlineUnixMS += 1000
	if err = store.RegisterSentenceHandoff(ctx, replay); err != nil {
		t.Fatal("replay", err)
	}
	foreign := h
	foreign.Binding.TenantID = "foreign"
	if store.RegisterSentenceHandoff(ctx, foreign) == nil {
		t.Fatal("tenant bypass")
	}
	if _, err = store.ClaimSentenceCommand(ctx, f); err != nil {
		t.Fatal(err)
	}
	// A current connection fence cannot erase the old device's execution fact.
	if err = store.SetConnectionEpoch(ctx, f.Binding.SessionID, f.Binding.ConnectionEpoch+1); err != nil {
		t.Fatal(err)
	}
	start, end := executionFor(f, false), executionFor(f, true)
	for _, e := range []SentenceDeviceExecution{start, end} {
		if _, err = store.RecordSentenceExecution(ctx, receiptScope(f), e); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = store.ReconcileSentenceHandoffs(ctx, 100); err != nil {
		t.Fatal(err)
	}
	lookup := TerminalLookup{Kind: TerminalKindDeviceEffect, SessionID: f.Binding.SessionID, CommandID: f.CommandID, Generation: f.Binding.RuntimeGeneration}
	if _, found, err := store.FindTerminal(ctx, lookup); err != nil || found {
		t.Fatal("partial cues closed", found, err)
	}
	var plan SentenceDeviceSchedule
	_ = json.Unmarshal([]byte(f.Payload), &plan)
	e := start
	e.CueID = plan.Cues[1].CueID
	e.Modality = "EXPRESSION"
	e.EventSeq = 3
	e.DeviceMonotonicMS = 21
	if _, err = store.RecordSentenceExecution(ctx, receiptScope(f), e); err != nil {
		t.Fatal(err)
	}
	e.Phase = "TERMINAL"
	e.State = "COMPLETED"
	e.EventSeq = 4
	e.DeviceMonotonicMS = 22
	if _, err = store.RecordSentenceExecution(ctx, receiptScope(f), e); err != nil {
		t.Fatal(err)
	}
	if _, err = store.db.ExecContext(ctx, `UPDATE device_gateway_sentence_handoff SET next_check_at=UTC_TIMESTAMP(3) WHERE tenant_id=? AND command_id=?`, h.Binding.TenantID, f.CommandID); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenMySQLStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := reopened.ReconcileSentenceHandoffs(ctx, 100); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	got, found, err := reopened.FindTerminal(ctx, lookup)
	if err != nil || !found || got.Status != TerminalStatusCompleted || got.ConnectionEpoch != f.Binding.ConnectionEpoch || got.OriginalScope == nil || got.OriginalScope.TenantID != f.Binding.TenantID {
		t.Fatalf("lost original outcome %+v %v %v", got, found, err)
	}
	pending, err := reopened.PendingRuntimeTerminals(ctx, 500)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, r := range pending {
		if r.CommandID == f.CommandID && r.SessionID == f.Binding.SessionID {
			count++
		}
	}
	if count != 1 {
		t.Fatal("outbox not atomic", count)
	}
	// Recovery does not acquire a new claim or make any device output.
	var countClaims int
	if err = reopened.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM device_gateway_sentence_device_command WHERE tenant_id=? AND command_id=?`, h.Binding.TenantID, f.CommandID).Scan(&countClaims); err != nil || countClaims != 1 {
		t.Fatal(countClaims, err)
	}
}

func TestMySQLSentenceHandoffMissingReceiptIsUnknownNotCompleted(t *testing.T) {
	dsn := os.Getenv("DEVICE_GATEWAY_SENTENCE_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("isolated MySQL not configured")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	store, err := OpenMySQLStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	f, ad := sentenceDeviceFixture(t)
	f.Binding.SessionID += "-timeout-" + fmt.Sprint(time.Now().UnixNano())
	f.Device.LogicalSessionID = f.Binding.SessionID
	f.Binding.ContentVersion = "sentence_" + stableHash(f.Binding.TenantID, f.Binding.DeviceID, f.Binding.SessionID, f.Binding.RunID, f.Binding.OutputSegmentID, f.Binding.TextSHA256)
	f.Binding.Expression.ValidUntilUnixMS = time.Now().Add(-30 * time.Second).UnixMilli()
	f, err = FreezeSentenceCommand(f.Binding, f.Device, ad, time.Now().Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if err = store.SetConnectionEpoch(ctx, f.Binding.SessionID, f.Binding.ConnectionEpoch); err != nil {
		t.Fatal(err)
	}
	if _, _, err = store.FreezeSentenceBinding(ctx, f.Binding); err != nil {
		t.Fatal(err)
	}
	h := handoffFor(t, f)
	h.Terminal.StartedUnixMS = time.Now().Add(-time.Minute).UnixMilli()
	h.DeadlineUnixMS = f.Binding.Expression.ValidUntilUnixMS + 20000
	if err = store.RegisterSentenceHandoff(ctx, h); err != nil {
		t.Fatal(err)
	}
	if _, err = store.ReconcileSentenceHandoffs(ctx, 100); err != nil {
		t.Fatal(err)
	}
	got, found, err := store.FindTerminal(ctx, TerminalLookup{Kind: TerminalKindDeviceEffect, SessionID: f.Binding.SessionID, CommandID: f.CommandID, Generation: f.Binding.RuntimeGeneration})
	if err != nil || !found || got.Status != TerminalStatusUnevaluable || got.ReasonCode != "sentence_execution_receipt_timeout" {
		t.Fatalf("%+v %v %v", got, found, err)
	}
}
