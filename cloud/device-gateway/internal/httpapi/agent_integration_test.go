package httpapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
	"device-gateway/internal/agentclient"
	"device-gateway/internal/config"
	"device-gateway/internal/observability"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/types/known/structpb"
)

type gatewayAgentDataPlane struct {
	agentv1.UnimplementedAgentRuntimeDataPlaneServer
	done chan struct{}
	tts  chan *agentv1.TtsText
}

func (s *gatewayAgentDataPlane) StreamAudio(stream agentv1.AgentRuntimeDataPlane_StreamAudioServer) error {
	start, err := stream.Recv()
	if err != nil {
		return err
	}
	frame, err := stream.Recv()
	if err != nil {
		return err
	}
	if start.GetStart() == nil || frame.GetAudio() == nil || len(frame.GetAudio().GetPcm()) == 0 {
		return fmt.Errorf("unexpected audio commands: start=%+v frame=%+v", start, frame)
	}
	for {
		command, err := stream.Recv()
		if err != nil {
			return err
		}
		if command.GetStop() != nil {
			if err := stream.Send(&agentv1.AudioStreamEvent{Body: &agentv1.AudioStreamEvent_Asr{Asr: &agentv1.ASRResult{
				Type: "utterance_committed", StreamId: start.GetStart().GetStreamId(), UtteranceId: "utterance-1", Text: "帮我调大音量", Revision: 1,
				ShouldSubmit: true, VoiceprintId: "voiceprint-1", VoiceprintScore: 0.9, EffectiveThreshold: 0.37,
				QualityStatus: "ACCEPTED", IdentityEvidenceMode: "sentence_score", DecisionReason: "sentence_score_meets_owner_threshold",
			}}}); err != nil {
				return err
			}
			return stream.Send(&agentv1.AudioStreamEvent{Body: &agentv1.AudioStreamEvent_Asr{Asr: &agentv1.ASRResult{Type: "completed", StreamId: start.GetStart().GetStreamId()}}})
		}
	}
}

func (s *gatewayAgentDataPlane) StreamTtsAudio(_ *agentv1.TtsAudioSubscription, stream agentv1.AgentRuntimeDataPlane_StreamTtsAudioServer) error {
	if err := stream.Send(&agentv1.TtsAudioEvent{Body: &agentv1.TtsAudioEvent_Ready{Ready: &agentv1.TtsAudioReady{}}}); err != nil {
		return err
	}
	select {
	case planned := <-s.tts:
		if err := stream.Send(&agentv1.TtsAudioEvent{Body: &agentv1.TtsAudioEvent_Started{Started: &agentv1.TtsAudioStarted{
			DeliveryId: planned.GetDeliveryId(), UtteranceId: planned.GetUtteranceId(), OutputId: planned.GetOutputId(), SentenceSeq: planned.GetSentenceSeq(),
			AudioEpoch: planned.GetAudioEpoch(), Execution: planned.GetExecution(), Encoding: "PCM_S16LE", SampleRateHz: 24000, ChannelCount: 1,
		}}}); err != nil {
			return err
		}
		if err := stream.Send(&agentv1.TtsAudioEvent{Body: &agentv1.TtsAudioEvent_Audio{Audio: &agentv1.TtsAudioChunk{DeliveryId: planned.GetDeliveryId(), ChunkSeq: 1, Pcm: []byte{1, 0, 2, 0}}}}); err != nil {
			return err
		}
		if err := stream.Send(&agentv1.TtsAudioEvent{Body: &agentv1.TtsAudioEvent_Terminal{Terminal: &agentv1.TtsAudioTerminal{DeliveryId: planned.GetDeliveryId(), State: agentv1.TtsAudioTerminalState_TTS_AUDIO_COMPLETED, TotalChunks: 1}}}); err != nil {
			return err
		}
	case <-stream.Context().Done():
		return stream.Context().Err()
	}
	<-stream.Context().Done()
	return stream.Context().Err()
}

