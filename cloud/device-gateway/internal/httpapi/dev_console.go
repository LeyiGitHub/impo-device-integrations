package httpapi

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"device-gateway/internal/config"
	"device-gateway/internal/robot"
	"device-gateway/internal/twin"
)

const (
	devConsoleBasePath           = "/debug/device"
	devConsoleSessionRefreshPath = devConsoleBasePath + "/api/session/refresh"
	devConsoleCookieName         = "device_gateway_dev_console"
	devConsoleSessionHeader      = "X-Device-Gateway-Dev-Session"
	devConsoleSessionQuery       = "console_session_id"
	devConsoleSessionIDMaxBytes  = 128
	devConsoleIdentityMaxBytes   = 128
	devConsoleDeviceID           = "device-001"
	devConsoleProductID          = "browser-device"
	devConsoleVoiceprintMode     = "voiceprint"
	devConsoleASROnlyMode        = "asr_only"
)

type devConsoleSessionCreateRequest struct {
	DeviceID       string `json:"device_id"`
	ProductID      string `json:"product_id"`
	AgentID        string `json:"agent_id"`
	VoiceprintMode string `json:"voiceprint_mode"`
}

type devConsoleIdentity struct {
	Binding        config.Binding
	AgentID        string
	VoiceprintMode string
}

//go:embed devconsole_dist
var devConsoleAssets embed.FS

func (s *Server) registerDevConsole(mux *http.ServeMux) {
	if s == nil || mux == nil || s.config.Environment != config.EnvironmentDev || !s.config.DevConsoleEnabled {
		return
	}
	mux.HandleFunc("GET "+devConsoleBasePath, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, devConsoleBasePath+"/", http.StatusTemporaryRedirect)
	})
	mux.HandleFunc("GET "+devConsoleBasePath+"/api/bootstrap", s.handleDevConsoleBootstrap)
	mux.HandleFunc("POST "+devConsoleBasePath+"/api/session", s.handleDevConsoleSessionCreate)
	mux.HandleFunc("POST "+devConsoleSessionRefreshPath, s.handleDevConsoleSessionRefresh)
	mux.HandleFunc("DELETE "+devConsoleBasePath+"/api/session", s.handleDevConsoleSessionDelete)
	mux.HandleFunc("GET "+devConsoleBasePath+"/api/status", s.handleDevConsoleStatus)
	mux.HandleFunc("POST "+devConsoleSharedCanvasToolPath, s.handleDevConsoleSharedCanvasTool)
	mux.HandleFunc("GET "+devConsoleVoiceProfilePath, s.handleDevConsoleVoiceProfile)
	mux.HandleFunc("DELETE "+devConsoleVoiceProfilePath, s.handleDevConsoleVoiceProfile)
	mux.HandleFunc("POST "+devConsoleVoiceEnrollmentPath, s.handleDevConsoleVoiceEnrollmentCreate)
	mux.HandleFunc("GET "+devConsoleVoiceEnrollmentPath+"/{sessionId}", s.handleDevConsoleVoiceEnrollmentGet)
	mux.HandleFunc("GET "+devConsoleTTSVoicesPath, s.handleDevConsoleTTSVoices)
	mux.HandleFunc("PUT "+devConsoleTTSVoicePath, s.handleDevConsoleTTSVoiceUpdate)
	mux.HandleFunc("GET "+devConsoleCharacterPath, s.handleDevConsoleCharacter)
	mux.HandleFunc("GET "+devConsoleChatHistoryPath, s.handleDevConsoleChatHistory)
	mux.HandleFunc("GET "+devConsoleBasePath+"/ws", s.handleDevConsoleWebSocket)
	if viewerProxy := s.devConsoleIToyViewerProxy(); viewerProxy != nil {
		mux.Handle("GET /itoy-viewer/", viewerProxy)
	}
	mux.Handle("GET "+devConsoleBasePath+"/", s.devConsoleStaticHandler())
}

