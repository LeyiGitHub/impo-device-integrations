package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
)

// End business work without closing Control/Media or changing the input mode.
// The console also sends the existing device exit tool to stop local capture.
func (s *Server) handleDebugAgentExit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method_not_allowed"})
		return
	}
	if !s.authorizeDebugRequest(w, r) {
		return
	}
	var request struct {
		SessionID string `json:"session_id"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&request) != nil || !errors.Is(decoder.Decode(&struct{}{}), io.EOF) || strings.TrimSpace(request.SessionID) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_json"})
		return
	}
	session, err := s.debugMCPSession(strings.TrimSpace(request.SessionID))
	if err != nil {
		writeDebugMCPError(w, err, nil)
		return
	}
	session.phase6AdmissionMu.Lock()
	session.retireDebugTextOwner("CONVERSATION_ENDED")
	session.endContinuousConversation("debug_console_exit", "")
	session.phase6AdmissionMu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{
		"session_id": session.ID, "device_id": session.DeviceID, "tenant_id": session.TenantID,
		"status": "ended", "device_idle_confirmed": false,
	})
}
