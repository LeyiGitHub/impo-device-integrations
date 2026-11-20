package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"device-gateway/internal/robot"
)

const (
	itoyPreviewSessionKind  = "browser-itoy-preview"
	itoyPreviewCookieName   = "itoy_preview_session"
	itoyPreviewSessionQuery = "itoy_session_id"
	itoyPreviewBasePath     = "/v1/browser/itoy"
	itoyPreviewWSPath       = itoyPreviewBasePath + "/ws"
	itoyPreviewVoicePath    = itoyPreviewBasePath + "/voice"
)

type itoyPreviewSessionRequest struct {
	TenantID                      string `json:"tenant_id"`
	PreviewProjectID              string `json:"preview_project_id,omitempty"`
	ProductID                     string `json:"product_id"`
	ProductContextRevision        int64  `json:"product_context_revision,omitempty"`
	DeviceID                      string `json:"device_id"`
	AgentID                       string `json:"agent_id"`
	PreviewBindingID              string `json:"preview_binding_id,omitempty"`
	RuntimeBindingRevision        int64  `json:"runtime_binding_revision,omitempty"`
	RuntimeSnapshotHash           string `json:"runtime_snapshot_hash,omitempty"`
	ProductRuntimeContractVersion int64  `json:"product_runtime_contract_version,omitempty"`
	RuntimeMode                   string `json:"runtime_mode,omitempty"`
	ExpectedPersonaRevision       int64  `json:"expected_persona_revision,omitempty"`
	ExpectedPersonaHash           string `json:"expected_persona_hash,omitempty"`
	SessionGeneration             int64  `json:"session_generation,omitempty"`
	CreativeContractMode          string `json:"creative_contract_mode,omitempty"`
	CreativeRevisionID            string `json:"creative_revision_id,omitempty"`
	CreativeManifestHash          string `json:"creative_manifest_hash,omitempty"`
	CreativeRendererMode          string `json:"creative_renderer_mode,omitempty"`
	CreativeManifestSchemaVersion string `json:"creative_manifest_schema_version,omitempty"`
	VoiceID                       string `json:"voice_id,omitempty"`
	DuplexMode                    string `json:"duplex_mode,omitempty"`
}

type itoyPreviewSessionRevokeRequest struct {
	TenantID                      string `json:"tenant_id"`
	PreviewProjectID              string `json:"preview_project_id"`
	VirtualDeviceID               string `json:"virtual_device_id"`
	AgentID                       string `json:"agent_id"`
	ProductID                     string `json:"product_id"`
	ProductContextRevision        int64  `json:"product_context_revision"`
	PreviewBindingID              string `json:"preview_binding_id"`
	RuntimeBindingRevision        int64  `json:"runtime_binding_revision"`
	RuntimeSnapshotHash           string `json:"runtime_snapshot_hash"`
	SessionGeneration             int64  `json:"session_generation"`
	CreativeContractMode          string `json:"creative_contract_mode"`
	CreativeRevisionID            string `json:"creative_revision_id"`
	CreativeManifestHash          string `json:"creative_manifest_hash"`
	CreativeRendererMode          string `json:"creative_renderer_mode"`
	CreativeManifestSchemaVersion string `json:"creative_manifest_schema_version"`
	TokenID                       string `json:"token_id"`
	SessionID                     string `json:"session_id"`
}