func (s *Server) handleDevConsoleBootstrap(w http.ResponseWriter, r *http.Request) {
	binding := s.devConsoleBinding()
	capabilities := []string{
		"audio_speaker_get_volume",
		"audio_speaker_set_volume",
		"build_action_sequence",
		"screen_show_emoji",
		"ls.playback_control",
		"voiceprint_enroll_capture",
	}
	sharedCanvasAvailable := s.devConsoleSharedCanvasAvailable()
	if sharedCanvasAvailable {
		capabilities = append(capabilities, devConsoleSharedCanvasToolNames...)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"mode":                      "browser_device",
		"environment":               s.config.Environment,
		"device_id":                 binding.DeviceID,
		"robot_device_id":           binding.RobotDeviceID,
		"product_id":                binding.ProductID,
		"agent_id":                  firstNonEmpty(strings.TrimSpace(s.config.AgentRuntime.AgentID), config.DefaultAgentID),
		"session_endpoint":          devConsoleBasePath + "/api/session",
		"session_refresh_endpoint":  devConsoleSessionRefreshPath,
		"status_endpoint":           devConsoleBasePath + "/api/status",
		"websocket_path":            devConsoleBasePath + "/ws",
		"voice_profile_endpoint":    devConsoleVoiceProfilePath,
		"voice_enrollment_endpoint": devConsoleVoiceEnrollmentPath,
		"tts_voices_endpoint":       devConsoleTTSVoicesPath,
		"tts_voice_endpoint":        devConsoleTTSVoicePath,
		"character_endpoint":        devConsoleCharacterPath,
		"chat_history_endpoint":     devConsoleChatHistoryPath,
		"shared_canvas": map[string]any{
			"available":     sharedCanvasAvailable,
			"tool_endpoint": devConsoleSharedCanvasToolPath,
		},
		"itoy_viewer_url": s.config.IToyViewerURL,
		"agent_debug_url": strings.TrimRight(s.config.AgentRuntime.ManagementURL, "/") + "/debug/gateway",
		"audio": map[string]any{
			"encoding":       "PCM_S16LE",
			"sample_rate_hz": 16000,
			"channel_count":  1,
		},
		"capabilities": capabilities,
	})
}

func (s *Server) handleDevConsoleSessionCreate(w http.ResponseWriter, r *http.Request) {
	if !devConsoleSameOrigin(w, r) {
		return
	}
	request, bodyProvided, ok := decodeDevConsoleSessionCreateRequest(w, r)
	if !ok {
		return
	}
	identity, ok := s.resolveDevConsoleIdentity(w, request)
	if !ok {
		return
	}
	if s.devConsoleDeviceInUse(identity.Binding) {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":   "dev_console_device_in_use",
			"message": "虚拟设备 " + identity.Binding.DeviceID + " 已在线，请换一个 Device ID 后重试",
		})
		return
	}
	h5Binding, h5BindingConfigured, err := s.ensureConsumerDevConsoleDevice(r.Context(), identity)
	if err != nil {
		s.warn(r.Context(), "device_gateway.dev_console.consumer_device_ensure_failed", "", map[string]any{
			"device_id": identity.Binding.DeviceID, "product_id": identity.Binding.ProductID, "agent_id": identity.AgentID, "error": err.Error(),
		})
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"error":   "h5_device_binding_failed",
			"message": "调试设备未能自动注册到 H5 配置页，请稍后重试或检查 consumer-service",
		})
		return
	}
	consoleSessionID := newID("devtab")
	tokenPayload := robot.TokenPayload{
		TenantID:          identity.Binding.TenantID,
		ProductID:         identity.Binding.ProductID,
		DeviceID:          identity.Binding.DeviceID,
		RobotDeviceID:     identity.Binding.RobotDeviceID,
		AgentID:           identity.AgentID,
		SessionKind:       "browser-dev-console",
		DisableVoiceprint: identity.VoiceprintMode == devConsoleASROnlyMode,
		TokenID:           consoleSessionID,
	}
	cookieName := devConsoleCookieName
	if bodyProvided {
		cookieName = devConsoleSessionCookieName(consoleSessionID)
	}
	expiresAt, err := s.issueDevConsoleSessionCredential(w, r, cookieName, tokenPayload)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "dev_console_token_unavailable"})
		return
	}
	s.log(r.Context(), "device_gateway.dev_console.session_issued", "", map[string]any{
		"device_id": identity.Binding.DeviceID, "product_id": identity.Binding.ProductID,
		"agent_id": identity.AgentID, "expires_at": expiresAt.Format(time.RFC3339Nano),
		"h5_binding": h5BindingConfigured, "voiceprint_mode": identity.VoiceprintMode,
	})
	payload := map[string]any{
		"device_id":          identity.Binding.DeviceID,
		"robot_device_id":    identity.Binding.RobotDeviceID,
		"product_id":         identity.Binding.ProductID,
		"agent_id":           identity.AgentID,
		"voiceprint_mode":    identity.VoiceprintMode,
		"expires_at":         expiresAt.Format(time.RFC3339Nano),
		"websocket_path":     devConsoleBasePath + "/ws",
		"console_session_id": consoleSessionID,
	}
	if h5BindingConfigured {
		payload["h5_binding"] = h5Binding
	}
	writeJSON(w, http.StatusCreated, payload)
}

