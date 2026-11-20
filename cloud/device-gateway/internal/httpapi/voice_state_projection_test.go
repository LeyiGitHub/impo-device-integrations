package httpapi

import (
	"context"
	"io"
	"testing"

	"device-gateway/internal/config"
	"device-gateway/internal/observability"
	"device-gateway/internal/robot"
	"device-gateway/internal/voicecoord"
	"device-gateway/internal/ws"
)

func TestVoiceStatePhaseConvergesNoOutputAndTransportLoss(t *testing.T) {
	tests := []struct {
		name          string
		snapshot      voicecoord.Snapshot
		captureActive bool
		want          string
	}{
		{
			name: "silent terminal returns to bounded followup",
			snapshot: voicecoord.Snapshot{
				SessionState: voicecoord.SessionActive,
				Control:      voicecoord.LinkSnapshot{State: voicecoord.LinkUp},
				TurnState:    voicecoord.WorkTerminal,
			},
			captureActive: true,
			want:          "FOLLOWUP_READY",
		},
		{
			name: "terminal turn without live capture is idle",
			snapshot: voicecoord.Snapshot{
				SessionState: voicecoord.SessionActive,
				Control:      voicecoord.LinkSnapshot{State: voicecoord.LinkUp},
				TurnState:    voicecoord.WorkTerminal,
			},
			want: "SESSION_IDLE",
		},
		{
			name: "control loss always projects recovery",
			snapshot: voicecoord.Snapshot{
				SessionState: voicecoord.SessionActive,
				Control:      voicecoord.LinkSnapshot{State: voicecoord.LinkDown},
				TurnState:    voicecoord.WorkTerminal,
			},
			captureActive: true,
			want:          "NETWORK_RECOVERING",
		},
		{
			name: "running turn projects thinking",
			snapshot: voicecoord.Snapshot{
				SessionState: voicecoord.SessionActive,
				Control:      voicecoord.LinkSnapshot{State: voicecoord.LinkUp},
				TurnState:    voicecoord.WorkRunning,
			},
			captureActive: true,
			want:          "THINKING",
		},
		{
			name: "open output projects streaming",
			snapshot: voicecoord.Snapshot{
				SessionState: voicecoord.SessionActive,
				Control:      voicecoord.LinkSnapshot{State: voicecoord.LinkUp},
				TurnState:    voicecoord.WorkTerminal,
				OutputState:  voicecoord.OutputOpen,
			},
			want: "OUTPUT_STREAMING",
		},
		{
			name:     "session end is terminal",
			snapshot: voicecoord.Snapshot{SessionState: voicecoord.SessionEnded},
			want:     "SESSION_ENDED",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := voiceStatePhase(test.snapshot, test.captureActive); got != test.want {
				t.Fatalf("voiceStatePhase() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestVoiceStateProjectionIsBestEffortCapability(t *testing.T) {
	var nilSession *Session
	if nilSession.voiceStateSnapshotEnabled() {
		t.Fatal("nil session unexpectedly enabled state snapshots")
	}
	legacy := &Session{protocol: sessionProtocolAIUI}
	legacy.signalVoiceStateChanged() // Must not allocate, block, or panic.
	if legacy.voiceStateSnapshotEnabled() {
		t.Fatal("legacy session unexpectedly enabled state snapshots")
	}
	enabled := &Session{
		protocol:          sessionProtocolAIUI,
		voiceStateChanged: make(chan struct{}, 1),
	}
	enabled.param.VoiceStateSnapshot = true
	enabled.signalVoiceStateChanged()
	enabled.signalVoiceStateChanged() // Coalesced; Coordinator must never block.
	if got := len(enabled.voiceStateChanged); got != 1 {
		t.Fatalf("coalesced state notifications = %d, want 1", got)
	}
}

func TestVoiceStateProjectionSuppressesFalseListeningWhileMediaIsDown(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	session := newSession(
		context.Background(), server, server.config.Binding, nil,
		robot.InteractionParam{Type: "full_duplex", MediaWebSocket: true, VoiceStateSnapshot: true},
		"http://gateway.test",
	)
	defer session.shutdown()
	session.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventControlConnected, LinkEpoch: 1})
	session.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventMediaConnected, LinkEpoch: 9})
	session.dispatchCoordinator(voicecoord.Event{
		Kind: voicecoord.EventMediaDisconnected, LinkEpoch: 9, Reason: "write_failed",
	})
	session.agentStateMu.Lock()
	session.audioEpoch = 4
	session.captureActive = true
	session.audioAwaiting = true
	session.agentStateMu.Unlock()

	projection := session.voiceStateProjectionData()
	if projection["phase"] != "MEDIA_RECOVERING" {
		t.Fatalf("phase = %v, want MEDIA_RECOVERING", projection["phase"])
	}
	if projection["capture_active"] != false || projection["capture_requested"] != true {
		t.Fatalf("capture projection remained falsely active: %+v", projection)
	}
	if projection["media_state"] != "DOWN" || projection["media_epoch"] != uint64(9) {
		t.Fatalf("media recovery fence missing from projection: %+v", projection)
	}
}

