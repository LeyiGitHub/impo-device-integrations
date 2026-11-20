package httpapi

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
	speechidentityv1 "device-gateway/api/gen/speechidentity/v1"
	"device-gateway/internal/observability"
	"device-gateway/internal/phase6"
	"golang.org/x/net/websocket"
)

func TestEasyTurnV2RejectsReplacedWindowOwner(t *testing.T) {
	for _, changed := range []string{"run", "runtime_generation", "playback_generation", "audio_epoch"} {
		t.Run(changed, func(t *testing.T) {
			server := NewServer(testConfig(), observability.New(io.Discard))
			defer server.Close()
			s := &Session{Context: context.Background(), ID: "followup-owner", server: server,
				agentRunID: "old", agentGeneration: 2, audioEpoch: 7, playbackGeneration: 24,
				playbackSuppressUntil: time.Now().Add(time.Minute)}
			window := s.ensureEasyTurnV2PlaybackWindowLocked()
			switch changed {
			case "run":
				s.agentRunID = "new"
			case "runtime_generation":
				s.agentGeneration++
			case "playback_generation":
				s.playbackGeneration++
			case "audio_epoch":
				s.audioEpoch++
			}
			generation := s.playbackGeneration
			s.handleEasyTurnV2Decision(window, easyTurnV2WireEvent{Type: "interrupt", ShouldInterrupt: true})
			if s.playbackInterruptedRunID != "" || s.playbackGeneration != generation || s.playbackLocalInterruptPending {
				t.Fatalf("stale owner interrupted replacement: run=%q generation=%d pending=%v", s.playbackInterruptedRunID, s.playbackGeneration, s.playbackLocalInterruptPending)
			}
		})
	}
}

// Keep every Runtime response and remote cancellation blocked. A new question
// must still reach Runtime and obtain playable output without releasing them.
type followupInterruptCoordinator struct {
	session *Session
	calls   chan phase6FinalASRInput
	release <-chan struct{}
}

func (c *followupInterruptCoordinator) ProcessFinalASR(_ context.Context, input phase6FinalASRInput) (phase6.ProcessResult, error) {
	c.session.agentStateMu.Lock()
	c.session.agentRunID = "run-" + input.ClientTurnID
	c.session.agentTurnID = "runtime-" + input.ClientTurnID
	c.session.commitPhase6RecallOutputLocked(c.session.agentRunID)
	c.session.agentStateMu.Unlock()
	c.calls <- input
	<-c.release
	return phase6.ProcessResult{}, nil
}

func (c *followupInterruptCoordinator) CancelActive(context.Context, string) ([]phase6.TerminalRecord, error) {
	<-c.release
	return nil, nil
}

func TestPhase6FollowupsRemainPlayableWithLateInterruptAndBlockedRuntime(t *testing.T) {
	t.Run("runtime_in_flight", func(t *testing.T) { testPhase6FollowupInterrupt(t, false) })
	t.Run("runtime_completed_audio_remaining", func(t *testing.T) { testPhase6FollowupInterrupt(t, true) })
}

