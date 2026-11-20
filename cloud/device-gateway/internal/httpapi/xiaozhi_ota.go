package httpapi

import (
	"crypto/subtle"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"device-gateway/internal/config"
	"device-gateway/internal/robot"
)

var errInvalidPublicBaseURL = errors.New("public base URL must use http or https and include a host")

func (s *Server) handleXiaozhiDevOTA(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost && r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method_not_allowed"})
		return
	}
	if !s.config.XiaozhiOTABootstrapEnabled || s.config.Environment == config.EnvironmentProd {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "not_found"})
		return
	}
	expectedBootstrap := strings.TrimSpace(s.config.XiaozhiDevBootstrapToken)
	receivedBootstrap := strings.TrimSpace(r.URL.Query().Get("bootstrap"))
	if expectedBootstrap == "" ||
		subtle.ConstantTimeCompare([]byte(receivedBootstrap), []byte(expectedBootstrap)) != 1 {
		s.warn(r.Context(), "device_gateway.xiaozhi.dev_ota_rejected", "", map[string]any{
			"reason": "invalid_bootstrap", "device_id_header_present": strings.TrimSpace(r.Header.Get("Device-Id")) != "",
		})
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_bootstrap"})
		return
	}
	robotDeviceID := strings.TrimSpace(r.Header.Get("Device-Id"))
	binding, err := s.resolveBinding(r.Context(), robotDeviceID)
	if err != nil {
		s.warn(r.Context(), "device_gateway.xiaozhi.dev_ota_rejected", "", map[string]any{
			"reason": "device_not_registered", "received_robot_device_id": robotDeviceID,
		})
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_device_binding"})
		return
	}
	if binding.SupportRequired && !s.config.Phase6Gateway.Cutover() {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "support_runtime_unavailable"})
		return
	}
	now := time.Now().UTC()
	expiresAt := now.Add(s.config.TokenTTL)
	token, err := robot.IssueToken(s.config.TokenSigningKey, robot.TokenPayload{
		TenantID:        binding.TenantID,
		ProductID:       binding.ProductID,
		SupportRequired: binding.SupportRequired,
		DeviceID:        binding.DeviceID,
		RobotDeviceID:   binding.RobotDeviceID,
		SessionKind:     "robot-aiui",
		IssuedAt:        now.Unix(),
		ExpiresAt:       expiresAt.Unix(),
		TokenID:         newID("tok"),
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "token_issue_failed"})
		return
	}
	webSocketURL, err := xiaozhiWebSocketURL(s.config.PublicBaseURL)
	if err != nil {
		s.warn(r.Context(), "device_gateway.xiaozhi.dev_ota_failed", "", map[string]any{"error": err.Error()})
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "invalid_public_base_url"})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	s.log(r.Context(), "device_gateway.xiaozhi.dev_ota_issued", "", map[string]any{
		"tenant_id": binding.TenantID, "product_id": binding.ProductID,
		"device_id": binding.DeviceID, "robot_device_id": binding.RobotDeviceID,
		"expires_at": expiresAt.Format(time.RFC3339Nano),
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"websocket": map[string]any{
			"url":     webSocketURL,
			"token":   token,
			"version": robot.XiaozhiProtocolVersion,
		},
	})
}

func xiaozhiWebSocketURL(publicBaseURL string) (string, error) {
	parsed, err := url.Parse(strings.TrimRight(strings.TrimSpace(publicBaseURL), "/"))
	if err != nil {
		return "", err
	}
	switch parsed.Scheme {
	case "http":
		parsed.Scheme = "ws"
	case "https":
		parsed.Scheme = "wss"
	default:
		return "", &url.Error{Op: "parse", URL: publicBaseURL, Err: errInvalidPublicBaseURL}
	}
	if parsed.Host == "" {
		return "", &url.Error{Op: "parse", URL: publicBaseURL, Err: errInvalidPublicBaseURL}
	}
	parsed.Path = "/xiaozhi/v1/ws"
	parsed.RawPath = ""
	parsed.RawQuery = ""
	parsed.Fragment = ""
	return parsed.String(), nil
}
