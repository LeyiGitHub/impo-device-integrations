package httpapi

import (
	speechidentityv1 "device-gateway/api/gen/speechidentity/v1"
	"device-gateway/internal/robot"
	"device-gateway/internal/voicecoord"
	"encoding/json"
	"testing"
	"time"
)

func TestDeviceIdleNegotiationAndLegacyFallback(t *testing.T) {
	var p robot.InteractionParam
	if err := json.Unmarshal([]byte(`{"device_idle_window":true,"voice_state_snapshot":true}`), &p); err != nil {
		t.Fatal(err)
	}
	s := &Session{param: p, interactionKnown: true, interactionContinuous: true, followupIdleSeconds: 60}
	if !s.deviceOwnsIdleWindow() || s.followupIdleTimeout() != 0 {
		t.Fatal("device handoff missing")
	}
	s.param.VoiceStateSnapshot = false
	if s.deviceOwnsIdleWindow() || s.followupIdleTimeout() != time.Minute {
		t.Fatal("legacy fallback lost")
	}
	s.param.VoiceStateSnapshot = true
	s.groupModeActive = true
	if s.deviceOwnsIdleWindow() {
		t.Fatal("group mode handed off")
	}
}
func TestDeviceIdleStaleTimerAndStopKeepCapture(t *testing.T) {
	s, _ := newPhase6SemanticEOUTestSession(t, &phase6SemanticEOUClassifierFake{}, time.Second)
	s.param.DeviceIdleWindow = true
	s.param.VoiceStateSnapshot = true
	s.interactionKnown = true
	s.interactionContinuous = true
	s.followupIdleSeconds = 60
	s.captureActive = true
	s.audioAwaiting = true
	s.followupWindow.ExpiresAt = time.Now().Add(-time.Hour)
	s.followupWindow.Config.Enabled = true
	if _, enabled := s.followupGateDeadline(); enabled {
		t.Fatal("expired gateway window active")
	}
	if s.startFollowupWindowAfterRun("run") || s.resetFollowupWindowAfterPlaybackInterruption(time.Now(), 1, 7, "run") {
		t.Fatal("legacy window recreated")
	}
	s.handleFollowupIdleTimeout(7, "stale", time.Minute, false)
	if !s.captureActive || !s.audioAwaiting {
		t.Fatal("stale timer closed capture")
	}
	if !s.consumePhase6VoiceControl(&speechidentityv1.RecognizeEvent{Text: "闭嘴。", Revision: 1}) {
		t.Fatal("stop not consumed")
	}
	if !s.captureActive || s.followupConversationEnded {
		t.Fatal("stop ended dialogue")
	}
	if got := s.decideFollowupGate("继续说", time.Now(), time.Now()); got.Action != followupGateBypass {
		t.Fatalf("next turn blocked: %+v", got)
	}
	if s.voiceStateProjectionData()["idle_window_owner"] != "device" {
		t.Fatal("ownership not projected")
	}
}
func TestDeviceIdleExplicitEndPublishesTerminal(t *testing.T) {
	s, _ := newPhase6SemanticEOUTestSession(t, &phase6SemanticEOUClassifierFake{}, time.Second)
	s.param.DeviceIdleWindow = true
	s.param.VoiceStateSnapshot = true
	s.interactionKnown = true
	s.interactionContinuous = true
	s.captureActive = true
	if s.coordinatorSnapshot().SessionState != voicecoord.SessionActive {
		s.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventActivateSession, SessionGeneration: 1, CoordinatorEpoch: 1})
	}
	if s.coordinatorSnapshot().SessionState != voicecoord.SessionActive {
		t.Fatal("test session not active")
	}
	before := s.coordinatorSnapshot()
	s.endContinuousConversation("test", "")
	if s.captureActive || !s.followupConversationEnded {
		t.Fatal("explicit end did not stop capture")
	}
	snap := s.coordinatorSnapshot()
	if snap.SessionState == voicecoord.SessionActive {
		t.Fatal("session still active")
	}
	if got := s.voiceStateProjectionData()["phase"]; got != "SESSION_ENDED" {
		t.Fatalf("phase=%v", got)
	}
	if !s.ensureLogicalVoiceSessionActive("test_wake") {
		t.Fatal("wake rejected")
	}
	after := s.coordinatorSnapshot()
	if after.SessionState != voicecoord.SessionActive || after.SessionGeneration <= before.SessionGeneration || after.OutputGeneration <= before.OutputGeneration {
		t.Fatal("wake did not fence old session")
	}
	if s.coordinator.Dispatch(voicecoord.Event{Kind: voicecoord.EventBeginSessionEnd, SessionGeneration: before.SessionGeneration, CoordinatorEpoch: before.CoordinatorEpoch}).Accepted {
		t.Fatal("old generation affected new session")
	}

}
