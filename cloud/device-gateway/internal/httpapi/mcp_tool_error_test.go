package httpapi

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/url"
	"testing"
	"time"

	"device-gateway/internal/command"
)

func TestMCPApplicationErrorPreservesFailureAndDoesNotProjectVolume(t *testing.T) {
	for _, protocol := range []string{"", "2024-11-05"} {
		t.Run("protocol_"+protocol, func(t *testing.T) {
			gateway, server := newTestHTTPServer(t)
			param := base64.StdEncoding.EncodeToString([]byte(fmt.Sprintf(
				`{"scene":"main","mcp":true,"tool_protocol_version":%q}`, protocol)))
			client := dialRobotWSPath(t, server.URL, issueTokenForTest(t), "/v1/interaction?param="+url.QueryEscape(param))
			defer client.close()
			expectAction(t, client.readJSON(t), "connected")
			session := gateway.latestSessionForDevice("device_dev")
			if session == nil {
				t.Fatal("missing session")
			}
			session.setMCPCatalog(map[string]MCPTool{"ls.set_volume": {Name: "ls.set_volume"}}, time.Now())
			capability, err := gateway.deviceMCPCapabilitySnapshot(session)
			if err != nil {
				t.Fatal(err)
			}
			type outcome struct {
				result MCPToolResult
				err    error
			}
			done := make(chan outcome, 1)
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				result, err := gateway.ExecuteMCPTool(ctx, MCPToolRequest{ProductID: "product_dev", DeviceID: "device_dev",
					SessionID: capability.SessionID, CatalogVersion: capability.CatalogVersion,
					ActionID: "failed-volume", ToolName: "ls.set_volume", Arguments: map[string]any{"intent": "set", "value": "90"}})
				done <- outcome{result, err}
			}()
			frame := client.readJSON(t)["data"].(map[string]any)
			// Both protocol versions carry CallToolResult at the same result level.
			client.writeText(t, fmt.Sprintf(`{"action":"mcp","id":%q,"method":"tools/call","result":{"isError":true,"volume":90,"content":[{"type":"text","text":"speaker busy"}]}}`, frame["id"]))
			completed := <-done
			if completed.err == nil || completed.result.Status != command.StatusAckFailed ||
				completed.result.ErrorCode != "MCP_TOOL_ERROR" || completed.result.ErrorMessage != "speaker busy" {
				t.Fatalf("failed tool result: %+v err=%v", completed.result, completed.err)
			}
			if mcp, ok := completed.result.Result["mcp"].(map[string]any); !ok || mcp["isError"] != true {
				t.Fatalf("lost device evidence: %+v", completed.result)
			}
			if twin, found := gateway.twins.Get("tenant_dev", "device_dev"); found && twin.ReportedStatus["volume"] != nil {
				t.Fatalf("failed command projected success state: %+v", twin.ReportedStatus)
			}
		})
	}
}

func TestMCPApplicationErrorRequiresBooleanAndHasFallbackMessage(t *testing.T) {
	for _, value := range []any{nil, false, "true", 1} {
		if message, failed := mcpToolFailureMessage(map[string]any{"isError": value}); failed || message != "" {
			t.Fatalf("non-error %v marked failed: %q", value, message)
		}
	}
	if message, failed := mcpToolFailureMessage(map[string]any{"isError": true}); !failed || message == "" {
		t.Fatal("missing content must retain application failure")
	}
}