func testPhase6FollowupInterrupt(t *testing.T, completed bool) {
	classifier := &phase6SemanticEOUClassifierFake{results: []phase6SemanticEOUClassification{
		{IsComplete: true}, {IsComplete: true}, {IsComplete: true},
	}}
	s, _ := newPhase6SemanticEOUTestSession(t, classifier, 50*time.Millisecond)
	setPhase6SemanticEOUMeasuredSilence(s, 7, 600*time.Millisecond)
	stream := &phase6SpeechIdentityStream{audioEpoch: 7}
	s.phase6Speech = stream
	release := make(chan struct{})
	defer close(release)
	c := &followupInterruptCoordinator{session: s, calls: make(chan phase6FinalASRInput, 3), release: release}
	s.phase6 = c
	var oldWindow int64
	var previous phase6FinalASRInput
	for i, text := range []string{"悟空讲个故事", "什么石头啊", "那块石头在哪里"} {
		if completed && i > 0 {
			s.finishPhase6Turn(previous)
		}
		s.submitPhase6SpeechIdentityFinal(stream, &speechidentityv1.RecognizeEvent{
			Type: "utterance_committed", UtteranceId: fmt.Sprint(i + 1), Text: text, ShouldSubmit: true, Revision: 1,
		})
		input := receivePhase6SemanticEOUCall(t, c.calls)
		if input.Text != text {
			t.Fatalf("followup was merged into old question: %q", input.Text)
		}
		if i > 0 {
			s.agentStateMu.Lock()
			pending := s.playbackLocalInterruptPending
			s.agentStateMu.Unlock()
			if !pending {
				t.Error("old physical playback can reopen an Easy-Turn window on the new run")
			}
			s.handleEasyTurnV2Decision(oldWindow, easyTurnV2WireEvent{Type: "interrupt", ShouldInterrupt: true})
			// Late completion and duplicate ASR must not replace the new owner.
			s.finishPhase6Turn(previous)
			s.submitPhase6SpeechIdentityFinal(stream, &speechidentityv1.RecognizeEvent{
				Type: "utterance_committed", UtteranceId: fmt.Sprint(i + 1), Text: text, ShouldSubmit: true, Revision: 1,
			})
			if _, err := s.phase6PhysicalPlaybackTTS(phase6.PlaybackRequest{Scope: phase6.Scope{RunID: "run-" + previous.ClientTurnID}}); err == nil {
				t.Fatal("superseded output was resurrected")
			}
		}
		tts, err := s.phase6PhysicalPlaybackTTS(phase6.PlaybackRequest{Scope: phase6.Scope{RunID: "run-" + input.ClientTurnID}, Generation: 1})
		if err != nil {
			t.Fatalf("followup %q cannot play: %v", text, err)
		}
		if err := s.validatePhase6PhysicalPlayback(tts); err != nil {
			t.Fatal(err)
		}
		s.markPlaybackAudioWindow(time.Minute, "故事或追问回复")
		s.agentStateMu.Lock()
		oldWindow = s.easyTurnV2WindowID
		s.agentStateMu.Unlock()
		previous = input
	}
	select {
	case extra := <-c.calls:
		t.Fatalf("duplicate endpoint created another run: %+v", extra)
	default:
	}
}

func TestPhase6InterruptConcurrentWithTakeoverDoesNotFenceNewRun(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	for i := 0; i < 100; i++ {
		s := &Session{Context: context.Background(), ID: "interrupt-takeover", server: server,
			agentRunID: "old", phase6ClientTurnID: "old-turn", audioEpoch: 7, playbackGeneration: 24,
			playbackSuppressUntil: time.Now().Add(time.Minute)}
		window := s.ensureEasyTurnV2PlaybackWindowLocked()
		start, done := make(chan struct{}), make(chan struct{})
		go func() {
			<-start
			s.handleEasyTurnV2Decision(window, easyTurnV2WireEvent{Type: "interrupt", ShouldInterrupt: true})
			close(done)
		}()
		close(start)
		s.detachPhase6Execution("NEW_SPEECH_SUPERSEDES_TURN", false)
		s.agentStateMu.Lock()
		s.agentRunID = "new"
		s.phase6ClientTurnID = "new-turn"
		s.agentStateMu.Unlock()
		<-done
		if _, err := s.phase6PhysicalPlaybackTTS(phase6.PlaybackRequest{Scope: phase6.Scope{RunID: "new"}}); err != nil {
			t.Fatalf("iteration %d: new reply blocked: %v", i, err)
		}
		if _, err := s.phase6PhysicalPlaybackTTS(phase6.PlaybackRequest{Scope: phase6.Scope{RunID: "old"}}); err == nil {
			t.Fatalf("iteration %d: old reply resurrected", i)
		}
	}
}

