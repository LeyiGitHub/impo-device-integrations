package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
)

var ErrImageUploadUnavailable = errors.New("agent image upload is not configured")

type DeviceImageUpload struct {
	DeviceID    string
	SessionID   string
	TraceID     string
	ImageID     string
	Filename    string
	ContentType string
	Data        []byte
}

type DeviceImageUploadResult struct {
	ImageID     string `json:"image_id"`
	DeviceID    string `json:"device_id"`
	ObjectKey   string `json:"object_key"`
	URL         string `json:"url"`
	ContentType string `json:"content_type"`
	SizeBytes   int64  `json:"size_bytes"`
	CreatedAt   string `json:"created_at"`
	Source      string `json:"source"`
}

// UploadDeviceImageWithMetadata uploads an image through the legacy configured
// agent-service endpoint and returns the complete persistence metadata.
// Firmware asset uploads use UploadDeviceImage instead.
func (s *Server) UploadDeviceImageWithMetadata(ctx context.Context, upload DeviceImageUpload) (DeviceImageUploadResult, error) {
	if s == nil {
		return DeviceImageUploadResult{}, ErrImageUploadUnavailable
	}
	baseURL := strings.TrimRight(strings.TrimSpace(s.config.AgentServiceURL), "/")
	deviceID := strings.TrimSpace(upload.DeviceID)
	if deviceID == "" {
		deviceID = strings.TrimSpace(s.config.Binding.DeviceID)
	}
	if baseURL == "" || deviceID == "" || len(upload.Data) == 0 {
		return DeviceImageUploadResult{}, ErrImageUploadUnavailable
	}

	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if upload.ImageID != "" {
		_ = writer.WriteField("image_id", upload.ImageID)
	}
	if upload.SessionID != "" {
		_ = writer.WriteField("session_id", upload.SessionID)
	}
	if upload.ContentType != "" {
		_ = writer.WriteField("content_type", upload.ContentType)
	}
	filename := strings.TrimSpace(upload.Filename)
	if filename == "" {
		filename = "device-image"
	}
	part, err := writer.CreateFormFile("image", filename)
	if err != nil {
		return DeviceImageUploadResult{}, err
	}
	if _, err := part.Write(upload.Data); err != nil {
		return DeviceImageUploadResult{}, err
	}
	if err := writer.Close(); err != nil {
		return DeviceImageUploadResult{}, err
	}

	target := baseURL + "/internal/gateway/v1/devices/" + url.PathEscape(deviceID) + "/images"
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body.Bytes()))
	if err != nil {
		return DeviceImageUploadResult{}, err
	}
	request.Header.Set("Content-Type", writer.FormDataContentType())
	if upload.TraceID != "" {
		request.Header.Set("X-Trace-ID", upload.TraceID)
	}

	response, err := http.DefaultClient.Do(request)
	if err != nil {
		s.warn(ctx, "device_gateway.image_upload.submit_failed", upload.SessionID, map[string]any{
			"trace_id":     upload.TraceID,
			"image_id":     upload.ImageID,
			"content_type": upload.ContentType,
			"size_bytes":   len(upload.Data),
			"error":        err.Error(),
		})
		return DeviceImageUploadResult{}, err
	}
	defer response.Body.Close()
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		message, _ := io.ReadAll(io.LimitReader(response.Body, 64<<10))
		s.warn(ctx, "device_gateway.image_upload.rejected", upload.SessionID, map[string]any{
			"trace_id":     upload.TraceID,
			"image_id":     upload.ImageID,
			"content_type": upload.ContentType,
			"size_bytes":   len(upload.Data),
			"status":       response.StatusCode,
		})
		return DeviceImageUploadResult{}, fmt.Errorf("agent image upload rejected with HTTP %d: %s", response.StatusCode, strings.TrimSpace(string(message)))
	}
	var result DeviceImageUploadResult
	decoder := json.NewDecoder(io.LimitReader(response.Body, 128<<10))
	if err := decoder.Decode(&result); err != nil {
		return DeviceImageUploadResult{}, fmt.Errorf("decode agent image upload response: %w", err)
	}
	if result.URL == "" || result.ObjectKey == "" {
		return DeviceImageUploadResult{}, errors.New("agent image upload response is incomplete")
	}
	s.trace(ctx, "device_gateway.image_upload.submitted", upload.SessionID, map[string]any{
		"trace_id":     upload.TraceID,
		"image_id":     result.ImageID,
		"object_key":   result.ObjectKey,
		"content_type": result.ContentType,
		"size_bytes":   result.SizeBytes,
	})
	return result, nil
}
