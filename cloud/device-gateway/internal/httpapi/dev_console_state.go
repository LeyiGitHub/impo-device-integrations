package httpapi

import (
	"strings"
	"time"

	"device-gateway/internal/command"
	"device-gateway/internal/robot"
)

// projectMCPDeviceState turns an acknowledged device-side control into the
// Gateway's reported-state view. The device ACK is authoritative; request
// arguments are only a compatibility fallback for older MCP implementations.
func (s *Server) projectMCPDeviceState(source *Session, completed command.Command, now time.Time) {
	if s == nil || source == nil || !strings.EqualFold(strings.TrimSpace(completed.Method), "tools/call") {
		return
	}
	toolName := strings.TrimSpace(robotString(completed.Params["name"]))
	if toolName != "audio_speaker_set_volume" && toolName != "ls.set_volume" {
		return
	}

	volume, ok := volumeFromMCPResult(MCPToolResult{Result: completed.Result})
	if !ok {
		arguments, _ := completed.Params["arguments"].(map[string]any)
		volume, ok = volumeFromAny(arguments["volume"])
	}
	if !ok {
		return
	}
	record, applied := s.twins.ApplyStatus(source.TenantID, source.DeviceID, map[string]any{"volume": volume}, now)
	if !applied {
		return
	}
	s.broadcastDevConsoleDeviceState(source, record.ReportedStatus)
}

func robotString(value any) string {
	switch typed := value.(type) {
	case string:
		return typed
	default:
		return ""
	}
}

func (s *Server) broadcastDevConsoleDeviceState(source *Session, reported map[string]any) {
	if s == nil || source == nil {
		return
	}
	volume, ok := volumeFromAny(reported["volume"])
	if !ok {
		return
	}
	payload := map[string]any{
		"volume":     volume,
		"version":    reported["reported_status_version"],
		"updated_at": reported["reported_status_updated_at"],
	}

	s.sessionsMu.RLock()
	targets := make([]*Session, 0, len(s.sessions))
	for _, session := range s.sessions {
		if session.devConsoleSessionID == "" || session.TenantID != source.TenantID || session.ProductID != source.ProductID || session.DeviceID != source.DeviceID {
			continue
		}
		targets = append(targets, session)
	}
	s.sessionsMu.RUnlock()

	frame := map[string]any{"action": "device_state", "data": payload}
	for _, target := range targets {
		_ = target.writeJSON(frame)
	}
}

// broadcastDevConsoleDeviceEvent mirrors the normalized event record back to
// an attached browser device. This gives the presentation layer server-side
// ingestion evidence without treating the browser's initial local animation
// as proof that a physical actuator ran.
func (s *Server) broadcastDevConsoleDeviceEvent(source *Session, event robot.EventRecord) {
	if s == nil || source == nil {
		return
	}

	s.sessionsMu.RLock()
	targets := make([]*Session, 0, len(s.sessions))
	for _, session := range s.sessions {
		if session.devConsoleSessionID == "" || session.TenantID != source.TenantID || session.ProductID != source.ProductID || session.DeviceID != source.DeviceID {
			continue
		}
		targets = append(targets, session)
	}
	s.sessionsMu.RUnlock()

	frame := map[string]any{"action": "device_event", "data": event}
	for _, target := range targets {
		_ = target.writeJSON(frame)
	}
}
