package httpapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"device-gateway/internal/command"
	"device-gateway/internal/robot"
)

// This optional cross-repository test runs the actual firmware tool callbacks.
// Build the peer with yaotoudiantou/tools/build_lifelike_mcp_peer.py, then set
// YTDT_MCP_PEER to its absolute executable path. Hardware services are stubs.
func TestYTDTFirmwareToolsThroughLifeLikeGateway(t *testing.T) {
	peer := os.Getenv("YTDT_MCP_PEER")
	if peer == "" {
		t.Skip("set YTDT_MCP_PEER to the compiled firmware host peer")
	}
	runPeer := func(args ...string) map[string]any {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		wire, err := exec.CommandContext(ctx, peer, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("firmware peer %v: %v: %s", args, err, wire)
		}
		var result map[string]any
		if err := json.Unmarshal(wire, &result); err != nil {
			t.Fatalf("firmware peer JSON: %v: %s", err, wire)
		}
		return result
	}
	catalog := runPeer("catalog")
	gateway, server := newTestHTTPServer(t)
	curtime := time.Now().Unix()
	request := fmt.Sprintf(`{"productId":"product_dev","deviceId":"robot_dev","curtime":%d,"checksum":%q}`,
		curtime, robot.ExpectedChecksum("robot-secret", "robot_dev", curtime))
	response, err := http.Post(server.URL+"/v1/auth/tokens", "application/json", strings.NewReader(request))
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var token struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(response.Body).Decode(&token); err != nil || response.StatusCode != http.StatusOK || token.Token == "" {
		t.Fatalf("firmware checksum auth: status=%d error=%v", response.StatusCode, err)
	}
	// Exactly the capabilities of this firmware; no PCM downlink/media WS claims.
	param := base64.StdEncoding.EncodeToString([]byte(`{"scene":"main","mcp":true,"type":"fullduplex"}`))
	client := dialRobotWSPath(t, server.URL, token.Token, "/v1/interaction?param="+url.QueryEscape(param))
	defer client.close()
	if err := client.conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	expectAction(t, client.readJSON(t), "connected")
	reply := func(frame map[string]any, result map[string]any) {
		t.Helper()
		if id, ok := frame["id"].(string); !ok || id == "" {
			t.Fatalf("YTDT parser requires string MCP id: %+v", frame)
		}
		wire, err := json.Marshal(map[string]any{"action": "mcp", "id": frame["id"], "method": frame["method"], "result": result})
		if err != nil {
			t.Fatal(err)
		}
		client.writeText(t, string(wire))
	}
	type capabilityOutcome struct {
		snapshot MCPCapabilitySnapshot
		err      error
	}
	capabilities := make(chan capabilityOutcome, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		snapshot, err := gateway.MCPCapabilities(ctx, MCPCapabilityRequest{ProductID: "product_dev", DeviceID: "device_dev"})
		capabilities <- capabilityOutcome{snapshot, err}
	}()
	initialize := client.readJSON(t)["data"].(map[string]any)
	if initialize["method"] != "initialize" {
		t.Fatalf("initialize: %+v", initialize)
	}
	reply(initialize, map[string]any{"protocolVersion": "2024-11-05", "capabilities": map[string]any{"tools": map[string]any{}}})
	list := client.readJSON(t)["data"].(map[string]any)
	if list["method"] != "tools/list" {
		t.Fatalf("tools/list: %+v", list)
	}
	reply(list, catalog)
	discovered := <-capabilities
	if discovered.err != nil {
		t.Fatal(discovered.err)
	}
	if len(discovered.snapshot.Tools) != 2 || !discovered.snapshot.hasTool("head_motion") || !discovered.snapshot.hasTool("ls.built_in.set_emotion") {
		t.Fatalf("firmware native catalog: %+v", discovered.snapshot)
	}
	for i, scenario := range []struct {
		name, argument, value, mode string
		failed                      bool
	}{
		{"head_motion", "action", "nod", "", false},
		{"head_motion", "action", "left", "", false},
		{"head_motion", "action", "right", "", false},
		{"head_motion", "action", "center", "", false},
		{"ls.built_in.set_emotion", "emotion", "happy", "", false},
		{"head_motion", "action", "nod", "busy", true},
		{"head_motion", "action", "invalid", "", true},
		{"ls.built_in.set_emotion", "emotion", "invalid", "", true},
	} {
		t.Run(fmt.Sprintf("%d_%s_%s", i, scenario.name, scenario.value), func(t *testing.T) {
			arguments := map[string]any{scenario.argument: scenario.value}
			type outcome struct {
				result MCPToolResult
				err    error
			}
			done := make(chan outcome, 1)
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				result, err := gateway.ExecuteMCPTool(ctx, MCPToolRequest{ProductID: "product_dev", DeviceID: "device_dev",
					SessionID: discovered.snapshot.SessionID, CatalogVersion: discovered.snapshot.CatalogVersion,
					ActionID: fmt.Sprintf("ytdt-%d", i), ToolName: scenario.name, Arguments: arguments})
				done <- outcome{result, err}
			}()
			frame := client.readJSON(t)["data"].(map[string]any)
			params := frame["params"].(map[string]any)
			if frame["method"] != "tools/call" || params["name"] != scenario.name ||
				params["arguments"].(map[string]any)[scenario.argument] != scenario.value {
				t.Fatalf("native arguments changed: %+v", frame)
			}
			wire, err := json.Marshal(params["arguments"])
			if err != nil {
				t.Fatal(err)
			}
			args := []string{"call", scenario.name, string(wire)}
			if scenario.mode != "" {
				args = append(args, scenario.mode)
			}
			result := runPeer(args...)
			reply(frame, result)
			completed := <-done
			want := command.StatusAckSuccess
			if scenario.failed {
				want = command.StatusAckFailed
			}
			if completed.result.Status != want || (completed.err != nil) != scenario.failed {
				t.Fatalf("native tool result: status=%s err=%v want=%s payload=%+v", completed.result.Status, completed.err, want, result)
			}
			if !scenario.failed && !strings.Contains(fmt.Sprint(completed.result.Result), "accepted:") {
				t.Fatalf("queued acceptance evidence lost: %+v", completed.result)
			}
		})
	}
}