func (s *Server) handleDevConsoleSessionRefresh(w http.ResponseWriter, r *http.Request) {
	payload, ok := s.authorizeDevConsoleAPI(w, r)
	if !ok {
		return
	}
	if s.devConsoleAPISession(r, payload) == nil {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": "device_offline", "message": "设备会话已离线，请重新启动",
		})
		return
	}
	cookie, err := devConsoleRequestCookie(r, payload.TokenID)
	if err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "dev_console_session_required"})
		return
	}
	expiresAt, err := s.issueDevConsoleSessionCredential(w, r, cookie.Name, payload)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "dev_console_token_unavailable"})
		return
	}
	s.log(r.Context(), "device_gateway.dev_console.session_refreshed", "", map[string]any{
		"device_id": payload.DeviceID, "product_id": payload.ProductID,
		"agent_id": payload.AgentID, "expires_at": expiresAt.Format(time.RFC3339Nano),
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"console_session_id": payload.TokenID,
		"expires_at":         expiresAt.Format(time.RFC3339Nano),
	})
}

func (s *Server) issueDevConsoleSessionCredential(
	w http.ResponseWriter,
	r *http.Request,
	cookieName string,
	payload robot.TokenPayload,
) (time.Time, error) {
	now := time.Now().UTC()
	ttl := minDuration(s.config.TokenTTL, 30*time.Minute)
	if ttl <= 0 {
		ttl = 30 * time.Minute
	}
	expiresAt := now.Add(ttl)
	payload.IssuedAt = now.Unix()
	payload.ExpiresAt = expiresAt.Unix()
	token, err := robot.IssueToken(s.config.TokenSigningKey, payload)
	if err != nil {
		return time.Time{}, err
	}
	http.SetCookie(w, &http.Cookie{
		Name: cookieName, Value: token, Path: devConsoleBasePath,
		HttpOnly: true, Secure: r.TLS != nil, SameSite: http.SameSiteStrictMode,
		Expires: expiresAt, MaxAge: int(time.Until(expiresAt).Seconds()),
	})
	return expiresAt, nil
}

func decodeDevConsoleSessionCreateRequest(
	w http.ResponseWriter,
	r *http.Request,
) (devConsoleSessionCreateRequest, bool, bool) {
	if r.Body == nil || r.ContentLength == 0 {
		return devConsoleSessionCreateRequest{}, false, true
	}
	defer r.Body.Close()
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10))
	decoder.DisallowUnknownFields()
	var request devConsoleSessionCreateRequest
	if err := decoder.Decode(&request); err != nil {
		if errors.Is(err, io.EOF) {
			return devConsoleSessionCreateRequest{}, false, true
		}
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": "invalid_json", "message": "设备调试身份参数无效",
		})
		return devConsoleSessionCreateRequest{}, false, false
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": "invalid_json", "message": "设备调试身份参数无效",
		})
		return devConsoleSessionCreateRequest{}, false, false
	}
	return request, true, true
}

