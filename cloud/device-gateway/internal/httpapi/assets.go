package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"device-gateway/internal/robot"
)

const maxDeviceAssetUploadBytes = 8 << 20

// AssetUpload is the media supplied by the robot in the multipart file field.
// The interface deliberately keeps the transport contract out of the HTTP
// handler so the eventual internal asset service client is easy to substitute.
type AssetUpload struct {
	DeviceID     string
	Filename     string
	ContentType  string
	Contents     []byte
	ImageID      string
	SessionID    string
	RunID        string
	TurnID       string
	ClientTurnID string
	ActionID     string
	CallID       string
	CapturedAt   time.Time
}

// AssetUploader persists an uploaded asset and returns its externally usable
// URL.
type AssetUploader interface {
	Upload(context.Context, AssetUpload) (string, error)
}

type assetUploaderFunc func(context.Context, AssetUpload) (string, error)

func (f assetUploaderFunc) Upload(ctx context.Context, asset AssetUpload) (string, error) {
	return f(ctx, asset)
}

type agentServiceImageUploadResponse struct {
	URL string `json:"url"`
}

const maxAgentServiceImageResponseBytes = 64 << 10

// UploadDeviceImage sends a device-uploaded media asset to agent-service's
// gateway-only media API and returns the signed object URL that it provides.
// Existing firmware uploads photos through this path; voiceprint enrollment also
// uses it for short WAV captures.
func (s *Server) UploadDeviceImage(ctx context.Context, asset AssetUpload) (string, error) {
	if s == nil {
		return "", errors.New("device gateway server is nil")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if len(asset.Contents) == 0 {
		return "", errors.New("asset contents are required")
	}
	baseURL := strings.TrimRight(strings.TrimSpace(s.config.AgentRuntime.ManagementURL), "/")
	deviceID := strings.TrimSpace(asset.DeviceID)
	if deviceID == "" {
		// Legacy internal callers predate token-derived device identity. Normal
		// firmware uploads always set this from the authenticated token.
		deviceID = strings.TrimSpace(s.config.Binding.DeviceID)
	}
	if baseURL == "" || deviceID == "" {
		return "", errors.New("agent service URL and device ID are required")
	}

	contentType := strings.TrimSpace(asset.ContentType)
	if contentType == "" {
		contentType = mime.TypeByExtension(path.Ext(asset.Filename))
	}
	if contentType == "" {
		contentType = http.DetectContentType(asset.Contents)
	}
	filename := strings.TrimSpace(asset.Filename)
	if filename == "" {
		filename = defaultDeviceAssetFilename(contentType)
	}
	isAudio := isDeviceAudioAsset(contentType, filename)
	uploadField := "image"
	endpointPath := "/images"
	if isAudio {
		uploadField = "file"
		endpointPath = "/assets"
	}

	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	if imageID := strings.TrimSpace(asset.ImageID); imageID != "" {
		if err := form.WriteField("image_id", imageID); err != nil {
			return "", fmt.Errorf("write image ID: %w", err)
		}
	}
	if sessionID := strings.TrimSpace(asset.SessionID); sessionID != "" {
		if err := form.WriteField("session_id", sessionID); err != nil {
			return "", fmt.Errorf("write image session ID: %w", err)
		}
	}
	for name, value := range map[string]string{
		"run_id": asset.RunID, "turn_id": asset.TurnID, "client_turn_id": asset.ClientTurnID,
		"action_id": asset.ActionID, "call_id": asset.CallID,
	} {
		if value = strings.TrimSpace(value); value != "" {
			if err := form.WriteField(name, value); err != nil {
				return "", fmt.Errorf("write image %s: %w", name, err)
			}
		}
	}
	if !asset.CapturedAt.IsZero() {
		if err := form.WriteField("captured_at", asset.CapturedAt.UTC().Format(time.RFC3339Nano)); err != nil {
			return "", fmt.Errorf("write image captured_at: %w", err)
		}
	}
	if err := form.WriteField("content_type", contentType); err != nil {
		return "", fmt.Errorf("write image content type: %w", err)
	}
	part, err := form.CreateFormFile(uploadField, filename)
	if err != nil {
		return "", fmt.Errorf("create asset multipart field: %w", err)
	}
	if _, err := part.Write(asset.Contents); err != nil {
		return "", fmt.Errorf("write asset multipart field: %w", err)
	}
	if err := form.Close(); err != nil {
		return "", fmt.Errorf("finish asset multipart request: %w", err)
	}

	endpoint := baseURL + "/internal/gateway/v1/devices/" + url.PathEscape(deviceID) + endpointPath
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, &body)
	if err != nil {
		return "", fmt.Errorf("build agent service asset request: %w", err)
	}
	request.Header.Set("Content-Type", form.FormDataContentType())
	if token := strings.TrimSpace(s.config.InternalToken); token != "" {
		request.Header.Set("X-Gateway-Media-Token", token)
	}
	client := &http.Client{Timeout: s.config.AgentRuntime.DialTimeout}
	if client.Timeout <= 0 {
		client.Timeout = 5 * time.Second
	}
	response, err := client.Do(request)
	if err != nil {
		return "", fmt.Errorf("upload asset to agent service: %w", err)
	}
	defer response.Body.Close()
	responseBody, err := io.ReadAll(io.LimitReader(response.Body, maxAgentServiceImageResponseBytes+1))
	if err != nil {
		return "", fmt.Errorf("read agent service asset response: %w", err)
	}
	if len(responseBody) > maxAgentServiceImageResponseBytes {
		return "", errors.New("agent service asset response exceeds limit")
	}
	if response.StatusCode != http.StatusCreated {
		return "", fmt.Errorf("agent service asset upload returned HTTP %d", response.StatusCode)
	}
	var payload agentServiceImageUploadResponse
	if err := json.Unmarshal(responseBody, &payload); err != nil {
		return "", fmt.Errorf("decode agent service asset response: %w", err)
	}
	if strings.TrimSpace(payload.URL) == "" {
		return "", errors.New("agent service asset response has no URL")
	}
	return payload.URL, nil
}

