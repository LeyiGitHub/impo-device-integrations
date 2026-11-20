package agentbridge

import (
	"context"
	"errors"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/structpb"
)

func TestRunStreamCarriesTurnAndReturnsFencedExternalResult(t *testing.T) {
	listener := bufconn.Listen(1 << 20)
	server := grpc.NewServer()
	stub := &runtimeStub{commands: make(chan *agentv1.AgentRuntimeCommand, 2)}
	agentv1.RegisterAgentRuntimeDataPlaneServer(server, stub)
	go func() { _ = server.Serve(listener) }()
	defer server.Stop()

	client, err := NewWithOptions(Config{
		Address: "passthrough:///bufnet", WorkloadID: "device-gateway", ContractVersion: "phoneclaw.agent.v1", CommandTimeout: time.Second,
	}, grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	toolCalled := make(chan ToolRequest, 1)
	stream, err := client.Open(context.Background(), Scope{
		ProductID: "product-1", DeviceID: "device-1", SessionID: "session-1", TraceID: "trace-1", AgentID: "agent-1",
	}, Callbacks{HandleTool: func(_ context.Context, request ToolRequest) ToolResult {
		toolCalled <- request
		return ToolResult{Succeeded: true, Result: map[string]any{"changed": true}}
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()

	if err := stream.StartTurn(context.Background(), Turn{ClientTurnID: "turn-1", Text: "调小音量", Attributes: map[string]string{"mcp_catalog_version": "catalog-1"}}); err != nil {
		t.Fatal(err)
	}

	select {
	case received := <-stub.commands:
		turn := received.GetStartTurn()
		if turn == nil || turn.GetClientTurnId() != "turn-1" || turn.GetAttributes()["gateway_product_id"] != "product-1" ||
			turn.GetAttributes()["gateway_session_id"] != "session-1" || turn.GetAttributes()["mcp_catalog_version"] != "catalog-1" {
			t.Fatalf("StartTurn = %#v", turn)
		}
	case <-time.After(time.Second):
		t.Fatal("did not receive StartTurn")
	}

	select {
	case request := <-toolCalled:
		if request.ToolName != "esp_device" || request.Arguments["action"] != "audio_speaker_set_volume" || request.ExpectedStateVersion != 7 {
			t.Fatalf("ToolRequest = %#v", request)
		}
	case <-time.After(time.Second):
		t.Fatal("tool callback was not invoked")
	}

	select {
	case received := <-stub.commands:
		result := received.GetExternalResult()
		if result == nil || result.GetActionId() != "action-1" || result.GetStatus() != agentv1.ActionStatus_ACTION_SUCCEEDED ||
			result.GetExpectedStateVersion() != 7 || result.GetExpectedExecutionId() != "exec-1" ||
			result.GetExpectedGeneration() != 3 || result.GetResult().AsMap()["changed"] != true {
			t.Fatalf("ExternalResult = %#v", result)
		}
	case <-time.After(time.Second):
		t.Fatal("did not receive ExternalResult")
	}
}

func TestVoiceTurnCommandsUseRunDeadlineNotCommandTimeout(t *testing.T) {
	listener := bufconn.Listen(1 << 20)
	server := grpc.NewServer()
	stub := &captureRuntimeStub{commands: make(chan *agentv1.AgentRuntimeCommand, 3)}
	agentv1.RegisterAgentRuntimeDataPlaneServer(server, stub)
	go func() { _ = server.Serve(listener) }()
	defer server.Stop()

	client, err := NewWithOptions(Config{
		Address: "passthrough:///bufnet", WorkloadID: "device-gateway", ContractVersion: "phoneclaw.agent.v1", CommandTimeout: time.Second,
	}, grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	session, err := client.Open(context.Background(), Scope{
		ProductID: "product-1", DeviceID: "device-1", SessionID: "session-1", TraceID: "trace-1", AgentID: "agent-1",
	}, Callbacks{HandleTool: func(context.Context, ToolRequest) ToolResult { return ToolResult{} }})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	voice := session.(VoiceSession)

	commandCtx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := voice.StartVoiceTurn(commandCtx, "turn-voice", nil); err != nil {
		t.Fatal(err)
	}
	assertRunDeadline(t, receiveRuntimeCommand(t, stub.commands))
	if err := voice.InputRevision(commandCtx, "turn-voice", 1, 1, "你好", true, nil); err != nil {
		t.Fatal(err)
	}
	legacyRevision := receiveRuntimeCommand(t, stub.commands)
	assertRunDeadline(t, legacyRevision)
	if legacyRevision.GetInputRevision().GetResponseDecision() != nil {
		t.Fatalf("legacy revision unexpectedly carries response decision: %#v", legacyRevision.GetInputRevision().GetResponseDecision())
	}
	decisionVoice := session.(ResponseDecisionVoiceSession)
	decision := &agentv1.ResponseDecisionContext{
		Policy: agentv1.ResponseDecisionPolicy_RESPONSE_DECISION_FAST_DECIDE_V1, ConversationPhase: 1,
		TargetSpeaker: "悟空", TargetAliases: []string{"大圣"},
		Mode: agentv1.ResponseDecisionMode_RESPONSE_DECISION_ENFORCE, ConversationContextId: "voice:session-1:1",
	}
	if err := decisionVoice.InputRevisionWithResponseDecision(commandCtx, "turn-voice", 1, 2, "天气不错", true, nil, decision); err != nil {
		t.Fatal(err)
	}
	got := receiveRuntimeCommand(t, stub.commands).GetInputRevision().GetResponseDecision()
	if got.GetTargetSpeaker() != "悟空" || len(got.GetTargetAliases()) != 1 || got.GetConversationContextId() != "voice:session-1:1" {
		t.Fatalf("response decision = %#v", got)
	}
}

func assertRunDeadline(t *testing.T, command *agentv1.AgentRuntimeCommand) {
	t.Helper()
	deadline := time.UnixMilli(command.GetContext().GetDeadlineUnixMs())
	if deadline.Before(time.Now().Add(2 * time.Minute)) {
		t.Fatalf("run deadline = %v, want at least two minutes", deadline)
	}
}

func receiveRuntimeCommand(t *testing.T, commands <-chan *agentv1.AgentRuntimeCommand) *agentv1.AgentRuntimeCommand {
	t.Helper()
	select {
	case command := <-commands:
		return command
	case <-time.After(time.Second):
		t.Fatal("did not receive runtime command")
		return nil
	}
}

func TestStartAudioReplacesActiveStream(t *testing.T) {
	listener := bufconn.Listen(1 << 20)
	server := grpc.NewServer()
	stub := &runtimeStub{
		commands:       make(chan *agentv1.AgentRuntimeCommand, 2),
		audioCommands:  make(chan *agentv1.AudioStreamCommand, 3),
		audioEventSent: make(chan struct{}),
		completeOnStop: true,
	}
	agentv1.RegisterAgentRuntimeDataPlaneServer(server, stub)
	go func() { _ = server.Serve(listener) }()
	defer server.Stop()

	client, err := NewWithOptions(Config{
		Address: "passthrough:///bufnet", WorkloadID: "device-gateway", ContractVersion: "phoneclaw.agent.v1", CommandTimeout: time.Second,
	}, grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	audioEvents := make(chan *agentv1.AudioStreamEvent, 1)
	session, err := client.Open(context.Background(), Scope{
		ProductID: "product-1", DeviceID: "device-1", SessionID: "session-1", TraceID: "trace-1", AgentID: "agent-1",
		DisableVoiceprint: true, AllowOwnerAudioEnrollment: true,
	}, Callbacks{
		HandleTool:  func(context.Context, ToolRequest) ToolResult { return ToolResult{} },
		HandleAudio: func(event *agentv1.AudioStreamEvent) { audioEvents <- event },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	voice := session.(VoiceSession)

	if err := voice.StartAudio(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	firstStart := receiveAudioCommand(t, stub.audioCommands)
	if firstStart.GetStart() == nil || firstStart.GetStart().GetAudioEpoch() != 1 || !firstStart.GetStart().GetDisableVoiceprint() ||
		!firstStart.GetStart().GetAllowOwnerAudioEnrollment() {
		t.Fatalf("first audio command = %#v", firstStart)
	}

	if err := voice.StartAudio(context.Background(), 2); err != nil {
		t.Fatal(err)
	}
	replacementCommands := []*agentv1.AudioStreamCommand{
		receiveAudioCommand(t, stub.audioCommands),
		receiveAudioCommand(t, stub.audioCommands),
	}
	var replacementStop, secondStart *agentv1.AudioStreamCommand
	for _, command := range replacementCommands {
		if stop := command.GetStop(); stop != nil && stop.GetReasonCode() == "GATEWAY_REPLACED_BY_NEW_CAPTURE" {
			replacementStop = command
		}
		if start := command.GetStart(); start != nil && start.GetAudioEpoch() == 2 {
			secondStart = command
		}
	}
	if replacementStop == nil {
		t.Fatalf("replacement stop command missing from %#v", replacementCommands)
	}
	if secondStart == nil {
		t.Fatalf("second audio start command missing from %#v", replacementCommands)
	}
	select {
	case <-stub.audioEventSent:
	case <-time.After(time.Second):
		t.Fatal("replacement stream did not send its terminal event")
	}
	select {
	case event := <-audioEvents:
		t.Fatalf("superseded stream event was delivered: %#v", event)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestAudioSubstreamFailureDoesNotCloseRunStream(t *testing.T) {
	listener := bufconn.Listen(1 << 20)
	server := grpc.NewServer()
	stub := &runtimeStub{
		commands: make(chan *agentv1.AgentRuntimeCommand, 1), audioCommands: make(chan *agentv1.AudioStreamCommand, 1),
		failAudioAfterStart: true,
	}
	agentv1.RegisterAgentRuntimeDataPlaneServer(server, stub)
	go func() { _ = server.Serve(listener) }()
	defer server.Stop()

	client, err := NewWithOptions(Config{
		Address: "passthrough:///bufnet", WorkloadID: "device-gateway", ContractVersion: "phoneclaw.agent.v1", CommandTimeout: time.Second,
	}, grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	runtimeErrors := make(chan error, 1)
	session, err := client.Open(context.Background(), testScope(), Callbacks{
		HandleTool: func(context.Context, ToolRequest) ToolResult { return ToolResult{} },
		OnError:    func(err error) { runtimeErrors <- err },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	voice := session.(VoiceSession)
	if err := voice.StartAudio(context.Background(), 1); err != nil {
		t.Fatal(err)
	}
	receiveAudioCommand(t, stub.audioCommands)

	deadline := time.Now().Add(time.Second)
	for {
		err = voice.SendAudio(context.Background(), []byte{0, 0})
		if errors.Is(err, ErrAudioStreamUnavailable) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("audio stream did not become unavailable: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	select {
	case err := <-runtimeErrors:
		t.Fatalf("audio-only failure closed the Run stream: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	if err := session.StartTurn(context.Background(), Turn{ClientTurnID: "turn-after-audio-failure", Text: "继续"}); err != nil {
		t.Fatalf("Run stream failed after audio substream error: %v", err)
	}
	if command := receiveRuntimeCommand(t, stub.commands); command.GetStartTurn() == nil {
		t.Fatalf("Run command after audio failure = %#v", command)
	}
}

func TestStopAudioSuppressesCommittedStreamCleanupOnly(t *testing.T) {
	tests := []struct {
		name        string
		reason      string
		wantEvent   bool
		wantCommand string
	}{
		{name: "committed", reason: "GATEWAY_UTTERANCE_COMMITTED", wantCommand: "GATEWAY_UTTERANCE_COMMITTED"},
		{name: "capture stopped", reason: "GATEWAY_CAPTURE_STOPPED", wantEvent: true, wantCommand: "GATEWAY_CAPTURE_STOPPED"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			listener := bufconn.Listen(1 << 20)
			server := grpc.NewServer()
			stub := &runtimeStub{
				audioCommands:  make(chan *agentv1.AudioStreamCommand, 2),
				audioEventSent: make(chan struct{}),
				completeOnStop: true,
			}
			agentv1.RegisterAgentRuntimeDataPlaneServer(server, stub)
			go func() { _ = server.Serve(listener) }()
			defer server.Stop()

			client, err := NewWithOptions(Config{
				Address: "passthrough:///bufnet", WorkloadID: "device-gateway", ContractVersion: "phoneclaw.agent.v1", CommandTimeout: time.Second,
			}, grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }))
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()

			audioEvents := make(chan *agentv1.AudioStreamEvent, 1)
			session, err := client.Open(context.Background(), testScope(), Callbacks{
				HandleTool:  func(context.Context, ToolRequest) ToolResult { return ToolResult{} },
				HandleAudio: func(event *agentv1.AudioStreamEvent) { audioEvents <- event },
			})
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close()
			voice := session.(VoiceSession)

			if err := voice.StartAudio(context.Background(), 1); err != nil {
				t.Fatal(err)
			}
			if start := receiveAudioCommand(t, stub.audioCommands).GetStart(); start == nil {
				t.Fatal("missing audio start")
			}
			if err := voice.StopAudio(context.Background(), test.reason); err != nil {
				t.Fatal(err)
			}
			stop := receiveAudioCommand(t, stub.audioCommands).GetStop()
			if stop == nil || stop.GetReasonCode() != test.wantCommand {
				t.Fatalf("stop command = %#v, want reason %q", stop, test.wantCommand)
			}
			select {
			case <-stub.audioEventSent:
			case <-time.After(time.Second):
				t.Fatal("stub did not send terminal audio event")
			}

			select {
			case event := <-audioEvents:
				if !test.wantEvent {
					t.Fatalf("suppressed stream event was delivered: %#v", event)
				}
			case <-time.After(50 * time.Millisecond):
				if test.wantEvent {
					t.Fatal("audio event was not delivered")
				}
			}
		})
	}
}

func TestOpenRetriesTemporaryTTSUnavailabilityAndRecordsMetrics(t *testing.T) {
	listener := bufconn.Listen(1 << 20)
	server := grpc.NewServer()
	stub := &flakyTTSRuntimeStub{}
	agentv1.RegisterAgentRuntimeDataPlaneServer(server, stub)
	go func() { _ = server.Serve(listener) }()
	defer server.Stop()

	client, err := NewWithOptions(Config{
		Address: "passthrough:///bufnet", WorkloadID: "device-gateway", ContractVersion: "phoneclaw.agent.v1", CommandTimeout: time.Second,
	}, grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	session, err := client.Open(context.Background(), testScope(), Callbacks{HandleTool: func(context.Context, ToolRequest) ToolResult { return ToolResult{} }})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()

	if got := stub.ttsCalls.Load(); got != 2 {
		t.Fatalf("TTS stream attempts = %d, want 2", got)
	}
	metrics := client.Metrics()
	if metrics.OpenAttempts != 2 || metrics.OpenFailures != 1 || metrics.OpenRetries != 1 || metrics.OpenSuccesses != 1 {
		t.Fatalf("unexpected resilience metrics: %+v", metrics)
	}
}

func TestOpenCircuitBreakerFailsFastAfterRepeatedUnavailability(t *testing.T) {
	listener := bufconn.Listen(1 << 20)
	server := grpc.NewServer()
	agentv1.RegisterAgentRuntimeDataPlaneServer(server, &unavailableTTSRuntimeStub{})
	go func() { _ = server.Serve(listener) }()
	defer server.Stop()

	client, err := NewWithOptions(Config{
		Address: "passthrough:///bufnet", WorkloadID: "device-gateway", ContractVersion: "phoneclaw.agent.v1", CommandTimeout: time.Second,
		OpenAttempts: 1, CircuitBreakerThreshold: 1, CircuitBreakerCooldown: time.Minute,
	}, grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	callbacks := Callbacks{HandleTool: func(context.Context, ToolRequest) ToolResult { return ToolResult{} }}
	if _, err := client.Open(context.Background(), testScope(), callbacks); err == nil {
		t.Fatal("first Open succeeded, want unavailable error")
	}
	if _, err := client.Open(context.Background(), testScope(), callbacks); !errors.Is(err, ErrCircuitOpen) {
		t.Fatalf("second Open error = %v, want ErrCircuitOpen", err)
	}
	metrics := client.Metrics()
	if !metrics.CircuitOpen || metrics.CircuitOpenRejections != 1 {
		t.Fatalf("unexpected circuit metrics: %+v", metrics)
	}
}

func testScope() Scope {
	return Scope{ProductID: "product-1", DeviceID: "device-1", SessionID: "session-1", TraceID: "trace-1", AgentID: "agent-1"}
}

func TestResumeWaitsForOrderedAgentAcknowledgement(t *testing.T) {
	listener := bufconn.Listen(1 << 20)
	server := grpc.NewServer()
	stub := &resumeRuntimeStub{received: make(chan *agentv1.AgentRuntimeCommand, 1), releaseAck: make(chan struct{})}
	agentv1.RegisterAgentRuntimeDataPlaneServer(server, stub)
	go func() { _ = server.Serve(listener) }()
	defer server.Stop()

	client, err := NewWithOptions(Config{
		Address: "passthrough:///bufnet", WorkloadID: "device-gateway",
		ContractVersion: "phoneclaw.agent.v1", CommandTimeout: time.Second,
	}, grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	replayed := make(chan *agentv1.AgentRuntimeEvent, 1)
	runtime, err := client.Open(context.Background(), testScope(), Callbacks{
		HandleTool: func(context.Context, ToolRequest) ToolResult { return ToolResult{} },
		HandleEvent: func(event *agentv1.AgentRuntimeEvent) {
			if event.GetRunState() != nil {
				replayed <- event
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close()
	recovery, ok := runtime.(RecoverySession)
	if !ok {
		t.Fatal("production bridge does not implement RecoverySession")
	}
	resumeDone := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		resumeDone <- recovery.Resume(ctx, "resume-run", "event-1", 7)
	}()

	command := <-stub.received
	if command.GetResume().GetCheckpointId() != "event-1" || command.GetContext().GetRunId() != "resume-run" {
		t.Fatalf("resume command = %#v", command)
	}
	select {
	case event := <-replayed:
		if event.GetEventId() != "event-2" {
			t.Fatalf("replayed event = %#v", event)
		}
	case <-time.After(time.Second):
		t.Fatal("retained event was not replayed")
	}
	select {
	case err := <-resumeDone:
		t.Fatalf("Resume returned before acknowledgement: %v", err)
	default:
	}
	close(stub.releaseAck)
	if err := <-resumeDone; err != nil {
		t.Fatalf("Resume after acknowledgement = %v", err)
	}
}

func receiveAudioCommand(t *testing.T, commands <-chan *agentv1.AudioStreamCommand) *agentv1.AudioStreamCommand {
	t.Helper()
	select {
	case command := <-commands:
		return command
	case <-time.After(time.Second):
		t.Fatal("did not receive audio command")
		return nil
	}
}

type runtimeStub struct {
	agentv1.UnimplementedAgentRuntimeDataPlaneServer
	commands            chan *agentv1.AgentRuntimeCommand
	audioCommands       chan *agentv1.AudioStreamCommand
	audioEventSent      chan struct{}
	completeOnStop      bool
	failAudioAfterStart bool
}

type resumeRuntimeStub struct {
	agentv1.UnimplementedAgentRuntimeDataPlaneServer
	received   chan *agentv1.AgentRuntimeCommand
	releaseAck chan struct{}
}

func (s *resumeRuntimeStub) StreamTtsAudio(_ *agentv1.TtsAudioSubscription, stream agentv1.AgentRuntimeDataPlane_StreamTtsAudioServer) error {
	if err := stream.Send(&agentv1.TtsAudioEvent{Body: &agentv1.TtsAudioEvent_Ready{Ready: &agentv1.TtsAudioReady{}}}); err != nil {
		return err
	}
	<-stream.Context().Done()
	return stream.Context().Err()
}

func (s *resumeRuntimeStub) Run(stream agentv1.AgentRuntimeDataPlane_RunServer) error {
	command, err := stream.Recv()
	if err != nil {
		return err
	}
	s.received <- command
	if err := stream.Send(&agentv1.AgentRuntimeEvent{
		Context: command.GetContext(), EventId: "event-2", RunEventSeq: 2,
		Body: &agentv1.AgentRuntimeEvent_RunState{RunState: &agentv1.RunState{
			RunId: "resume-run", Execution: &agentv1.ExecutionRef{RunId: "resume-run", Generation: 7},
		}},
	}); err != nil {
		return err
	}
	select {
	case <-s.releaseAck:
	case <-stream.Context().Done():
		return stream.Context().Err()
	}
	return stream.Send(&agentv1.AgentRuntimeEvent{
		Context: command.GetContext(), EventId: "resume-ack:resume-run:7:event-1",
		Body: &agentv1.AgentRuntimeEvent_ResumeAcknowledged{ResumeAcknowledged: &agentv1.ResumeAcknowledged{
			RunId: "resume-run", CheckpointId: "event-1", Generation: 7,
		}},
	})
}

type captureRuntimeStub struct {
	agentv1.UnimplementedAgentRuntimeDataPlaneServer
	commands chan *agentv1.AgentRuntimeCommand
}

type flakyTTSRuntimeStub struct {
	agentv1.UnimplementedAgentRuntimeDataPlaneServer
	ttsCalls atomic.Int32
}

func (s *flakyTTSRuntimeStub) StreamTtsAudio(_ *agentv1.TtsAudioSubscription, stream agentv1.AgentRuntimeDataPlane_StreamTtsAudioServer) error {
	if s.ttsCalls.Add(1) == 1 {
		return status.Error(codes.Unavailable, "temporary Agent outage")
	}
	if err := stream.Send(&agentv1.TtsAudioEvent{Body: &agentv1.TtsAudioEvent_Ready{Ready: &agentv1.TtsAudioReady{}}}); err != nil {
		return err
	}
	<-stream.Context().Done()
	return stream.Context().Err()
}

func (s *flakyTTSRuntimeStub) Run(stream agentv1.AgentRuntimeDataPlane_RunServer) error {
	for {
		if _, err := stream.Recv(); err != nil {
			return err
		}
	}
}

type unavailableTTSRuntimeStub struct {
	agentv1.UnimplementedAgentRuntimeDataPlaneServer
}

func (*unavailableTTSRuntimeStub) StreamTtsAudio(*agentv1.TtsAudioSubscription, agentv1.AgentRuntimeDataPlane_StreamTtsAudioServer) error {
	return status.Error(codes.Unavailable, "Agent unavailable")
}

func (*unavailableTTSRuntimeStub) Run(stream agentv1.AgentRuntimeDataPlane_RunServer) error {
	for {
		if _, err := stream.Recv(); err != nil {
			return err
		}
	}
}

func (s *captureRuntimeStub) StreamTtsAudio(_ *agentv1.TtsAudioSubscription, stream agentv1.AgentRuntimeDataPlane_StreamTtsAudioServer) error {
	if err := stream.Send(&agentv1.TtsAudioEvent{Body: &agentv1.TtsAudioEvent_Ready{Ready: &agentv1.TtsAudioReady{}}}); err != nil {
		return err
	}
	<-stream.Context().Done()
	return stream.Context().Err()
}

func (s *captureRuntimeStub) Run(stream agentv1.AgentRuntimeDataPlane_RunServer) error {
	for {
		command, err := stream.Recv()
		if err != nil {
			return err
		}
		s.commands <- command
	}
}

func (s *runtimeStub) StreamAudio(stream agentv1.AgentRuntimeDataPlane_StreamAudioServer) error {
	for {
		command, err := stream.Recv()
		if err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
		if s.audioCommands != nil {
			s.audioCommands <- command
		}
		if s.failAudioAfterStart && command.GetStart() != nil {
			return status.Error(codes.Unavailable, "Speech Identity audio send failed")
		}
		if s.completeOnStop && command.GetStop() != nil {
			if err := stream.Send(&agentv1.AudioStreamEvent{Body: &agentv1.AudioStreamEvent_Asr{Asr: &agentv1.ASRResult{Type: "completed"}}}); err != nil {
				return err
			}
			close(s.audioEventSent)
		}
	}
}

func (s *runtimeStub) StreamTtsAudio(_ *agentv1.TtsAudioSubscription, stream agentv1.AgentRuntimeDataPlane_StreamTtsAudioServer) error {
	if err := stream.Send(&agentv1.TtsAudioEvent{Body: &agentv1.TtsAudioEvent_Ready{Ready: &agentv1.TtsAudioReady{}}}); err != nil {
		return err
	}
	<-stream.Context().Done()
	return stream.Context().Err()
}

func (s *runtimeStub) Run(stream agentv1.AgentRuntimeDataPlane_RunServer) error {
	metadataValue, _ := metadata.FromIncomingContext(stream.Context())
	if values := metadataValue.Get(workloadMetadataKey); len(values) != 1 || values[0] != "device-gateway" {
		return nil
	}
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	s.commands <- first
	arguments, _ := structpb.NewStruct(map[string]any{"action": "audio_speaker_set_volume", "arguments": map[string]any{"volume": 30}})
	if err := stream.Send(&agentv1.AgentRuntimeEvent{Body: &agentv1.AgentRuntimeEvent_ToolRequest{ToolRequest: &agentv1.ToolRequest{
		ActionId: "action-1", CallId: "call-1", ToolName: "esp_device", Arguments: arguments,
		DeadlineUnixMs: time.Now().Add(time.Second).UnixMilli(), ExpectedStateVersion: 7,
		Execution: &agentv1.ExecutionRef{RunId: "run-1", TurnId: "turn-1", ExecutionId: "exec-1", Generation: 3},
	}}}); err != nil {
		return err
	}
	second, err := stream.Recv()
	if err != nil {
		return err
	}
	s.commands <- second
	return nil
}