func TestPhase6DelayedStopKeepsCapturedDeviceFenceAndDelivery(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	param := base64.StdEncoding.EncodeToString([]byte(`{"scene":"main","playback_feedback":true,"pcm_stream_playback":true,"urgent_playback_stop":true,"media_websocket":true}`))
	token := issueTokenForTest(t)
	client := dialRobotWSPath(t, httpServer.URL, token, "/v1/interaction?param="+url.QueryEscape(param))
	defer client.close()
	connected := client.readJSON(t)
	expectAction(t, connected, "connected")
	media := dialBoundMediaWS(t, httpServer.URL, token, connected, 1)
	defer media.close()
	s := srv.latestSession("tenant_dev", "device_dev")
	s.agentStateMu.Lock()
	s.agentRunID = "old"
	s.playbackGeneration = 24
	oldTTS := &agentv1.TtsText{Execution: &agentv1.ExecutionRef{RunId: "old"}, DeliveryId: "old-delivery", PlaybackGeneration: 24}
	s.activePCMStream = &activePCMStream{
		pendingPCMStreamCancel: pendingPCMStreamCancel{streamID: "old-stream", deliveryID: "old-delivery"},
		tts:                    oldTTS, done: make(chan struct{}), cancellationStarted: make(chan struct{}),
	}
	generation, cancelled, cancels := s.advanceLocalPlaybackGenerationLocked("easy_turn_v2_should_interrupt", "", "old")
	s.agentRunID = "new"
	s.agentStateMu.Unlock()
	newTTS, err := s.phase6PhysicalPlaybackTTS(phase6.PlaybackRequest{Scope: phase6.Scope{RunID: "new"}, DeliveryID: "new-delivery"})
	if err != nil {
		t.Fatal(err)
	}
	newStream := &activePCMStream{
		pendingPCMStreamCancel: pendingPCMStreamCancel{streamID: "new-stream", deliveryID: "new-delivery"},
		tts:                    newTTS, done: make(chan struct{}), cancellationStarted: make(chan struct{}),
	}
	s.agentStateMu.Lock()
	s.activePCMStream = newStream
	s.agentStateMu.Unlock()
	done := make(chan struct{})
	go func() {
		s.dispatchPlaybackInterruption("", "easy_turn_v2_should_interrupt", generation, cancelled, cancels, true)
		close(done)
	}()
	stop := client.readJSON(t)
	expectAction(t, stop, "playback_interrupt")
	if got := stop["data"].(map[string]any)["playback_generation"]; got != float64(generation) || generation >= newTTS.PlaybackGeneration {
		t.Fatalf("late stop targets new device fence: command=%+v new=%d", stop, newTTS.PlaybackGeneration)
	}
	cancel := media.readJSON(t)
	expectAction(t, cancel, "pcm_stream")
	if cancel["event"] != "cancel" || cancel["stream_id"] != "old-stream" {
		t.Fatalf("late cancel targets new stream: %+v", cancel)
	}
	<-done
	s.agentStateMu.Lock()
	active := s.activePCMStream
	s.agentStateMu.Unlock()
	if active != newStream {
		t.Fatal("old cancellation cleared the new stream")
	}
	if err := s.validatePhase6PhysicalPlayback(newTTS); err != nil {
		t.Fatal(err)
	}
}

func TestPhase6ScopedStopDoesNotFallbackToUnfencedSilence(t *testing.T) {
	srv, httpServer := newTestHTTPServer(t)
	client := dialRobotWS(t, httpServer.URL, issueTokenForTest(t))
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")
	s := srv.latestSession("tenant_dev", "device_dev")
	s.dispatchPlaybackInterruption("", "easy_turn_v2_should_interrupt", 24, nil, nil, true)
	srv.tts.mu.RLock()
	stored := len(srv.tts.objects)
	srv.tts.mu.RUnlock()
	if stored != 0 {
		t.Fatalf("late scoped stop injected unversioned silence: %d TTS objects", stored)
	}
}

