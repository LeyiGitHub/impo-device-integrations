package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
	"device-gateway/internal/config"
	"device-gateway/internal/observability"
	"device-gateway/internal/robot"
)

func TestDevConsoleChatHistoryProxiesAuthenticatedDeviceSession(t *testing.T) {
	var receivedPath string
	var receivedQuery url.Values
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedPath = r.URL.Path
		receivedQuery = r.URL.Query()
		writeJSON(w, http.StatusOK, devConsoleChatHistoryResponse{
			DeviceID:         "browser-kitty",
			CurrentSessionID: "history-session",
			Sessions: []devConsoleChatHistorySession{{
				SessionID: "history-session", MessageCount: 2, Current: true,
			}},
			Messages: []devConsoleChatHistoryMessage{
				{MessageID: "message-1", Role: "user", MessageType: "text", Text: "你好", CreatedAt: "2026-07-28T09:00:00Z"},
				{MessageID: "message-2", Role: "assistant", MessageType: "text", Text: "你好，我是 Kitty", CreatedAt: "2026-07-28T09:00:01Z"},
			},
			Source: "agent-history",
		})
	}))
	defer agent.Close()

	cfg := testConfig()
	cfg.Environment = config.EnvironmentDev
	cfg.DevConsoleEnabled = true
	cfg.AgentRuntime.ManagementURL = agent.URL
	server := NewServer(cfg, observability.New(io.Discard))
	httpServer := httptest.NewServer(server.Routes())
	t.Cleanup(func() {
		httpServer.Close()
		_ = server.Close()
	})

	created, cookie := createDevConsoleChatHistorySession(t, server, httpServer.URL, "browser-kitty")
	session := newSessionWithAgentID(
		context.Background(),
		server,
		config.Binding{
			TenantID: created.TenantID, ProductID: created.ProductID,
			DeviceID: created.DeviceID, RobotDeviceID: created.RobotDeviceID,
		},
		nil,
		defaultInteractionParam(),
		httpServer.URL,
		created.AgentID,
	)
	session.devConsoleSessionID = created.TokenID
	server.sessionsMu.Lock()
	server.sessions[session.ID] = session
	server.sessionsMu.Unlock()
	t.Cleanup(func() {
		session.shutdown()
		server.sessionsMu.Lock()
		delete(server.sessions, session.ID)
		server.sessionsMu.Unlock()
	})

	request, err := http.NewRequest(http.MethodGet, httpServer.URL+devConsoleChatHistoryPath+"?session_id=history-session&page_token=older-24&page_size=24", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Origin", httpServer.URL)
	request.Header.Set(devConsoleSessionHeader, created.TokenID)
	request.AddCookie(cookie)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("history status = %d body = %s", response.StatusCode, body)
	}
	if receivedPath != "/internal/runtime/v1/devices/browser-kitty/chat-history" ||
		receivedQuery.Get("session_id") != "history-session" ||
		receivedQuery.Get("page_token") != "older-24" ||
		receivedQuery.Get("page_size") != "24" ||
		receivedQuery.Get("order") != "desc" {
		t.Fatalf("Agent history request path=%q query=%s", receivedPath, receivedQuery.Encode())
	}
	var history devConsoleChatHistoryResponse
	if err := json.NewDecoder(response.Body).Decode(&history); err != nil {
		t.Fatal(err)
	}
	if history.DeviceID != "browser-kitty" || history.CurrentSessionID != "history-session" ||
		len(history.Sessions) != 1 || len(history.Messages) != 2 || history.Messages[1].Role != "assistant" {
		t.Fatalf("unexpected history response: %+v", history)
	}
}