func TestMediaRecoveryRetiresOldCaptureAndResumesWithFreshEpoch(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	session := newSession(
		context.Background(), server, server.config.Binding, nil,
		robot.InteractionParam{Type: "full_duplex", MediaWebSocket: true},
		"http://gateway.test",
	)
	defer func() {
		session.mediaMu.Lock()
		session.mediaConn = nil
		session.mediaMu.Unlock()
		session.shutdown()
	}()
	session.mediaMu.Lock()
	session.mediaConn = &ws.Conn{}
	session.mediaEpoch = 1
	session.mediaMu.Unlock()
	session.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventMediaConnected, LinkEpoch: 1})
	session.agentStateMu.Lock()
	session.audioEpoch = 7
	session.captureActive = true
	session.audioAwaiting = true
	session.audioStarted = false
	session.agentStateMu.Unlock()

	session.mediaMu.Lock()
	session.mediaConn = nil
	session.mediaMu.Unlock()
	session.dispatchCoordinator(voicecoord.Event{
		Kind: voicecoord.EventMediaDisconnected, LinkEpoch: 1, Reason: "write_failed",
	})
	session.suspendAgentAudioForMediaRecovery("write_failed")
	session.agentStateMu.Lock()
	if session.captureActive || session.audioAwaiting || session.audioStarted ||
		!session.mediaCaptureSuspended || session.retiredAudioEpoch != 7 {
		t.Fatalf("capture did not converge on Media loss: epoch=%d retired=%d active=%v awaiting=%v started=%v suspended=%v",
			session.audioEpoch, session.retiredAudioEpoch, session.captureActive,
			session.audioAwaiting, session.audioStarted, session.mediaCaptureSuspended)
	}
	session.agentStateMu.Unlock()

	session.mediaMu.Lock()
	session.mediaConn = &ws.Conn{}
	session.mediaEpoch = 2
	session.mediaMu.Unlock()
	session.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventMediaConnected, LinkEpoch: 2})
	audioEpoch, resumed := session.resumeContinuousAgentAudioAfterMediaRecovery("media_connected")
	if !resumed || audioEpoch != 8 {
		t.Fatalf("Media recovery = (%d, %v), want fresh epoch 8", audioEpoch, resumed)
	}
	session.agentStateMu.Lock()
	defer session.agentStateMu.Unlock()
	if !session.captureActive || !session.audioAwaiting || session.audioStarted || session.mediaCaptureSuspended {
		t.Fatalf("capture not ready after Media recovery: active=%v awaiting=%v started=%v suspended=%v",
			session.captureActive, session.audioAwaiting, session.audioStarted, session.mediaCaptureSuspended)
	}
}

func TestMediaRecoveryUsesCanonicalTurnLifecycle(t *testing.T) {
	for _, tc := range []struct {
		name, mode                   string
		inFlight, finish, wantResume bool
	}{
		{"canonical-already-finished", "cutover", false, false, true},
		{"canonical-finishes-after-media-attaches", "cutover", true, true, true},
		{"canonical-still-running", "cutover", true, false, false},
		{"legacy-awaits-its-own-terminal", "shadow", false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := NewServer(testConfig(), observability.New(io.Discard))
			defer server.Close()
			s := newSession(t.Context(), server, server.config.Binding, nil,
				robot.InteractionParam{Type: "full_duplex", MediaWebSocket: true}, "http://gateway.test")
			defer func() {
				s.mediaMu.Lock()
				s.mediaConn = nil
				s.mediaMu.Unlock()
				s.shutdown()
			}()
			server.config.Phase6Gateway.Mode = config.Phase6GatewayMode(tc.mode)
			s.mediaMu.Lock()
			s.mediaConn, s.mediaEpoch = &ws.Conn{}, 2
			s.mediaMu.Unlock()
			s.agentStateMu.Lock()
			s.audioEpoch, s.retiredAudioEpoch = 7, 7
			s.mediaCaptureSuspended = true
			s.agentTurnID, s.agentRunID = "canonical-turn", "canonical-run"
			s.agentTurnAudioEpoch = 7
			s.phase6ClientTurnID = "client-turn"
			s.phase6TurnInFlight = tc.inFlight
			s.agentStateMu.Unlock()
			_, resumed := s.resumeContinuousAgentAudioAfterMediaRecovery("media_connected")
			if tc.finish {
				if resumed {
					t.Fatal("resumed an in-flight canonical turn")
				}
				s.finishPhase6Turn(phase6FinalASRInput{ClientTurnID: "client-turn", AudioEpoch: 7})
			}
			s.agentStateMu.Lock()
			defer s.agentStateMu.Unlock()
			if tc.wantResume {
				if s.audioEpoch != 8 || !s.captureActive || !s.audioAwaiting || s.audioStarted || s.mediaCaptureSuspended {
					t.Fatalf("new chain remained deaf after media recovery: epoch=%d active=%v awaiting=%v suspended=%v", s.audioEpoch, s.captureActive, s.audioAwaiting, s.mediaCaptureSuspended)
				}
			} else if resumed || s.audioEpoch != 7 || !s.mediaCaptureSuspended || s.agentRunID != "canonical-run" {
				t.Fatal("recovery overrode a still-owned turn")
			}
			if s.agentTerminalRunID != "" {
				t.Fatal("microphone recovery fabricated a business terminal")
			}
		})
	}
}
