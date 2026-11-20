package httpapi

import (
	"fmt"
	"testing"
	"time"
)

func TestIgnoredFeedbackRecordsFailedAcknowledgement(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	client := dialRobotWS(t, httpServer.URL, issueTokenForTest(t))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")
	session := srv.latestSession("tenant_dev", "device_dev")
	if session == nil {
		t.Fatal("missing session")
	}
	session.agentStateMu.Lock()
	session.agentRunID = "run-1"
	session.agentGeneration = 4
	session.playbackGeneration = 7
	session.agentStateMu.Unlock()
	session.setMCPCatalog(responseFeedbackTestSession().mcpCatalog.tools, time.Now())

	session.handleResponseDecisionFeedback(responseFeedbackTestDecision(time.Now()))
	frame := client.readJSON(t)
	expectAction(t, frame, "mcp")
	data := frame["data"].(map[string]any)
	params := data["params"].(map[string]any)
	if data["method"] != "tools/call" || params["name"] != deviceResponseFeedbackToolName {
		t.Fatalf("unexpected MCP frame: %#v", frame)
	}
	arguments := params["arguments"].(map[string]any)
	modalities, _ := arguments["modalities"].([]any)
	if arguments["feedback_id"] != "feedback-1" ||
		arguments["semantic"] != deviceResponseFeedbackSemantic ||
		arguments["profile"] != deviceResponseFeedbackProfile ||
		arguments["text"] != deviceResponseFeedbackText ||
		arguments["text_style"] != deviceResponseFeedbackTextStyle ||
		arguments["duration_ms"] != float64(2000) ||
		arguments["playback_generation"] != float64(7) ||
		len(modalities) != 1 || modalities[0] != "TEXT" {
		t.Fatalf("unexpected feedback arguments: %#v", arguments)
	}
	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"tools/call","result":{"structuredContent":{"status":"ignored","reason":"stale_generation"},"isError":false}}`, data["id"]))
	eventually(t, func() bool {
		session.mu.Lock()
		defer session.mu.Unlock()
		record, ok := srv.commands.Get(session.TenantID, data["id"].(string))
		return len(session.pendingMCP) == 0 && ok && record.Status == "ack_failed" && record.ErrorCode == "DEVICE_FEEDBACK_IGNORED"
	})
}