func TestDevConsoleChatHistoryRequiresActiveDeviceSession(t *testing.T) {
	server, httpServer := newDevConsoleTestServer(t)
	created, cookie := createDevConsoleChatHistorySession(t, server, httpServer.URL, "browser-offline")
	request, err := http.NewRequest(http.MethodGet, httpServer.URL+devConsoleChatHistoryPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Origin", httpServer.URL)
	request.Header.Set(devConsoleSessionHeader, created.TokenID)
	request.AddCookie(cookie)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusConflict {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("offline history status = %d body = %s", response.StatusCode, body)
	}
}

func TestDevConsoleChatHistoryPageSize(t *testing.T) {
	for _, test := range []struct {
		value string
		want  int
		ok    bool
	}{
		{value: "", want: devConsoleChatHistoryDefaultLimit, ok: true},
		{value: "120", want: 120, ok: true},
		{value: "121", ok: false},
		{value: "0", ok: false},
		{value: "bad", ok: false},
	} {
		got, ok := devConsoleChatHistoryPageSize(test.value)
		if got != test.want || ok != test.ok {
			t.Fatalf("page size %q = (%d, %t), want (%d, %t)", test.value, got, ok, test.want, test.ok)
		}
	}
}

func TestSessionFiltersGroupModeChatHistory(t *testing.T) {
	session := &Session{}
	groupStartedAt := time.Date(2026, time.July, 28, 11, 0, 0, 0, time.UTC)
	session.mu.Lock()
	session.groupHistoryClientTurnIDs = map[string]struct{}{"group-turn": {}}
	session.groupHistoryRunIDs = map[string]struct{}{"group-run": {}}
	session.mu.Unlock()

	filtered := session.filterGroupModeHistory([]devConsoleChatHistoryMessage{
		{MessageID: "before", Role: "user", Text: "群聊前的单人对话", CreatedAt: groupStartedAt.Add(-time.Second).Format(time.RFC3339Nano)},
		// A PRE_OPEN or OPEN state must not hide an unrelated one-to-one
		// conversation simply because it happened in the same time period.
		{MessageID: "window", Role: "user", Text: "群聊期间的单人对话", CreatedAt: groupStartedAt.Add(time.Second).Format(time.RFC3339Nano)},
		{MessageID: "turn", Role: "user", Text: "群聊主人提问", ClientTurnID: "group-turn", CreatedAt: groupStartedAt.Add(2 * time.Minute).Format(time.RFC3339Nano)},
		{MessageID: "reply", Role: "assistant", Text: "群聊回复", RunID: "group-run", CreatedAt: groupStartedAt.Add(2 * time.Minute).Format(time.RFC3339Nano)},
		{MessageID: "after", Role: "assistant", Text: "群聊后的单人回复", CreatedAt: groupStartedAt.Add(3 * time.Minute).Format(time.RFC3339Nano)},
	})

	if len(filtered) != 3 || filtered[0].MessageID != "before" || filtered[1].MessageID != "window" || filtered[2].MessageID != "after" {
		t.Fatalf("filtered group history = %+v", filtered)
	}
}

func TestGroupCueStartsNormalRunDoesNotHideChatHistory(t *testing.T) {
	cue := &agentv1.GroupCueDecision{ClientTurnId: "owner-turn", StartNormalRun: true}
	if groupCueHidesChatHistory(cue) {
		t.Fatal("normal owner Run must remain visible in chat history")
	}
	if !groupCueHidesChatHistory(&agentv1.GroupCueDecision{ClientTurnId: "group-turn", StartNormalRun: false}) {
		t.Fatal("group-only observation must remain hidden from one-to-one history")
	}
}

func createDevConsoleChatHistorySession(t *testing.T, server *Server, baseURL string, deviceID string) (robot.TokenPayload, *http.Cookie) {
	t.Helper()
	request, err := http.NewRequest(
		http.MethodPost,
		baseURL+devConsoleBasePath+"/api/session",
		strings.NewReader(`{"device_id":"`+deviceID+`","product_id":"browser-device","agent_id":"default"}`),
	)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Origin", baseURL)
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusCreated {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("session status = %d body = %s", response.StatusCode, body)
	}
	cookies := response.Cookies()
	if len(cookies) != 1 {
		t.Fatalf("session cookies = %+v", cookies)
	}
	payload, err := robot.VerifyToken(server.config.TokenSigningKey, cookies[0].Value, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	return payload, cookies[0]
}
