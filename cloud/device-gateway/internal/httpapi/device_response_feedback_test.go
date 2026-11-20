package httpapi

import (
	"fmt"
	"testing"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
)

func TestHandleResponseDecisionFeedbackDispatchesDedicatedMCPAndAcceptsAck(t *testing.T) {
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
	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"tools/call","result":{"content":[{"type":"text","text":"反馈已呈现"}],"isError":false}}`, data["id"]))
	eventually(t, func() bool {
		session.mu.Lock()
		defer session.mu.Unlock()
		return len(session.pendingMCP) == 0
	})
}

func TestPlanResponseDecisionFeedbackAppliesTextCapabilityAndDeduplicates(t *testing.T) {
	now := time.Unix(100, 0)
	session := responseFeedbackTestSession()
	decision := responseFeedbackTestDecision(now)

	plan, reason, ok := session.planResponseDecisionFeedback(decision, now)
	if !ok {
		t.Fatalf("valid feedback rejected: %s", reason)
	}
	if plan.feedbackID != "feedback-1" || plan.runID != "run-1" || plan.generation != 4 ||
		plan.playbackGeneration != 7 ||
		plan.duration != 2*time.Second || len(plan.modalities) != 1 || plan.modalities[0] != "TEXT" {
		t.Fatalf("unexpected plan: %+v", plan)
	}
	if _, reason, ok := session.planResponseDecisionFeedback(decision, now.Add(100*time.Millisecond)); ok || reason != "duplicate" {
		t.Fatalf("duplicate result ok=%v reason=%q", ok, reason)
	}
}

func TestDistinctSilentTurnsEachCreateFeedbackWithoutRateSuppression(t *testing.T) {
	now := time.Unix(100, 0)
	session := responseFeedbackTestSession()
	first := responseFeedbackTestDecision(now)
	if _, reason, ok := session.planResponseDecisionFeedback(first, now); !ok {
		t.Fatalf("first feedback rejected: %s", reason)
	}

	second := responseFeedbackTestDecision(now.Add(100 * time.Millisecond))
	second.RunId = "run-2"
	second.Execution.RunId = "run-2"
	second.Execution.ExecutionId = "execution-2"
	second.Execution.Generation = 5
	second.Feedback.FeedbackId = "feedback-2"
	session.agentStateMu.Lock()
	session.agentRunID = "run-2"
	session.agentGeneration = 5
	session.agentStateMu.Unlock()
	if plan, reason, ok := session.planResponseDecisionFeedback(second, now.Add(100*time.Millisecond)); !ok || plan.feedbackID != "feedback-2" {
		t.Fatalf("second feedback plan=%+v ok=%v reason=%s", plan, ok, reason)
	}
}

func TestPlanResponseDecisionFeedbackFeatureFlagDisablesDispatch(t *testing.T) {
	t.Setenv("DEVICE_RESPONSE_FEEDBACK_ENABLED", "false")
	if _, reason, ok := responseFeedbackTestSession().planResponseDecisionFeedback(
		responseFeedbackTestDecision(time.Now()), time.Now(),
	); ok || reason != "disabled" {
		t.Fatalf("disabled result ok=%v reason=%q", ok, reason)
	}
}

func TestPlanResponseDecisionFeedbackRejectsStaleExpiredAndUnsupportedInputs(t *testing.T) {
	now := time.Unix(100, 0)
	for _, test := range []struct {
		name   string
		mutate func(*Session, *agentv1.ResponseDecisionEvent)
		reason string
	}{
		{name: "stale generation", mutate: func(s *Session, _ *agentv1.ResponseDecisionEvent) { s.agentGeneration = 5 }, reason: "stale_generation"},
		{name: "expired", mutate: func(_ *Session, d *agentv1.ResponseDecisionEvent) { d.Feedback.ValidUntilUnixMs = now.UnixMilli() }, reason: "expired"},
		{name: "wrong trigger", mutate: func(_ *Session, d *agentv1.ResponseDecisionEvent) {
			d.Feedback.Trigger = agentv1.ResponseFeedbackTrigger_RESPONSE_FEEDBACK_TRIGGER_UNSPECIFIED
		}, reason: "unsupported_feedback_profile"},
		{name: "speak", mutate: func(_ *Session, d *agentv1.ResponseDecisionEvent) {
			d.AppliedDisposition = agentv1.ResponseDisposition_RESPONSE_DISPOSITION_SPEAK
		}, reason: "ineligible_decision"},
		{name: "tool missing", mutate: func(s *Session, _ *agentv1.ResponseDecisionEvent) {
			delete(s.mcpCatalog.tools, deviceResponseFeedbackToolName)
		}, reason: "tool_unavailable"},
	} {
		t.Run(test.name, func(t *testing.T) {
			session := responseFeedbackTestSession()
			decision := responseFeedbackTestDecision(now)
			test.mutate(session, decision)
			if _, reason, ok := session.planResponseDecisionFeedback(decision, now); ok || reason != test.reason {
				t.Fatalf("result ok=%v reason=%q, want %q", ok, reason, test.reason)
			}
		})
	}
}

func TestDeviceResponseFeedbackPreemptionInvalidatesPendingDispatch(t *testing.T) {
	now := time.Now()
	session := responseFeedbackTestSession()
	plan, reason, ok := session.planResponseDecisionFeedback(responseFeedbackTestDecision(now), now)
	if !ok {
		t.Fatalf("valid feedback rejected: %s", reason)
	}
	if reason, current := session.deviceResponseFeedbackPlanCurrent(plan, now); !current {
		t.Fatalf("fresh plan is not current: %s", reason)
	}
	session.preemptDeviceResponseFeedback("new_asr")
	if reason, current := session.deviceResponseFeedbackPlanCurrent(plan, now); current || reason != "preempted" {
		t.Fatalf("preempted plan current=%v reason=%q", current, reason)
	}
}

func TestDeviceResponseFeedbackArgumentsOmitMissingPlaybackFence(t *testing.T) {
	arguments := deviceResponseFeedbackArguments(deviceResponseFeedbackPlan{
		feedbackID: "feedback-1", modalities: []string{"TEXT"},
		duration: 2 * time.Second,
	})
	if _, found := arguments["playback_generation"]; found {
		t.Fatalf("zero playback generation must not be emitted: %#v", arguments)
	}
}

func responseFeedbackTestSession() *Session {
	return &Session{
		agentRunID: "run-1", agentGeneration: 4, playbackGeneration: 7,
		deviceFeedbackSeen: make(map[string]time.Time),
		mcpCatalog: mcpCatalog{tools: map[string]MCPTool{
			deviceResponseFeedbackToolName: {
				Name: deviceResponseFeedbackToolName,
				InputSchema: map[string]any{"properties": map[string]any{
					"semantic":   map[string]any{"enum": []any{"ACKNOWLEDGED_SILENCE"}},
					"modalities": map[string]any{"items": map[string]any{"enum": []any{"TEXT"}}},
				}},
			},
		}},
	}
}

func responseFeedbackTestDecision(now time.Time) *agentv1.ResponseDecisionEvent {
	return &agentv1.ResponseDecisionEvent{
		RunId: "run-1", AppliedDisposition: agentv1.ResponseDisposition_RESPONSE_DISPOSITION_SILENT,
		Mode: agentv1.ResponseDecisionMode_RESPONSE_DECISION_ENFORCE, ReasonCode: "FAST_DECIDE_OK",
		Execution: &agentv1.ExecutionRef{RunId: "run-1", ExecutionId: "execution-1", Generation: 4},
		Feedback: &agentv1.ResponseFeedback{
			FeedbackId: "feedback-1", Code: agentv1.ResponseFeedbackCode_RESPONSE_FEEDBACK_ACKNOWLEDGED_SILENCE,
			Trigger:             agentv1.ResponseFeedbackTrigger_RESPONSE_FEEDBACK_TURN_SILENT,
			PresentationProfile: deviceResponseFeedbackProfile,
			PreferredModalities: []agentv1.ResponseFeedbackModality{
				agentv1.ResponseFeedbackModality_RESPONSE_FEEDBACK_TEXT,
				agentv1.ResponseFeedbackModality_RESPONSE_FEEDBACK_EXPRESSION,
				agentv1.ResponseFeedbackModality_RESPONSE_FEEDBACK_MOTION,
			},
			DurationMs: 2000, ValidUntilUnixMs: now.Add(3 * time.Second).UnixMilli(),
			PolicyVersion: deviceResponseFeedbackPolicy,
		},
	}
}
