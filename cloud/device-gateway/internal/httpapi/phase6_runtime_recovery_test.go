package httpapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	commonv1 "device-gateway/api/gen/canonical/common/v1"
	gatewayv1 "device-gateway/api/gen/canonical/gateway/v1"
	"device-gateway/internal/observability"
	"device-gateway/internal/phase6"
	"device-gateway/internal/robot"
	"device-gateway/internal/ws"
)

func TestPhase6SpeechRecoveryAfterMediaLossDoesNotWaitForTurnToFinish(t *testing.T) {
	cfg := testConfig()
	cfg.Phase6Gateway.Mode = "cutover"
	server := NewServer(cfg, observability.New(io.Discard))
	defer server.Close()
	s := newSession(t.Context(), server, server.config.Binding, nil,
		robot.InteractionParam{Type: "full_duplex", MediaWebSocket: true}, "http://gateway.test")
	defer func() {
		s.controlMu.Lock()
		s.conn = nil
		s.controlMu.Unlock()
		s.mediaMu.Lock()
		s.mediaConn = nil
		s.mediaMu.Unlock()
		s.shutdown()
	}()
	s.controlMu.Lock()
	s.controlEpoch, s.conn = 1, &ws.Conn{}
	s.controlMu.Unlock()
	s.agentStateMu.Lock()
	s.audioEpoch, s.retiredAudioEpoch = 7, 6
	s.captureActive = true
	s.phase6ClientTurnID, s.phase6TurnInFlight = "client", true
	s.agentStateMu.Unlock()
	turn := phase6.RuntimeTurn{SessionID: s.ID, ClientTurnID: "client", RunID: "run", TurnID: "turn", ConnectionEpoch: 1, AudioEpoch: 7}

	// Follow the real Media-loss path, which retires the microphone epoch.
	s.suspendAgentAudioForMediaRecovery("peer_closed")
	s.mediaMu.Lock()
	s.mediaConn, s.mediaEpoch = &ws.Conn{}, 2
	s.mediaMu.Unlock()
	if _, resumed := s.resumeContinuousAgentAudioAfterMediaRecovery("media_connected"); resumed {
		t.Fatal("capture resumed before the canonical turn settled")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	binding, err := s.waitPhase6SpeechTransport(ctx, turn)
	if err != nil || binding == nil || binding.AudioEpoch != 8 || binding.Scope.RunID != turn.RunID || binding.Scope.ConnectionEpoch != 1 {
		t.Fatalf("reconnected Media could not deliver the in-flight turn: binding=%+v err=%v", binding, err)
	}
	s.agentStateMu.Lock()
	invalidRecovery := !s.phase6TurnInFlight || s.captureActive || !s.mediaCaptureSuspended || !s.staleAgentAudioEpochLocked(7)
	s.agentStateMu.Unlock()
	if invalidRecovery {
		t.Fatal("speech recovery reopened retired microphone input or settled the turn")
	}
	request := phase6.PlaybackRequest{Scope: binding.Scope, AudioEpoch: binding.AudioEpoch, Generation: 1}
	tts, err := s.phase6PhysicalPlaybackTTS(request)
	if err != nil {
		t.Fatalf("recovered speech binding cannot play: %v", err)
	}
	queued := &pendingPCMStreamWrite{tts: tts, ownerRunID: turn.RunID,
		ownerAudioEpoch: tts.GetAudioEpoch(), ownerPlaybackGeneration: tts.GetPlaybackGeneration()}
	if again, err := s.waitPhase6SpeechTransport(ctx, turn); err != nil || again == nil || again.AudioEpoch != binding.AudioEpoch {
		t.Fatalf("recovery allocated another epoch for the same turn: binding=%+v err=%v", again, err)
	}
	s.finishPhase6Turn(phase6FinalASRInput{ClientTurnID: "client", AudioEpoch: 7})
	s.agentStateMu.Lock()
	resumed := s.captureActive && !s.mediaCaptureSuspended
	queuedReason := s.invalidPCMStreamWriteReasonLocked(queued)
	s.agentStateMu.Unlock()
	if !resumed {
		t.Fatal("microphone did not resume after the recovered turn finished")
	}
	// Runtime and synthesis can finish before paced speaker egress drains.
	// Recovering capture must not cancel that already accepted response.
	if queuedReason != "" {
		t.Fatalf("capture recovery cancelled queued response audio: %s", queuedReason)
	}
	if err := s.validatePhase6PhysicalPlayback(tts); err != nil {
		t.Fatalf("capture recovery invalidated the response terminal: %v", err)
	}
	s.resetAgentTurnState()
	s.agentStateMu.Lock()
	queuedReason = s.invalidPCMStreamWriteReasonLocked(queued)
	s.agentStateMu.Unlock()
	if queuedReason == "" {
		t.Fatal("explicit capture reset failed to fence the old response")
	}
}

func TestPhase6SpeechRecoveryReportsOriginalOutputFailureToRuntime(t *testing.T) {
	runtime := &phase6RuntimeContractFake{playbackTerminals: make(chan *gatewayv1.PlaybackTerminal, 1)}
	address := startPhase6GatewayRuntimeServer(t, runtime)
	cfg := testConfig()
	cfg.AgentRuntime.Enabled, cfg.AgentRuntime.Address = true, address
	cfg.Phase6Gateway.Mode = "cutover"
	server := NewServerWithDependencies(cfg, observability.New(io.Discard), Dependencies{})
	defer server.Close()
	s := &Session{Context: t.Context(), ID: "session", server: server, controlEpoch: 1,
		phase6ClientTurnID: "client", audioEpoch: 7, retiredAudioEpoch: 7,
		outputFailedRuns: map[string]string{"run": "ROBOT_MEDIA_DISCONNECTED"}}
	turn := phase6.RuntimeTurn{SessionID: s.ID, ClientTurnID: "client", RunID: "run", TurnID: "turn", ConnectionEpoch: 1, AudioEpoch: 7}
	_, err := s.waitPhase6SpeechTransport(t.Context(), turn)
	if err == nil {
		t.Fatal("failed output did not stop recovery")
	}
	s.recordPhase6SpeechRecoveryFailure(t.Context(), turn, fmt.Errorf("delivery: %w", err))
	select {
	case terminal := <-runtime.playbackTerminals:
		if terminal.GetTerminal().GetStatus() != commonv1.ActionStatus_ACTION_STATUS_FAILED || terminal.GetTerminal().GetError().GetReasonCode() != "ROBOT_MEDIA_DISCONNECTED" {
			t.Fatalf("Runtime lost physical failure evidence: %+v", terminal)
		}
	case <-time.After(time.Second):
		t.Fatal("Runtime did not receive playback failure")
	}
}

func TestPhase6SpeechRecoveryStopsFailedOutputWithoutWaitingForTransport(t *testing.T) {
	for _, reconnected := range []bool{false, true} {
		t.Run(fmt.Sprint(reconnected), func(t *testing.T) {
			s := &Session{Context: t.Context(), controlEpoch: 1, phase6ClientTurnID: "client",
				audioEpoch: 7, retiredAudioEpoch: 7, phase6TurnInFlight: true, mediaCaptureSuspended: true,
				outputFailedRuns: map[string]string{"run": "ROBOT_MEDIA_DISCONNECTED"}}
			if reconnected {
				s.conn = &ws.Conn{}
			}
			ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
			defer cancel()
			binding, err := s.waitPhase6SpeechTransport(ctx, phase6.RuntimeTurn{ClientTurnID: "client", RunID: "run", ConnectionEpoch: 1, AudioEpoch: 7})
			if err == nil || !strings.Contains(err.Error(), "ROBOT_MEDIA_DISCONNECTED") || binding != nil {
				t.Fatalf("failed output waited for recovery instead of preserving its cause: binding=%+v err=%v", binding, err)
			}
			if s.audioEpoch != 7 || s.outputFailedRuns["run"] == "" {
				t.Fatal("recovery resurrected failed output")
			}
		})
	}
}

func TestWaitPhase6SpeechTransportRecoversSameTurnOnReplacement(t *testing.T) {
	t.Parallel()
	s := &Session{Context: context.Background(), ID: "session", controlEpoch: 1,
		phase6ClientTurnID: "client", audioEpoch: 7, retiredAudioEpoch: 6}
	turn := phase6.RuntimeTurn{SessionID: s.ID, ClientTurnID: "client", RunID: "run", TurnID: "turn", ConnectionEpoch: 1, AudioEpoch: 5}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	done := make(chan *phase6.RuntimeDeliveryBinding, 1)
	errCh := make(chan error, 1)
	go func() {
		binding, err := s.waitPhase6SpeechTransport(ctx, turn)
		done <- binding
		errCh <- err
	}()
	s.controlMu.Lock()
	s.controlEpoch, s.conn = 2, &ws.Conn{}
	s.controlMu.Unlock()
	binding := <-done
	if err := <-errCh; err != nil || binding == nil || binding.Scope.ConnectionEpoch != 2 || binding.AudioEpoch != 7 || binding.Scope.RunID != turn.RunID {
		t.Fatalf("binding=%+v err=%v", binding, err)
	}
}

func TestWaitPhase6SpeechTransportRejectsSupersededOrCancelledTurn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		active      string
		recalled    bool
		interrupted bool
		suppressed  bool
	}{
		{name: "new_input", active: "new-client"},
		{name: "recalled", active: "client", recalled: true},
		{name: "explicit_interruption", active: "client", interrupted: true},
		{name: "suppressed", active: "client", suppressed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &Session{Context: context.Background(), ID: "session", controlEpoch: 2, conn: &ws.Conn{},
				phase6ClientTurnID: tc.active, audioEpoch: 7, retiredAudioEpoch: 7,
				phase6TurnInFlight: true, mediaCaptureSuspended: true, phase6RecalledRuns: map[string]bool{"run": tc.recalled}}
			if tc.interrupted {
				s.playbackInterruptedRunID = "run"
			}
			if tc.suppressed {
				s.phase6SuppressedClientTurnID = "client"
			}
			binding, err := s.waitPhase6SpeechTransport(context.Background(), phase6.RuntimeTurn{ClientTurnID: "client", RunID: "run", ConnectionEpoch: 1, AudioEpoch: 5})
			if !errors.Is(err, context.Canceled) || binding != nil {
				t.Fatalf("binding=%+v err=%v", binding, err)
			}
			if s.audioEpoch != 7 {
				t.Fatal("cancelled turn reserved a new audio epoch")
			}
		})
	}
}

