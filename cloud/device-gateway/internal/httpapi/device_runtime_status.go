package httpapi

import (
	"net/http"
	"strings"
	"time"

	"device-gateway/internal/twin"
)

type deviceRuntimeStatusResponse struct {
	DeviceID         string `json:"device_id"`
	Online           bool   `json:"online"`
	ConnectionStatus string `json:"connection_status"`
	LastSeenAt       string `json:"last_seen_at,omitempty"`
	SessionID        string `json:"session_id,omitempty"`
	Source           string `json:"source"`
}

func (s *Server) handleConsumerDeviceRuntimeStatus(w http.ResponseWriter, r *http.Request) {
	deviceID := strings.TrimSpace(r.PathValue("deviceId"))
	if deviceID == "" {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "device_not_found", "message": "device is not managed by this gateway"})
		return
	}

	tenantID := strings.TrimSpace(s.config.Binding.TenantID)
	if session := s.latestSessionForDevice(deviceID); session != nil {
		tenantID = session.TenantID
	} else if strings.TrimSpace(s.config.Binding.DeviceID) != "" && deviceID != s.config.Binding.DeviceID {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "device_not_found", "message": "device is not managed by this gateway"})
		return
	}
	if tenantID == "" {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "runtime_status_not_found", "message": "device runtime status is not available"})
		return
	}

	record, ok := s.twins.Get(tenantID, deviceID)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "runtime_status_not_found", "message": "device runtime status is not available"})
		return
	}

	response := deviceRuntimeStatusResponse{
		DeviceID:         record.DeviceID,
		Online:           record.ConnectionStatus == twin.StatusOnline,
		ConnectionStatus: record.ConnectionStatus,
		SessionID:        record.SessionID,
		Source:           "device-gateway-runtime",
	}
	if !record.LastSeenAt.IsZero() {
		response.LastSeenAt = record.LastSeenAt.UTC().Format(time.RFC3339Nano)
	}
	writeJSON(w, http.StatusOK, response)
}
