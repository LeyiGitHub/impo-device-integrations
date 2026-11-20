package httpapi

import (
	"context"
	agentv1 "device-gateway/api/gen/agent/v1"
	"device-gateway/internal/phase6"
	"device-gateway/internal/robot"
	"testing"
)

func TestTouchAttentionOneTurnScopeAndReplay(t *testing.T) {
	s := responseTestSession(t, "fastdecide", "http://127.0.0.1/unused")
	s.ID = "control"
	s.interactionKnown = true
	s.interactionContinuous = true
	s.currentCID = "capture"
	s.captureActive = true
	s.voiceConversationContextID = "history-kept"
	s.voiceConversationTurnCount = 8
	a := robot.AIUIAction{ID: "touch-1", CID: "capture", ControlSessionID: "control", Event: "head"}
	if !s.acceptTouchAttention(a) {
		t.Fatal("rejected")
	}
	if d := s.responseDecisionForCommittedTurn(); d.GetPolicy() != agentv1.ResponseDecisionPolicy_RESPONSE_DECISION_FORCE_SPEAK || d.GetConversationContextId() != "history-kept" {
		t.Fatal(d)
	}
	s.noteResponseDecisionTurnSubmitted("history-kept")
	if !s.acceptTouchAttention(a) {
		t.Fatal("retry must be acknowledged")
	}
	if s.responseDecisionForCommittedTurn().GetPolicy() != agentv1.ResponseDecisionPolicy_RESPONSE_DECISION_TURN_ADMISSION_V2 {
		t.Fatal("replay rearmed")
	}
	a.ID = "touch-2"
	a.CID = "old"
	if s.acceptTouchAttention(a) {
		t.Fatal("stale capture")
	}
	a.CID = "capture"
	a.ControlSessionID = "old"
	if s.acceptTouchAttention(a) {
		t.Fatal("stale control")
	}
	a.ControlSessionID = "control"
	s.captureActive = false
	if s.acceptTouchAttention(a) {
		t.Fatal("sleep")
	}
}

func TestPhase6TouchAttentionUsesOneTurnAndRejectsReplay(t *testing.T) {
	s := responseTestSession(t, "fastdecide", "http://127.0.0.1/unused")
	s.interactionKnown = true
	s.interactionContinuous = true
	s.captureActive = true
	s.currentCID = "capture"
	s.voiceConversationContextID = "context"
	s.recordPhase6QuietControl("闭嘴", "stop")
	a := robot.AIUIAction{ID: "touch", CID: s.currentCID, ControlSessionID: s.ID, Event: "head"}
	if !s.acceptTouchAttention(a) {
		t.Fatal("touch rejected")
	}
	v, err := s.beginPhase6ResponseDecision(context.Background(), phase6.RuntimeTurn{ClientTurnID: "after-touch", Text: "继续"}, nil).await(context.Background())
	if err != nil || !v.Speak || v.Reason != "TOUCH_ATTENTION" {
		t.Fatalf("verdict=%+v err=%v", v, err)
	}
	if !s.acceptTouchAttention(a) || s.phase6TouchPending {
		t.Fatal("duplicate touch rearmed exemption")
	}
	a.ID = "next"
	if !s.acceptTouchAttention(a) {
		t.Fatal("new touch rejected")
	}
	s.voiceConversationContextID = "new-context"
	s.recordPhase6QuietControl("闭嘴", "new-stop")
	if s.phase6TouchPending {
		t.Fatal("old touch survived new quiet context")
	}
}
