package httpapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"

	"device-gateway/internal/robot"
)

const (
	devConsoleVoiceProfilePath          = devConsoleBasePath + "/api/voice-profile"
	devConsoleVoiceEnrollmentPath       = devConsoleVoiceProfilePath + "/enrollment-sessions"
	devConsoleVoiceProfileResponseLimit = 1 << 20
	devConsoleVoiceOwnerMaxBytes        = 128
	devConsoleVoiceThreshold            = 0.37
	devConsoleVoiceThresholdMin         = 0.35
	devConsoleVoiceThresholdMax         = 0.95
	devConsoleVoiceDurationMS           = 5000
	devConsoleVoiceDurationMinMS        = 1000
	devConsoleVoiceDurationMaxMS        = 15000
)

type devConsoleVoiceProfile struct {
	DeviceID   string  `json:"device_id"`
	OwnerLabel string  `json:"owner_label"`
	Threshold  float64 `json:"threshold"`
	Version    uint64  `json:"version,omitempty"`
	Registered bool    `json:"registered"`
	UpdatedAt  string  `json:"updated_at,omitempty"`
	Source     string  `json:"source"`
}

type devConsoleVoiceEnrollmentRequest struct {
	OwnerLabel string  `json:"owner_label,omitempty"`
	Threshold  float64 `json:"threshold,omitempty"`
	DurationMS int     `json:"duration_ms,omitempty"`
}

type devConsoleVoiceEnrollment struct {
	SessionID    string                  `json:"session_id"`
	DeviceID     string                  `json:"device_id"`
	Status       string                  `json:"status"`
	Message      string                  `json:"message,omitempty"`
	VoiceProfile *devConsoleVoiceProfile `json:"voice_profile,omitempty"`
	CreatedAt    string                  `json:"created_at"`
	UpdatedAt    string                  `json:"updated_at"`
	ExpiresAt    string                  `json:"expires_at"`
	Source       string                  `json:"source"`
}

type devConsoleAgentError struct {
	Error   string `json:"error"`
	Message string `json:"message"`
}

func (s *Server) handleDevConsoleVoiceProfile(w http.ResponseWriter, r *http.Request) {
	payload, ok := s.authorizeDevConsoleAPI(w, r)
	if !ok {
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodDelete {
		w.Header().Set("Allow", "GET, DELETE")
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method_not_allowed"})
		return
	}

	target := "/internal/consumer/v1/devices/" + url.PathEscape(payload.DeviceID) + "/voice-profile"
	var profile devConsoleVoiceProfile
	status, upstreamError, err := s.requestAgentDevConsoleJSON(r, r.Method, target, nil, &profile)
	if err != nil {
		s.writeDevConsoleAgentError(w, r, err)
		return
	}
	if upstreamError != nil {
		writeJSON(w, status, upstreamError)
		return
	}
	writeJSON(w, status, profile)
}

func (s *Server) handleDevConsoleVoiceEnrollmentCreate(w http.ResponseWriter, r *http.Request) {
	payload, ok := s.authorizeDevConsoleAPI(w, r)
	if !ok {
		return
	}
	if s.devConsoleAPISession(r, payload) == nil {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": "device_offline", "message": "请先启动设备，再录入声纹",
		})
		return
	}

	request := devConsoleVoiceEnrollmentRequest{}
	if r.Body != nil && r.ContentLength != 0 {
		defer r.Body.Close()
		decoder := json.NewDecoder(io.LimitReader(r.Body, 8<<10))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&request); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_json", "message": "声纹注册参数无效"})
			return
		}
	}
	request.OwnerLabel = strings.TrimSpace(request.OwnerLabel)
	if request.OwnerLabel == "" {
		request.OwnerLabel = "主人"
	}
	if len(request.OwnerLabel) > devConsoleVoiceOwnerMaxBytes {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_owner_label", "message": "主人名称过长"})
		return
	}
	if request.Threshold == 0 {
		request.Threshold = devConsoleVoiceThreshold
	}
	if math.IsNaN(request.Threshold) || math.IsInf(request.Threshold, 0) ||
		request.Threshold < devConsoleVoiceThresholdMin || request.Threshold > devConsoleVoiceThresholdMax {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_threshold", "message": "声纹阈值无效"})
		return
	}
	if request.DurationMS == 0 {
		request.DurationMS = devConsoleVoiceDurationMS
	}
	if request.DurationMS < devConsoleVoiceDurationMinMS || request.DurationMS > devConsoleVoiceDurationMaxMS {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_duration", "message": "声纹录音时长必须在 1–15 秒之间"})
		return
	}

	target := "/internal/consumer/v1/devices/" + url.PathEscape(payload.DeviceID) + "/voice-profile/enrollment-sessions"
	var enrollment devConsoleVoiceEnrollment
	status, upstreamError, err := s.requestAgentDevConsoleJSON(r, http.MethodPost, target, request, &enrollment)
	if err != nil {
		s.writeDevConsoleAgentError(w, r, err)
		return
	}
	if upstreamError != nil {
		writeJSON(w, status, upstreamError)
		return
	}
	writeJSON(w, status, enrollment)
}

