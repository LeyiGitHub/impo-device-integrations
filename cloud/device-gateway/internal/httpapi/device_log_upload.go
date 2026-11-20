package httpapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	deviceLogUploadToolName     = "ls.built_in.upload_log"
	deviceLogUploadMaxBytes     = 512 << 10
	deviceLogUploadChunkBytes   = 32 << 10
	deviceLogUploadTicketTTL    = 3 * time.Minute
	deviceLogUploadCallTimeout  = 130 * time.Second
	deviceLogUploadTokenBytes   = 32
	deviceLogUploadSLSEvent     = "device_gateway.device_log.chunk"
	deviceLogUploadSummaryEvent = "device_gateway.device_log.uploaded"
)

var (
	errDeviceLogUploadTicketNotFound = errors.New("device log upload ticket not found")
	errDeviceLogUploadTicketUsed     = errors.New("device log upload ticket already used")
)

type deviceLogUploadTicketState uint8

const (
	deviceLogUploadTicketReady deviceLogUploadTicketState = iota
	deviceLogUploadTicketReceiving
	deviceLogUploadTicketConsumed
)

type deviceLogUploadTicket struct {
	UploadID      string
	CommandID     string
	TenantID      string
	ProductID     string
	DeviceID      string
	RobotDeviceID string
	SessionID     string
	ExpiresAt     time.Time
	State         deviceLogUploadTicketState
}

type consumerDeviceLogUploadRequest struct {
	CommandID string `json:"command_id"`
}

type consumerDeviceLogUploadResponse struct {
	UploadID  string         `json:"upload_id"`
	CommandID string         `json:"command_id"`
	DeviceID  string         `json:"device_id"`
	SessionID string         `json:"session_id"`
	Status    string         `json:"status"`
	Result    map[string]any `json:"result,omitempty"`
	SLSEvent  string         `json:"sls_event"`
}

func (s *Server) handleConsumerDeviceLogUpload(w http.ResponseWriter, r *http.Request) {
	deviceID := strings.TrimSpace(r.PathValue("deviceId"))
	if deviceID == "" {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "device_not_found"})
		return
	}

	var request consumerDeviceLogUploadRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_json"})
		return
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_json"})
		return
	}
	request.CommandID = strings.TrimSpace(request.CommandID)
	if request.CommandID == "" || len(request.CommandID) > 160 {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": "invalid_command_id", "message": "command_id is required and must not exceed 160 bytes",
		})
		return
	}

	session := s.latestSessionForDevice(deviceID)
	if session == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "device_offline"})
		return
	}
	if !session.mcpEnabled() {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "mcp_not_supported"})
		return
	}

	ticketToken, uploadURL, ticket, err := s.createDeviceLogUploadTicket(session, request.CommandID, time.Now().UTC())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "upload_ticket_create_failed"})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), deviceLogUploadCallTimeout)
	defer cancel()
	capability, err := s.MCPCapabilities(ctx, MCPCapabilityRequest{
		ProductID: session.ProductID,
		DeviceID:  session.DeviceID,
		SessionID: session.ID,
	})
	if err != nil {
		s.discardDeviceLogUploadTicket(ticketToken)
		writeDeviceLogUploadError(w, err)
		return
	}
	if !capability.hasTool(deviceLogUploadToolName) {
		s.discardDeviceLogUploadTicket(ticketToken)
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "log_upload_not_supported"})
		return
	}

	result, err := s.ExecuteMCPTool(ctx, MCPToolRequest{
		ProductID:      capability.ProductID,
		DeviceID:       capability.DeviceID,
		SessionID:      capability.SessionID,
		CatalogVersion: capability.CatalogVersion,
		ActionID:       request.CommandID,
		ToolName:       deviceLogUploadToolName,
		Arguments:      map[string]any{"upload_url": uploadURL},
	})
	if err != nil {
		// A timed-out caller does not revoke the short-lived upload ticket: the
		// device may already be uploading and must still be able to finish.
		if !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
			s.discardDeviceLogUploadTicket(ticketToken)
		}
		writeDeviceLogUploadError(w, err)
		return
	}

	s.trace(r.Context(), "device_gateway.device_log.request_completed", session.ID, map[string]any{
		"upload_id": ticket.UploadID, "command_id": request.CommandID, "status": result.Status,
	})
	writeJSON(w, http.StatusOK, consumerDeviceLogUploadResponse{
		UploadID: ticket.UploadID, CommandID: request.CommandID, DeviceID: deviceID,
		SessionID: session.ID, Status: result.Status, Result: result.Result, SLSEvent: deviceLogUploadSLSEvent,
	})
}