func (s *Server) resolveDevConsoleIdentity(
	w http.ResponseWriter,
	request devConsoleSessionCreateRequest,
) (devConsoleIdentity, bool) {
	binding := s.devConsoleBinding()
	agentID := firstNonEmpty(strings.TrimSpace(s.config.AgentRuntime.AgentID), config.DefaultAgentID)
	values := []struct {
		name     string
		value    string
		fallback string
		target   *string
	}{
		{name: "device_id", value: request.DeviceID, fallback: binding.DeviceID, target: &binding.DeviceID},
		{name: "product_id", value: request.ProductID, fallback: binding.ProductID, target: &binding.ProductID},
		{name: "agent_id", value: request.AgentID, fallback: agentID, target: &agentID},
	}
	for _, value := range values {
		resolved := strings.TrimSpace(value.value)
		if resolved == "" {
			resolved = strings.TrimSpace(value.fallback)
		}
		if !validDevConsoleIdentity(resolved) {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error":   "invalid_" + value.name,
				"message": value.name + " 只能包含字母、数字、点、下划线、冒号和连字符，且长度为 1–128 字节",
			})
			return devConsoleIdentity{}, false
		}
		*value.target = resolved
	}
	voiceprintMode, validMode := normalizeDevConsoleVoiceprintMode(request.VoiceprintMode)
	if !validMode {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": "invalid_voiceprint_mode", "message": "voiceprint_mode 仅支持 voiceprint 或 asr_only",
		})
		return devConsoleIdentity{}, false
	}
	binding.RobotDeviceID = binding.DeviceID
	return devConsoleIdentity{Binding: binding, AgentID: agentID, VoiceprintMode: voiceprintMode}, true
}

func normalizeDevConsoleVoiceprintMode(value string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", devConsoleVoiceprintMode:
		return devConsoleVoiceprintMode, true
	case devConsoleASROnlyMode:
		return devConsoleASROnlyMode, true
	default:
		return "", false
	}
}

func validDevConsoleIdentity(value string) bool {
	if value == "" || len(value) > devConsoleIdentityMaxBytes {
		return false
	}
	for _, character := range value {
		if !(character == '-' || character == '_' || character == '.' || character == ':' ||
			(character >= 'a' && character <= 'z') || (character >= 'A' && character <= 'Z') ||
			(character >= '0' && character <= '9')) {
			return false
		}
	}
	return true
}

// devConsoleDeviceInUse enforces an exclusive lease for each browser virtual
// device. Agent TTS subscriptions, Twin state and voiceprint profiles are
// keyed by device_id, so a different Product or Agent ID cannot bypass it.
func (s *Server) devConsoleDeviceInUse(binding config.Binding) bool {
	if s == nil {
		return false
	}
	s.sessionsMu.RLock()
	defer s.sessionsMu.RUnlock()
	for _, session := range s.sessions {
		// Device ID is the canonical isolation key for Twin state, voiceprint
		// profiles, and Agent TTS subscriptions. A different Product or Agent
		// ID must not be allowed to bypass the single active device lease.
		if session.TenantID == binding.TenantID && session.DeviceID == binding.DeviceID {
			return true
		}
	}
	return false
}

func (s *Server) handleDevConsoleSessionDelete(w http.ResponseWriter, r *http.Request) {
	if !devConsoleSameOrigin(w, r) {
		return
	}
	rawSelector := strings.TrimSpace(r.Header.Get(devConsoleSessionHeader))
	consoleSessionID := normalizeDevConsoleSessionID(rawSelector)
	if rawSelector != "" && consoleSessionID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_dev_console_session_id"})
		return
	}
	cookieName := devConsoleCookieName
	if consoleSessionID != "" {
		cookieName = devConsoleSessionCookieName(consoleSessionID)
	}
	http.SetCookie(w, &http.Cookie{
		Name: cookieName, Value: "", Path: devConsoleBasePath,
		HttpOnly: true, Secure: r.TLS != nil, SameSite: http.SameSiteStrictMode,
		Expires: time.Unix(1, 0), MaxAge: -1,
	})
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleDevConsoleWebSocket(w http.ResponseWriter, r *http.Request) {
	if !devConsoleSameOrigin(w, r) {
		return
	}
	rawSelector := strings.TrimSpace(r.URL.Query().Get(devConsoleSessionQuery))
	selector := normalizeDevConsoleSessionID(rawSelector)
	if rawSelector != "" && selector == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_dev_console_session_id"})
		return
	}
	cookie, err := devConsoleRequestCookie(r, selector)
	if err != nil || strings.TrimSpace(cookie.Value) == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "dev_console_session_required"})
		return
	}
	request := r.Clone(r.Context())
	request.Header = r.Header.Clone()
	request.Header.Set("Authorization", "Bearer "+cookie.Value)
	param := defaultInteractionParam()
	param.ToolProtocolVersion = "2024-11-05"
	param.FirmwareInfo = robot.FirmwareInfo{Type: "browser", Version: "dev-console-v1"}
	// The virtual device plays Agent PCM directly in Web Audio.  Unlike an
	// HTMLAudioElement loading a complete WAV URL, this allows the first PCM
	// chunk to become audible immediately and makes the console's TTFT match
	// the low-latency device path.
	param.PlaybackFeedback = true
	param.PCMStreamPlayback = true
	s.handleRobotWebSocketWithPublicBaseURL(w, request, param, devConsolePublicBaseURL(r))
}