// Model inference can time out without producing an Easy-Turn decision. Once
// Gateway supersedes the old execution, device stop must not depend on a new
// TTS chunk or on the old Runtime acknowledging cancellation.
func TestPhase6TakeoverStopsPlaybackWithoutModelResultOrRuntimeCancellation(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		completed, confirmed bool
	}{
		{"runtime_inflight", false, false},
		{"runtime_completed_audio_remaining", true, false},
		{"remote_cancel_confirmed_audio_remaining", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, httpServer := newTestHTTPServer(t)
			param := base64.StdEncoding.EncodeToString([]byte(`{"scene":"main","playback_feedback":true,"pcm_stream_playback":true,"urgent_playback_stop":true,"media_websocket":true}`))
			token := issueTokenForTest(t)
			client := dialRobotWSPath(t, httpServer.URL, token, "/v1/interaction?param="+url.QueryEscape(param))
			defer client.close()
			connected := client.readJSON(t)
			media := dialBoundMediaWS(t, httpServer.URL, token, connected, 1)
			defer media.close()
			s := srv.latestSession("tenant_dev", "device_dev")
			release := make(chan struct{})
			defer close(release)
			var remote *cancellationRuntimeFake
			var cancelled chan error
			if tc.confirmed {
				remote = &cancellationRuntimeFake{}
				s.server.config.AgentRuntime.Address = startPhase6GatewayRuntimeServer(t, remote)
				p := phase6CanonicalRuntimePort{session: s}
				if err := p.CancelRuntimeTurn(t.Context(), phase6.CancelRequest{Scope: phase6.Scope{RunID: "old"}, RuntimeGeneration: 7}); err != nil {
					t.Fatal(err)
				}
				cancelled = make(chan error, 1)
			}
			s.agentStateMu.Lock()
			s.phase6 = &followupInterruptCoordinator{session: s, release: release}
			if tc.confirmed {
				store := phase6.NewMemoryStore()
				s.phase6 = &observedPhase6Cancellation{phase6SessionCoordinator: &phase6SessionCoordinator{session: s, terminals: store, surfaces: store}, done: cancelled}
				s.agentTurnRuntimeGeneration = 7
			}
			s.agentRunID, s.agentTurnID, s.phase6ClientTurnID = "old", "old-turn", "old-client"
			s.phase6TurnInFlight, s.phase6TurnCompleted = !tc.completed, tc.completed
			s.playbackGeneration = 24
			oldTTS := &agentv1.TtsText{Execution: &agentv1.ExecutionRef{RunId: "old"}, DeliveryId: "old-delivery", PlaybackGeneration: 24}
			s.activePCMStream = &activePCMStream{
				pendingPCMStreamCancel: pendingPCMStreamCancel{streamID: "old-stream", deliveryID: "old-delivery"},
				tts:                    oldTTS, sentFrame: true, done: make(chan struct{}), cancellationStarted: make(chan struct{}),
			}
			s.agentStateMu.Unlock()
			s.phase6AdmissionMu.Lock()
			s.supersedePhase6ForNewInput()
			s.phase6AdmissionMu.Unlock()
			// No model result, new playback or remote-cancel release occurs here.
			_ = client.conn.SetReadDeadline(time.Now().Add(time.Second))
			_ = media.conn.SetReadDeadline(time.Now().Add(time.Second))
			stop := client.readJSON(t)
			expectAction(t, stop, "playback_interrupt")
			cancel := media.readJSON(t)
			if cancel["event"] != "cancel" || cancel["stream_id"] != "old-stream" {
				t.Fatalf("wrong playback cancellation: %+v", cancel)
			}
			if err := s.validatePhase6PhysicalPlayback(oldTTS); err == nil {
				t.Fatal("old queued audio remains playable")
			}
			s.agentStateMu.Lock()
			s.agentRunID = "new"
			s.agentStateMu.Unlock()
			newTTS, err := s.phase6PhysicalPlaybackTTS(phase6.PlaybackRequest{Scope: phase6.Scope{RunID: "new"}})
			if err != nil {
				t.Fatal(err)
			}
			if stop["data"].(map[string]any)["playback_generation"].(float64) >= float64(newTTS.PlaybackGeneration) {
				t.Fatal("old stop can fence the new reply")
			}
			if tc.confirmed {
				select {
				case err := <-cancelled:
					if err != nil {
						t.Fatal(err)
					}
				case <-time.After(time.Second):
					t.Fatal("local cancellation did not finish")
				}
				if remote.calls.Load() != 1 {
					t.Fatal("confirmed cancellation was sent again")
				}
			}
		})
	}
}

type observedPhase6Cancellation struct {
	*phase6SessionCoordinator
	done chan error
}

func (c *observedPhase6Cancellation) capturePhase6CancellationLocked(reason string) func(context.Context) ([]phase6.TerminalRecord, error) {
	cancel := c.phase6SessionCoordinator.capturePhase6CancellationLocked(reason)
	return func(ctx context.Context) ([]phase6.TerminalRecord, error) {
		terminals, err := cancel(ctx)
		c.done <- err
		return terminals, err
	}
}

