package httpapi

import (
	"net/http"
	"strings"
)

type consumerRuntimeConfigRefreshResponse struct {
	DeviceID        string `json:"device_id"`
	Online          bool   `json:"online"`
	SessionsUpdated int    `json:"sessions_updated"`
	VoiceID         string `json:"voice_id,omitempty"`
}

func (s *Server) handleConsumerRuntimeConfigRefresh(w http.ResponseWriter, r *http.Request) {
	deviceID := strings.TrimSpace(r.PathValue("deviceId"))
	if deviceID == "" {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "device_not_found"})
		return
	}

	s.sessionsMu.RLock()
	sessions := make([]*Session, 0, 1)
	for _, session := range s.sessions {
		if session.DeviceID == deviceID {
			sessions = append(sessions, session)
		}
	}
	s.sessionsMu.RUnlock()

	response := consumerRuntimeConfigRefreshResponse{DeviceID: deviceID, Online: len(sessions) > 0}
	var refreshErr error
	for _, session := range sessions {
		applied, err := session.applyConsumerRuntimeConfig(r.Context(), nil)
		if err != nil {
			refreshErr = err
			continue
		}
		if applied {
			response.SessionsUpdated++
			response.VoiceID = session.currentSelectedTTSVoiceID()
		}
	}
	if refreshErr != nil && response.SessionsUpdated == 0 {
		s.warn(r.Context(), "device_gateway.consumer_config.runtime_refresh_failed", "", map[string]any{
			"device_id": deviceID,
			"online":    response.Online,
			"error":     refreshErr.Error(),
		})
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "runtime_config_refresh_failed"})
		return
	}

	s.trace(r.Context(), "device_gateway.consumer_config.runtime_refreshed", "", map[string]any{
		"device_id":        deviceID,
		"online":           response.Online,
		"sessions_updated": response.SessionsUpdated,
		"voice_id":         response.VoiceID,
	})
	writeJSON(w, http.StatusOK, response)
}