func (s *Server) handleDevConsoleVoiceEnrollmentGet(w http.ResponseWriter, r *http.Request) {
	payload, ok := s.authorizeDevConsoleAPI(w, r)
	if !ok {
		return
	}
	sessionID := strings.TrimSpace(r.PathValue("sessionId"))
	if sessionID == "" || len(sessionID) > 128 {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "enrollment_session_not_found"})
		return
	}
	target := "/internal/consumer/v1/devices/" + url.PathEscape(payload.DeviceID) +
		"/voice-profile/enrollment-sessions/" + url.PathEscape(sessionID)
	var enrollment devConsoleVoiceEnrollment
	status, upstreamError, err := s.requestAgentDevConsoleJSON(r, http.MethodGet, target, nil, &enrollment)
	if err != nil {
		s.writeDevConsoleAgentError(w, r, err)
		return
	}
	if upstreamError != nil {
		writeJSON(w, status, upstreamError)
		return
	}
	writeJSON(w, status, enrollment)
}

func (s *Server) authorizeDevConsoleAPI(w http.ResponseWriter, r *http.Request) (robot.TokenPayload, bool) {
	w.Header().Set("Cache-Control", "no-store")
	if !devConsoleSameOrigin(w, r) {
		return robot.TokenPayload{}, false
	}
	rawSelector := strings.TrimSpace(r.Header.Get(devConsoleSessionHeader))
	consoleSessionID := normalizeDevConsoleSessionID(rawSelector)
	if rawSelector != "" && consoleSessionID == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_dev_console_session", "message": "设备会话已失效，请重新启动"})
		return robot.TokenPayload{}, false
	}
	cookie, err := devConsoleRequestCookie(r, consoleSessionID)
	if err != nil || strings.TrimSpace(cookie.Value) == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "dev_console_session_required", "message": "请先启动设备"})
		return robot.TokenPayload{}, false
	}
	payload, err := robot.VerifyToken(s.config.TokenSigningKey, cookie.Value, time.Now().UTC())
	if err != nil || payload.SessionKind != "browser-dev-console" {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_dev_console_session", "message": "设备会话已失效，请重新启动"})
		return robot.TokenPayload{}, false
	}
	if consoleSessionID == "" {
		consoleSessionID = normalizeDevConsoleSessionID(payload.TokenID)
	}
	if consoleSessionID == "" || payload.TokenID != consoleSessionID {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid_dev_console_session", "message": "设备会话已失效，请重新启动"})
		return robot.TokenPayload{}, false
	}
	return payload, true
}

func (s *Server) requestAgentDevConsoleJSON(
	r *http.Request,
	method string,
	targetPath string,
	body any,
	result any,
) (int, *devConsoleAgentError, error) {
	base := strings.TrimRight(strings.TrimSpace(s.config.Phase6Gateway.SpeechIdentityHTTPURL), "/")
	parsed, err := url.Parse(base + targetPath)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return 0, nil, fmt.Errorf("Agent 管理地址未配置")
	}
	var reader io.Reader
	if body != nil {
		encoded, marshalErr := json.Marshal(body)
		if marshalErr != nil {
			return 0, nil, marshalErr
		}
		reader = bytes.NewReader(encoded)
	}
	request, err := http.NewRequestWithContext(r.Context(), method, parsed.String(), reader)
	if err != nil {
		return 0, nil, err
	}
	request.Header.Set("Accept", "application/json")
	if token := strings.TrimSpace(s.config.InternalToken); token != "" {
		request.Header.Set(internalTokenHeader, token)
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	for _, name := range []string{"X-Trace-ID", "X-Request-ID"} {
		if value := strings.TrimSpace(r.Header.Get(name)); value != "" {
			request.Header.Set(name, value)
		}
	}
	timeout := s.config.AgentRuntime.DialTimeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	client := &http.Client{Timeout: timeout}
	response, err := client.Do(request)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(response.Body, devConsoleVoiceProfileResponseLimit+1))
	if err != nil {
		return 0, nil, err
	}
	if len(payload) > devConsoleVoiceProfileResponseLimit {
		return 0, nil, fmt.Errorf("Agent 声纹响应过大")
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		upstreamError := &devConsoleAgentError{Error: "agent_voice_profile_failed", Message: "Agent 声纹服务请求失败"}
		_ = json.Unmarshal(payload, upstreamError)
		if strings.TrimSpace(upstreamError.Message) == "" {
			upstreamError.Message = "Agent 声纹服务请求失败"
		}
		return response.StatusCode, upstreamError, nil
	}
	if result != nil && len(payload) > 0 {
		if err := json.Unmarshal(payload, result); err != nil {
			return 0, nil, fmt.Errorf("Agent 声纹响应无效")
		}
	}
	return response.StatusCode, nil, nil
}

func (s *Server) writeDevConsoleAgentError(w http.ResponseWriter, r *http.Request, err error) {
	s.warn(r.Context(), "device_gateway.dev_console.voice_profile_unavailable", "", map[string]any{"error": err.Error()})
	writeJSON(w, http.StatusBadGateway, map[string]any{
		"error": "agent_voice_profile_unavailable", "message": "Agent 声纹服务暂不可用，请确认 Agent 已启动",
	})
}
