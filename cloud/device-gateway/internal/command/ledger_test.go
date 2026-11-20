package command

import (
	"errors"
	"testing"
	"time"
)

func TestLedgerPrunesExpiredTerminalCommands(t *testing.T) {
	base := time.Date(2026, 7, 22, 0, 0, 0, 0, time.UTC)
	ledger := newLedgerWithLimits(time.Minute, 2)
	createCommand(t, ledger, "old", base)
	ledger.AckSuccess("tenant", "old", nil, base)
	createCommand(t, ledger, "current", base.Add(2*time.Minute))

	if _, ok := ledger.Get("tenant", "old"); ok {
		t.Fatal("expired terminal command was not pruned")
	}
	if _, ok := ledger.Get("tenant", "current"); !ok {
		t.Fatal("current command was pruned")
	}
}

func TestLedgerCapacityEvictsOldestTerminalCommand(t *testing.T) {
	base := time.Date(2026, 7, 22, 0, 0, 0, 0, time.UTC)
	ledger := newLedgerWithLimits(time.Hour, 2)
	for index, id := range []string{"one", "two", "three"} {
		now := base.Add(time.Duration(index) * time.Second)
		createCommand(t, ledger, id, now)
		ledger.AckSuccess("tenant", id, nil, now)
	}
	if _, ok := ledger.Get("tenant", "one"); ok {
		t.Fatal("oldest terminal command was not evicted")
	}
}

func TestLedgerRejectsNewCommandWhenCapacityContainsOnlyActiveCommands(t *testing.T) {
	base := time.Date(2026, 7, 22, 0, 0, 0, 0, time.UTC)
	ledger := newLedgerWithLimits(time.Hour, 1)
	createCommand(t, ledger, "active", base)
	if _, err := ledger.CreateMCP("tenant", "product", "device", "overflow", "tools/call", nil, base.Add(time.Second)); !errors.Is(err, ErrCapacity) {
		t.Fatalf("CreateMCP() error = %v, want %v", err, ErrCapacity)
	}
}

func createCommand(t *testing.T, ledger *Ledger, id string, now time.Time) Command {
	t.Helper()
	command, err := ledger.CreateMCP("tenant", "product", "device", id, "tools/call", nil, now)
	if err != nil {
		t.Fatal(err)
	}
	return command
}
