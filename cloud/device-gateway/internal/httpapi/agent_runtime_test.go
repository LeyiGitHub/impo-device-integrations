package httpapi

import (
	"context"
	"errors"
	"io"
	"sync"
	"testing"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
	"device-gateway/internal/agentbridge"
	"device-gateway/internal/observability"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestAgentRuntimeInitialOpenFailureRetriesUntilAvailable(t *testing.T) {
	runtime := &recoveringAgentRuntime{
		failuresRemaining: 1,
		opened:            make(chan struct{}),
	}
	server := NewServerWithDependencies(testConfig(), observability.New(io.Discard), Dependencies{
		AgentRuntime: runtime,
	})
	ctx, cancel := context.WithCancel(context.Background())
	session := &Session{
		Context: ctx,
		ID:      "session-reconnect-test",
		server:  server,
	}
	defer func() {
		cancel()
		session.closeAgentRuntime()
	}()

	if session.attachAgentRuntime() {
		t.Fatal("initial attachment unexpectedly succeeded")
	}

	select {
	case <-runtime.opened:
	case <-time.After(2 * time.Second):
		t.Fatal("agent runtime was not reattached after the initial failure")
	}

	// recoveringAgentRuntime closes opened inside Open, immediately before the
	// caller installs the returned Session. Observe that asynchronous handoff
	// with an eventual assertion instead of racing the return instruction.
	attachedDeadline := time.Now().Add(2 * time.Second)
	for {
		session.agentMu.RLock()
		attached := session.agent != nil
		session.agentMu.RUnlock()
		if attached {
			break
		}
		if time.Now().After(attachedDeadline) {
			t.Fatal("successful retry did not install the agent session")
		}
		time.Sleep(time.Millisecond)
	}
	if attempts := runtime.openAttempts(); attempts != 2 {
		t.Fatalf("open attempts = %d, want 2", attempts)
	}
}

func TestAgentRuntimeTerminalStreamErrorReleasesUnadmittedVoiceTurn(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runtime := &trackingAgentSession{closed: make(chan struct{})}
	session := &Session{
		Context:                    ctx,
		ID:                         "session-terminal-stream-error",
		server:                     server,
		agent:                      runtime,
		agentTurnID:                "turn-unadmitted",
		agentTurnAudioEpoch:        7,
		agentTurnRuntimeGeneration: 1,
		agentRevision:              3,
		audioEpoch:                 7,
		audioStarted:               true,
		captureActive:              true,
		interactionKnown:           true,
		interactionContinuous:      true,
	}

	session.handleAgentRuntimeStreamError(runtime, status.Error(codes.InvalidArgument, "bad turn"))

	if session.agentSession() != nil {
		t.Fatal("terminal stream remained attached")
	}
	session.agentStateMu.Lock()
	turnID, revision := session.agentTurnID, session.agentRevision
	awaiting, captureActive := session.audioAwaiting, session.captureActive
	session.agentStateMu.Unlock()
	if turnID != "" || revision != 0 || !awaiting || !captureActive {
		t.Fatalf("pending turn was not rearmed: turn=%q revision=%d awaiting=%v capture=%v",
			turnID, revision, awaiting, captureActive)
	}
	select {
	case <-runtime.closed:
	case <-time.After(time.Second):
		t.Fatal("terminal runtime stream was not closed")
	}
}

func TestAgentRuntimeReconnectResumesAdmittedRunFromSafeCheckpoint(t *testing.T) {
	runtime := &resumeRecordingRuntime{session: &resumeRecordingAgentSession{resumed: make(chan resumeRequest, 1)}}
	server := NewServerWithDependencies(testConfig(), observability.New(io.Discard), Dependencies{AgentRuntime: runtime})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	session := &Session{
		Context: ctx, ID: "session-resume-test", server: server,
		agentTurnAdmitted: true, agentRunID: "run-1", agentGeneration: 7,
		agentCheckpointRunID: "run-1", agentCheckpointEventID: "event-9",
	}
	defer session.closeAgentRuntime()

	if !session.attachAgentRuntime() {
		t.Fatal("agent runtime attachment with active Run failed")
	}
	select {
	case request := <-runtime.session.resumed:
		if request.runID != "run-1" || request.checkpointID != "event-9" || request.generation != 7 {
			t.Fatalf("resume request = %#v", request)
		}
	case <-time.After(time.Second):
		t.Fatal("active Run was not resumed after runtime attachment")
	}
}

func TestAgentRuntimeCheckpointDoesNotAdvancePastPendingToolRequest(t *testing.T) {
	session := &Session{
		agentRunID: "run-1", agentCheckpointRunID: "run-1", agentCheckpointEventID: "event-4",
	}
	session.recordAgentRuntimeCheckpoint(&agentv1.AgentRuntimeEvent{
		Context: &agentv1.RequestContext{RunId: "run-1"}, EventId: "event-5", RunEventSeq: 5,
		Body: &agentv1.AgentRuntimeEvent_ToolRequest{ToolRequest: &agentv1.ToolRequest{}},
	})
	if session.agentCheckpointEventID != "event-4" {
		t.Fatalf("pending tool request advanced checkpoint to %q", session.agentCheckpointEventID)
	}
	session.recordAgentRuntimeCheckpoint(&agentv1.AgentRuntimeEvent{
		Context: &agentv1.RequestContext{RunId: "run-1"}, EventId: "event-6", RunEventSeq: 6,
		Body: &agentv1.AgentRuntimeEvent_RunState{RunState: &agentv1.RunState{RunId: "run-1"}},
	})
	if session.agentCheckpointEventID != "event-6" {
		t.Fatalf("completed runtime event checkpoint = %q, want event-6", session.agentCheckpointEventID)
	}
}

type recoveringAgentRuntime struct {
	mu                sync.Mutex
	failuresRemaining int
	attempts          int
	opened            chan struct{}
	openedOnce        sync.Once
}

type resumeRequest struct {
	runID        string
	checkpointID string
	generation   uint64
}

type resumeRecordingRuntime struct {
	session *resumeRecordingAgentSession
}

func (r *resumeRecordingRuntime) Open(context.Context, agentbridge.Scope, agentbridge.Callbacks) (agentbridge.Session, error) {
	return r.session, nil
}

func (*resumeRecordingRuntime) Close() error { return nil }

type resumeRecordingAgentSession struct {
	resumed chan resumeRequest
}

func (*resumeRecordingAgentSession) StartTurn(context.Context, agentbridge.Turn) error { return nil }
func (*resumeRecordingAgentSession) Close() error                                      { return nil }
func (s *resumeRecordingAgentSession) ResumeRun(_ context.Context, runID, checkpointID string, generation uint64) error {
	s.resumed <- resumeRequest{runID: runID, checkpointID: checkpointID, generation: generation}
	return nil
}

func (r *recoveringAgentRuntime) Open(context.Context, agentbridge.Scope, agentbridge.Callbacks) (agentbridge.Session, error) {
	r.mu.Lock()
	r.attempts++
	if r.failuresRemaining > 0 {
		r.failuresRemaining--
		r.mu.Unlock()
		return nil, errors.New("agent service unavailable")
	}
	r.mu.Unlock()
	r.openedOnce.Do(func() { close(r.opened) })
	return recoveringAgentSession{}, nil
}

func (*recoveringAgentRuntime) Close() error { return nil }

func (r *recoveringAgentRuntime) openAttempts() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.attempts
}

type recoveringAgentSession struct{}

func (recoveringAgentSession) StartTurn(context.Context, agentbridge.Turn) error { return nil }
func (recoveringAgentSession) Close() error                                      { return nil }

type trackingAgentSession struct {
	closed chan struct{}
	once   sync.Once
}

func (*trackingAgentSession) StartTurn(context.Context, agentbridge.Turn) error { return nil }
func (s *trackingAgentSession) Close() error {
	s.once.Do(func() { close(s.closed) })
	return nil
}
