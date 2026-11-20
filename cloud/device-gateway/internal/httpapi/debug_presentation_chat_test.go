package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDebugPresentationChatCurrentAuthenticatedSessionOnly(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	client := dialRobotWS(t, httpServer.URL, issueTokenForTest(t))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")
	session := srv.latestActiveSession()
	if session == nil {
		t.Fatal("missing session")
	}
	var gotPath, gotSession string
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotSession = r.URL.Path, r.URL.Query().Get("session_id")
		writeJSON(w, http.StatusOK, devConsoleChatHistoryResponse{
			DeviceID: session.DeviceID, CurrentSessionID: session.ID,
			Messages: []devConsoleChatHistoryMessage{
				{MessageID: "user-1", Role: "user", Text: "请点头", RunID: "run-1"},
				{MessageID: "assistant-1", Role: "assistant", Text: "好的。", RunID: "run-1"},
			},
		})
	}))
	defer agent.Close()
	srv.config.AgentRuntime.ManagementURL = agent.URL
	for _, tc := range []struct {
		path, token string
		want        int
	}{
		{"/debug/agent/presentation-chat?session_id=" + session.ID, "wrong", 401},
		{"/debug/agent/presentation-chat", srv.config.DebugToken, 400},
		{"/debug/agent/presentation-chat?session_id=other", srv.config.DebugToken, 409},
		{"/debug/agent/presentation-chat?session_id=" + session.ID, srv.config.DebugToken, 200},
	} {
		r := httptest.NewRequest(http.MethodGet, tc.path, nil)
		r.Header.Set("X-Debug-Token", tc.token)
		w := httptest.NewRecorder()
		srv.handleDebugPresentationChat(w, r)
		if w.Code != tc.want {
			t.Fatalf("%s: %d (%s), want %d", tc.path, w.Code, w.Body.String(), tc.want)
		}
		if tc.want == 200 {
			var body struct {
				SessionID string `json:"session_id"`
				Messages  []struct {
					Text string `json:"text"`
				} `json:"messages"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body.SessionID != session.ID || len(body.Messages) != 2 || body.Messages[1].Text != "好的。" || strings.Contains(w.Body.String(), "Sessions") {
				t.Fatalf("bad scoped history: %v %s", err, w.Body.String())
			}
		}
	}
	if gotPath != "/internal/runtime/v1/devices/"+session.DeviceID+"/chat-history" || gotSession != session.ID {
		t.Fatalf("upstream scope: %s %s", gotPath, gotSession)
	}
}

func TestDebugPresentationChatRejectsUpstreamScopeMismatch(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	client := dialRobotWS(t, httpServer.URL, issueTokenForTest(t))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")
	session := srv.latestActiveSession()
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, devConsoleChatHistoryResponse{
			DeviceID: "another-device", CurrentSessionID: session.ID,
			Messages: []devConsoleChatHistoryMessage{{MessageID: "private", Role: "user", Text: "private"}},
		})
	}))
	defer agent.Close()
	srv.config.AgentRuntime.ManagementURL = agent.URL
	r := httptest.NewRequest(http.MethodGet, "/debug/agent/presentation-chat?session_id="+session.ID, nil)
	r.Header.Set("X-Debug-Token", srv.config.DebugToken)
	w := httptest.NewRecorder()
	srv.handleDebugPresentationChat(w, r)
	if w.Code != http.StatusBadGateway || strings.Contains(w.Body.String(), "private") {
		t.Fatalf("scope mismatch leaked history: status=%d body=%s", w.Code, w.Body.String())
	}
}