func (s *Server) handleDevConsoleStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	binding := s.devConsoleBinding()
	var session *Session
	if strings.TrimSpace(r.Header.Get(devConsoleSessionHeader)) != "" {
		payload, ok := s.authorizeDevConsoleAPI(w, r)
		if !ok {
			return
		}
		binding = config.Binding{
			TenantID: payload.TenantID, ProductID: payload.ProductID,
			DeviceID: payload.DeviceID, RobotDeviceID: payload.RobotDeviceID,
		}
		session = s.devConsoleAPISession(r, payload)
	}
	device := map[string]any{
		"device_id": binding.DeviceID, "robot_device_id": binding.RobotDeviceID,
		"product_id": binding.ProductID, "online": false, "connection_status": twin.StatusOffline,
	}
	status := map[string]any{
		"gateway": map[string]any{"status": "ready"},
		"agent":   map[string]any{"status": "disabled"},
		"device":  device,
		"group_mode": map[string]any{
			"state": "OFF", "automatic_enabled": false,
		},
	}
	if s.config.AgentRuntime.Enabled {
		agentStatus := "unavailable"
		if s.agent != nil && s.agentControl != nil {
			ctx, cancel := context.WithTimeout(r.Context(), 650*time.Millisecond)
			if s.agentControl.Ready(ctx) == nil {
				agentStatus = "ready"
			}
			cancel()
		}
		status["agent"] = map[string]any{"status": agentStatus}
	}
	if record, found := s.twins.Get(binding.TenantID, binding.DeviceID); found {
		device["last_seen_at"] = record.LastSeenAt
		device["reported_status"] = record.ReportedStatus
		device["recent_events"] = record.RecentEvents
	}
	if session != nil {
		device["online"] = true
		device["connection_status"] = twin.StatusOnline
		device["session_id"] = session.ID
		status["capability"] = session.capabilitySnapshot()
		status["group_mode"] = session.groupModeSnapshot()
	}
	writeJSON(w, http.StatusOK, status)
}

func (s *Server) devConsoleBinding() config.Binding {
	tenantID := strings.TrimSpace(s.config.Binding.TenantID)
	if tenantID == "" {
		tenantID = config.DefaultTenantID
	}
	return config.Binding{
		TenantID: tenantID, ProductID: devConsoleProductID,
		DeviceID: devConsoleDeviceID, RobotDeviceID: devConsoleDeviceID,
	}
}

func devConsoleSessionIDFromWebSocket(r *http.Request, fallback string) string {
	value := ""
	if r != nil {
		value = r.URL.Query().Get(devConsoleSessionQuery)
	}
	if strings.TrimSpace(value) == "" {
		value = fallback
	}
	return normalizeDevConsoleSessionID(value)
}

func devConsoleSessionIDFromAPI(r *http.Request, fallback string) string {
	value := ""
	if r != nil {
		value = r.Header.Get(devConsoleSessionHeader)
	}
	if strings.TrimSpace(value) == "" {
		value = fallback
	}
	return normalizeDevConsoleSessionID(value)
}

func normalizeDevConsoleSessionID(value string) string {
	value = strings.TrimSpace(value)
	if value == "" || len(value) > devConsoleSessionIDMaxBytes {
		return ""
	}
	for _, character := range value {
		if !(character == '-' || character == '_' || character == '.' || character == ':' ||
			(character >= 'a' && character <= 'z') || (character >= 'A' && character <= 'Z') ||
			(character >= '0' && character <= '9')) {
			return ""
		}
	}
	return value
}

func devConsoleSessionCookieName(consoleSessionID string) string {
	return devConsoleCookieName + "_" + consoleSessionID
}