func (s *gatewayAgentDataPlane) Run(stream agentv1.AgentRuntimeDataPlane_RunServer) error {
	workloads := metadata.ValueFromIncomingContext(stream.Context(), agentclient.WorkloadMetadataKey)
	if len(workloads) != 1 || workloads[0] != "device-gateway" {
		return fmt.Errorf("unexpected workload metadata: %v", workloads)
	}
	start, err := stream.Recv()
	if err != nil {
		return err
	}
	revision, err := stream.Recv()
	if err != nil {
		return err
	}
	if start.GetGatewaySeq() != 1 || revision.GetGatewaySeq() != 2 ||
		start.GetContext().GetDeviceId() != "device_dev" || start.GetContext().GetSessionId() == "spoof-session" ||
		start.GetContext().GetTraceId() == "" || start.GetStartTurn().GetAgentId() != "phoneclaw" ||
		revision.GetInputRevision().GetText() != "帮我调大音量" || !revision.GetInputRevision().GetIsFinal() {
		return fmt.Errorf("unexpected Agent commands: start=%+v revision=%+v", start, revision)
	}
	execution := &agentv1.ExecutionRef{RunId: "run-1", TurnId: "turn-1", ExecutionId: "execution-1", Generation: 1}
	if err := stream.Send(&agentv1.AgentRuntimeEvent{
		Body: &agentv1.AgentRuntimeEvent_TurnAccepted{TurnAccepted: &agentv1.StartTurnAccepted{
			RunId: "run-1", TurnId: "turn-1", ClientTurnId: start.GetStartTurn().GetClientTurnId(), StateVersion: 2, Execution: execution,
		}},
	}); err != nil {
		return err
	}
	arguments, err := structpb.NewStruct(map[string]any{
		"action":    "audio_speaker_set_volume",
		"arguments": map[string]any{"volume": 80},
	})
	if err != nil {
		return err
	}
	if err := stream.Send(&agentv1.AgentRuntimeEvent{
		Body: &agentv1.AgentRuntimeEvent_ToolRequest{ToolRequest: &agentv1.ToolRequest{
			ActionId: "action-1", CallId: "call-1", ToolName: "esp_device", Arguments: arguments,
			ExecutionDomain: agentv1.ExecutionDomain_EXECUTION_DEVICE, Execution: execution,
			ExpectedStateVersion: 2, DeadlineUnixMs: time.Now().Add(2 * time.Second).UnixMilli(),
		}},
	}); err != nil {
		return err
	}
	externalCommand, err := stream.Recv()
	if err != nil {
		return err
	}
	external := externalCommand.GetExternalResult()
	if externalCommand.GetGatewaySeq() != 3 || external.GetActionId() != "action-1" ||
		external.GetStatus() != agentv1.ActionStatus_ACTION_SUCCEEDED || external.GetExpectedStateVersion() != 2 ||
		external.GetExpectedExecutionId() != "execution-1" || external.GetExpectedGeneration() != 1 || external.GetResultSha256() == "" {
		return fmt.Errorf("unexpected external result: %+v", externalCommand)
	}
	planned := &agentv1.TtsText{
		UtteranceId: "run-1:output-1", UtteranceSeq: 1, SentenceSeq: 1,
		Text: "音量已经调大了。", FinalSentence: true, AudioEpoch: revision.GetInputRevision().GetAudioEpoch(),
		Execution: execution, OutputId: "output-1", DeliveryId: "delivery-1", Lane: agentv1.OutputLane_OUTPUT_MAIN,
	}
	if err := stream.Send(&agentv1.AgentRuntimeEvent{Body: &agentv1.AgentRuntimeEvent_TtsText{TtsText: planned}}); err != nil {
		return err
	}
	s.tts <- planned
	playbackStates := []agentv1.PlaybackState{
		agentv1.PlaybackState_PLAYBACK_ACCEPTED,
		agentv1.PlaybackState_PLAYBACK_STARTED,
		agentv1.PlaybackState_PLAYBACK_SENTENCE_STARTED,
		agentv1.PlaybackState_PLAYBACK_SENTENCE_COMPLETED,
		agentv1.PlaybackState_PLAYBACK_COMPLETED,
	}
	for index, expectedState := range playbackStates {
		playbackCommand, err := stream.Recv()
		if err != nil {
			return err
		}
		playback := playbackCommand.GetPlayback()
		if playbackCommand.GetGatewaySeq() != uint64(index+4) || playback.GetState() != expectedState ||
			playback.GetDeliverySeq() != uint64(index+1) || playback.GetDeliveryId() != "delivery-1" ||
			playback.GetExecution().GetExecutionId() != "execution-1" {
			return fmt.Errorf("unexpected playback callback %d: %+v", index, playbackCommand)
		}
	}
	if err := stream.Send(&agentv1.AgentRuntimeEvent{
		Body: &agentv1.AgentRuntimeEvent_Terminal{Terminal: &agentv1.RunTerminal{
			RunId: "run-1", TurnId: "turn-1", Status: agentv1.RunStatus_RUN_COMPLETED, Execution: execution,
		}},
	}); err != nil {
		return err
	}
	close(s.done)
	return nil
}

