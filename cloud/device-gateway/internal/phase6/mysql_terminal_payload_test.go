package phase6

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"
)

func TestMySQLTerminalPayloadPreservesExactResultAndRejectsCorruption(t *testing.T) {
	original := []byte(`{"rms":1854.7903663554541,"zero":-0,"text":"你好"}`)
	record := TerminalRecord{Kind: TerminalKindDeviceTool, ResultJSON: original, ResultSHA256: stableHashBytes(original)}
	payload, err := marshalTerminalPayload(record)
	if err != nil {
		t.Fatal(err)
	}
	var mysqlReformatted map[string]any
	if err := json.Unmarshal(payload, &mysqlReformatted); err != nil {
		t.Fatal(err)
	}
	// The searchable JSON can be reformatted independently by MySQL.
	mysqlReformatted["ResultJSON"] = map[string]any{"rms": 1854.790366355454, "zero": 0, "text": "你好"}
	payload, _ = json.Marshal(mysqlReformatted)
	var restored TerminalRecord
	if err := unmarshalTerminalPayload(payload, &restored); err != nil || !bytes.Equal(restored.ResultJSON, original) {
		t.Fatalf("exact result was not preserved: error=%v", err)
	}
	mysqlReformatted["_result_json_bytes"] = []byte(`{"rms":100}`)
	payload, _ = json.Marshal(mysqlReformatted)
	if err := unmarshalTerminalPayload(payload, &restored); err == nil {
		t.Fatal("corrupted exact bytes were accepted")
	}
	legacy, _ := json.Marshal(record)
	if err := unmarshalTerminalPayload(legacy, &restored); err != nil || !bytes.Equal(restored.ResultJSON, original) {
		t.Fatalf("legacy payload is no longer readable: %v", err)
	}
}

func TestMySQLStoreExactDeviceToolResultAcrossStoreAndOutbox(t *testing.T) {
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
	defer store.Close()
	store.SetRuntimeTerminalSynchronousLease(time.Millisecond)
	suffix := fmt.Sprint(time.Now().UnixNano())
	scope := Scope{SessionID: "exact-session-" + suffix, RunID: "exact-run-" + suffix, TurnID: "exact-turn-" + suffix, ConnectionEpoch: 1}
	if err := store.SetConnectionEpoch(ctx, scope.SessionID, 1); err != nil {
		t.Fatal(err)
	}
	result := []byte(`{"rms":1854.7903663554541,"zero":-0,"text":"你好"}`)
	record := TerminalRecord{Kind: TerminalKindDeviceTool, Status: TerminalStatusCompleted,
		CommandID: "exact-command-" + suffix, Generation: 1, ResultJSON: result, ResultSHA256: stableHashBytes(result)}.WithScope(scope)
	if _, _, err := store.Record(ctx, record); err != nil {
		t.Fatal(err)
	}
	found, ok, err := store.FindTerminal(ctx, TerminalLookup{Kind: record.Kind, SessionID: record.SessionID, CommandID: record.CommandID, Generation: 1})
	if err != nil || !ok || !bytes.Equal(found.ResultJSON, result) {
		t.Fatalf("database round trip changed result bytes: found=%v error=%v", ok, err)
	}
	if _, duplicate, err := store.Record(ctx, record); err != nil || !duplicate {
		t.Fatalf("repeat result lost original fingerprint: duplicate=%v error=%v", duplicate, err)
	}
	pending, err := store.PendingRuntimeTerminals(ctx, 500)
	if err != nil {
		t.Fatal(err)
	}
	present := false
	for _, terminal := range pending {
		if terminal.CommandID == record.CommandID {
			if !bytes.Equal(terminal.ResultJSON, result) || terminal.ResultSHA256 != stableHashBytes(terminal.ResultJSON) {
				t.Fatal("outbox changed the result covered by the terminal digest")
			}
			present = true
		}
	}
	if !present {
		t.Fatal("device tool result missing from pending outbox")
	}
	time.Sleep(5 * time.Millisecond) // Let the original synchronous lease expire.
	claims, err := store.ClaimRuntimeTerminals(ctx, "exact-owner-"+suffix, time.Second, 500)
	if err != nil {
		t.Fatal(err)
	}
	for _, claim := range claims {
		if claim.Terminal.CommandID == record.CommandID {
			if !bytes.Equal(claim.Terminal.ResultJSON, result) {
				t.Fatal("leased outbox delivery lost the exact original result")
			}
			return
		}
	}
	t.Fatal("exact result missing from claimed outbox")
}