func writeDeviceLogUploadError(w http.ResponseWriter, err error) {
	status := http.StatusBadGateway
	code := "log_upload_failed"
	switch {
	case errors.Is(err, ErrMCPDeviceNotOnline), errors.Is(err, ErrMCPNotSupported):
		status, code = http.StatusServiceUnavailable, "device_unavailable"
	case errors.Is(err, ErrMCPToolNotFound), errors.Is(err, ErrMCPInvalidRequest):
		status, code = http.StatusBadRequest, "invalid_log_upload_request"
	case errors.Is(err, ErrMCPProductMismatch), errors.Is(err, ErrMCPSessionMismatch),
		errors.Is(err, ErrMCPCatalogMismatch), errors.Is(err, ErrMCPActionInProgress):
		status, code = http.StatusConflict, "log_upload_conflict"
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		status, code = http.StatusGatewayTimeout, "log_upload_timeout"
	}
	writeJSON(w, status, map[string]any{"error": code, "message": err.Error()})
}

func (s *Server) createDeviceLogUploadTicket(session *Session, commandID string, now time.Time) (string, string, deviceLogUploadTicket, error) {
	if session == nil || strings.TrimSpace(session.publicBaseURL) == "" {
		return "", "", deviceLogUploadTicket{}, errors.New("device public base URL is unavailable")
	}
	random := make([]byte, deviceLogUploadTokenBytes)
	if _, err := rand.Read(random); err != nil {
		return "", "", deviceLogUploadTicket{}, err
	}
	token := base64.RawURLEncoding.EncodeToString(random)
	ticket := deviceLogUploadTicket{
		UploadID: newID("device_log"), CommandID: commandID,
		TenantID: session.TenantID, ProductID: session.ProductID, DeviceID: session.DeviceID,
		RobotDeviceID: session.RobotDeviceID, SessionID: session.ID,
		ExpiresAt: now.Add(deviceLogUploadTicketTTL), State: deviceLogUploadTicketReady,
	}

	s.deviceLogUploadsMu.Lock()
	s.cleanupDeviceLogUploadTicketsLocked(now)
	s.deviceLogUploads[token] = &ticket
	s.deviceLogUploadsMu.Unlock()

	uploadURL := strings.TrimRight(session.publicBaseURL, "/") + "/v1/device/log-uploads?ticket=" + token
	return token, uploadURL, ticket, nil
}

