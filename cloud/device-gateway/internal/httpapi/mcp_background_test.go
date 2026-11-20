package httpapi

import (
	"fmt"
	"testing"
	"time"

	"device-gateway/internal/robot"
)

func TestMCPBackgroundCatalogOutlivesRPCDialWithoutBlockingTurn(t *testing.T) {
	cfg := testConfig()
	cfg.AgentRuntime.DialTimeout = 200 * time.Millisecond
	srv, httpServer := newTestHTTPServerWithConfig(t, cfg)
	defer srv.Close()
	agent := newCallbackAgentRuntime()
	srv.agent = agent
	client := dialRobotWS(t, httpServer.URL, issueTokenForTest(t))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")
	initialize := client.readJSON(t)["data"].(map[string]any)
	session := srv.latestSession("tenant_dev", "device_dev")
	started := time.Now()
	session.startAgentTurn("你好")
	select {
	case <-agent.turns:
		if time.Since(started) >= 100*time.Millisecond {
			t.Fatal("background MCP delayed the conversation")
		}
	case <-time.After(100 * time.Millisecond):
		t.Fatal("conversation waited for the device catalog")
	}
	// Both device responses arrive later than the RPC dial deadline. Neither
	// should become an unmatched response or discard the current catalog.
	time.Sleep(250 * time.Millisecond)
	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"initialize","result":{}}`, initialize["id"]))
	list := client.readJSON(t)["data"].(map[string]any)
	if list["method"] != "tools/list" {
		t.Fatalf("expected tools/list, got %v", list)
	}
	time.Sleep(250 * time.Millisecond)
	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"tools/list","result":{"tools":[{"name":"ls.get_device_info"}]}}`, list["id"]))
	eventually(t, session.hasMCPCatalog)
}

func TestMCPBackgroundInteractionSyncOutlivesRPCDial(t *testing.T) {
	cfg := testConfig()
	cfg.AgentRuntime.DialTimeout = 200 * time.Millisecond
	srv, httpServer := newTestHTTPServerWithConfig(t, cfg)
	defer srv.Close()
	client := dialRobotWS(t, httpServer.URL, issueTokenForTest(t))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")
	session := srv.latestSession("tenant_dev", "device_dev")
	session.applyDeviceInteractionConfigAsync(normalizedConsumerInteractionConfig{Mode: "half_duplex", FollowupIdleSeconds: 15})
	initialize := client.readJSON(t)["data"].(map[string]any)
	time.Sleep(250 * time.Millisecond)
	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"initialize","result":{}}`, initialize["id"]))
	list := client.readJSON(t)["data"].(map[string]any)
	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"tools/list","result":{"tools":[{"name":"ls.built_in.switch_full_duplex_v2"},{"name":"ls.built_in.set_interaction_config"}]}}`, list["id"]))
	for range 2 {
		call := client.readJSON(t)["data"].(map[string]any)
		if call["method"] != "tools/call" {
			t.Fatalf("expected configuration call, got %v", call)
		}
		time.Sleep(250 * time.Millisecond)
		client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"tools/call","result":{"content":"ok"}}`, call["id"]))
	}
	eventually(t, func() bool {
		session.mu.Lock()
		defer session.mu.Unlock()
		return session.deviceInteractionModeSynced == "half_duplex:15" && session.deviceInteractionModeSyncedEpoch == 1
	})
}

func TestMCPBackgroundWorkCannotPublishAfterCancelOrConnectionReplacement(t *testing.T) {
	for _, operation := range []string{"catalog", "mode_then_timeout", "final_mode_ack"} {
		for _, stop := range []string{"cancel", "replace"} {
			t.Run(operation+"/"+stop, func(t *testing.T) {
				srv, httpServer := newTestHTTPServer(t)
				defer srv.Close()
				client := dialRobotWS(t, httpServer.URL, issueTokenForTest(t))
				defer client.close()
				expectAction(t, client.readJSON(t), "connected")
				session := srv.latestSession("tenant_dev", "device_dev")
				var reply robot.AIUIAction
				if operation == "catalog" {
					session.startMCPCatalogRefresh("test")
					initialize := client.readJSON(t)["data"].(map[string]any)
					client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"initialize","result":{}}`, initialize["id"]))
					list := client.readJSON(t)["data"].(map[string]any)
					reply = robot.AIUIAction{ID: list["id"].(string), Method: "tools/list", Result: map[string]any{"tools": []any{map[string]any{"name": "late-tool"}}}}
				} else {
					session.setMCPCatalog(map[string]MCPTool{
						"ls.built_in.switch_full_duplex_v2":  {Name: "ls.built_in.switch_full_duplex_v2"},
						"ls.built_in.set_interaction_config": {Name: "ls.built_in.set_interaction_config"},
					}, time.Now())
					config := normalizedConsumerInteractionConfig{Mode: "half_duplex"}
					if operation == "mode_then_timeout" {
						config.FollowupIdleSeconds = 15
					}
					session.applyDeviceInteractionConfigAsync(config)
					call := client.readJSON(t)["data"].(map[string]any)
					reply = robot.AIUIAction{ID: call["id"].(string), Method: "tools/call", Result: map[string]any{"content": "ok"}}
				}
				if stop == "cancel" {
					session.cancel()
				} else {
					// Simulate an old response already decoded while replacement
					// advances the connection fence, before the waiter resumes.
					session.controlMu.Lock()
					session.controlEpoch++
					session.signalControlChangedLocked()
					session.controlMu.Unlock()
				}
				session.handleMCP(reply)
				if operation == "catalog" {
					eventually(t, func() bool { return !session.mcpCatalogRefreshInFlight.Load() })
					if session.hasMCPCatalog() {
						t.Fatal("late discovery published a stale/cancelled catalog")
					}
				} else {
					assertNoDeviceWebSocketFrame(t, client)
					session.mu.Lock()
					key, epoch := session.deviceInteractionModeSynced, session.deviceInteractionModeSyncedEpoch
					session.mu.Unlock()
					if key != "" || epoch != 0 {
						t.Fatalf("late configuration marked the replacement synced: %q epoch=%d", key, epoch)
					}
				}
			})
		}
	}
}
