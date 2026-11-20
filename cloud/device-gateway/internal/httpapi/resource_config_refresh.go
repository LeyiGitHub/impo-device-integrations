package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"device-gateway/internal/robot"
)

const (
	wakeWordResource   = "wake_word"
	promptToneResource = "prompt_tone"
	allResources       = "all"
)

type resourceConfigRefreshRequest struct {
	CommandID string `json:"command_id"`
	Resource  string `json:"resource"`
	Revision  int64  `json:"revision"`
}

type resourceConfigRefreshResponse struct {
	DeviceID  string `json:"device_id"`
	SessionID string `json:"session_id,omitempty"`
	CommandID string `json:"command_id"`
	Resource  string `json:"resource"`
	Revision  int64  `json:"revision"`
	Online    bool   `json:"online"`
	Delivered bool   `json:"delivered"`
	Reason    string `json:"reason,omitempty"`
	Source    string `json:"source"`
}

func (s *Server) handleConsumerResourceConfigRefresh(w http.ResponseWriter, r *http.Request) {
	deviceID := strings.TrimSpace(r.PathValue("deviceId"))
	if deviceID == "" {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "device_not_found"})
		return
	}

	var request resourceConfigRefreshRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil && !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_json", "message": "resource refresh request is invalid"})
		return
	}
	request.CommandID = strings.TrimSpace(request.CommandID)
	request.Resource = strings.TrimSpace(request.Resource)
	if request.CommandID == "" || len(request.CommandID) > 160 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_command_id", "message": "command_id is required and must not exceed 160 bytes"})
		return
	}
	if request.Resource != wakeWordResource && request.Resource != promptToneResource && request.Resource != allResources {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "unsupported_resource", "message": "resource must be wake_word, prompt_tone, or all"})
		return
	}
	if request.Revision <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_revision", "message": "revision must be positive"})
		return
	}

	response := resourceConfigRefreshResponse{
		DeviceID:  deviceID,
		CommandID: request.CommandID,
		Resource:  request.Resource,
		Revision:  request.Revision,
		Source:    "device-gateway-runtime",
	}
	session := s.latestSessionForDevice(deviceID)
	if session == nil {
		response.Reason = "device_offline"
		writeJSON(w, http.StatusOK, response)
		return
	}
	response.Online = true
	response.SessionID = session.ID
	if session.protocol != sessionProtocolAIUI {
		response.Reason = "unsupported_device_protocol"
		writeJSON(w, http.StatusOK, response)
		return
	}

	frame := robot.ResourceConfigRefreshFrame(request.CommandID, request.Resource, request.Revision)
	if err := session.writeJSON(frame); err != nil {
		s.warn(r.Context(), "device_gateway.resource_config.refresh_delivery_failed", session.ID, map[string]any{
			"tenant_id": session.TenantID, "device_id": deviceID, "command_id": request.CommandID,
			"resource": request.Resource, "revision": request.Revision, "error": err.Error(),
		})
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "resource_refresh_delivery_failed", "message": "device event delivery failed"})
		return
	}

	response.Delivered = true
	s.trace(r.Context(), "device_gateway.resource_config.refresh_delivered", session.ID, map[string]any{
		"tenant_id": session.TenantID, "device_id": deviceID, "command_id": request.CommandID,
		"resource": request.Resource, "revision": request.Revision,
	})
	writeJSON(w, http.StatusOK, response)
}
