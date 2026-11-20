package httpapi

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"testing"
	"time"

	"device-gateway/internal/config"
	"device-gateway/internal/observability"
	"device-gateway/internal/phase6"
)

func TestPhase6CanonicalRuntimeCursorSurvivesProcessKillMySQL(t *testing.T) {
	dsn := os.Getenv("DEVICE_GATEWAY_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("DEVICE_GATEWAY_TEST_MYSQL_DSN is not configured")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	store, err := phase6.OpenMySQLStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	runtime := &phase6ReceiptRuntimeFake{resumes: make(chan uint64, 3)}
	address := startPhase6GatewayRuntimeServer(t, runtime)
	sessionID := fmt.Sprintf("receipt-crash-%d", time.Now().UnixNano())
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	child := exec.CommandContext(ctx, executable, "-test.run=^TestPhase6RuntimeReceiptCrashChild$", "-test.v")
	child.Env = append(os.Environ(), "DEVICE_GATEWAY_RECEIPT_CRASH_CHILD=1", "DEVICE_GATEWAY_RECEIPT_CRASH_ADDR="+address, "DEVICE_GATEWAY_RECEIPT_CRASH_SESSION="+sessionID)
	stdout, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	child.Stderr = os.Stderr
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = child.Process.Kill(); _ = child.Wait() })
	received := make(chan bool, 1)
	go func() {
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			if scanner.Text() == "UNFINISHED_EFFECT_AND_LATER_MAIN_RECEIVED" {
				received <- true
				return
			}
		}
		received <- false
	}()
	select {
	case ready := <-received:
		if !ready {
			t.Fatal("child exited before receiving later Main event")
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	cursor, err := store.CurrentRuntimeEventCursor(ctx, sessionID, "client-turn")
	if err != nil || cursor.DeliverySequence != 10 {
		t.Fatalf("cursor before process kill=%+v err=%v", cursor, err)
	}
	if err := child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := child.Wait(); err == nil {
		t.Fatal("child should have been killed with an unfinished receipt")
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = phase6.OpenMySQLStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	port, turn, closePort := receiptCrashPort(ctx, address, sessionID, store)
	defer closePort()
	replayed := 0
	err = port.RunFinalTurn(ctx, turn, func(event phase6.RuntimeEvent) error {
		if event.Type == phase6.RuntimeEventPresentation {
			replayed++
		}
		return nil
	})
	if err != nil || replayed != 1 {
		t.Fatalf("after kill replayed=%d err=%v", replayed, err)
	}
	if first, second := <-runtime.resumes, <-runtime.resumes; first != 0 || second != 10 {
		t.Fatalf("resume cursors=%d,%d", first, second)
	}
}

func TestPhase6RuntimeReceiptCrashChild(t *testing.T) {
	if os.Getenv("DEVICE_GATEWAY_RECEIPT_CRASH_CHILD") != "1" {
		t.Skip("subprocess helper")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	store, err := phase6.OpenMySQLStore(ctx, os.Getenv("DEVICE_GATEWAY_TEST_MYSQL_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	port, turn, closePort := receiptCrashPort(ctx, os.Getenv("DEVICE_GATEWAY_RECEIPT_CRASH_ADDR"), os.Getenv("DEVICE_GATEWAY_RECEIPT_CRASH_SESSION"), store)
	defer closePort()
	err = port.RunFinalTurn(ctx, turn, func(event phase6.RuntimeEvent) error {
		if event.Type == phase6.RuntimeEventPresentation {
			event.Delivery.Defer()
		}
		if event.Type == phase6.RuntimeEventSurface && event.Surface.SurfaceEventID == "surface-30" {
			fmt.Println("UNFINISHED_EFFECT_AND_LATER_MAIN_RECEIVED")
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	})
	t.Fatalf("child unexpectedly survived: %v", err)
}

func receiptCrashPort(ctx context.Context, address, sessionID string, store phase6.DurableStore) (phase6CanonicalRuntimePort, phase6.RuntimeTurn, func()) {
	cfg := testConfig()
	cfg.AgentRuntime.Enabled, cfg.AgentRuntime.Address = true, address
	cfg.AgentRuntime.WorkloadID = config.DefaultAgentWorkloadID
	server := NewServerWithDependencies(cfg, observability.New(io.Discard), Dependencies{})
	session := &Session{Context: ctx, ID: sessionID, server: server}
	port := phase6CanonicalRuntimePort{session: session, surfaces: store}
	turn := phase6.RuntimeTurn{SessionID: sessionID, ClientTurnID: "client-turn", FinalTurnID: "final-turn", RunID: "runtime-run", TurnID: "final-turn", Text: "final input", TextSHA256: phase6TextHash("final input"), AudioEpoch: 1, InputRevision: 1, ConnectionEpoch: 1}
	return port, turn, func() { _ = server.Close() }
}