func (s *Server) handleIToyPreviewSessionCreate(w http.ResponseWriter, r *http.Request) {
	defer r.Body.Close()
	var request itoyPreviewSessionRequest
	decoder := json.NewDecoder(io.LimitReader(r.Body, 16<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_json"})
		return
	}
	request.TenantID = strings.TrimSpace(request.TenantID)
	request.ProductID = strings.TrimSpace(request.ProductID)
	request.DeviceID = strings.TrimSpace(request.DeviceID)
	request.AgentID = strings.TrimSpace(request.AgentID)
	request.VoiceID = strings.TrimSpace(request.VoiceID)
	request.RuntimeMode = strings.TrimSpace(request.RuntimeMode)
	if !validIToyPreviewIdentity(request.TenantID) || !validIToyPreviewIdentity(request.ProductID) ||
		!validIToyPreviewIdentity(request.DeviceID) || !validIToyPreviewIdentity(request.AgentID) ||
		len(request.VoiceID) > 256 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_itoy_preview_identity"})
		return
	}
	if request.ProductRuntimeContractVersion != 0 {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": "unsupported_product_runtime_contract"})
		return
	}
	now := time.Now().UTC()
	ttl := minDuration(s.config.TokenTTL, 10*time.Minute)
	if ttl <= 0 {
		ttl = 10 * time.Minute
	}
	expiresAt := now.Add(ttl)
	tokenID := newID("itoyws")
	token, err := robot.IssueToken(s.config.TokenSigningKey, robot.TokenPayload{
		TenantID: request.TenantID, ProductID: request.ProductID,
		DeviceID: request.DeviceID, RobotDeviceID: request.DeviceID,
		AgentID: request.AgentID, VoiceID: request.VoiceID,
		SessionKind: itoyPreviewSessionKind, DisableVoiceprint: true,
		IssuedAt: now.Unix(), ExpiresAt: expiresAt.Unix(), TokenID: tokenID,
	})
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "token_issue_failed"})
		return
	}
	response := map[string]any{
		"token": token, "session_id": tokenID, "websocket_path": itoyPreviewWSPath,
		"media_websocket_path": "/v1/media", "transport_mode": "device_gateway_dual_ws",
		"expires_at": expiresAt.Format(time.RFC3339Nano), "expires_in": int64(time.Until(expiresAt).Seconds()),
		"tenant_id": request.TenantID, "preview_project_id": request.PreviewProjectID,
		"virtual_device_id": request.DeviceID, "agent_id": request.AgentID,
		"product_id": request.ProductID, "product_context_revision": request.ProductContextRevision,
		"preview_binding_id":       request.PreviewBindingID,
		"runtime_binding_revision": request.RuntimeBindingRevision,
		"runtime_snapshot_hash":    request.RuntimeSnapshotHash, "runtime_mode": request.RuntimeMode,
		"expected_persona_revision":        request.ExpectedPersonaRevision,
		"expected_persona_hash":            request.ExpectedPersonaHash,
		"session_generation":               request.SessionGeneration,
		"creative_contract_mode":           request.CreativeContractMode,
		"creative_revision_id":             request.CreativeRevisionID,
		"creative_manifest_hash":           request.CreativeManifestHash,
		"creative_renderer_mode":           request.CreativeRendererMode,
		"creative_manifest_schema_version": request.CreativeManifestSchemaVersion,
	}
	writeJSON(w, http.StatusOK, response)
}

func (s *Server) handleIToyPreviewSessionRevoke(w http.ResponseWriter, r *http.Request) {
	defer r.Body.Close()
	var request itoyPreviewSessionRevokeRequest
	decoder := json.NewDecoder(io.LimitReader(r.Body, 16<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_json"})
		return
	}
	tokenAction := strings.TrimSpace(r.PathValue("tokenAction"))
	if !strings.HasSuffix(tokenAction, ":revoke") {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "not_found"})
		return
	}
	tokenID := strings.TrimSpace(strings.TrimSuffix(tokenAction, ":revoke"))
	if tokenID == "" || tokenID != strings.TrimSpace(request.TokenID) || tokenID != strings.TrimSpace(request.SessionID) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_itoy_preview_session_id"})
		return
	}
	s.sessionsMu.RLock()
	var active *Session
	for _, session := range s.sessions {
		if session != nil && session.itoyPreviewSessionID == tokenID {
			active = session
			break
		}
	}
	s.sessionsMu.RUnlock()
	if active != nil {
		active.shutdown()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"revoked": true, "token_id": tokenID, "tenant_id": request.TenantID,
		"agent_id": request.AgentID, "product_id": request.ProductID,
		"product_context_revision":         request.ProductContextRevision,
		"session_generation":               request.SessionGeneration,
		"creative_contract_mode":           request.CreativeContractMode,
		"creative_revision_id":             request.CreativeRevisionID,
		"creative_manifest_hash":           request.CreativeManifestHash,
		"creative_renderer_mode":           request.CreativeRendererMode,
		"creative_manifest_schema_version": request.CreativeManifestSchemaVersion,
	})
}