func (s *Server) handleDeviceLogUpload(w http.ResponseWriter, r *http.Request) {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || !strings.EqualFold(mediaType, "text/plain") {
		writeJSON(w, http.StatusUnsupportedMediaType, map[string]any{"error": "text_plain_required"})
		return
	}

	token := strings.TrimSpace(r.URL.Query().Get("ticket"))
	ticket, err := s.beginDeviceLogUpload(token, time.Now().UTC())
	if err != nil {
		status := http.StatusNotFound
		if errors.Is(err, errDeviceLogUploadTicketUsed) {
			status = http.StatusConflict
		}
		writeJSON(w, status, map[string]any{"error": "invalid_or_used_upload_ticket"})
		return
	}
	consumed := false
	defer func() { s.finishDeviceLogUpload(token, consumed) }()

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, deviceLogUploadMaxBytes+1))
	if err != nil || len(body) > deviceLogUploadMaxBytes {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"error": "device_log_too_large"})
		return
	}
	if len(body) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "device_log_empty"})
		return
	}
	if !utf8.Valid(body) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "device_log_invalid_utf8"})
		return
	}

	// Firmware logs the incoming MCP frame before taking its upload snapshot,
	// so the one-time ticket may appear inside the uploaded text itself. The
	// ticket is already locked against reuse, but redact it before stdout/Logtail
	// persistence so credentials never remain in SLS.
	storedBody := bytes.ReplaceAll(body, []byte(token), []byte("[redacted-upload-ticket]"))
	digest := sha256.Sum256(storedBody)
	digestText := hex.EncodeToString(digest[:])
	chunks := splitDeviceLogUTF8(storedBody, deviceLogUploadChunkBytes)
	for index, chunk := range chunks {
		s.logger.InfoContext(r.Context(), deviceLogUploadSLSEvent, map[string]any{
			"tenant_id": ticket.TenantID, "product_id": ticket.ProductID,
			"device_id": ticket.DeviceID, "robot_device_id": ticket.RobotDeviceID,
			"session_id": ticket.SessionID, "upload_id": ticket.UploadID, "command_id": ticket.CommandID,
			"chunk_index": index, "chunk_count": len(chunks), "chunk_bytes": len(chunk),
			"log_sha256": digestText, "device_log_text": string(chunk),
		})
	}
	s.logger.InfoContext(r.Context(), deviceLogUploadSummaryEvent, map[string]any{
		"tenant_id": ticket.TenantID, "product_id": ticket.ProductID,
		"device_id": ticket.DeviceID, "robot_device_id": ticket.RobotDeviceID,
		"session_id": ticket.SessionID, "upload_id": ticket.UploadID, "command_id": ticket.CommandID,
		"received_log_bytes": len(body), "stored_log_bytes": len(storedBody),
		"chunk_count": len(chunks), "log_sha256": digestText,
	})
	consumed = true
	w.WriteHeader(http.StatusNoContent)
}

func splitDeviceLogUTF8(data []byte, maxBytes int) [][]byte {
	if len(data) == 0 || maxBytes <= 0 {
		return nil
	}
	chunks := make([][]byte, 0, (len(data)+maxBytes-1)/maxBytes)
	for offset := 0; offset < len(data); {
		end := offset + maxBytes
		if end >= len(data) {
			end = len(data)
		} else {
			for end > offset && !utf8.RuneStart(data[end]) {
				end--
			}
		}
		chunks = append(chunks, data[offset:end])
		offset = end
	}
	return chunks
}

func (s *Server) beginDeviceLogUpload(token string, now time.Time) (deviceLogUploadTicket, error) {
	if token == "" {
		return deviceLogUploadTicket{}, errDeviceLogUploadTicketNotFound
	}
	s.deviceLogUploadsMu.Lock()
	defer s.deviceLogUploadsMu.Unlock()
	s.cleanupDeviceLogUploadTicketsLocked(now)
	ticket := s.deviceLogUploads[token]
	if ticket == nil {
		return deviceLogUploadTicket{}, errDeviceLogUploadTicketNotFound
	}
	if ticket.State != deviceLogUploadTicketReady {
		return deviceLogUploadTicket{}, errDeviceLogUploadTicketUsed
	}
	ticket.State = deviceLogUploadTicketReceiving
	return *ticket, nil
}

func (s *Server) finishDeviceLogUpload(token string, consumed bool) {
	s.deviceLogUploadsMu.Lock()
	defer s.deviceLogUploadsMu.Unlock()
	if ticket := s.deviceLogUploads[token]; ticket != nil && ticket.State == deviceLogUploadTicketReceiving {
		if consumed {
			ticket.State = deviceLogUploadTicketConsumed
		} else {
			ticket.State = deviceLogUploadTicketReady
		}
	}
}

func (s *Server) discardDeviceLogUploadTicket(token string) {
	s.deviceLogUploadsMu.Lock()
	delete(s.deviceLogUploads, token)
	s.deviceLogUploadsMu.Unlock()
}

func (s *Server) cleanupDeviceLogUploadTicketsLocked(now time.Time) {
	for token, ticket := range s.deviceLogUploads {
		if ticket == nil || !now.Before(ticket.ExpiresAt) {
			delete(s.deviceLogUploads, token)
		}
	}
}