func TestPhase6SpeechRecoveryDoesNotAdvanceEpochWithoutMedia(t *testing.T) {
	s := &Session{Context: t.Context(), controlEpoch: 1, conn: &ws.Conn{},
		param: robot.InteractionParam{MediaWebSocket: true}, phase6ClientTurnID: "client",
		audioEpoch: 7, retiredAudioEpoch: 7, phase6TurnInFlight: true, mediaCaptureSuspended: true}
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Millisecond)
	defer cancel()
	binding, err := s.waitPhase6SpeechTransport(ctx, phase6.RuntimeTurn{ClientTurnID: "client", RunID: "run", ConnectionEpoch: 1, AudioEpoch: 7})
	if !errors.Is(err, context.DeadlineExceeded) || binding != nil || s.audioEpoch != 7 || s.captureActive {
		t.Fatalf("missing Media was treated as recovery: binding=%+v err=%v epoch=%d", binding, err, s.audioEpoch)
	}
}

func TestWaitPhase6SpeechTransportHonorsRequestDeadline(t *testing.T) {
	t.Parallel()
	s := &Session{Context: context.Background(), controlEpoch: 1, phase6ClientTurnID: "client"}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.waitPhase6SpeechTransport(ctx, phase6.RuntimeTurn{ClientTurnID: "client"}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestCanonicalRuntimeSpeechRecoveryKeepsCanonicalRunThroughEOF(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	runtime := &phase6ReceiptRuntimeFake{resumes: make(chan uint64, 1)}
	address := startPhase6GatewayRuntimeServer(t, runtime)
	cfg := testConfig()
	cfg.AgentRuntime.Enabled = true
	cfg.AgentRuntime.Address = address
	server := NewServerWithDependencies(cfg, observability.New(io.Discard), Dependencies{})
	defer server.Close()
	s := &Session{Context: ctx, ID: "speech-resume", server: server, controlEpoch: 2, conn: &ws.Conn{}, phase6ClientTurnID: "client-turn", audioEpoch: 2, retiredAudioEpoch: 1}
	port := phase6CanonicalRuntimePort{session: s, surfaces: phase6.NewMemoryStore()}
	turn := phase6.RuntimeTurn{SessionID: s.ID, ClientTurnID: "client-turn", FinalTurnID: "final-turn", RunID: "provisional-run", TurnID: "provisional-turn", Text: "input", TextSHA256: phase6TextHash("input"), AudioEpoch: 1, InputRevision: 1, ConnectionEpoch: 1, Modality: phase6.RuntimeInputModalityEvent}
	count := 0
	terminalSeen := false
	err := port.RunFinalTurn(ctx, turn, func(event phase6.RuntimeEvent) error {
		count++
		if event.DeliveryBinding == nil || event.DeliveryBinding.Scope.ConnectionEpoch != 2 || event.DeliveryBinding.AudioEpoch != 2 || event.DeliveryBinding.Scope.RunID != "runtime-run" {
			t.Fatalf("binding=%+v", event.DeliveryBinding)
		}
		if event.Type == phase6.RuntimeEventAgentTerminal {
			terminalSeen = true
			if event.RunID != "runtime-run" || event.TurnID != "final-turn" || event.AgentTerminal.ConnectionEpoch != 2 {
				t.Fatalf("terminal=%+v", event)
			}
		}
		return nil
	})
	if err != nil || count != 4 || !terminalSeen {
		t.Fatalf("count=%d terminal=%v err=%v", count, terminalSeen, err)
	}
}
