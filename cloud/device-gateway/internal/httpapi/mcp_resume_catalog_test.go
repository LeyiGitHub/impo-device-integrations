package httpapi

import (
	"fmt"
	"testing"
	"time"
)

func TestMCPControlResumeReloadsUpdatedApplicationCatalog(t *testing.T) {
	server, httpServer := newTestHTTPServer(t)
	server.agent = newCallbackAgentRuntime()
	server.config.WebSocketResumeGrace = time.Second
	token := issueTokenForTest(t)
	first := dialRobotWS(t, httpServer.URL, token)
	defer first.close()
	hello := first.readJSON(t)
	expectAction(t, hello, "connected")
	sessionID := hello["control_session_id"].(string)
	initialize := first.readJSON(t)["data"].(map[string]any)
	if initialize["method"] != "initialize" {
		t.Fatalf("first catalog initialization = %+v", initialize)
	}
	first.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"initialize","result":{}}`, initialize["id"]))
	list := first.readJSON(t)["data"].(map[string]any)
	first.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"tools/list","result":{"tools":[{"name":"old_tool"}]}}`, list["id"]))
	session := server.sessionByID(sessionID)
	eventually(t, func() bool { return session.hasMCPTool("old_tool") })
	first.close()

	second := dialRobotWS(t, httpServer.URL, token)
	defer second.close()
	hello = second.readJSON(t)
	if hello["resumed"] != true || hello["control_session_id"] != sessionID {
		t.Fatalf("application reconnect did not resume original session: %+v", hello)
	}
	if session.hasMCPTool("old_tool") {
		t.Fatal("replacement application retained the old cached tool catalog")
	}
	initialize = second.readJSON(t)["data"].(map[string]any)
	if initialize["method"] != "initialize" {
		t.Fatalf("replacement catalog initialization = %+v", initialize)
	}
	second.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"initialize","result":{}}`, initialize["id"]))
	list = second.readJSON(t)["data"].(map[string]any)
	second.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"tools/list","result":{"tools":[{"name":"impo_delegate"}]}}`, list["id"]))
	eventually(t, func() bool { return session.hasMCPTool("impo_delegate") })
	if session.hasMCPTool("old_tool") {
		t.Fatal("replacement catalog still contains a retired tool")
	}
}
