package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"device-gateway/internal/voicecoord"
)

// This is a development ingress filter, never a hardware microphone mute.
func (s *Session) debugVoiceBlocked() bool { return s != nil && s.debugTextOnly.Load() }

func (s *Session) setDebugTextOnly(enabled bool) {
	s.controlReplaceMu.Lock()
	defer s.controlReplaceMu.Unlock()
	s.debugInputMu.Lock()
	defer s.debugInputMu.Unlock()
	if s.debugTextOnly.Load() == enabled {
		return
	}
	// Block producers before retiring queued speech/sidecar observations.
	s.debugTextOnly.Store(true)
	s.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventExternalInputBoundary, Reason: "debug_input_mode_changed"})
	s.debugInputGeneration.Add(1)
	s.phase6AdmissionMu.Lock()
	s.resetPhase6QuietGate()
	s.phase6PCMMu.Lock()
	s.closePhase6SpeechIdentity("DEBUG_INPUT_MODE_CHANGED")
	s.phase6SemanticEOU.mu.Lock()
	s.phase6SemanticEOU.resetLocked("")
	s.phase6SemanticEOU.mu.Unlock()
	s.phase6PCMMu.Unlock()
	s.phase6AdmissionMu.Unlock()
	s.agentStateMu.Lock()
	if enabled {
		s.captureActive, s.audioAwaiting, s.audioStarted = false, false, false
	}
	s.advanceEasyTurnV2PlaybackWindowLocked()
	s.agentStateMu.Unlock()
	s.audioVADMu.Lock()
	s.audioVADWindowID = 0
	s.audioVADAudioEpoch = 0
	s.audioVADEvidence = nil
	s.audioVADLatest = audioVADObservation{}
	s.audioVADConfirmed = audioVADObservation{}
	s.audioVADMu.Unlock()
	s.debugTextOnly.Store(enabled)
	s.signalVoiceStateChanged()
	s.server.log(s.Context, "device_gateway.debug.input_mode_changed", s.ID, map[string]any{
		"text_only": enabled, "scope": "gateway_ingress", "hardware_microphone_muted": false,
	})
}

func (s *Server) handleDebugInputMode(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method_not_allowed"})
		return
	}
	if !s.authorizeDebugRequest(w, r) {
		return
	}
	sessionID := strings.TrimSpace(r.URL.Query().Get("session_id"))
	var request struct {
		SessionID string `json:"session_id"`
		Enabled   *bool  `json:"enabled"`
	}
	if r.Method == http.MethodPost {
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&request) != nil || !errors.Is(decoder.Decode(&struct{}{}), io.EOF) || request.Enabled == nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_json"})
			return
		}
		sessionID = strings.TrimSpace(request.SessionID)
	}
	if sessionID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "session_id_required"})
		return
	}
	session, err := s.debugMCPSession(sessionID)
	if err != nil {
		writeDebugMCPError(w, err, nil)
		return
	}
	if !s.config.Phase6Gateway.Cutover() || session.protocol != sessionProtocolAIUI {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "input_mode_unsupported"})
		return
	}
	if r.Method == http.MethodPost {
		session.setDebugTextOnly(*request.Enabled)
	}
	session.debugInputMu.RLock()
	defer session.debugInputMu.RUnlock()
	writeJSON(w, http.StatusOK, map[string]any{
		"session_id": session.ID, "device_id": session.DeviceID, "tenant_id": session.TenantID,
		"enabled": session.debugVoiceBlocked(), "scope": "gateway_ingress", "hardware_microphone_muted": false,
	})
}