func isDeviceAudioAsset(contentType, filename string) bool {
	contentType = strings.ToLower(strings.TrimSpace(strings.Split(contentType, ";")[0]))
	if contentType == "audio/wav" || contentType == "audio/wave" || contentType == "audio/x-wav" || contentType == "audio/vnd.wave" {
		return true
	}
	return strings.EqualFold(path.Ext(strings.TrimSpace(filename)), ".wav")
}

func defaultDeviceAssetFilename(contentType string) string {
	if isDeviceAudioAsset(contentType, "") {
		return "voiceprint.wav"
	}
	return "photo.jpg"
}

func deviceAssetMultipartDiagnostics(r *http.Request) map[string]any {
	fields := map[string]any{
		"content_length":             r.ContentLength,
		"content_type_present":       strings.TrimSpace(r.Header.Get("Content-Type")) != "",
		"multipart_boundary_present": false,
		"multipart_boundary_length":  0,
	}

	mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil {
		fields["content_type_parse_error_class"] = fmt.Sprintf("%T", err)
		return fields
	}
	fields["media_type"] = mediaType
	if boundary := params["boundary"]; boundary != "" {
		fields["multipart_boundary_present"] = true
		fields["multipart_boundary_length"] = len(boundary)
	}
	return fields
}

func deviceAssetFormFileErrorCategory(r *http.Request, err error) string {
	mediaType, params, parseErr := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if parseErr != nil {
		return "invalid_content_type"
	}
	if !strings.EqualFold(mediaType, "multipart/form-data") {
		return "not_multipart"
	}
	if strings.TrimSpace(params["boundary"]) == "" {
		return "missing_boundary"
	}
	if errors.Is(err, http.ErrMissingFile) {
		return "missing_file_field"
	}
	var maxBytesError *http.MaxBytesError
	if errors.As(err, &maxBytesError) || errors.Is(err, multipart.ErrMessageTooLarge) {
		return "request_too_large"
	}
	if errors.Is(err, io.ErrUnexpectedEOF) {
		return "unexpected_eof"
	}
	if errors.Is(err, io.EOF) {
		return "empty_or_truncated_body"
	}
	return "malformed_multipart"
}

func deviceAssetReadErrorCategory(err error, bytesRead int) string {
	if err == nil && bytesRead == 0 {
		return "empty_file"
	}
	var maxBytesError *http.MaxBytesError
	if errors.As(err, &maxBytesError) || errors.Is(err, multipart.ErrMessageTooLarge) {
		return "request_too_large"
	}
	if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
		return "truncated_file"
	}
	return "file_read_failed"
}

