package phase6

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"device-gateway/internal/robot"
)

func TestMySQLSentenceDeviceClaimReceiptsAndReopen(t *testing.T) {
	dsn := os.Getenv("DEVICE_GATEWAY_SENTENCE_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("isolated DEVICE_GATEWAY_SENTENCE_TEST_MYSQL_DSN is not configured")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	store, err := OpenMySQLStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	f, ad := sentenceDeviceFixture(t)
	f.Binding.SessionID += "-" + fmt.Sprint(time.Now().UnixNano())
	f.Device.LogicalSessionID = f.Binding.SessionID
	f.Binding.ContentVersion = "sentence_" + stableHash(f.Binding.TenantID, f.Binding.DeviceID, f.Binding.SessionID, f.Binding.RunID, f.Binding.OutputSegmentID, f.Binding.TextSHA256)
	f, err = FreezeSentenceCommand(f.Binding, f.Device, ad, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetConnectionEpoch(ctx, f.Binding.SessionID, f.Binding.ConnectionEpoch); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ClaimSentenceCommand(ctx, f); err == nil {
		t.Fatal("claimed without bound audio")
	}
	if _, _, err := store.FreezeSentenceBinding(ctx, f.Binding); err != nil {
		t.Fatal(err)
	}
	var newClaims atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			dup, err := store.ClaimSentenceCommand(ctx, f)
			if err != nil {
				t.Error(err)
			}
			if err == nil && !dup {
				newClaims.Add(1)
			}
		}()
	}
	wg.Wait()
	if newClaims.Load() != 1 {
		t.Fatal("claim not exclusive", newClaims.Load())
	}
	reopen, err := OpenMySQLStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer reopen.Close()
	if dup, err := reopen.ClaimSentenceCommand(ctx, f); err != nil || !dup {
		t.Fatal("claim lost on reopen", dup, err)
	}
	changed := f.Device
	changed.MediaEpoch++
	changedCommand, err := FreezeSentenceCommand(f.Binding, changed, ad, time.UnixMilli(f.FrozenUnixMS))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reopen.ClaimSentenceCommand(ctx, changedCommand); err == nil {
		t.Fatal("new media relabelled original claim")
	}
	start, end := executionFor(f, false), executionFor(f, true)
	if outcome, err := reopen.ReadSentenceOutcome(ctx, receiptScope(f), f.CommandID); err != nil || outcome.Closed || len(outcome.Events) != 0 {
		t.Fatal("claim invented execution", outcome, err)
	}
	if _, err := reopen.RecordSentenceExecution(ctx, receiptScope(f), end); err == nil {
		t.Fatal("terminal without start persisted")
	}
	if _, err := reopen.RecordSentenceExecution(ctx, SentenceReceiptScope{"wrong", f.Binding.DeviceID, f.Binding.SessionID}, start); err == nil {
		t.Fatal("tenant bypass")
	}
	if _, err := reopen.RecordSentenceExecution(ctx, SentenceReceiptScope{f.Binding.TenantID, "wrong", f.Binding.SessionID}, start); err == nil {
		t.Fatal("device bypass")
	}
	if _, err := reopen.RecordSentenceExecution(ctx, SentenceReceiptScope{f.Binding.TenantID, f.Binding.DeviceID, "wrong"}, start); err == nil {
		t.Fatal("session bypass")
	}
	for _, e := range []SentenceDeviceExecution{start, end} {
		var inserted atomic.Int32
		for i := 0; i < 10; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				dup, err := reopen.RecordSentenceExecution(ctx, receiptScope(f), e)
				if err != nil {
					t.Error(err)
				}
				if err == nil && !dup {
					inserted.Add(1)
				}
			}()
		}
		wg.Wait()
		if inserted.Load() != 1 {
			t.Fatal("receipt not exclusive", inserted.Load())
		}
		outcome, err := reopen.ReadSentenceOutcome(ctx, receiptScope(f), f.CommandID)
		if err != nil || outcome.Closed != (e.Phase == "TERMINAL") || len(outcome.Events) != int(e.EventSeq) {
			t.Fatal("outcome mismatch", outcome, err)
		}
	}
	if _, err := reopen.ReadSentenceOutcome(ctx, SentenceReceiptScope{"wrong", f.Binding.DeviceID, f.Binding.SessionID}, f.CommandID); err == nil {
		t.Fatal("outcome tenant bypass")
	}
	conflict := end
	conflict.State = "FAILED"
	conflict.ReasonCode = "EXECUTION_FAILED"
	if _, err := reopen.RecordSentenceExecution(ctx, receiptScope(f), conflict); err == nil {
		t.Fatal("immutable fact rewritten")
	}
	if err := store.SetConnectionEpoch(ctx, f.Binding.SessionID, f.Binding.ConnectionEpoch+1); err != nil {
		t.Fatal(err)
	}
	if _, err := reopen.ClaimSentenceCommand(ctx, f); err == nil {
		t.Fatal("stale connection dispatched")
	}
	// A historical fact is still legal after the dispatch connection retired.
	raw, _ := json.Marshal(end)
	ack, err := PersistSentenceExecution(ctx, reopen, receiptScope(f), raw)
	if err != nil || ack.Status != "DUPLICATE" {
		t.Fatal("historical duplicate not acknowledged", ack, err)
	}
	// Same human-readable session/IDs in another tenant cannot expose these facts.
	other := f.Binding
	other.TenantID = "other-tenant"
	other.ContentVersion = "sentence_" + stableHash(other.TenantID, other.DeviceID, other.SessionID, other.RunID, other.OutputSegmentID, other.TextSHA256)
	other.ConnectionEpoch++
	if _, _, err := reopen.FreezeSentenceBinding(ctx, other); err != nil {
		t.Fatal(err)
	}
	otherDevice := f.Device
	otherDevice.ControlEpoch = other.ConnectionEpoch
	next, err := FreezeSentenceCommand(other, otherDevice, robot.PresentationAdvertisement(ad), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if dup, err := reopen.ClaimSentenceCommand(ctx, next); err != nil || dup {
		t.Fatal("other tenant claim", dup, err)
	}
	if ack, err := PersistSentenceExecution(ctx, (*MySQLStore)(nil), receiptScope(f), raw); err == nil || ack.Status != "" {
		t.Fatal("ACK on unavailable store")
	}
}
