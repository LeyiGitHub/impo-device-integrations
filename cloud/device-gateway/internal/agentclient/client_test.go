package agentclient

import (
	"context"
	"net"
	"testing"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

type recordingDataPlane struct {
	agentv1.UnimplementedAgentRuntimeDataPlaneServer
	t *testing.T
}

type delayedTTSVoiceDataPlane struct {
	agentv1.UnimplementedAgentRuntimeDataPlaneServer
	t *testing.T
}

func (s delayedTTSVoiceDataPlane) ListTtsVoices(ctx context.Context, request *agentv1.ListTtsVoicesRequest) (*agentv1.ListTtsVoicesResponse, error) {
	assertWorkloadMetadata(s.t, ctx)
	if remaining := time.Until(time.UnixMilli(request.GetContext().GetDeadlineUnixMs())); remaining < 20*time.Second {
		s.t.Errorf("TTS catalog request deadline remaining=%s, want operation-specific budget", remaining)
	}
	timer := time.NewTimer(120 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C:
		return &agentv1.ListTtsVoicesResponse{DefaultVoiceId: "voice-slow"}, nil
	}
}

func (s recordingDataPlane) Run(stream agentv1.AgentRuntimeDataPlane_RunServer) error {
	assertWorkloadMetadata(s.t, stream.Context())
	command, err := stream.Recv()
	if err != nil {
		return err
	}
	if command.GetGatewaySeq() != 1 || command.GetContext().GetDeviceId() != "trusted-device" ||
		command.GetContext().GetSessionId() != "trusted-session" || command.GetStartTurn().GetClientTurnId() != "turn-1" {
		s.t.Errorf("unexpected data-plane command: %+v", command)
	}
	return stream.Send(&agentv1.AgentRuntimeEvent{
		Body: &agentv1.AgentRuntimeEvent_TurnAccepted{TurnAccepted: &agentv1.StartTurnAccepted{RunId: "run-1"}},
	})
}

func (s recordingDataPlane) ListTtsVoices(ctx context.Context, request *agentv1.ListTtsVoicesRequest) (*agentv1.ListTtsVoicesResponse, error) {
	assertWorkloadMetadata(s.t, ctx)
	if request.GetContext().GetDeviceId() != "trusted-device" ||
		request.GetContext().GetSessionId() != "trusted-session" ||
		request.GetContext().GetLocale() != "zh-CN" || !request.GetRefresh() {
		s.t.Errorf("unexpected TTS voice request: %+v", request)
	}
	return &agentv1.ListTtsVoicesResponse{
		Voices: []*agentv1.TtsVoice{
			{Id: "voice-a", Name: "音色 A", Language: "zh-CN", Available: true},
		},
		Provider: "test", Source: "test", Total: 1, AvailableTotal: 1, DefaultVoiceId: "voice-a",
	}, nil
}

func (s recordingDataPlane) SynthesizePrompt(ctx context.Context, request *agentv1.SynthesizePromptRequest) (*agentv1.SynthesizePromptResponse, error) {
	assertWorkloadMetadata(s.t, ctx)
	if request.GetContext().GetDeviceId() != "trusted-device" ||
		request.GetContext().GetSessionId() != "trusted-session" ||
		request.GetText() != "我没听清。" || request.GetVoiceId() != "voice-a" {
		s.t.Errorf("unexpected TTS prompt request: %+v", request)
	}
	return &agentv1.SynthesizePromptResponse{
		Pcm: []byte{1, 0, 2, 0}, Encoding: "PCM_S16LE",
		SampleRateHz: 24000, ChannelCount: 1,
	}, nil
}

type recordingControl struct {
	agentv1.UnimplementedConversationControlServer
	t *testing.T
}

func (s recordingControl) GetRun(ctx context.Context, request *agentv1.GetRunRequest) (*agentv1.GetRunResponse, error) {
	assertWorkloadMetadata(s.t, ctx)
	if request.GetContext().GetDeviceId() != "trusted-device" || request.GetRunId() != "run-1" {
		s.t.Errorf("unexpected control request: %+v", request)
	}
	return &agentv1.GetRunResponse{Run: &agentv1.RunSnapshot{RunId: "run-1", StateVersion: 2}}, nil
}

func (s recordingControl) ReportInteractiveTaskEvent(ctx context.Context, request *agentv1.ReportInteractiveTaskEventRequest) (*agentv1.Ack, error) {
	assertWorkloadMetadata(s.t, ctx)
	if request.GetContext().GetDeviceId() != "trusted-device" ||
		request.GetContext().GetSessionId() != "trusted-session" ||
		request.GetTaskId() != "task-1" || request.GetEventId() != "event-1" ||
		request.GetExpectedPlanGeneration() != 2 || request.GetExpectedStateRevision() != 4 {
		s.t.Errorf("unexpected interactive task event: %+v", request)
	}
	return &agentv1.Ack{Accepted: true, ResourceId: request.GetTaskId(), Version: 5}, nil
}

type recordingHistory struct {
	agentv1.UnimplementedConversationHistoryServiceServer
	t *testing.T
}

func (s recordingHistory) ListMessages(ctx context.Context, request *agentv1.ListHistoryMessagesRequest) (*agentv1.ListHistoryMessagesResponse, error) {
	assertWorkloadMetadata(s.t, ctx)
	if request.GetContext().GetSessionId() != "trusted-session" {
		s.t.Errorf("unexpected history request: %+v", request)
	}
	return &agentv1.ListHistoryMessagesResponse{}, nil
}

func TestClientConnectsDataControlAndHistoryPlanes(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer()
	agentv1.RegisterAgentRuntimeDataPlaneServer(server, recordingDataPlane{t: t})
	agentv1.RegisterConversationControlServer(server, recordingControl{t: t})
	agentv1.RegisterConversationHistoryServiceServer(server, recordingHistory{t: t})
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() {
		server.Stop()
		_ = listener.Close()
	})

	client, err := New(Config{
		Address: listener.Addr().String(), ManagementURL: "http://127.0.0.1:1",
		WorkloadID: "device-gateway", Contract: "phoneclaw.agent.v1", RequestTimeout: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	scope := Scope{DeviceID: "trusted-device", SessionID: "trusted-session", TraceID: "trace-1", Locale: "zh-CN"}
	stream, err := client.OpenSession(context.Background(), scope)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.StartTurn(&agentv1.StartTurn{ClientTurnId: "turn-1", AgentId: "phoneclaw"}, "start:turn-1"); err != nil {
		t.Fatal(err)
	}
	if event, err := stream.Recv(); err != nil || event.GetTurnAccepted().GetRunId() != "run-1" {
		t.Fatalf("data plane response = %+v, %v", event, err)
	}
	voices, err := client.ListTTSVoices(context.Background(), scope, true, "list-voices-1")
	if err != nil || len(voices.GetVoices()) != 1 || voices.GetDefaultVoiceId() != "voice-a" {
		t.Fatalf("TTS voices response = %+v, %v", voices, err)
	}
	prompt, err := client.SynthesizePrompt(context.Background(), scope, "我没听清。", "voice-a", "repair-1")
	if err != nil || len(prompt.GetPcm()) != 4 || prompt.GetSampleRateHz() != 24000 {
		t.Fatalf("TTS prompt response = %+v, %v", prompt, err)
	}

	if response, err := client.GetRun(context.Background(), scope, "run-1", "get-run-1"); err != nil || response.GetRun().GetStateVersion() != 2 {
		t.Fatalf("control response = %+v, %v", response, err)
	}
	taskEvent := &agentv1.ReportInteractiveTaskEventRequest{
		Context: &agentv1.RequestContext{DeviceId: "spoof-device", SessionId: "spoof-session"},
		TaskId:  "task-1", EventId: "event-1",
		EventType:              agentv1.InteractiveTaskEventType_INTERACTIVE_TASK_PROGRESS,
		ExpectedPlanGeneration: 2, ExpectedStateRevision: 4,
	}
	if ack, err := client.ReportInteractiveTaskEvent(context.Background(), scope, taskEvent, "interactive-event-1"); err != nil || !ack.GetAccepted() || ack.GetVersion() != 5 {
		t.Fatalf("interactive task event ack = %+v, %v", ack, err)
	}
	if taskEvent.GetContext().GetDeviceId() != "trusted-device" || taskEvent.GetContext().GetSessionId() != "trusted-session" {
		t.Fatalf("interactive event context was not overwritten: %+v", taskEvent.GetContext())
	}
	spoofed := &agentv1.ListHistoryMessagesRequest{Context: &agentv1.RequestContext{DeviceId: "spoof-device", SessionId: "spoof-session"}}
	if _, err := client.ListMessages(context.Background(), scope, spoofed, "list-history-1"); err != nil {
		t.Fatal(err)
	}
	if spoofed.GetContext().GetDeviceId() != "trusted-device" || spoofed.GetContext().GetSessionId() != "trusted-session" {
		t.Fatalf("history context was not overwritten: %+v", spoofed.GetContext())
	}
}

func TestListTTSVoicesUsesCatalogRefreshTimeout(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer()
	agentv1.RegisterAgentRuntimeDataPlaneServer(server, delayedTTSVoiceDataPlane{t: t})
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() {
		server.Stop()
		_ = listener.Close()
	})

	client, err := New(Config{
		Address: listener.Addr().String(), ManagementURL: "http://127.0.0.1:1",
		WorkloadID: "device-gateway", Contract: "phoneclaw.agent.v1", RequestTimeout: 40 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	response, err := client.ListTTSVoices(context.Background(), Scope{
		DeviceID: "trusted-device", SessionID: "trusted-session", TraceID: "trace-1", Locale: "zh-CN",
	}, true, "refresh-slow-catalog")
	if err != nil || response.GetDefaultVoiceId() != "voice-slow" {
		t.Fatalf("slow TTS catalog response=%+v err=%v", response, err)
	}
}

func assertWorkloadMetadata(t *testing.T, ctx context.Context) {
	t.Helper()
	values := metadata.ValueFromIncomingContext(ctx, WorkloadMetadataKey)
	if len(values) != 1 || values[0] != "device-gateway" {
		t.Fatalf("workload metadata = %v", values)
	}
}
