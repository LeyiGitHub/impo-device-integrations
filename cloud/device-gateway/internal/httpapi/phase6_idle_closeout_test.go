package httpapi

import (
	"encoding/json"
	"testing"
	"time"

	"device-gateway/internal/robot"
	"device-gateway/internal/voicecoord"
)

func idleCloseoutSession(t *testing.T) *Session {
	t.Helper()
	s, _ := newPhase6SemanticEOUTestSession(t, &phase6SemanticEOUClassifierFake{}, time.Second)
	s.interactionKnown, s.interactionContinuous = true, true
	s.interactionMode = "full_duplex"
	s.followupIdleSeconds = 1
	s.agentTurnID = ""
	s.captureActive, s.audioAwaiting = true, true
	s.ensureLogicalVoiceSessionActive("test")
	s.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventControlConnected, LinkEpoch: 1})
	t.Cleanup(s.disarmFollowupIdle)
	return s
}

func TestPhase6IdleStartWithoutPCMFinishesAndCanRewake(t *testing.T) {
	s := idleCloseoutSession(t)
	a, err := robot.DecodeAIUIAction([]byte(`{"action":"start","params":{"data_type":"audio","aue":"raw","fullduplex":"1","fullduplex_timeout":"1"}}`))
	if err != nil {
		t.Fatal(err)
	}
	s.handleStart(a)
	epoch := s.currentAudioEpoch()
	s.followupIdleMu.Lock()
	armed := s.followupIdleTimer != nil
	s.followupIdleMu.Unlock()
	if !armed {
		t.Fatal("no first PCM leaves capture without an idle timer")
	}
	eventually(t, func() bool { return s.voiceStateProjectionData()["phase"] == "SESSION_ENDED" })
	if s.voiceStateProjectionData()["capture_active"] != false {
		t.Fatal("ended capture still projected")
	}
	s.handleStart(a)
	if s.currentAudioEpoch() <= epoch || s.voiceStateProjectionData()["phase"] != "FOLLOWUP_READY" {
		t.Fatalf("wake did not reopen capture: epoch=%d old=%d state=%+v", s.currentAudioEpoch(), epoch, s.voiceStateProjectionData())
	}
	s.handleFollowupIdleTimeout(epoch, "late_old_timer", time.Second, false)
	if s.voiceStateProjectionData()["phase"] != "FOLLOWUP_READY" {
		t.Fatal("old epoch closed new wake")
	}
}

func TestPhase6IdleCompletedTurnIsNotActiveWork(t *testing.T) {
	for _, changedEpoch := range []bool{false, true} {
		t.Run(map[bool]string{false: "same_epoch", true: "capture_rotated_during_reply"}[changedEpoch], func(t *testing.T) {
			s := idleCloseoutSession(t)
			s.phase6ClientTurnID, s.agentTurnID, s.agentRunID = "client", "runtime-turn", "runtime-run"
			s.phase6TurnInFlight = true
			epoch := s.currentAudioEpoch()
			input := phase6FinalASRInput{ClientTurnID: "client", AudioEpoch: epoch}
			if changedEpoch {
				s.audioEpoch++
			}
			s.finishPhase6Turn(input)
			if s.agentRunID != "runtime-run" || s.agentTurnID != "runtime-turn" {
				t.Fatal("correlation evidence erased")
			}
			s.followupIdleMu.Lock()
			armed := s.followupIdleTimer != nil
			s.followupIdleMu.Unlock()
			if !armed {
				t.Fatal("settled canonical turn did not arm inactivity")
			}
			s.handleFollowupIdleTimeout(s.currentAudioEpoch(), "test", time.Second, false)
			if s.voiceStateProjectionData()["phase"] != "SESSION_ENDED" {
				t.Fatal("retained runtime IDs blocked idle")
			}
		})
	}
}

func TestPhase6IdleDoesNotEndActiveWorkOrDeviceOwnedWindow(t *testing.T) {
	for _, kind := range []string{"runtime", "semantic_pending", "playback", "device_owned"} {
		t.Run(kind, func(t *testing.T) {
			s := idleCloseoutSession(t)
			switch kind {
			case "runtime":
				s.phase6TurnInFlight = true
				s.agentRunID = "run"
			case "semantic_pending":
				s.agentTurnID = "pending"
			case "playback":
				s.playbackSuppressUntil = time.Now().Add(time.Second)
			case "device_owned":
				s.param.DeviceIdleWindow, s.param.VoiceStateSnapshot = true, true
			}
			s.handleFollowupIdleTimeout(s.currentAudioEpoch(), "test", time.Second, false)
			if !s.captureActive || !s.audioAwaiting {
				t.Fatal("idle expired while owned/protected")
			}
		})
	}
}

func TestPhase6IdleLateCompletionDoesNotRearmReplacement(t *testing.T) {
	s := idleCloseoutSession(t)
	s.phase6ClientTurnID, s.phase6TurnInFlight = "new", true
	s.finishPhase6Turn(phase6FinalASRInput{ClientTurnID: "old", AudioEpoch: 7})
	s.followupIdleMu.Lock()
	defer s.followupIdleMu.Unlock()
	if s.followupIdleTimer != nil || !s.phase6TurnInFlight {
		t.Fatal("late completion affected replacement")
	}
}

func TestAIUIIdleTimeoutFallbackAndRuntimePrecedence(t *testing.T) {
	for _, value := range []any{"40", json.Number("40"), float64(40)} {
		s := &Session{interactionContinuous: true}
		s.applyStartInteractionModeLocked(robot.AIUIAction{Params: robot.AIUIParams{Raw: map[string]any{"fullduplex_timeout": value}}})
		if s.followupIdleSeconds != 40 {
			t.Fatalf("timeout lost: %v", value)
		}
	}
	for _, value := range []any{"0", "-1", "bad", "999999999999999999999", "86401", "0.5", true} {
		s := &Session{interactionContinuous: true, followupIdleSeconds: 12}
		s.applyStartInteractionModeLocked(robot.AIUIAction{Params: robot.AIUIParams{Raw: map[string]any{"fullduplex_timeout": value}}})
		if s.followupIdleSeconds != 12 {
			t.Fatalf("invalid timeout accepted: %v", value)
		}
	}
	for _, seconds := range []int{0, 60} {
		s := &Session{interactionContinuous: true, interactionRuntimeConfigured: true, followupIdleSeconds: seconds}
		s.applyStartInteractionModeLocked(robot.AIUIAction{Params: robot.AIUIParams{Raw: map[string]any{"fullduplex_timeout": "40"}}})
		if s.followupIdleSeconds != seconds {
			t.Fatal("device overrode runtime")
		}
	}
}

func TestPhase6IdleUnstagedSpeechRefreshButHeartbeatDoesNot(t *testing.T) {
	s := idleCloseoutSession(t)
	s.armFollowupIdle(s.currentAudioEpoch(), "start")
	s.followupIdleMu.Lock()
	before := s.followupIdleGeneration
	s.followupIdleMu.Unlock()
	s.voiceStateProjectionData()
	s.followupIdleMu.Lock()
	afterHeartbeat := s.followupIdleGeneration
	s.followupIdleMu.Unlock()
	if afterHeartbeat != before {
		t.Fatal("heartbeat extended idle")
	}
	s.refreshFollowupWindowForAudio(time.Now(), "uplink_stable_human_speech")
	s.followupIdleMu.Lock()
	afterSpeech := s.followupIdleGeneration
	s.followupIdleMu.Unlock()
	if afterSpeech <= before {
		t.Fatal("real speech did not refresh unstaged idle")
	}
}
