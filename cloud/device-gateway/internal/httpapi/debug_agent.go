package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
)

var errDebugAgentRuntimeUnavailable = errors.New("debug agent runtime unavailable")
var errDebugAgentTurnBusy = errors.New("agent turn is busy")

type debugAgentTurnRequest struct {
	SessionID string `json:"session_id"`
	Text      string `json:"text"`
}

// handleDebugAgentTurn submits an exact text turn through the active device
// session. It is useful for isolating Agent and MCP behavior from ASR errors.
func (s *Server) handleDebugAgentTurn(w http.ResponseWriter, r *http.Request) {
	s.handleDebugText(w, r, false)
}

func (s *Server) handleDebugAgentInterrupt(w http.ResponseWriter, r *http.Request) {
	s.handleDebugText(w, r, true)
}

func (s *Server) handleDebugText(w http.ResponseWriter, r *http.Request, interrupt bool) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method_not_allowed"})
		return
	}
	if !s.authorizeDebugRequest(w, r) {
		return
	}

	var request debugAgentTurnRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_json"})
		return
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_json"})
		return
	}

	text := strings.TrimSpace(request.Text)
	if text == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "text_required"})
		return
	}
	if interrupt && strings.TrimSpace(request.SessionID) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "session_id_required"})
		return
	}
	session, err := s.debugMCPSession(request.SessionID)
	if err != nil {
		writeDebugMCPError(w, err, nil)
		return
	}
	turnID, err := session.startDebugText(text, interrupt)
	if err != nil {
		status := http.StatusServiceUnavailable
		if errors.Is(err, errDebugAgentTurnBusy) {
			status = http.StatusConflict
		}
		writeJSON(w, status, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{
		"status":         "accepted",
		"session_id":     session.ID,
		"client_turn_id": turnID,
	})
}

func (s *Session) startDebugAgentTurn(text string) (string, error) {
	return s.startDebugText(text, false)
}

func (s *Session) startDebugText(text string, interrupt bool) (string, error) {
	if s == nil || s.server == nil {
		return "", errDebugAgentRuntimeUnavailable
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return "", errDebugAgentRuntimeUnavailable
	}
	if !s.server.config.Phase6Gateway.Enabled() {
		if interrupt {
			return "", errDebugAgentRuntimeUnavailable
		}
		if s.ensureAgentSession() == nil {
			return "", errDebugAgentRuntimeUnavailable
		}
		s.startAgentTurn(text)
		return "", nil
	}
	if s.phase6 == nil {
		return "", errDebugAgentRuntimeUnavailable
	}
	s.phase6AdmissionMu.Lock()
	defer s.phase6AdmissionMu.Unlock()
	if interrupt {
		// Explicit text replaces the old question without ending the dialogue
		// or fabricating acoustic/EasyTurn evidence.
		s.interruptRobotPlayback("", "USER_BARGE_IN")
		s.retireDebugTextOwner("USER_BARGE_IN")
	}
	s.agentStateMu.Lock()
	busy := s.phase6TurnInFlight || s.debugTurnPending
	s.agentStateMu.Unlock()
	if busy {
		return "", errDebugAgentTurnBusy
	}
	if !s.ensureLogicalVoiceSessionActive("debug_text_start") {
		return "", errDebugAgentRuntimeUnavailable
	}
	s.resetPhase6QuietGate()

	s.agentStateMu.Lock()
	s.audioEpoch++
	if s.audioEpoch <= 0 {
		s.audioEpoch = 1
	}
	audioEpoch := s.audioEpoch
	s.agentRevision++
	revision := s.agentRevision
	clientTurnID := newID("agent_turn")
	utteranceID := newID("debug_utterance")
	s.agentTurnID = clientTurnID
	s.agentTurnUtteranceID = utteranceID
	s.agentTurnAudioEpoch = audioEpoch
	s.agentTurnRuntimeGeneration = s.agentRuntimeGeneration.Load()
	s.agentTurnAdmitted = false
	s.agentTurnLastFinalAt = time.Time{}
	// Reserve admission before the goroutine starts, including concurrent tabs.
	s.debugTurnPending = true
	s.debugTurnID = clientTurnID
	s.agentStateMu.Unlock()

	go func() {
		defer func() {
			s.agentStateMu.Lock()
			if s.debugTurnID == clientTurnID {
				s.debugTurnPending = false
				s.debugTurnID = ""
			}
			s.agentStateMu.Unlock()
		}()
		if s.processPhase6FinalASR(s.Context, phase6FinalASRInput{
			RequestID:    newID("debug_request"),
			ClientTurnID: clientTurnID,
			UtteranceID:  utteranceID,
			Text:         text,
			AudioEpoch:   audioEpoch,
			Revision:     revision,
			EOUReason:    "debug_text_final",
			ReceivedAt:   time.Now(),
		}) {
			s.markPhase6FinalSubmitted(clientTurnID)
		}
	}()
	return clientTurnID, nil
}

// Caller holds phase6AdmissionMu. Reuse speech's scoped supersession: capture
// remote ownership before detaching, fence late RuntimeAccepted/output, and
// release admission without waiting for the obsolete stream to unwind.
func (s *Session) retireDebugTextOwner(reason string) {
	s.agentStateMu.Lock()
	if client := s.debugTurnID; s.debugTurnPending && client != "" {
		if s.phase6SupersededClientTurns == nil {
			s.phase6SupersededClientTurns = make(map[string]string)
		}
		s.phase6SupersededClientTurns[client] = reason
	}
	s.debugTurnPending = false
	s.debugTurnID = ""
	s.agentStateMu.Unlock()
	s.detachPhase6Execution(reason, false)
}
