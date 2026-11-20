package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	devConsoleChatHistoryPath         = devConsoleBasePath + "/api/chat-history"
	devConsoleChatHistoryDefaultLimit = 80
	devConsoleChatHistoryMaxLimit     = 120
	devConsoleChatHistoryResponseMax  = 2 << 20
)

// devConsoleChatHistoryResponse is the device-safe projection of the durable
// Agent conversation store. It deliberately contains no prompt, tool input or
// hidden reasoning, only the message stream that a device companion may show.
type devConsoleChatHistoryResponse struct {
	DeviceID         string                         `json:"device_id"`
	CurrentSessionID string                         `json:"current_session_id,omitempty"`
	Sessions         []devConsoleChatHistorySession `json:"sessions"`
	Messages         []devConsoleChatHistoryMessage `json:"messages"`
	NextPageToken    string                         `json:"next_page_token,omitempty"`
	HasMore          bool                           `json:"has_more"`
	Source           string                         `json:"source"`
}

type devConsoleChatHistorySession struct {
	SessionID     string `json:"session_id"`
	Revision      uint64 `json:"revision"`
	MessageCount  uint64 `json:"message_count"`
	StartedAt     string `json:"started_at,omitempty"`
	LastMessageAt string `json:"last_message_at,omitempty"`
	Current       bool   `json:"current"`
}

type devConsoleChatHistoryMessage struct {
	MessageID     string            `json:"message_id"`
	Role          string            `json:"role"`
	MessageType   string            `json:"message_type"`
	Text          string            `json:"text"`
	CreatedAt     string            `json:"created_at,omitempty"`
	RunID         string            `json:"run_id,omitempty"`
	TurnID        string            `json:"turn_id,omitempty"`
	ClientTurnID  string            `json:"client_turn_id,omitempty"`
	OutputID      string            `json:"output_id,omitempty"`
	SourceMessage string            `json:"source_message_id,omitempty"`
	Channel       string            `json:"channel,omitempty"`
	Partial       bool              `json:"partial,omitempty"`
	Attributes    map[string]string `json:"attributes,omitempty"`
	AudioSampleID string            `json:"audio_sample_id,omitempty"`
	AudioURL      string            `json:"audio_url,omitempty"`
	AudioDuration int64             `json:"audio_duration_ms,omitempty"`
	AudioType     string            `json:"audio_content_type,omitempty"`
}

// handleDevConsoleChatHistory keeps the Agent management endpoint inside the
// Gateway trust boundary. The browser only receives records for the Device ID
// embedded in its signed, HttpOnly dev-console session.
func (s *Server) handleDevConsoleChatHistory(w http.ResponseWriter, r *http.Request) {
	payload, ok := s.authorizeDevConsoleAPI(w, r)
	if !ok {
		return
	}
	session := s.devConsoleAPISession(r, payload)
	if session == nil {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": "device_offline", "message": "请先启动设备，再读取聊天记录",
		})
		return
	}
	pageSize, ok := devConsoleChatHistoryPageSize(r.URL.Query().Get("page_size"))
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": "invalid_page_size", "message": "聊天记录分页大小不正确",
		})
		return
	}
	sessionID := strings.TrimSpace(r.URL.Query().Get("session_id"))
	sessionID = firstNonEmpty(sessionID, session.ID)
	pageToken := strings.TrimSpace(r.URL.Query().Get("page_token"))
	if len(sessionID) > devConsoleSessionIDMaxBytes || len(pageToken) > 1024 {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": "invalid_chat_history_cursor", "message": "聊天记录会话或分页游标无效",
		})
		return
	}

	history, err := s.fetchDevConsoleChatHistory(r.Context(), payload.DeviceID, sessionID, pageToken, pageSize)
	if err != nil {
		s.warn(r.Context(), "device_gateway.dev_console.chat_history_unavailable", "", map[string]any{
			"device_id": payload.DeviceID, "session_id": sessionID, "error": err.Error(),
		})
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"error": "chat_history_unavailable", "message": "聊天记录暂时不可读取，请确认 Agent Service 已启动",
		})
		return
	}
	history.Messages = session.filterGroupModeHistory(history.Messages)
	writeJSON(w, http.StatusOK, history)
}

