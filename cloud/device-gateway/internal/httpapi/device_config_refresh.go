package httpapi

import (
	"net/http"
	"strings"
)

type deviceConfigRefreshResponse struct {
	DeviceID  string `json:"device_id"`
	SessionID string `json:"session_id,omitempty"`
	Revision  int64  `json:"revision,omitempty"`
	Online    bool   `json:"online"`
	Applied   bool   `json:"applied"`
	Source    string `json:"source"`
}

func (s *Server) handleConsumerDeviceConfigRefresh(w http.ResponseWriter, r *http.Request) {
	deviceID := strings.TrimSpace(r.PathValue("deviceId"))
	if deviceID == "" {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "device_not_found", "message": "device is not managed by this gateway"})
		return
	}
	if strings.TrimSpace(s.config.ConsumerServiceURL) == "" {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"error":   "consumer_service_not_configured",
			"message": "consumer service URL is not configured",
		})
		return
	}

	session := s.latestSessionForDevice(deviceID)
	if session == nil {
		writeJSON(w, http.StatusOK, deviceConfigRefreshResponse{
			DeviceID: deviceID,
			Online:   false,
			Applied:  false,
			Source:   "device-gateway-runtime",
		})
		return
	}

	runtimeConfig, found, err := session.refreshConsumerRuntimeConfig(r.Context())
	if err != nil {
		s.warn(r.Context(), "device_gateway.consumer_config.refresh_failed", session.ID, map[string]any{
			"device_id": deviceID,
			"error":     err.Error(),
		})
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"error":   "consumer_config_refresh_failed",
			"message": err.Error(),
		})
		return
	}
	if !found {
		writeJSON(w, http.StatusNotFound, map[string]any{
			"error":   "consumer_config_not_found",
			"message": "consumer configuration is not available",
		})
		return
	}

	s.trace(r.Context(), "device_gateway.consumer_config.refreshed", session.ID, map[string]any{
		"device_id": deviceID,
		"revision":  runtimeConfig.Revision,
	})
	writeJSON(w, http.StatusOK, deviceConfigRefreshResponse{
		DeviceID:  deviceID,
		SessionID: session.ID,
		Revision:  runtimeConfig.Revision,
		Online:    true,
		Applied:   true,
		Source:    "device-gateway-runtime",
	})
}
