package httpapi

import (
	"context"
	"io"
	"testing"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
	"device-gateway/internal/agentbridge"
	"device-gateway/internal/observability"
)

func TestAgentAudioIdleStopsActiveStream(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{stopped: make(chan string, 1)}
	session := &Session{
		Context:          context.Background(),
		ID:               "session-idle-test",
		server:           server,
		agent:            voice,
		audioEpoch:       7,
		audioAwaiting:    true,
		audioStarted:     true,
		audioIdleTimeout: 10 * time.Millisecond,
	}
	session.armAgentAudioIdle(7)
	defer session.disarmAgentAudioIdle()

	select {
	case reason := <-voice.stopped:
		if reason != "GATEWAY_CAPTURE_IDLE" {
			t.Fatalf("stop reason = %q", reason)
		}
	case <-time.After(time.Second):
		t.Fatal("idle audio stream was not stopped")
	}
}

func TestContinuousAgentAudioIgnoresShortFrameIdle(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{stopped: make(chan string, 1)}
	session := &Session{
		Context:               context.Background(),
		ID:                    "session-continuous-idle-test",
		server:                server,
		agent:                 voice,
		audioEpoch:            7,
		audioAwaiting:         true,
		audioStarted:          true,
		audioIdleTimeout:      10 * time.Millisecond,
		interactionKnown:      true,
		interactionContinuous: true,
	}
	session.armAgentAudioIdle(7)

	select {
	case reason := <-voice.stopped:
		t.Fatalf("continuous audio stream stopped on short frame idle: %s", reason)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestFirstAudioFrameLazilyStartsAgentStream(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{
		started: make(chan int64, 1),
		audio:   make(chan []byte, 2),
		stopped: make(chan string, 1),
	}
	session := &Session{
		Context:          context.Background(),
		ID:               "session-lazy-audio-test",
		server:           server,
		agent:            voice,
		currentCodec:     "raw",
		audioEpoch:       9,
		audioAwaiting:    true,
		audioIdleTimeout: time.Second,
	}
	defer session.disarmAgentAudioIdle()

	session.handleBinary([]byte{1, 0, 2, 0})
	select {
	case epoch := <-voice.started:
		if epoch != 9 {
			t.Fatalf("audio epoch = %d", epoch)
		}
	case <-time.After(time.Second):
		t.Fatal("first audio frame did not start Agent stream")
	}
	select {
	case pcm := <-voice.audio:
		if len(pcm) != 4 {
			t.Fatalf("PCM bytes = %d", len(pcm))
		}
	case <-time.After(time.Second):
		t.Fatal("first audio frame was not forwarded")
	}

	session.handleBinary([]byte{3, 0, 4, 0})
	select {
	case epoch := <-voice.started:
		t.Fatalf("second frame restarted Agent stream with epoch %d", epoch)
	default:
	}
}

func TestTrailingFrameAfterAgentTerminalIsDropped(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	session := &Session{
		Context:       context.Background(),
		ID:            "session-trailing-frame-test",
		server:        server,
		currentCodec:  "raw",
		audioEpoch:    11,
		audioAwaiting: true,
		audioStarted:  true,
	}
	voice := &idleVoiceSession{}
	voice.sendAudio = func([]byte) error {
		session.agentStateMu.Lock()
		session.audioAwaiting = false
		session.audioStarted = false
		session.agentStateMu.Unlock()
		return agentbridge.ErrAudioStreamUnavailable
	}
	session.agent = voice

	session.handleBinary([]byte{1, 0, 2, 0})
}

func TestRetryableContinuousAudioFailureReopensStreamAndResendsFrame(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	voice := &idleVoiceSession{
		started: make(chan int64, 1),
		audio:   make(chan []byte, 1),
	}
	sendAttempts := 0
	voice.sendAudio = func(pcm []byte) error {
		sendAttempts++
		if sendAttempts == 1 {
			return agentbridge.ErrAudioStreamUnavailable
		}
		voice.audio <- append([]byte(nil), pcm...)
		return nil
	}
	session := &Session{
		Context:               context.Background(),
		ID:                    "session-retryable-continuous-audio-test",
		server:                server,
		agent:                 voice,
		currentCodec:          "raw",
		audioEpoch:            7,
		audioAwaiting:         true,
		audioStarted:          true,
		captureActive:         true,
		interactionKnown:      true,
		interactionContinuous: true,
	}
	defer session.disarmAgentAudioIdle()

	session.handleBinary([]byte{1, 0, 2, 0})

	select {
	case epoch := <-voice.started:
		if epoch != 8 {
			t.Fatalf("recovered stream epoch = %d, want 8", epoch)
		}
	case <-time.After(time.Second):
		t.Fatal("retryable failure did not reopen the Agent audio stream")
	}
	select {
	case pcm := <-voice.audio:
		if len(pcm) != 4 {
			t.Fatalf("recovered PCM bytes = %d, want 4", len(pcm))
		}
	case <-time.After(time.Second):
		t.Fatal("recovered stream did not receive the failed PCM frame")
	}
	if sendAttempts != 2 {
		t.Fatalf("SendAudio attempts = %d, want 2", sendAttempts)
	}
	session.agentStateMu.Lock()
	defer session.agentStateMu.Unlock()
	if session.audioEpoch != 8 || !session.audioAwaiting || !session.audioStarted {
		t.Fatalf("audio state = epoch %d awaiting %v started %v, want recovered active stream",
			session.audioEpoch, session.audioAwaiting, session.audioStarted)
	}
}

func TestRetryableAgentAudioErrorArmsContinuousRecovery(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	session := &Session{
		Context:               context.Background(),
		ID:                    "session-retryable-audio-event-test",
		server:                server,
		audioEpoch:            7,
		audioAwaiting:         true,
		audioStarted:          true,
		captureActive:         true,
		interactionKnown:      true,
		interactionContinuous: true,
	}

	session.handleAgentAudioEvent(&agentv1.AudioStreamEvent{
		Body: &agentv1.AudioStreamEvent_Error{Error: &agentv1.ErrorStatus{
			ReasonCode: "SPEECH_IDENTITY_STREAM_FAILED", Retryable: true, Upstream: "speech-identity",
		}},
	})

	session.agentStateMu.Lock()
	defer session.agentStateMu.Unlock()
	if session.audioEpoch != 8 || !session.audioAwaiting || session.audioStarted {
		t.Fatalf("audio state = epoch %d awaiting %v started %v, want rearmed stream",
			session.audioEpoch, session.audioAwaiting, session.audioStarted)
	}
}

type idleVoiceSession struct {
	started          chan int64
	audio            chan []byte
	stopped          chan string
	voiceTurnStarted chan string
	inputRevisions   chan *agentv1.InputRevision
	cancels          chan string
	playback         chan *agentv1.Playback
	sendAudio        func([]byte) error
	sendPlayback     func(*agentv1.Playback) error
}

func (*idleVoiceSession) StartTurn(context.Context, agentbridge.Turn) error { return nil }
func (s *idleVoiceSession) StartVoiceTurn(_ context.Context, clientTurnID string, _ map[string]string) error {
	if s.voiceTurnStarted != nil {
		s.voiceTurnStarted <- clientTurnID
	}
	return nil
}
func (s *idleVoiceSession) InputRevision(_ context.Context, clientTurnID string, audioEpoch int64, revision uint64, text string, isFinal bool, evidence *agentv1.TranscriptEvidence) error {
	if s.inputRevisions != nil {
		s.inputRevisions <- &agentv1.InputRevision{
			ClientTurnId: clientTurnID,
			AudioEpoch:   audioEpoch,
			Revision:     revision,
			Text:         text,
			IsFinal:      isFinal,
			Evidence:     evidence,
		}
	}
	return nil
}
func (s *idleVoiceSession) InputRevisionWithResponseDecision(
	ctx context.Context,
	clientTurnID string,
	audioEpoch int64,
	revision uint64,
	text string,
	isFinal bool,
	evidence *agentv1.TranscriptEvidence,
	_ *agentv1.ResponseDecisionContext,
) error {
	return s.InputRevision(ctx, clientTurnID, audioEpoch, revision, text, isFinal, evidence)
}
func (*idleVoiceSession) GroupObservation(context.Context, *agentv1.GroupObservation) error {
	return nil
}
func (s *idleVoiceSession) StartAudio(_ context.Context, epoch int64) error {
	if s.started != nil {
		s.started <- epoch
	}
	return nil
}
func (s *idleVoiceSession) SendAudio(_ context.Context, pcm []byte) error {
	if s.sendAudio != nil {
		return s.sendAudio(pcm)
	}
	if s.audio != nil {
		s.audio <- append([]byte(nil), pcm...)
	}
	return nil
}
func (s *idleVoiceSession) StopAudio(_ context.Context, reason string) error {
	if s.stopped != nil {
		s.stopped <- reason
	}
	return nil
}
func (s *idleVoiceSession) Cancel(_ context.Context, _ string, _ uint64, reason string) error {
	if s.cancels != nil {
		s.cancels <- reason
	}
	return nil
}
func (s *idleVoiceSession) Playback(_ context.Context, playback *agentv1.Playback) error {
	if s.sendPlayback != nil {
		return s.sendPlayback(playback)
	}
	if s.playback != nil {
		s.playback <- playback
	}
	return nil
}
func (*idleVoiceSession) Close() error { return nil }