func (s *Server) fetchDevConsoleChatHistory(
	ctx context.Context,
	deviceID string,
	sessionID string,
	pageToken string,
	pageSize int,
) (devConsoleChatHistoryResponse, error) {
	base := strings.TrimRight(strings.TrimSpace(s.config.AgentRuntime.ManagementURL), "/")
	if base == "" {
		return devConsoleChatHistoryResponse{}, fmt.Errorf("Agent 管理地址未配置")
	}
	query := url.Values{}
	if sessionID != "" {
		query.Set("session_id", sessionID)
	}
	if pageToken != "" {
		query.Set("page_token", pageToken)
	}
	query.Set("page_size", strconv.Itoa(pageSize))
	// The companion starts at the newest page and lazily prepends older
	// messages while the user scrolls upward. The Agent cursor keeps that
	// snapshot stable across the whole browse operation.
	query.Set("order", "desc")
	target := base + "/internal/runtime/v1/devices/" + url.PathEscape(deviceID) + "/chat-history?" + query.Encode()

	timeout := s.config.AgentRuntime.DialTimeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	requestCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	request, err := http.NewRequestWithContext(requestCtx, http.MethodGet, target, nil)
	if err != nil {
		return devConsoleChatHistoryResponse{}, err
	}
	request.Header.Set("Accept", "application/json")
	response, err := (&http.Client{Timeout: timeout}).Do(request)
	if err != nil {
		return devConsoleChatHistoryResponse{}, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, devConsoleChatHistoryResponseMax+1))
	if err != nil {
		return devConsoleChatHistoryResponse{}, err
	}
	if len(body) > devConsoleChatHistoryResponseMax {
		return devConsoleChatHistoryResponse{}, fmt.Errorf("Agent 聊天记录响应过大")
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return devConsoleChatHistoryResponse{}, fmt.Errorf("Agent 聊天记录请求失败（HTTP %d）", response.StatusCode)
	}
	var history devConsoleChatHistoryResponse
	if err := json.Unmarshal(body, &history); err != nil {
		return devConsoleChatHistoryResponse{}, fmt.Errorf("Agent 聊天记录响应无效: %w", err)
	}
	history.DeviceID = firstNonEmpty(strings.TrimSpace(history.DeviceID), deviceID)
	history.Sessions = normalizeDevConsoleChatHistorySessions(history.Sessions)
	history.Messages = normalizeDevConsoleChatHistoryMessages(history.Messages)
	history.Source = firstNonEmpty(strings.TrimSpace(history.Source), "agent-history")
	return history, nil
}

func devConsoleChatHistoryPageSize(value string) (int, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return devConsoleChatHistoryDefaultLimit, true
	}
	parsed, err := strconv.Atoi(value)
	if err != nil || parsed < 1 || parsed > devConsoleChatHistoryMaxLimit {
		return 0, false
	}
	return parsed, true
}

func normalizeDevConsoleChatHistorySessions(items []devConsoleChatHistorySession) []devConsoleChatHistorySession {
	result := make([]devConsoleChatHistorySession, 0, len(items))
	for _, item := range items {
		item.SessionID = strings.TrimSpace(item.SessionID)
		if item.SessionID != "" {
			result = append(result, item)
		}
	}
	return result
}

func normalizeDevConsoleChatHistoryMessages(items []devConsoleChatHistoryMessage) []devConsoleChatHistoryMessage {
	result := make([]devConsoleChatHistoryMessage, 0, len(items))
	for _, item := range items {
		item.MessageID = strings.TrimSpace(item.MessageID)
		item.Role = strings.ToLower(strings.TrimSpace(item.Role))
		item.MessageType = strings.ToLower(strings.TrimSpace(item.MessageType))
		item.Text = strings.TrimSpace(item.Text)
		if item.MessageID == "" || item.Role == "" || item.Text == "" {
			continue
		}
		result = append(result, item)
	}
	return result
}

func (s *Session) markGroupHistoryClientTurn(clientTurnID string) {
	clientTurnID = strings.TrimSpace(clientTurnID)
	if s == nil || clientTurnID == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.groupHistoryClientTurnIDs == nil {
		s.groupHistoryClientTurnIDs = make(map[string]struct{})
	}
	s.groupHistoryClientTurnIDs[clientTurnID] = struct{}{}
}

func (s *Session) markGroupHistoryRun(clientTurnID string, runID string) {
	clientTurnID = strings.TrimSpace(clientTurnID)
	runID = strings.TrimSpace(runID)
	if s == nil || clientTurnID == "" || runID == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, found := s.groupHistoryClientTurnIDs[clientTurnID]; !found {
		return
	}
	if s.groupHistoryRunIDs == nil {
		s.groupHistoryRunIDs = make(map[string]struct{})
	}
	s.groupHistoryRunIDs[runID] = struct{}{}
}

func (s *Session) filterGroupModeHistory(items []devConsoleChatHistoryMessage) []devConsoleChatHistoryMessage {
	if s == nil || len(items) == 0 {
		return items
	}
	s.mu.Lock()
	clientTurnIDs := make(map[string]struct{}, len(s.groupHistoryClientTurnIDs))
	for id := range s.groupHistoryClientTurnIDs {
		clientTurnIDs[id] = struct{}{}
	}
	runIDs := make(map[string]struct{}, len(s.groupHistoryRunIDs))
	for id := range s.groupHistoryRunIDs {
		runIDs[id] = struct{}{}
	}
	s.mu.Unlock()
	if len(clientTurnIDs) == 0 && len(runIDs) == 0 {
		return items
	}
	result := make([]devConsoleChatHistoryMessage, 0, len(items))
	for _, item := range items {
		if _, found := clientTurnIDs[strings.TrimSpace(item.ClientTurnID)]; found {
			continue
		}
		if _, found := runIDs[strings.TrimSpace(item.RunID)]; found {
			continue
		}
		result = append(result, item)
	}
	return result
}