func devConsoleRequestCookie(r *http.Request, consoleSessionID string) (*http.Cookie, error) {
	if r == nil {
		return nil, http.ErrNoCookie
	}
	if consoleSessionID != "" {
		if cookie, err := r.Cookie(devConsoleSessionCookieName(consoleSessionID)); err == nil {
			return cookie, nil
		}
	}
	return r.Cookie(devConsoleCookieName)
}

func (s *Server) devConsoleAPISession(r *http.Request, payload robot.TokenPayload) *Session {
	consoleSessionID := devConsoleSessionIDFromAPI(r, payload.TokenID)
	if consoleSessionID == "" {
		return nil
	}
	s.sessionsMu.RLock()
	defer s.sessionsMu.RUnlock()
	var latest *Session
	for _, session := range s.sessions {
		if session.devConsoleSessionID != consoleSessionID || session.TenantID != payload.TenantID || session.ProductID != payload.ProductID ||
			session.DeviceID != payload.DeviceID || session.RobotDeviceID != payload.RobotDeviceID {
			continue
		}
		if session.Context != nil {
			select {
			case <-session.Context.Done():
				continue
			default:
			}
		}
		if latest == nil || session.ConnectedAt.After(latest.ConnectedAt) {
			latest = session
		}
	}
	return latest
}

// devConsoleSameOrigin protects the cookie-backed browser adapter from a page
// on another origin driving a developer's local Gateway. Requests without an
// Origin remain usable by curl and other explicit local diagnostics.
func devConsoleSameOrigin(w http.ResponseWriter, r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	parsed, err := url.Parse(origin)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" || !strings.EqualFold(parsed.Host, r.Host) {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "cross_origin_dev_console_request"})
		return false
	}
	return true
}

func devConsolePublicBaseURL(r *http.Request) string {
	if origin, err := url.Parse(strings.TrimSpace(r.Header.Get("Origin"))); err == nil &&
		(origin.Scheme == "http" || origin.Scheme == "https") && origin.Host != "" {
		return origin.Scheme + "://" + origin.Host
	}
	return publicBaseURL("", r)
}

func (s *Server) devConsoleStaticHandler() http.Handler {
	root, err := fs.Sub(devConsoleAssets, "devconsole_dist")
	if err != nil {
		return http.NotFoundHandler()
	}
	files := http.FileServer(http.FS(root))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assetPath := strings.TrimPrefix(r.URL.Path, devConsoleBasePath+"/")
		if assetPath == "" {
			assetPath = "index.html"
		}
		if assetPath == "ws" || strings.HasPrefix(assetPath, "api/") {
			http.NotFound(w, r)
			return
		}
		if strings.Contains(assetPath, "..") || path.Clean("/"+assetPath) != "/"+assetPath {
			http.NotFound(w, r)
			return
		}
		if _, statErr := fs.Stat(root, assetPath); statErr != nil {
			if !errors.Is(statErr, fs.ErrNotExist) {
				http.Error(w, "development console unavailable", http.StatusInternalServerError)
				return
			}
			// Vite filenames include a content hash. Returning index.html for a
			// stale or missing script/style turns a cache/version mismatch into an
			// opaque browser MIME error and a blank page. Reserve SPA fallback for
			// extensionless routes only; assets must fail as real 404s.
			if strings.HasPrefix(assetPath, "assets/") || path.Ext(assetPath) != "" {
				http.NotFound(w, r)
				return
			}
			assetPath = "index.html"
		}
		w.Header().Set("Content-Security-Policy", "default-src 'self'; connect-src 'self' ws: wss:; frame-src 'self' http://127.0.0.1:3000 http://localhost:3000; img-src 'self' data:; media-src 'self' blob:; worker-src 'self' blob:; style-src 'self' 'unsafe-inline'; script-src 'self'; base-uri 'none'; frame-ancestors 'none'")
		w.Header().Set("Permissions-Policy", "microphone=(self)")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if assetPath == "index.html" {
			w.Header().Set("Cache-Control", "no-store")
		} else if strings.HasPrefix(assetPath, "assets/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		cloned := r.Clone(r.Context())
		if assetPath == "index.html" {
			// FileServer redirects an explicit /index.html to ./; serving it through
			// the directory root avoids a redirect loop under the mounted prefix.
			cloned.URL.Path = "/"
		} else {
			cloned.URL.Path = "/" + assetPath
		}
		files.ServeHTTP(w, cloned)
	})
}