func TestPhase6TakeoverResetsRemoteBeforeNewWindowPCM(t *testing.T) {
	firstPCM, secondPCM := make(chan struct{}, 1), make(chan struct{}, 1)
	resetReceived := make(chan string, 1)
	permitAck := make(chan struct{}, 1)
	defer func() {
		select {
		case permitAck <- struct{}{}:
		default:
		}
	}()
	remote := httptest.NewServer(websocket.Handler(func(conn *websocket.Conn) {
		if websocket.JSON.Send(conn, map[string]any{"type": "ready"}) != nil {
			return
		}
		var pcm []byte
		if websocket.Message.Receive(conn, &pcm) != nil {
			return
		}
		firstPCM <- struct{}{}
		var reset string
		if websocket.Message.Receive(conn, &reset) != nil {
			return
		}
		resetReceived <- reset
		// The old remote decision arrives after the replacement Run exists,
		// but before reset is acknowledged. It must not inherit the new window.
		if websocket.JSON.Send(conn, map[string]any{"type": "interrupt", "should_interrupt": true}) != nil {
			return
		}
		<-permitAck
		if websocket.JSON.Send(conn, map[string]any{"type": "reset"}) != nil {
			return
		}
		if websocket.Message.Receive(conn, &pcm) != nil {
			return
		}
		secondPCM <- struct{}{}
		_ = websocket.JSON.Send(conn, map[string]any{"type": "interrupt", "should_interrupt": true})
	}))
	defer remote.Close()
	windows := make(chan int64, 2)
	stream, err := newStreamingEasyTurnV2(context.Background(), "ws"+strings.TrimPrefix(remote.URL, "http"),
		func(window int64, _ easyTurnV2WireEvent) { windows <- window }, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	s := &Session{Context: context.Background(), ID: "remote-takeover", server: server,
		agentRunID: "old", audioEpoch: 7, playbackGeneration: 24, easyTurnV2: stream}
	oldWindow := s.ensureEasyTurnV2PlaybackWindowLocked()
	stream.Enqueue(oldWindow, make([]byte, easyTurnV2FrameBytes))
	select {
	case <-firstPCM:
	case <-time.After(time.Second):
		t.Fatal("old PCM not sent")
	}
	s.detachPhase6Execution("NEW_SPEECH_SUPERSEDES_TURN", false)
	s.agentStateMu.Lock()
	s.agentRunID = "new"
	s.agentStateMu.Unlock()
	// Playback admission is independent of the detector's pending reset ACK.
	if _, err := s.phase6PhysicalPlaybackTTS(phase6.PlaybackRequest{Scope: phase6.Scope{RunID: "new"}}); err != nil {
		t.Fatal(err)
	}
	s.agentStateMu.Lock()
	newWindow := s.ensureEasyTurnV2PlaybackWindowLocked()
	s.agentStateMu.Unlock()
	stream.Enqueue(newWindow, make([]byte, easyTurnV2FrameBytes))
	select {
	case reset := <-resetReceived:
		if reset != `{"type":"reset"}` {
			t.Fatalf("expected reset before new PCM, got %q", reset)
		}
	case <-time.After(time.Second):
		t.Fatal("takeover did not reset remote detector")
	}
	select {
	case window := <-windows:
		if window == newWindow {
			t.Fatal("old remote decision relabelled as new window")
		}
	case <-time.After(time.Second):
		t.Fatal("missing delayed old decision")
	}
	select {
	case <-secondPCM:
		t.Fatal("new detector PCM sent before reset ACK")
	case <-time.After(50 * time.Millisecond):
	}
	permitAck <- struct{}{}
	select {
	case <-secondPCM:
	case <-time.After(time.Second):
		t.Fatal("new detector PCM did not resume")
	}
	select {
	case window := <-windows:
		if window != newWindow {
			t.Fatalf("new decision uses stale window %d, want %d", window, newWindow)
		}
	case <-time.After(time.Second):
		t.Fatal("missing new decision after reset")
	}
}
