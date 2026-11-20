package httpapi

import (
	"net/http"
	"strings"
	"time"

	"device-gateway/internal/config"
	"device-gateway/internal/phase6"
)

const debugPresentationEventLimit = 96
const debugPresentationRunLimit = 32

// These are observations, not a synthesized success verdict. In particular,
// a Control write is not a device acceptance and a receipt is not physical
// playback evidence. Keep text, audio, credentials and raw payloads out.
type debugPresentationEvent struct {
	AtUnixMS        int64  `json:"at_unix_ms"`
	Stage           string `json:"stage"`
	ClientTurnID    string `json:"client_turn_id,omitempty"`
	RunID           string `json:"run_id,omitempty"`
	OutputSegmentID string `json:"output_segment_id,omitempty"`
	OutputLane      string `json:"output_lane,omitempty"`
	DeliveryID      string `json:"delivery_id,omitempty"`
	CommandID       string `json:"command_id,omitempty"`
	CueID           string `json:"cue_id,omitempty"`
	Intent          string `json:"intent,omitempty"`
	Constraint      string `json:"action_constraint,omitempty"`
	Expression      string `json:"screen_expression,omitempty"`
	Phase           string `json:"phase,omitempty"`
	State           string `json:"state,omitempty"`
	ReceiptStatus   string `json:"receipt_status,omitempty"`
	ReasonCode      string `json:"reason_code,omitempty"`
}

func (s *Session) recordDebugPresentation(event debugPresentationEvent) {
	if s == nil || s.server == nil || s.server.config.Environment != config.EnvironmentDev || strings.TrimSpace(s.server.config.DebugToken) == "" {
		return
	}
	event.AtUnixMS = time.Now().UnixMilli()
	s.debugPresentationMu.Lock()
	defer s.debugPresentationMu.Unlock()
	if event.RunID == "" && event.CommandID != "" {
		for i := len(s.debugPresentationEvents) - 1; i >= 0; i-- {
			previous := s.debugPresentationEvents[i]
			if previous.CommandID == event.CommandID && previous.RunID != "" {
				event.RunID = previous.RunID
				event.OutputSegmentID = previous.OutputSegmentID
				break
			}
		}
	}
	if event.RunID != "" && event.ClientTurnID != "" {
		if s.debugPresentationRuns == nil {
			s.debugPresentationRuns = make(map[string]string)
		}
		if _, exists := s.debugPresentationRuns[event.RunID]; !exists {
			if len(s.debugPresentationOrder) == debugPresentationRunLimit {
				delete(s.debugPresentationRuns, s.debugPresentationOrder[0])
				s.debugPresentationOrder = s.debugPresentationOrder[1:]
			}
			s.debugPresentationOrder = append(s.debugPresentationOrder, event.RunID)
		}
		s.debugPresentationRuns[event.RunID] = event.ClientTurnID
	}
	if event.ClientTurnID == "" && event.RunID != "" {
		event.ClientTurnID = s.debugPresentationRuns[event.RunID]
	}
	if len(s.debugPresentationEvents) == debugPresentationEventLimit {
		copy(s.debugPresentationEvents, s.debugPresentationEvents[1:])
		s.debugPresentationEvents[len(s.debugPresentationEvents)-1] = event
	} else {
		s.debugPresentationEvents = append(s.debugPresentationEvents, event)
	}
}

func (s *Session) debugPresentationSnapshot() []debugPresentationEvent {
	s.debugPresentationMu.Lock()
	defer s.debugPresentationMu.Unlock()
	events := make([]debugPresentationEvent, len(s.debugPresentationEvents))
	copy(events, s.debugPresentationEvents)
	return events
}

func (s *Session) recordRuntimePresentation(turn phase6.RuntimeTurn, event phase6.RuntimeEvent) {
	if event.Type != phase6.RuntimeEventOutput || event.Presentation == nil {
		return
	}
	item := debugPresentationEvent{Stage: "runtime_output", ClientTurnID: turn.ClientTurnID,
		RunID: event.RunID, OutputSegmentID: event.Output.OutputSegmentID,
		OutputLane: event.Output.OutputLane, Expression: event.Presentation.ScreenExpression}
	if expression := event.Presentation.SentenceExpression; expression != nil {
		item.Intent = strings.TrimPrefix(expression.Intent, "INTENT_")
		item.Constraint = strings.TrimPrefix(expression.ActionConstraint, "ACTION_CONSTRAINT_")
	}
	s.recordDebugPresentation(item)
}

func (s *Server) handleDebugPresentation(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method_not_allowed"})
		return
	}
	if !s.authorizeDebugRequest(w, r) {
		return
	}
	query := r.URL.Query()
	ids := query["session_id"]
	if len(query) != 1 || len(ids) != 1 || strings.TrimSpace(ids[0]) == "" || len(ids[0]) > 128 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "session_id_required"})
		return
	}
	session, err := s.debugMCPSession(ids[0])
	if err != nil {
		writeDebugMCPError(w, err, nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"session_id": session.ID, "tenant_id": session.TenantID,
		"device_id": session.DeviceID, "events": session.debugPresentationSnapshot(),
	})
}

// handleDebugPresentationChat exposes the existing Runtime transcript projection
// only for the authenticated device's current Gateway session. It is separate
// from the metadata-only presentation trace and never persists another copy.
func (s *Server) handleDebugPresentationChat(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method_not_allowed"})
		return
	}
	if !s.authorizeDebugRequest(w, r) {
		return
	}
	query := r.URL.Query()
	ids := query["session_id"]
	if len(query) != 1 || len(ids) != 1 || strings.TrimSpace(ids[0]) == "" || len(ids[0]) > 128 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "session_id_required"})
		return
	}
	session, err := s.debugMCPSession(ids[0])
	if err != nil {
		writeDebugMCPError(w, err, nil)
		return
	}
	history, err := s.fetchDevConsoleChatHistory(r.Context(), session.DeviceID, session.ID, "", 20)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "chat_history_unavailable"})
		return
	}
	// The upstream history API is device-scoped and may include session lists.
	// Do not expose those lists or messages if it failed to honor our exact scope.
	if history.DeviceID != session.DeviceID || history.CurrentSessionID != session.ID {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "chat_history_scope_mismatch"})
		return
	}
	type message struct {
		Role         string `json:"role"`
		Text         string `json:"text"`
		CreatedAt    string `json:"created_at,omitempty"`
		RunID        string `json:"run_id,omitempty"`
		ClientTurnID string `json:"client_turn_id,omitempty"`
		Partial      bool   `json:"partial,omitempty"`
	}
	messages := make([]message, 0, len(history.Messages))
	for _, item := range session.filterGroupModeHistory(history.Messages) {
		if item.Role != "user" && item.Role != "assistant" {
			continue
		}
		content := []rune(item.Text)
		if len(content) > 1500 {
			content = content[:1500]
		}
		messages = append(messages, message{Role: item.Role, Text: string(content), CreatedAt: item.CreatedAt,
			RunID: item.RunID, ClientTurnID: item.ClientTurnID, Partial: item.Partial})
	}
	if len(messages) > 24 {
		messages = messages[len(messages)-24:]
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"session_id": session.ID, "tenant_id": session.TenantID,
		"device_id": session.DeviceID, "messages": messages,
	})
}
