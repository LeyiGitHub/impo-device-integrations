package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net"
	"testing"
	"time"

	"device-gateway/internal/command"
)

func TestDispatchMCPExpiredContextDoesNotWriteDevice(t *testing.T) {
	tests := []struct {
		name    string
		context func() context.Context
		wantErr error
	}{
		{
			name: "deadline exceeded",
			context: func() context.Context {
				ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
				defer cancel()
				return ctx
			},
			wantErr: context.DeadlineExceeded,
		},
		{
			name: "canceled",
			context: func() context.Context {
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				return ctx
			},
			wantErr: context.Canceled,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, httpServer := newTestHTTPServer(t)
			client := dialRobotWS(t, httpServer.URL, issueTokenForTest(t))
			defer client.close()
			expectAction(t, client.readJSON(t), "connected")

			session := srv.latestSession("tenant_dev", "device_dev")
			if session == nil {
				t.Fatal("expected active device session")
			}
			commandID := "expired-context-" + tt.name
			_, err := srv.dispatchMCPAndAwaitAtEpoch(
				tt.context(), session, session.currentControlEpoch(), commandID, "tools/call",
				map[string]any{"name": "audio_speaker_set_volume", "arguments": map[string]any{"volume": 30}},
			)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("dispatchMCPAndAwaitAtEpoch() error = %v, want %v", err, tt.wantErr)
			}
			if command, found := srv.commands.Get(session.TenantID, commandID); found {
				t.Fatalf("expired context created command ledger entry: %+v", command)
			}

			assertNoDeviceWebSocketFrame(t, client)
		})
	}
}

func TestDispatchMCPContextExpiresWhileWaitingToWriteDoesNotWriteDevice(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	client := dialRobotWS(t, httpServer.URL, issueTokenForTest(t))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")

	session := srv.latestSession("tenant_dev", "device_dev")
	if session == nil {
		t.Fatal("expected active device session")
	}
	connectionEpoch := session.currentControlEpoch()
	commandID := "deadline-before-physical-write"
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	session.controlMu.Lock()
	locked := true
	defer func() {
		if locked {
			session.controlMu.Unlock()
		}
	}()
	errCh := make(chan error, 1)
	go func() {
		_, err := srv.dispatchMCPAndAwaitAtEpoch(
			ctx, session, connectionEpoch, commandID, "tools/call",
			map[string]any{"name": "audio_speaker_set_volume", "arguments": map[string]any{"volume": 30}},
		)
		errCh <- err
	}()

	eventually(t, func() bool {
		_, found := srv.commands.Get(session.TenantID, commandID)
		return found
	})
	<-ctx.Done()
	session.controlMu.Unlock()
	locked = false

	if err := <-errCh; !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("dispatchMCPAndAwaitAtEpoch() error = %v, want %v", err, context.DeadlineExceeded)
	}
	record, found := srv.commands.Get(session.TenantID, commandID)
	if !found || record.Status != command.StatusTimedOut {
		t.Fatalf("deadline-fenced command = %+v, found=%t", record, found)
	}
	assertNoDeviceWebSocketFrame(t, client)
}

func assertNoDeviceWebSocketFrame(t *testing.T, client *testWSClient) {
	t.Helper()
	if err := client.conn.SetReadDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	_, readErr := client.reader.Peek(1)
	if readErr == nil {
		t.Fatal("deadline-fenced MCP request produced an unexpected physical websocket frame")
	}
	netErr, ok := readErr.(net.Error)
	if !ok || !netErr.Timeout() {
		t.Fatalf("websocket read error = %v, want timeout proving no physical write", readErr)
	}
}

func TestMCPCallerEndNotifiesCapableDeviceAndKeepsTerminalReason(t *testing.T) {
	for _, deadline := range []bool{false, true} {
		t.Run(fmt.Sprint("deadline=", deadline), func(t *testing.T) {
			srv, httpServer := newTestHTTPServer(t)
			client := dialRobotWS(t, httpServer.URL, issueTokenForTest(t))
			defer client.close()
			expectAction(t, client.readJSON(t), "connected")
			session := srv.latestSession("tenant_dev", "device_dev")
			session.param.MCPCancellation = true
			ctx, cancel := context.WithCancel(context.Background())
			if deadline {
				ctx, cancel = context.WithTimeout(context.Background(), 150*time.Millisecond)
			}
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, err := srv.dispatchMCPAndAwaitAtEpoch(ctx, session, session.currentControlEpoch(), "cancel-dance", "tools/call", map[string]any{"name": "self.reachy.dance"})
				done <- err
			}()
			request := client.readJSON(t)
			expectAction(t, request, "mcp")
			if !deadline {
				cancel()
			}
			notice := client.readJSON(t)
			expectAction(t, notice, "mcp")
			data := notice["data"].(map[string]any)
			if data["method"] != "notifications/cancelled" || data["id"] != nil || data["params"].(map[string]any)["requestId"] != "cancel-dance" {
				t.Fatalf("bad cancellation: %+v", notice)
			}
			err := <-done
			status, code, wantErr := command.StatusCancelled, "MCP_CANCELLED", context.Canceled
			if deadline {
				status, code, wantErr = command.StatusTimedOut, "MCP_TIMEOUT", context.DeadlineExceeded
			}
			if !errors.Is(err, wantErr) {
				t.Fatalf("error=%v", err)
			}
			record, _ := srv.commands.Get(session.TenantID, "cancel-dance")
			if record.Status != status || record.ErrorCode != code || !record.Terminal() {
				t.Fatalf("record=%+v", record)
			}
			late, _ := srv.commands.AckSuccess(session.TenantID, "cancel-dance", map[string]any{"status": "started"}, time.Now())
			if late.Status != status {
				t.Fatalf("late reply overwrote cancellation: %+v", late)
			}
		})
	}
}
