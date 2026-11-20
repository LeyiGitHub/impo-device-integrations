package httpapi

import (
	"testing"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
	"google.golang.org/protobuf/types/known/structpb"
)

func TestHandleAgentSkillPresentationDispatchesOnlyUnifiedCapability(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	client := dialRobotWS(t, httpServer.URL, issueTokenForTest(t))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")
	session := srv.latestSession("tenant_dev", "device_dev")
	if session == nil {
		t.Fatal("missing session")
	}
	session.agentStateMu.Lock()
	session.agentRunID = "run-presentation"
	session.agentGeneration = 7
	session.agentStateMu.Unlock()
	session.setMCPCatalog(map[string]MCPTool{
		agentSkillPresentationTool: {Name: agentSkillPresentationTool, InputSchema: map[string]any{"type": "object"}},
	}, time.Now())
	parameters, err := structpb.NewStruct(map[string]any{
		"kind": "skill_presentation", "presentation_id": "presentation-1", "target": "shared_canvas", "state": "preparing", "ttl_ms": "3000",
	})
	if err != nil {
		t.Fatal(err)
	}
	session.handleAgentEvent(&agentv1.AgentRuntimeEvent{Body: &agentv1.AgentRuntimeEvent_BodyIntent{BodyIntent: &agentv1.BodyIntent{
		Intent: agentv1.BodyIntentType_BODY_INTENT_IDLE_GESTURE, Parameters: parameters, Confidence: 0.92,
		ValidUntilUnixMs: time.Now().Add(time.Second).UnixMilli(), Execution: &agentv1.ExecutionRef{RunId: "run-presentation", Generation: 7},
	}}})

	frame := client.readJSON(t)
	expectAction(t, frame, "mcp")
	data := frame["data"].(map[string]any)
	if data["method"] != "tools/call" {
		t.Fatalf("method=%v frame=%#v", data["method"], frame)
	}
	params := data["params"].(map[string]any)
	if params["name"] != agentSkillPresentationTool {
		t.Fatalf("tool=%v params=%#v", params["name"], params)
	}
	arguments := params["arguments"].(map[string]any)
	if arguments["presentation_id"] != "presentation-1" || arguments["target"] != "shared_canvas" || arguments["state"] != "preparing" || arguments["ttl_ms"] != float64(3000) {
		t.Fatalf("arguments=%#v", arguments)
	}
}

func TestResolveAgentSkillPresentationRejectsArbitraryOrExpiredInputs(t *testing.T) {
	session := &Session{}
	session.agentRunID = "run-1"
	session.agentGeneration = 1
	base := &agentv1.BodyIntent{Confidence: 0.9, ValidUntilUnixMs: time.Now().Add(time.Second).UnixMilli(), Execution: &agentv1.ExecutionRef{RunId: "run-1", Generation: 1}}
	if _, _, _, _, reason, ok := session.resolveAgentSkillPresentation(base, map[string]any{"presentation_id": "p", "target": "shared_canvas", "state": "preparing", "ttl_ms": "6000"}, time.Now()); ok || reason != "invalid_ttl" {
		t.Fatalf("ttl resolution ok=%v reason=%q", ok, reason)
	}
	if _, _, _, _, reason, ok := session.resolveAgentSkillPresentation(base, map[string]any{"presentation_id": "p", "target": "shared_canvas", "state": "bad/state", "ttl_ms": "1000"}, time.Now()); ok || reason != "invalid_state" {
		t.Fatalf("state resolution ok=%v reason=%q", ok, reason)
	}
}
