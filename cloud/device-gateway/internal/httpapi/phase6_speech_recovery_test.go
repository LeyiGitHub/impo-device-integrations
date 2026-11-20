package httpapi

import (
	"context"
	speechidentityv1 "device-gateway/api/gen/speechidentity/v1"
	"device-gateway/internal/config"
	"device-gateway/internal/observability"
	"errors"
	"google.golang.org/grpc"
	"io"
	"sync/atomic"
	"testing"
	"time"
)

type failedPhase6SpeechClient struct {
	grpc.ClientStream
	ctx     context.Context
	blocked bool
	sends   atomic.Int32
}

func (s *failedPhase6SpeechClient) Context() context.Context { return s.ctx }
func (s *failedPhase6SpeechClient) Send(*speechidentityv1.RecognizeRequest) error {
	s.sends.Add(1)
	if s.blocked {
		<-s.ctx.Done()
		return s.ctx.Err()
	}
	return errors.New("speech transport failed")
}
func (s *failedPhase6SpeechClient) CloseSend() error { return nil }
func (s *failedPhase6SpeechClient) Recv() (*speechidentityv1.RecognizeEvent, error) {
	return nil, io.EOF
}

func TestPhase6SpeechSendFailureRetiresStreamWithoutRecursiveLock(t *testing.T) {
	cfg := testConfig()
	cfg.Phase6Gateway = config.Phase6Gateway{Mode: config.Phase6GatewayModeCutover, SpeechIdentityAddress: "unused:1"}
	server := NewServerWithDependencies(cfg, observability.New(io.Discard), Dependencies{})
	t.Cleanup(func() { server.Close() })
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	client := &failedPhase6SpeechClient{ctx: ctx}
	speech := &phase6SpeechIdentityStream{stream: client, cancel: cancel, audioEpoch: 7}
	session := &Session{Context: t.Context(), ID: "send-failure", server: server, audioEpoch: 7, audioAwaiting: true, phase6Speech: speech}
	done := make(chan bool, 1)
	go func() { done <- session.forwardPCMToPhase6SpeechIdentity("pcm", []byte{1, 2}) }()
	select {
	case ok := <-done:
		if ok {
			t.Fatal("failed send accepted")
		}
	case <-time.After(time.Second):
		t.Fatal("failed sender deadlocked on its own cleanup lock")
	}
	if session.phase6Speech != nil || !speech.closed || client.sends.Load() != 1 {
		t.Fatalf("stream=%v closed=%v sends=%d", session.phase6Speech != nil, speech.closed, client.sends.Load())
	}
	if ctx.Err() == nil {
		t.Fatal("retired stream was not cancelled")
	}
}
func TestPhase6SpeechBlockedSendIsBoundedAndCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	client := &failedPhase6SpeechClient{ctx: ctx, blocked: true}
	speech := &phase6SpeechIdentityStream{stream: client, cancel: cancel}
	done := make(chan error, 1)
	go func() { done <- speech.send(&speechidentityv1.RecognizeRequest{}) }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("blocked send succeeded")
		}
	case <-time.After(time.Second):
		t.Fatal("speech write remained blocked")
	}
	speech.close("failed")
	if ctx.Err() == nil || !speech.closed || client.sends.Load() != 1 {
		t.Fatal("forced cleanup did not cancel blocked transport without another write")
	}
}
func TestPhase6SpeechForcedCloseUnblocksInFlightSender(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	client := &failedPhase6SpeechClient{ctx: ctx, blocked: true}
	speech := &phase6SpeechIdentityStream{stream: client, cancel: cancel}
	entered := make(chan struct{})
	done := make(chan struct{})
	go func() {
		speech.sendMu.Lock()
		close(entered)
		_ = speech.send(&speechidentityv1.RecognizeRequest{})
		speech.sendMu.Unlock()
		close(done)
	}()
	<-entered
	closed := make(chan struct{})
	go func() { speech.close("superseded"); close(closed) }()
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("cleanup waited for a sender without cancelling it")
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("sender did not exit")
	}
}