func TestRobotAudioRunsAgentAndDeliversTTS(t *testing.T) {
	agentListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	agentDone := make(chan struct{})
	dataPlane := &gatewayAgentDataPlane{done: agentDone, tts: make(chan *agentv1.TtsText, 1)}
	agentServer := grpc.NewServer()
	agentv1.RegisterAgentRuntimeDataPlaneServer(agentServer, dataPlane)
	go func() { _ = agentServer.Serve(agentListener) }()
	t.Cleanup(func() {
		agentServer.Stop()
		_ = agentListener.Close()
	})

	management := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/readyz" {
			http.NotFound(writer, request)
			return
		}
		_ = json.NewEncoder(writer).Encode(map[string]string{"status": "ready"})
	}))
	defer management.Close()
	cfg := testConfig()
	cfg.AgentRuntime = config.AgentRuntime{
		Enabled: true, Address: agentListener.Addr().String(), ManagementURL: management.URL,
		WorkloadID: "device-gateway", ContractVersion: "phoneclaw.agent.v1", AgentID: "phoneclaw", DialTimeout: 2 * time.Second,
	}
	gateway := NewServer(cfg, observability.New(io.Discard))
	defer gateway.Close()
	httpServer := httptest.NewServer(gateway.Routes())
	defer httpServer.Close()

	readyResponse, err := http.Get(httpServer.URL + "/readyz")
	if err != nil {
		t.Fatal(err)
	}
	_ = readyResponse.Body.Close()
	if readyResponse.StatusCode != http.StatusOK {
		t.Fatalf("gateway readiness = %d", readyResponse.StatusCode)
	}

	param := base64.RawURLEncoding.EncodeToString([]byte(`{"scene":"main","mcp":"true","playback_feedback":true}`))
	client := dialRobotWSPath(t, httpServer.URL, issueTokenForTest(t), "/v1/interaction?param="+param)
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")
	initialize := client.readJSON(t)
	expectAction(t, initialize, "mcp")
	initializeData := initialize["data"].(map[string]any)
	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"initialize","result":{"protocolVersion":"2024-11-05"}}`, initializeData["id"]))
	list := client.readJSON(t)
	expectAction(t, list, "mcp")
	listData := list["data"].(map[string]any)
	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"tools/list","result":{"tools":[{"name":"audio_speaker_set_volume","description":"Set volume","inputSchema":{"type":"object"}}]}}`, listData["id"]))
	client.writeText(t, `{"action":"start","cid":"cid-agent","rid":"1001","params":{"data_type":"audio","aue":"raw"}}`)
	expectAction(t, client.readJSON(t), "started")
	client.writeBinary(t, []byte{1, 0, 2, 0})
	client.writeText(t, `{"action":"end"}`)
	mcp := client.readJSON(t)
	expectAction(t, mcp, "mcp")
	mcpData := mcp["data"].(map[string]any)
	if mcpData["id"] != "action-1" {
		t.Fatalf("MCP command id = %v", mcpData["id"])
	}
	client.writeText(t, `{"id":"action-1","action":"mcp","method":"tools/call","result":{"content":"ok","tool":"audio_speaker_set_volume"}}`)

	result := client.readJSON(t)
	expectAction(t, result, "result")
	data := result["data"].(map[string]any)
	if result["delivery_id"] != "delivery-1" {
		t.Fatalf("delivery_id = %v, want delivery-1", result["delivery_id"])
	}
	encodedURL, _ := data["content"].(string)
	audioURL, err := base64.StdEncoding.DecodeString(encodedURL)
	if err != nil {
		t.Fatal(err)
	}
	audioResponse, err := http.Get(string(audioURL))
	if err != nil {
		t.Fatal(err)
	}
	audio, err := io.ReadAll(audioResponse.Body)
	_ = audioResponse.Body.Close()
	if err != nil || !strings.HasPrefix(string(audio), "RIFF") {
		t.Fatalf("delivered audio is not WAV: bytes=%d err=%v", len(audio), err)
	}
	client.writeText(t, `{"action":"playback","delivery_id":"delivery-1","state":"started","occurred_unix_ms":1784772000000}`)
	client.writeText(t, `{"action":"playback","delivery_id":"delivery-1","state":"completed","occurred_unix_ms":1784772000100}`)
	expectAction(t, client.readJSON(t), "finish")
	select {
	case <-agentDone:
	case <-time.After(2 * time.Second):
		t.Fatal("Agent stream did not receive playback callback")
	}
}

func TestMapMCPFailureUsesContractEnum(t *testing.T) {
	tests := map[error]agentv1.ErrorCode{
		ErrMCPInvalidRequest:     agentv1.ErrorCode_ERROR_INVALID_ARGUMENT,
		ErrMCPToolNotFound:       agentv1.ErrorCode_ERROR_NOT_FOUND,
		context.DeadlineExceeded: agentv1.ErrorCode_ERROR_DEADLINE_EXCEEDED,
		ErrMCPDeviceNotOnline:    agentv1.ErrorCode_ERROR_DEPENDENCY_UNAVAILABLE,
	}
	for mcpError, expected := range tests {
		if actual := mapMCPFailure(mcpError).ErrorCode; actual != expected {
			t.Errorf("mapMCPFailure(%v) = %s, want %s", mcpError, actual, expected)
		}
	}
}
