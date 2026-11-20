package httpapi

import (
	"testing"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
	"google.golang.org/protobuf/types/known/structpb"
)

func TestResolveAgentExpressionUsesDeviceEnumAndBoundsDuration(t *testing.T) {
	session := &Session{agentRunID: "run-1", agentGeneration: 4}
	session.setMCPCatalog(map[string]MCPTool{
		deviceEmotionToolName: {
			Name: deviceEmotionToolName,
			InputSchema: map[string]any{"properties": map[string]any{
				"emotion": map[string]any{"type": "string", "enum": []any{"伤心", "等待"}},
			}},
		},
	}, time.Now())
	now := time.Now()
	parameters := map[string]any{
		"kind": "expression", "semantic_expression": "STRESS", "duration_ms": "9000",
	}
	intent := &agentv1.BodyIntent{
		Confidence: 0.82, ValidUntilUnixMs: now.Add(time.Second).UnixMilli(),
		Execution: &agentv1.ExecutionRef{RunId: "run-1", Generation: 4},
	}

	emotion, duration, reason, ok := session.resolveAgentExpression(intent, parameters, now)
	if !ok || reason != "" || emotion != "伤心" || duration != 5*time.Second {
		t.Fatalf("resolveAgentExpression() = (%q, %s, %q, %v)", emotion, duration, reason, ok)
	}
}

func TestResolveAgentExpressionRejectsExpiredOrStaleRun(t *testing.T) {
	session := &Session{agentRunID: "run-current", agentGeneration: 2}
	session.setMCPCatalog(map[string]MCPTool{
		deviceEmotionToolName: {Name: deviceEmotionToolName},
	}, time.Now())
	now := time.Now()
	parameters := map[string]any{"kind": "expression", "semantic_expression": "HAPPY"}

	for _, test := range []struct {
		name       string
		runID      string
		generation uint64
		validUntil time.Time
		wantReason string
	}{
		{name: "stale run", runID: "run-old", generation: 2, validUntil: now.Add(time.Second), wantReason: "stale_run"},
		{name: "stale generation", runID: "run-current", generation: 1, validUntil: now.Add(time.Second), wantReason: "stale_generation"},
		{name: "expired", runID: "run-current", generation: 2, validUntil: now.Add(-time.Millisecond), wantReason: "expired"},
	} {
		t.Run(test.name, func(t *testing.T) {
			intent := &agentv1.BodyIntent{
				Confidence: 0.9, ValidUntilUnixMs: test.validUntil.UnixMilli(),
				Execution: &agentv1.ExecutionRef{RunId: test.runID, Generation: test.generation},
			}
			if _, _, reason, ok := session.resolveAgentExpression(intent, parameters, now); ok || reason != test.wantReason {
				t.Fatalf("resolveAgentExpression() ok=%v reason=%q, want false/%q", ok, reason, test.wantReason)
			}
		})
	}
}

func TestHandleAgentBodyIntentDispatchesLeasedDeviceExpression(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	client := dialRobotWS(t, httpServer.URL, issueTokenForTest(t))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")
	session := srv.latestSession("tenant_dev", "device_dev")
	if session == nil {
		t.Fatal("expected active session")
	}
	session.setMCPCatalog(map[string]MCPTool{
		deviceEmotionToolName: {
			Name: deviceEmotionToolName,
			InputSchema: map[string]any{"properties": map[string]any{
				"emotion": map[string]any{"enum": []any{"开心", "大笑"}},
			}},
		},
	}, time.Now())
	session.agentStateMu.Lock()
	session.agentRunID = "run-expression"
	session.agentGeneration = 7
	session.agentStateMu.Unlock()
	parameters, err := structpb.NewStruct(map[string]any{
		"kind": "expression", "semantic_expression": "HAPPY", "duration_ms": "3200",
	})
	if err != nil {
		t.Fatal(err)
	}

	session.handleAgentEvent(&agentv1.AgentRuntimeEvent{
		Body: &agentv1.AgentRuntimeEvent_BodyIntent{BodyIntent: &agentv1.BodyIntent{
			Intent: agentv1.BodyIntentType_BODY_INTENT_NOD, Parameters: parameters, Confidence: 0.8,
			ValidUntilUnixMs: time.Now().Add(time.Second).UnixMilli(),
			Execution:        &agentv1.ExecutionRef{RunId: "run-expression", Generation: 7},
		}},
	})

	frame := client.readJSON(t)
	expectAction(t, frame, "mcp")
	data := frame["data"].(map[string]any)
	params := data["params"].(map[string]any)
	arguments := params["arguments"].(map[string]any)
	if params["name"] != deviceEmotionToolName || arguments["emotion"] != "开心" || arguments["duration_ms"] != float64(3200) {
		t.Fatalf("unexpected expression MCP call: %+v", frame)
	}

	// TTS audio is delivered asynchronously after BodyIntent. Its legacy text
	// classifier must not overwrite the higher-priority model expression.
	session.setDeviceEmotionForSpeech("哈哈，这个办法挺好。", "late_tts_delivery")
	session.agentStateMu.Lock()
	currentEmotion, currentPriority := session.deviceEmotionCurrent, session.deviceEmotionPriority
	session.agentStateMu.Unlock()
	if currentEmotion != "开心" || currentPriority != deviceEmotionPriorityDialog {
		t.Fatalf("late TTS heuristic replaced dialogue expression: emotion=%q priority=%d",
			currentEmotion, currentPriority)
	}
}

func TestCanonicalPresentationSuppressesLegacyTTSExpressionClassifier(t *testing.T) {
	session := &Session{}
	tts := &agentv1.TtsText{DeliveryId: "delivery-v2", Text: "哈哈，这个办法太好了。"}
	session.markPresentationManagedTTS(tts.GetDeliveryId())
	session.setDeviceEmotionForTTS(tts, "tts_deliver", true)

	session.agentStateMu.Lock()
	emotion := session.deviceEmotionCurrent
	_, retained := session.presentationManagedTTS[tts.GetDeliveryId()]
	session.agentStateMu.Unlock()
	if emotion != "" {
		t.Fatalf("legacy classifier selected %q for canonical V2 TTS", emotion)
	}
	if retained {
		t.Fatal("terminal V2 delivery marker was not released")
	}
}
