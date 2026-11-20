package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"device-gateway/internal/config"
)

const consumerDeviceEnsureTimeout = 2 * time.Second

type consumerDeviceEnsureRequest struct {
	DeviceID   string `json:"device_id"`
	ProductID  string `json:"product_id"`
	TenantID   string `json:"tenant_id"`
	AgentID    string `json:"agent_id"`
	DeviceName string `json:"device_name,omitempty"`
	Source     string `json:"source,omitempty"`
}

type consumerDeviceEnsureResponse struct {
	DeviceID       string `json:"device_id"`
	UserID         string `json:"user_id"`
	TenantID       string `json:"tenant_id,omitempty"`
	ProductID      string `json:"product_id,omitempty"`
	DeviceCreated  bool   `json:"device_created"`
	BindingCreated bool   `json:"binding_created"`
	Bound          bool   `json:"bound"`
	Source         string `json:"source"`
	TemplateDevice string `json:"template_device_id,omitempty"`
}

// Keep the dev-console names as aliases for its focused tests and callers.
// Both virtual and physical devices now share the same ensure contract.
type consumerDevConsoleDeviceEnsureRequest = consumerDeviceEnsureRequest
type consumerDevConsoleDeviceEnsureResponse = consumerDeviceEnsureResponse

func (s *Server) ensureConsumerDevice(
	ctx context.Context,
	binding config.Binding,
	agentID string,
	deviceName string,
	source string,
	path string,
) (consumerDeviceEnsureResponse, bool, error) {
	baseURL := strings.TrimRight(strings.TrimSpace(s.config.ConsumerServiceURL), "/")
	if baseURL == "" {
		return consumerDeviceEnsureResponse{}, false, nil
	}
	requestPayload := consumerDeviceEnsureRequest{
		DeviceID:   strings.TrimSpace(binding.DeviceID),
		ProductID:  strings.TrimSpace(binding.ProductID),
		TenantID:   strings.TrimSpace(binding.TenantID),
		AgentID:    strings.TrimSpace(agentID),
		DeviceName: strings.TrimSpace(deviceName),
		Source:     strings.TrimSpace(source),
	}
	body, err := json.Marshal(requestPayload)
	if err != nil {
		return consumerDeviceEnsureResponse{}, true, err
	}
	fetchCtx, cancel := context.WithTimeout(ctx, consumerDeviceEnsureTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(fetchCtx, http.MethodPost, baseURL+path, bytes.NewReader(body))
	if err != nil {
		return consumerDeviceEnsureResponse{}, true, err
	}
	request.Header.Set("Content-Type", "application/json")
	if token := strings.TrimSpace(s.config.InternalToken); token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return consumerDeviceEnsureResponse{}, true, err
	}
	defer response.Body.Close()
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		message, _ := io.ReadAll(io.LimitReader(response.Body, 8<<10))
		return consumerDeviceEnsureResponse{}, true, fmt.Errorf("consumer device ensure status %d: %s", response.StatusCode, strings.TrimSpace(string(message)))
	}
	var payload consumerDeviceEnsureResponse
	if err := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&payload); err != nil {
		return consumerDeviceEnsureResponse{}, true, err
	}
	if !payload.Bound {
		return consumerDeviceEnsureResponse{}, true, fmt.Errorf("consumer device ensure returned unbound device %q", payload.DeviceID)
	}
	return payload, true, nil
}

func (s *Server) ensureConsumerDevConsoleDevice(ctx context.Context, identity devConsoleIdentity) (consumerDeviceEnsureResponse, bool, error) {
	return s.ensureConsumerDevice(
		ctx,
		identity.Binding,
		identity.AgentID,
		identity.Binding.DeviceID,
		"dev-console",
		"/internal/gateway/v1/dev-console/devices",
	)
}

func (s *Server) autoBindConsumerDevice(ctx context.Context, binding config.Binding) {
	if !s.config.AutoBindConsumerDevice {
		return
	}
	response, configured, err := s.ensureConsumerDevice(
		ctx,
		binding,
		s.config.AgentRuntime.AgentID,
		binding.DeviceID,
		"device-auth",
		"/internal/gateway/v1/devices/ensure-binding",
	)
	if !configured {
		s.warn(ctx, "device_gateway.consumer_device.auto_bind_skipped", "", map[string]any{
			"reason":    "consumer_service_url_missing",
			"device_id": binding.DeviceID,
		})
		return
	}
	if err != nil {
		s.warn(ctx, "device_gateway.consumer_device.auto_bind_failed", "", map[string]any{
			"device_id": binding.DeviceID,
			"error":     err.Error(),
		})
		return
	}
	s.log(ctx, "device_gateway.consumer_device.auto_bound", "", map[string]any{
		"device_id":       response.DeviceID,
		"user_id":         response.UserID,
		"binding_created": response.BindingCreated,
		"source":          response.Source,
	})
}