func (s *Server) withIToyPreviewCookie(w http.ResponseWriter, r *http.Request) (*http.Request, bool) {
	selector := strings.TrimSpace(r.URL.Query().Get(itoyPreviewSessionQuery))
	if selector == "" {
		return r, true
	}
	cookie, err := r.Cookie(itoyPreviewCookieName + "_" + selector)
	if err != nil || strings.TrimSpace(cookie.Value) == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "itoy_preview_session_required"})
		return r, false
	}
	payload, err := robot.VerifyToken(s.config.TokenSigningKey, cookie.Value, time.Now().UTC())
	if err != nil || payload.SessionKind != itoyPreviewSessionKind || payload.TokenID != selector {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_itoy_preview_session"})
		return r, false
	}
	clone := r.Clone(r.Context())
	clone.Header = r.Header.Clone()
	clone.Header.Set("Authorization", "Bearer "+cookie.Value)
	return clone, true
}

func (s *Server) handleIToyPreviewWebSocket(w http.ResponseWriter, r *http.Request) {
	_, token, ok := s.authorizeIToyPreview(w, r)
	if !ok {
		return
	}
	clone := r.Clone(r.Context())
	clone.Header = r.Header.Clone()
	clone.Header.Set("Authorization", "Bearer "+token)
	param := defaultInteractionParam()
	param.PCMStreamPlayback = true
	param.PlaybackFeedback = true
	param.UrgentPlaybackStop = true
	param.UrgentPlaybackDuck = true
	s.handleRobotWebSocket(w, clone, param)
}

func (s *Server) handleIToyPreviewVoiceUpdate(w http.ResponseWriter, r *http.Request) {
	payload, _, ok := s.authorizeIToyPreview(w, r)
	if !ok {
		return
	}
	request, decoded := decodeDevConsoleTTSVoiceUpdate(w, r)
	if !decoded || request.VoiceID == nil {
		return
	}
	voiceID := strings.TrimSpace(*request.VoiceID)
	if len(voiceID) > devConsoleTTSVoiceMaxBytes {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_tts_voice", "message": "TTS 音色 ID 无效"})
		return
	}
	session := s.itoyPreviewSession(payload)
	if session == nil {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "device_offline", "message": "数字形象会话已关闭"})
		return
	}
	if voiceID != "" {
		response, listed := s.listDevConsoleTTSVoices(w, r, session, false)
		if !listed {
			return
		}
		if !devConsoleTTSVoiceSelectable(response.GetVoices(), voiceID) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_tts_voice", "message": "所选 TTS 音色不存在或当前不可用"})
			return
		}
	}
	session.setDevConsoleTTSVoice(voiceID)
	writeJSON(w, http.StatusOK, map[string]any{"voice_id": voiceID, "effective_scope": "gateway_session"})
}

func (s *Server) authorizeIToyPreview(w http.ResponseWriter, r *http.Request) (robot.TokenPayload, string, bool) {
	w.Header().Set("Cache-Control", "no-store")
	cookie, err := r.Cookie(itoyPreviewCookieName)
	if err != nil || strings.TrimSpace(cookie.Value) == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "itoy_preview_session_required"})
		return robot.TokenPayload{}, "", false
	}
	payload, err := robot.VerifyToken(s.config.TokenSigningKey, cookie.Value, time.Now().UTC())
	if err != nil || payload.SessionKind != itoyPreviewSessionKind {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_itoy_preview_session"})
		return robot.TokenPayload{}, "", false
	}
	return payload, cookie.Value, true
}

func (s *Server) itoyPreviewSession(payload robot.TokenPayload) *Session {
	s.sessionsMu.RLock()
	defer s.sessionsMu.RUnlock()
	for _, session := range s.sessions {
		if session.sessionKind == itoyPreviewSessionKind && session.DeviceID == payload.DeviceID && session.AgentID == payload.AgentID {
			return session
		}
	}
	return nil
}

func validIToyPreviewIdentity(value string) bool {
	value = strings.TrimSpace(value)
	if value == "" || len(value) > 128 {
		return false
	}
	for _, character := range value {
		if (character >= 'a' && character <= 'z') || (character >= 'A' && character <= 'Z') ||
			(character >= '0' && character <= '9') || strings.ContainsRune("-_:.", character) {
			continue
		}
		return false
	}
	return true
}
