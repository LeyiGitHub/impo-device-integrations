package httpapi

import (
	"testing"
	"time"

	"device-gateway/internal/robot"
)

func TestMCPSessionSelectsExplicitOlderSessionForSameProductDevice(t *testing.T) {
	oldSession := &Session{
		ID:          "session-old",
		ProductID:   "product",
		DeviceID:    "device",
		ConnectedAt: time.Date(2026, 7, 22, 1, 0, 0, 0, time.UTC),
		param:       robot.InteractionParam{MCP: "true"},
	}
	newSession := &Session{
		ID:          "session-new",
		ProductID:   "product",
		DeviceID:    "device",
		ConnectedAt: oldSession.ConnectedAt.Add(time.Minute),
		param:       robot.InteractionParam{MCP: "true"},
	}
	server := &Server{sessions: map[string]*Session{
		oldSession.ID: oldSession,
		newSession.ID: newSession,
	}}

	selected, err := server.mcpSession("product", "device", oldSession.ID)
	if err != nil {
		t.Fatalf("select explicit older session: %v", err)
	}
	if selected != oldSession {
		t.Fatalf("selected session = %+v, want %q", selected, oldSession.ID)
	}
}
