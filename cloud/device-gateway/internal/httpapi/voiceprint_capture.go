package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"device-gateway/internal/config"
)

const (
	defaultVoiceprintCaptureDurationMS = 5000
	minVoiceprintCaptureDurationMS     = 1000
	maxVoiceprintCaptureDurationMS     = 15000
	voiceprintCaptureTimeout           = 30 * time.Second
)

var errInvalidVoiceprintCaptureResult = errors.New("device voiceprint capture did not return audio")

type voiceprintCaptureRequest struct {
	CaptureID  string `json:"capture_id,omitempty"`
	OwnerLabel string `json:"owner_label,omitempty"`
	DurationMS int    `json:"duration_ms,omitempty"`
}

type voiceprintCaptureResponse struct {
	CaptureID   string `json:"capture_id"`
	DeviceID    string `json:"device_id"`
	Status      string `json:"status"`
	AudioURL    string `json:"audio_url,omitempty"`
	AudioBase64 string `json:"audio_base64,omitempty"`
	ContentType string `json:"content_type,omitempty"`
	Message     string `json:"message,omitempty"`
	StartedAt   string `json:"started_at"`
	CompletedAt string `json:"completed_at,omitempty"`
	Source      string `json:"source"`
}

func (s *Server) handleVoiceprintCapture(w http.ResponseWriter, r *http.Request) {
	deviceID := strings.TrimSpace(r.PathValue("deviceId"))
	session := s.latestSessionForDevice(deviceID)
	if deviceID == "" || session == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "device_not_found", "message": "device is not managed by this gateway"})
		return
	}

	var request voiceprintCaptureRequest
	if r.Body != nil && r.ContentLength != 0 {
		defer r.Body.Close()
		decoder := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&request); err != nil && !errors.Is(err, io.EOF) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_json", "message": "voiceprint capture request is invalid"})
			return
		}
	}

	captureID := strings.TrimSpace(request.CaptureID)
	if captureID == "" {
		captureID = newID("voiceprint_capture")
	}
	durationMS := request.DurationMS
	if durationMS <= 0 {
		durationMS = defaultVoiceprintCaptureDurationMS
	}
	if durationMS < minVoiceprintCaptureDurationMS || durationMS > maxVoiceprintCaptureDurationMS {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_duration", "message": "voiceprint capture duration is out of range"})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), voiceprintCaptureTimeout)
	defer cancel()
	result, err := s.captureOwnerAudio(ctx, session, captureID, request.OwnerLabel, durationMS)
	if err != nil {
		s.writeVoiceprintCaptureError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

// captureOwnerAudio is the single device-MCP implementation shared by manual
// management capture and automatic first-wake enrollment.
func (s *Server) captureOwnerAudio(
	ctx context.Context,
	session *Session,
	captureID string,
	ownerLabel string,
	durationMS int,
) (voiceprintCaptureResponse, error) {
	if s == nil || session == nil || strings.TrimSpace(session.DeviceID) == "" {
		return voiceprintCaptureResponse{}, ErrMCPDeviceNotOnline
	}
	deviceID := strings.TrimSpace(session.DeviceID)
	captureID = strings.TrimSpace(captureID)
	if captureID == "" {
		captureID = newID("voiceprint_capture")
	}
	if durationMS < minVoiceprintCaptureDurationMS || durationMS > maxVoiceprintCaptureDurationMS {
		return voiceprintCaptureResponse{}, ErrMCPInvalidRequest
	}
	startedAt := time.Now().UTC()
	s.trace(ctx, "device_gateway.voiceprint_capture.started", session.ID, map[string]any{
		"capture_id": captureID, "requested_duration_ms": durationMS,
	})
	capability, err := s.MCPCapabilities(ctx, MCPCapabilityRequest{
		ProductID: session.ProductID,
		DeviceID:  deviceID,
	})
	if err != nil {
		s.warn(ctx, "device_gateway.voiceprint_capture.capability_failed", session.ID, map[string]any{
			"capture_id":  captureID,
			"duration_ms": time.Since(startedAt).Milliseconds(),
			"error":       err.Error(),
		})
		return voiceprintCaptureResponse{}, err
	}

	toolName := strings.TrimSpace(s.config.VoiceprintCaptureTool)
	if toolName == "" {
		toolName = config.DefaultVoiceprintCaptureTool
	}
	result, err := s.ExecuteMCPTool(ctx, MCPToolRequest{
		ProductID:      session.ProductID,
		DeviceID:       deviceID,
		SessionID:      capability.SessionID,
		CatalogVersion: capability.CatalogVersion,
		ActionID:       captureID,
		ToolName:       toolName,
		Arguments: map[string]any{
			"capture_id":        captureID,
			"owner_label":       strings.TrimSpace(ownerLabel),
			"duration_ms":       durationMS,
			"format":            "wav",
			"sample_rate":       16000,
			"sample_width_bits": 16,
			"channels":          1,
		},
	})
	if err != nil {
		s.warn(ctx, "device_gateway.voiceprint_capture.tool_failed", capability.SessionID, map[string]any{
			"capture_id":  captureID,
			"tool_name":   toolName,
			"duration_ms": time.Since(startedAt).Milliseconds(),
			"error":       err.Error(),
		})
		return voiceprintCaptureResponse{}, err
	}
	payload := extractVoiceprintCapturePayload(result.Result)
	audioURL := stringFromVoiceprintPayload(payload, "audio_url", "audioUrl", "url")
	audioBase64 := stringFromVoiceprintPayload(payload, "audio_base64", "audioBase64", "base64")
	contentType := firstNonEmpty(
		stringFromVoiceprintPayload(payload, "content_type", "contentType", "mime_type", "mimeType"),
		"audio/wav",
	)
	deviceMessage := stringFromVoiceprintPayload(payload, "message", "error", "reason")
	if audioURL == "" && audioBase64 == "" {
		responseMessage := firstNonEmpty(deviceMessage, "device voiceprint capture did not return audio")
		s.warn(ctx, "device_gateway.voiceprint_capture.invalid_result", capability.SessionID, map[string]any{
			"capture_id":     captureID,
			"tool_name":      toolName,
			"duration_ms":    time.Since(startedAt).Milliseconds(),
			"content_type":   contentType,
			"device_message": deviceMessage,
		})
		return voiceprintCaptureResponse{}, fmt.Errorf("%w: %s", errInvalidVoiceprintCaptureResult, responseMessage)
	}

	completedAt := time.Now().UTC()
	s.trace(ctx, "device_gateway.voiceprint_capture.completed", capability.SessionID, map[string]any{
		"capture_id":       captureID,
		"tool_name":        toolName,
		"duration_ms":      completedAt.Sub(startedAt).Milliseconds(),
		"content_type":     contentType,
		"has_audio_url":    audioURL != "",
		"has_inline_audio": audioBase64 != "",
		"requested_ms":     durationMS,
		"catalog_version":  capability.CatalogVersion,
	})
	return voiceprintCaptureResponse{
		CaptureID: captureID, DeviceID: deviceID, Status: "succeeded", AudioURL: audioURL, AudioBase64: audioBase64,
		ContentType: contentType, StartedAt: startedAt.Format(time.RFC3339Nano), CompletedAt: completedAt.Format(time.RFC3339Nano), Source: "device-gateway",
	}, nil
}

func (s *Server) writeVoiceprintCaptureError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrMCPDeviceNotOnline):
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "device_offline", "message": "device is not online"})
	case errors.Is(err, ErrMCPNotSupported), errors.Is(err, ErrMCPToolNotFound):
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "capture_tool_unavailable", "message": "device does not expose voiceprint capture capability"})
	case errors.Is(err, ErrMCPSessionMismatch), errors.Is(err, ErrMCPCatalogMismatch), errors.Is(err, ErrMCPActionInProgress):
		writeJSON(w, http.StatusConflict, map[string]any{"error": "capture_conflict", "message": "device capture capability changed or is busy"})
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		writeJSON(w, http.StatusGatewayTimeout, map[string]any{"error": "capture_timeout", "message": "device voiceprint capture timed out"})
	case errors.Is(err, ErrMCPInvalidRequest), errors.Is(err, ErrMCPInvalidToolReply):
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "invalid_capture_request", "message": "device voiceprint capture request is invalid"})
	case errors.Is(err, errInvalidVoiceprintCaptureResult):
		message := strings.TrimSpace(strings.TrimPrefix(err.Error(), errInvalidVoiceprintCaptureResult.Error()+":"))
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "invalid_capture_result", "message": message})
	default:
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "capture_failed", "message": "device voiceprint capture failed"})
	}
}

func extractVoiceprintCapturePayload(result map[string]any) map[string]any {
	payload := unwrapMCPResult(result)
	if payload == nil {
		return nil
	}
	if content, found := payload["content"]; found {
		if decoded := decodeVoiceprintCaptureContent(content); decoded != nil {
			return decoded
		}
	}
	return payload
}

func decodeVoiceprintCaptureContent(content any) map[string]any {
	switch value := content.(type) {
	case string:
		return decodeVoiceprintCaptureJSON(value)
	case []any:
		for _, entry := range value {
			item, ok := entry.(map[string]any)
			if !ok {
				continue
			}
			if decoded := decodeVoiceprintCaptureJSON(stringFromVoiceprintPayload(item, "text")); decoded != nil {
				return decoded
			}
		}
	}
	return nil
}

func decodeVoiceprintCaptureJSON(value string) map[string]any {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(value), &decoded); err != nil || decoded == nil {
		return nil
	}
	return decoded
}

func stringFromVoiceprintPayload(payload map[string]any, keys ...string) string {
	for _, key := range keys {
		value, found := payload[key]
		if !found {
			continue
		}
		if text, ok := value.(string); ok {
			if trimmed := strings.TrimSpace(text); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}
