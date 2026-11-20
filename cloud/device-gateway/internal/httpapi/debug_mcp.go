package httpapi

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"device-gateway/internal/config"
)

const defaultDebugMCPTool = "audio_speaker_get_volume"

var errDebugMCPSessionAmbiguous = errors.New("debug mcp session is ambiguous; provide session_id")

type debugMCPSmokeRequest struct {
	ToolName  string         `json:"tool_name"`
	Arguments map[string]any `json:"arguments"`
	Execute   *bool          `json:"execute"`
	SessionID string         `json:"session_id"`
}

type debugMCPSmokeResponse struct {
	Capabilities MCPCapabilitySnapshot `json:"capabilities"`
	Result       *MCPToolResult        `json:"result,omitempty"`
}

// handleDebugMCPSmoke preserves the read-only default tool used by the
// development smoke check.
func (s *Server) handleDebugMCPSmoke(w http.ResponseWriter, r *http.Request) {
	s.handleDebugMCP(w, r, false)
}

// handleDebugMCPCall is a temporary, development-only endpoint for directly
// calling a tool on the active robot. It requires tool_name and forwards
// arguments unchanged through the normal MCP execution path.
func (s *Server) handleDebugMCPCall(w http.ResponseWriter, r *http.Request) {
	s.handleDebugMCP(w, r, true)
}

// handleDebugMCP deliberately is available only in development with an
// explicitly configured token. It exercises the same authenticated robot
// session, catalog snapshot, command ledger, and response correlation used by
// Agent Service without requiring an Agent ToolRequest.
func (s *Server) handleDebugMCP(w http.ResponseWriter, r *http.Request, requireToolName bool) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method_not_allowed"})
		return
	}
	if !s.authorizeDebugRequest(w, r) {
		return
	}

	var request debugMCPSmokeRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_json"})
		return
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_json"})
		return
	}
	toolName := strings.TrimSpace(request.ToolName)
	if toolName == "" {
		if requireToolName {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "tool_name_required"})
			return
		}
		toolName = defaultDebugMCPTool
	}
	arguments := request.Arguments
	if arguments == nil {
		arguments = map[string]any{}
	}

	timeout := s.deviceToolExecutionTimeout()
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	session, err := s.debugMCPSession(request.SessionID)
	if err != nil {
		writeDebugMCPError(w, err, nil)
		return
	}
	capability, err := s.MCPCapabilities(ctx, MCPCapabilityRequest{
		ProductID: session.ProductID,
		DeviceID:  session.DeviceID,
		SessionID: session.ID,
	})
	if err != nil {
		writeDebugMCPError(w, err, nil)
		return
	}
	if request.Execute != nil && !*request.Execute {
		writeJSON(w, http.StatusOK, debugMCPSmokeResponse{Capabilities: capability})
		return
	}
	result, err := s.ExecuteMCPTool(ctx, MCPToolRequest{
		ProductID: capability.ProductID, DeviceID: capability.DeviceID, SessionID: capability.SessionID,
		CatalogVersion: capability.CatalogVersion, ActionID: newID("debug_mcp"), ToolName: toolName, Arguments: arguments,
	})
	if err != nil {
		writeDebugMCPError(w, err, &capability)
		return
	}
	writeJSON(w, http.StatusOK, debugMCPSmokeResponse{Capabilities: capability, Result: &result})
}

// debugMCPSession resolves a development tool call to an authenticated,
// currently connected device session. Static config.Binding is deliberately
// not used: registry-backed devices and the H5 device console get their
// canonical product/device identity from the signed WebSocket session.
//
// The no-selector form remains convenient when exactly one MCP device is
// online. With multiple eligible sessions we fail closed so a mutating tool
// cannot be sent to whichever device happened to connect last.
func (s *Server) debugMCPSession(sessionID string) (*Session, error) {
	if sessionID = strings.TrimSpace(sessionID); sessionID != "" {
		session := s.sessionByID(sessionID)
		if session == nil {
			return nil, ErrMCPSessionMismatch
		}
		if !session.mcpEnabled() {
			return nil, ErrMCPNotSupported
		}
		return session, nil
	}

	s.sessionsMu.RLock()
	defer s.sessionsMu.RUnlock()
	var selected *Session
	hasActiveSession := false
	for _, session := range s.sessions {
		hasActiveSession = true
		if !session.mcpEnabled() {
			continue
		}
		if selected != nil {
			return nil, errDebugMCPSessionAmbiguous
		}
		selected = session
	}
	if selected != nil {
		return selected, nil
	}
	if hasActiveSession {
		return nil, ErrMCPNotSupported
	}
	return nil, ErrMCPDeviceNotOnline
}

func (s *Server) authorizeDebugRequest(w http.ResponseWriter, r *http.Request) bool {
	if s.config.Environment != config.EnvironmentDev || strings.TrimSpace(s.config.DebugToken) == "" {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "not_found"})
		return false
	}
	provided := r.Header.Get("X-Debug-Token")
	if subtle.ConstantTimeCompare([]byte(provided), []byte(s.config.DebugToken)) != 1 {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_debug_token"})
		return false
	}
	return true
}

func writeDebugMCPError(w http.ResponseWriter, err error, capability *MCPCapabilitySnapshot) {
	status := http.StatusBadGateway
	switch {
	case errors.Is(err, ErrMCPDeviceNotOnline), errors.Is(err, ErrMCPNotSupported):
		status = http.StatusServiceUnavailable
	case errors.Is(err, ErrMCPToolNotFound), errors.Is(err, ErrMCPInvalidRequest):
		status = http.StatusBadRequest
	case errors.Is(err, ErrMCPProductMismatch), errors.Is(err, ErrMCPSessionMismatch), errors.Is(err, ErrMCPCatalogMismatch), errors.Is(err, ErrMCPActionInProgress), errors.Is(err, ErrMCPActionConflict), errors.Is(err, errDebugMCPSessionAmbiguous):
		status = http.StatusConflict
	case errors.Is(err, context.DeadlineExceeded):
		status = http.StatusGatewayTimeout
	}
	response := map[string]any{"error": err.Error()}
	if capability != nil {
		response["capabilities"] = capability
	}
	writeJSON(w, status, response)
}

// Device execution shares the configured operation budget. The Agent RPC dial
// timeout only bounds connection establishment, not physical preparation.
func (s *Server) deviceToolExecutionTimeout() time.Duration {
	if s.config.Phase6Gateway.RequestTimeout > 0 {
		return s.config.Phase6Gateway.RequestTimeout
	}
	return config.DefaultPhase6RequestTimeout
}