// handleDeviceAssetUpload implements the firmware's existing upload contract:
// POST /v1/device/assets, multipart/form-data field "file", and a bearer
// token. The successful JSON shape intentionally matches api.listenai.com.
func (s *Server) handleDeviceAssetUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method_not_allowed"})
		return
	}
	payload, ok := s.authorizeRobotRequest(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"statusCode": 1, "message": "invalid_token"})
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxDeviceAssetUploadBytes)
	file, header, err := r.FormFile("file")
	if err != nil {
		fields := deviceAssetMultipartDiagnostics(r)
		fields["stage"] = "form_file"
		fields["expected_file_field"] = "file"
		fields["error_class"] = fmt.Sprintf("%T", err)
		fields["error_category"] = deviceAssetFormFileErrorCategory(r, err)
		fields["device_id"] = payload.DeviceID
		s.warn(r.Context(), "device_gateway.asset_upload.invalid_file", "", fields)
		writeJSON(w, http.StatusBadRequest, map[string]any{"statusCode": 1, "message": "invalid_file"})
		return
	}
	defer file.Close()

	contents, err := io.ReadAll(file)
	if err != nil || len(contents) == 0 {
		fields := deviceAssetMultipartDiagnostics(r)
		fields["stage"] = "read_file"
		fields["error_category"] = deviceAssetReadErrorCategory(err, len(contents))
		fields["bytes_read"] = len(contents)
		fields["declared_file_size"] = header.Size
		fields["device_id"] = payload.DeviceID
		if err != nil {
			fields["error_class"] = fmt.Sprintf("%T", err)
		}
		s.warn(r.Context(), "device_gateway.asset_upload.invalid_file", "", fields)
		writeJSON(w, http.StatusBadRequest, map[string]any{"statusCode": 1, "message": "invalid_file"})
		return
	}

	contentType := header.Header.Get("Content-Type")
	if contentType == "" {
		contentType = mime.TypeByExtension(path.Ext(header.Filename))
	}
	upload := AssetUpload{
		DeviceID: payload.DeviceID, Filename: header.Filename, ContentType: contentType, Contents: contents,
	}
	associationSource := "not_applicable"
	if !isDeviceAudioAsset(contentType, header.Filename) {
		associationSource = "unassociated_upload"
		if capture, found := s.photoCapture(payload.DeviceID); found {
			upload.SessionID, upload.RunID, upload.TurnID = capture.SessionID, capture.RunID, capture.TurnID
			upload.ClientTurnID, upload.ActionID, upload.CallID = capture.ClientTurnID, capture.ActionID, capture.CallID
			upload.CapturedAt = capture.CapturedAt
			associationSource = "active_photo_tool"
		}
	}
	url, err := s.assets.Upload(r.Context(), upload)
	if err != nil || strings.TrimSpace(url) == "" {
		fields := map[string]any{
			"error":        assetUploadError(err),
			"filename":     header.Filename,
			"content_type": contentType,
			"bytes":        len(contents),
		}
		if err != nil {
			// UploadDeviceImage returns sanitized errors (network cause or HTTP
			// status only); retain that detail in the gateway log without
			// exposing it to the device or recording a signed object URL.
			fields["detail"] = err.Error()
		}
		s.logger.Error("device_gateway.asset_upload.failed", fields)
		writeJSON(w, http.StatusBadGateway, map[string]any{"statusCode": 1, "message": "asset_upload_failed"})
		return
	}
	if upload.ActionID != "" {
		s.completePhotoCapture(payload.DeviceID, upload.ActionID)
	}

	s.log(r.Context(), "device_gateway.asset_upload.completed", "", map[string]any{
		"filename": header.Filename, "content_type": contentType, "bytes": len(contents),
		"association_source": associationSource, "session_id": upload.SessionID, "run_id": upload.RunID,
		"turn_id": upload.TurnID, "client_turn_id": upload.ClientTurnID, "action_id": upload.ActionID,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"statusCode": 0,
		"data":       map[string]string{"url": url},
	})
}

func (s *Server) authorizeRobotRequest(r *http.Request) (robot.TokenPayload, bool) {
	token := robot.BearerToken(r.Header.Get("Authorization"))
	payload, err := robot.VerifyToken(s.config.TokenSigningKey, token, time.Now().UTC())
	if errors.Is(err, robot.ErrTokenExpired) && s.config.AcceptExpiredRobotTokens {
		acceptedPayload, acceptedErr := robot.VerifyTokenAllowExpired(s.config.TokenSigningKey, token, time.Now().UTC())
		if acceptedErr == nil {
			payload = acceptedPayload
			err = nil
			s.warn(r.Context(), "device_gateway.robot_request.expired_token_accepted", "", map[string]any{
				"http_path":          r.URL.Path,
				"remote_addr":        r.RemoteAddr,
				"token_expires_unix": acceptedPayload.ExpiresAt,
			})
		} else {
			err = acceptedErr
		}
	}
	if err != nil {
		return robot.TokenPayload{}, false
	}
	return payload, true
}

func assetUploadError(err error) string {
	if err == nil {
		return "empty_asset_url"
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return "request_context_cancelled"
	}
	return "internal_asset_service_error"
}
