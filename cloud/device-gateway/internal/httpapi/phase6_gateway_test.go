package httpapi

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
	affectivev1 "device-gateway/api/gen/canonical/affective/v1"
	commonv1 "device-gateway/api/gen/canonical/common/v1"
	gatewayv1 "device-gateway/api/gen/canonical/gateway/v1"
	speechidentityv1 "device-gateway/api/gen/speechidentity/v1"
	speechsynthesisv1 "device-gateway/api/gen/speechsynthesis/v1"
	"device-gateway/internal/config"
	"device-gateway/internal/observability"
	"device-gateway/internal/phase6"
	"device-gateway/internal/robot"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	healthgrpc "google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/structpb"
)

func TestPhase6ShadowSessionEntryCallsCoordinatorAndPreservesLegacyRuntime(t *testing.T) {
	cfg := testConfig()
	cfg.Phase6Gateway = config.Phase6Gateway{
		Mode:              config.Phase6GatewayModeShadow,
		GatewayInstanceID: "gateway-test",
		RequestTimeout:    time.Second,
	}
	spy := &recordingPhase6Coordinator{calls: make(chan phase6FinalASRInput, 1)}
	server := NewServerWithDependencies(cfg, observability.New(io.Discard), Dependencies{
		Phase6Factory: func(*Session) phase6FinalTurnCoordinator { return spy },
	})
	defer server.Close()

	session := newSessionWithProtocolAndAgentID(
		context.Background(),
		server,
		cfg.Binding,
		nil,
		robot.InteractionParam{},
		"",
		"",
		sessionProtocolAIUI,
	)
	voice := &idleVoiceSession{
		voiceTurnStarted: make(chan string, 1),
		inputRevisions:   make(chan *agentv1.InputRevision, 1),
	}
	session.agent = voice
	session.agentRuntimeGeneration.Store(1)
	session.forwardAgentTranscript(robot.EventRecord{
		ReceivedAt: time.Now(),
		TypedPayload: map[string]any{
			"request_id":   "request-phase6-entry",
			"utterance_id": "utterance-phase6-entry",
			"text":         "打开台灯",
			"is_last":      true,
		},
	})

	var call phase6FinalASRInput
	select {
	case call = <-spy.calls:
	case <-time.After(time.Second):
		t.Fatal("Phase6 coordinator was not called from the real final transcript entry")
	}
	if call.ClientTurnID == "" || call.UtteranceID != "utterance-phase6-entry" ||
		call.AudioEpoch == 0 || call.Revision != 1 || phase6TextHash(call.Text) == "" {
		t.Fatalf("Phase6 final ASR input = %+v, want fenced final turn identity", call)
	}
	select {
	case revision := <-voice.inputRevisions:
		if !revision.GetIsFinal() || revision.GetText() != "打开台灯" ||
			revision.GetEvidence().GetSource() != "device-gateway-legacy" {
			t.Fatalf("legacy runtime revision = %+v, want unchanged final legacy admission", revision)
		}
	case <-time.After(time.Second):
		t.Fatal("shadow mode did not preserve legacy Runtime admission")
	}
}

func TestPhase6FinalASRAdmissionPreservesSpeechIdentityEvidence(t *testing.T) {
	event := &speechidentityv1.RecognizeEvent{
		Type: "final", Text: "真实最终转写", UtteranceId: "utterance-speech-identity",
		Revision: 4, ShouldSubmit: true, DecisionReason: "semantic_eou",
		Identity: "verified_user", VoiceprintId: "speaker-7", VoiceprintScore: 0.91,
	}
	scope := phase6.Scope{
		RequestID: "request", TraceID: "trace", DeviceID: "device", SessionID: "session",
		RunID: "run", TurnID: "turn", IdempotencyKey: "idem", ConnectionEpoch: 2,
	}
	turn, err := (phase6FinalASRAdmission{scope: scope, input: phase6FinalASRInput{
		Text: "不应覆盖 Speech Identity", AudioEpoch: 3, SpeechIdentityFinal: event,
	}}).FinalTurn(context.Background(), phase6.SpeechRequest{Scope: scope, AudioEpoch: 3})
	if err != nil {
		t.Fatal(err)
	}
	if turn.Text != event.GetText() || turn.Revision != event.GetRevision() || turn.EOUReason != event.GetDecisionReason() ||
		turn.VoiceIdentity.SpeakerID != event.GetVoiceprintId() || turn.VoiceIdentity.Decision != event.GetIdentity() ||
		turn.VoiceIdentity.EvidenceSHA == "" || !turn.ShouldSubmit {
		t.Fatalf("FinalTurn = %+v, want exact Speech Identity final evidence", turn)
	}
}

func TestPhase6LogicalConversationIDSurvivesTransportReconnect(t *testing.T) {
	first := &Session{
		ID: "session-before-reconnect", TenantID: "tenant-1", DeviceID: "device-1", AgentID: "agent-1",
	}
	second := &Session{
		ID: "session-after-reconnect", TenantID: "tenant-1", DeviceID: "device-1", AgentID: "agent-1",
	}
	if got, want := phase6LogicalConversationID(second), phase6LogicalConversationID(first); got != want {
		t.Fatalf("conversation after reconnect = %q, want %q", got, want)
	}
	if phase6LogicalConversationID(&Session{TenantID: "tenant-1", DeviceID: "device-2", AgentID: "agent-1"}) == phase6LogicalConversationID(first) {
		t.Fatal("different devices share a logical conversation")
	}
	if phase6LogicalConversationID(&Session{TenantID: "tenant-1", DeviceID: "device-1", AgentID: "agent-2"}) == phase6LogicalConversationID(first) {
		t.Fatal("different agents share a logical conversation")
	}
}

func TestPhase6ProcessTerminalPayloadUsesCanonicalRuntimeIdentity(t *testing.T) {
	result := phase6.ProcessResult{
		TypedTurn: phase6.RuntimeTurn{RunID: "provisional-run", TurnID: "provisional-turn", FinalTurnID: "final-turn"},
		AgentTerminals: []phase6.TerminalRecord{{
			Kind: phase6.TerminalKindAgent, Status: phase6.TerminalStatusCompleted,
			ReasonCode: "run_completed", TraceID: "canonical-trace", RunID: "canonical-run", TurnID: "canonical-turn",
		}},
		TTSTerminals:          []phase6.TerminalRecord{{}},
		PlaybackTerminals:     []phase6.TerminalRecord{{}},
		DeviceEffectTerminals: []phase6.TerminalRecord{{}},
		SurfaceRevision:       17,
	}
	payload := phase6ProcessTerminalPayload("session-trace", phase6FinalASRInput{}, result, nil)
	if payload["trace_id"] != "canonical-trace" || payload["run_id"] != "canonical-run" || payload["turn_id"] != "canonical-turn" {
		t.Fatalf("terminal identity = %+v, want canonical Runtime identity", payload)
	}
	if payload["status"] != string(phase6.TerminalStatusCompleted) || payload["reason_code"] != "run_completed" ||
		payload["tts_terminals"] != 1 || payload["playback_terminals"] != 1 ||
		payload["device_effect_terminals"] != 1 || payload["surface_revision"] != uint64(17) {
		t.Fatalf("terminal payload = %+v, want complete convergence evidence", payload)
	}
}

func TestPhase6ProcessTerminalPayloadDoesNotPromoteIntermediateAgentStatus(t *testing.T) {
	payload := phase6ProcessTerminalPayload("trace", phase6FinalASRInput{ClientTurnID: "client-turn"}, phase6.ProcessResult{
		TypedTurn:      phase6.RuntimeTurn{FinalTurnID: "final-turn", RunID: "run", TurnID: "turn"},
		AgentTerminals: []phase6.TerminalRecord{{Kind: phase6.TerminalKindAgent, Status: phase6.TerminalStatusAccepted}},
	}, nil)
	if payload["status"] != string(phase6.TerminalStatusUnevaluable) || payload["reason_code"] != "missing_final_agent_terminal" {
		t.Fatalf("terminal payload = %+v, want explicit missing-final evidence", payload)
	}
}

func TestPhase6ProcessTerminalPayloadClassifiesTimeout(t *testing.T) {
	payload := phase6ProcessTerminalPayload("trace", phase6FinalASRInput{ClientTurnID: "client-turn"}, phase6.ProcessResult{}, context.DeadlineExceeded)
	if payload["status"] != string(phase6.TerminalStatusTimedOut) || payload["reason_code"] != "phase6_process_timed_out" {
		t.Fatalf("terminal payload = %+v, want timeout terminal", payload)
	}
}

func TestPhase6CutoverIsolatesLegacyFinalAfterSpeechIdentityOwnsEpoch(t *testing.T) {
	cfg := testConfig()
	cfg.Phase6Gateway = config.Phase6Gateway{
		Mode: config.Phase6GatewayModeCutover, GatewayInstanceID: "gateway-test", RequestTimeout: time.Second,
		SpeechIdentityAddress: "speech-identity.test:443",
	}
	spy := &recordingPhase6Coordinator{calls: make(chan phase6FinalASRInput, 1)}
	server := NewServerWithDependencies(cfg, observability.New(io.Discard), Dependencies{
		Phase6Factory: func(*Session) phase6FinalTurnCoordinator { return spy },
	})
	defer server.Close()
	session := newSessionWithProtocolAndAgentID(
		context.Background(), server, cfg.Binding, nil, robot.InteractionParam{}, "", "", sessionProtocolAIUI,
	)
	session.agentStateMu.Lock()
	session.audioEpoch = 7
	session.agentTurnID = "turn-owned-by-speech-identity"
	session.phase6SpeechIdentityFinalEpoch = 7
	session.agentStateMu.Unlock()
	session.forwardAgentTranscript(robot.EventRecord{
		ReceivedAt: time.Now(),
		TypedPayload: map[string]any{
			"request_id": "legacy-request", "utterance_id": "legacy-utterance",
			"text": "重复的旧 ASR final", "is_last": true,
		},
	})
	select {
	case input := <-spy.calls:
		t.Fatalf("legacy final was submitted after Speech Identity owned epoch: %+v", input)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestPhase6CutoverSessionEntryDoesNotSubmitLegacyRuntimeWhenAccepted(t *testing.T) {
	cfg := testConfig()
	cfg.Phase6Gateway = config.Phase6Gateway{
		Mode:              config.Phase6GatewayModeCutover,
		GatewayInstanceID: "gateway-test",
		RequestTimeout:    time.Second,
	}
	spy := &recordingPhase6Coordinator{calls: make(chan phase6FinalASRInput, 1)}
	server := NewServerWithDependencies(cfg, observability.New(io.Discard), Dependencies{
		Phase6Factory: func(*Session) phase6FinalTurnCoordinator { return spy },
	})
	defer server.Close()

	session := newSessionWithProtocolAndAgentID(
		context.Background(),
		server,
		cfg.Binding,
		nil,
		robot.InteractionParam{},
		"",
		"",
		sessionProtocolAIUI,
	)
	voice := &idleVoiceSession{
		voiceTurnStarted: make(chan string, 1),
		inputRevisions:   make(chan *agentv1.InputRevision, 1),
	}
	session.agent = voice
	session.agentRuntimeGeneration.Store(1)
	session.forwardAgentTranscript(robot.EventRecord{
		ReceivedAt: time.Now(),
		TypedPayload: map[string]any{
			"utterance_id": "utterance-cutover",
			"text":         "开始讲故事",
			"is_last":      true,
		},
	})

	select {
	case <-spy.calls:
	case <-time.After(time.Second):
		t.Fatal("Phase6 coordinator was not called in cutover mode")
	}
	select {
	case revision := <-voice.inputRevisions:
		t.Fatalf("legacy Runtime received cutover revision: %+v", revision)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestPhase6CutoverSessionEntryFailsClosedWithoutLegacyRuntimeFallback(t *testing.T) {
	cfg := testConfig()
	cfg.Phase6Gateway = config.Phase6Gateway{
		Mode: config.Phase6GatewayModeCutover, GatewayInstanceID: "gateway-test", RequestTimeout: time.Second,
	}
	spy := &recordingPhase6Coordinator{calls: make(chan phase6FinalASRInput, 1), err: errors.New("canonical runtime unavailable")}
	server := NewServerWithDependencies(cfg, observability.New(io.Discard), Dependencies{
		Phase6Factory: func(*Session) phase6FinalTurnCoordinator { return spy },
	})
	defer server.Close()

	session := newSessionWithProtocolAndAgentID(context.Background(), server, cfg.Binding, nil, robot.InteractionParam{}, "", "", sessionProtocolAIUI)
	voice := &idleVoiceSession{voiceTurnStarted: make(chan string, 1), inputRevisions: make(chan *agentv1.InputRevision, 1)}
	session.agent = voice
	session.agentRuntimeGeneration.Store(1)
	session.forwardAgentTranscript(robot.EventRecord{ReceivedAt: time.Now(), TypedPayload: map[string]any{
		"utterance_id": "utterance-cutover-failed", "text": "开始讲故事", "is_last": true,
	}})

	select {
	case <-spy.calls:
	case <-time.After(time.Second):
		t.Fatal("Phase6 coordinator was not called in cutover mode")
	}
	select {
	case revision := <-voice.inputRevisions:
		t.Fatalf("legacy Runtime received failed cutover revision: %+v", revision)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestPhase6CanonicalRuntimeTTSAndPlaybackUseRealGRPCContracts(t *testing.T) {
	runtime := &phase6RuntimeContractFake{
		turns: make(chan *gatewayv1.GatewayTurn, 1), surfaceRevision: 5, canonicalRunID: "runtime-run-canonical",
		surfaceEvents: []*gatewayv1.SurfaceEvent{{
			SurfaceEventId: "surface-event-5", SurfaceId: "surface-runtime",
			Kind:            gatewayv1.SurfaceKind_SURFACE_KIND_TEXT,
			Operation:       gatewayv1.SurfaceOperation_SURFACE_OPERATION_APPEND,
			OutputSegmentId: "segment-surface-5", SegmentRevision: 1,
			OccurredUnixMs: time.Now().UTC().UnixMilli(),
		}},
	}
	runtimeAddress := startPhase6GatewayRuntimeServer(t, runtime)
	synthesis := &phase6SynthesisContractFake{texts: make(chan string, 1), rates: make(chan float64, 1)}
	synthesisAddress := startPhase6SynthesisServer(t, synthesis)

	cfg := testConfig()
	cfg.AgentRuntime.Enabled = true
	cfg.AgentRuntime.Address = runtimeAddress
	cfg.AgentRuntime.WorkloadID = config.DefaultAgentWorkloadID
	cfg.Phase6Gateway = config.Phase6Gateway{
		Mode:                   config.Phase6GatewayModeShadow,
		SpeechSynthesisAddress: synthesisAddress,
		GatewayInstanceID:      "gateway-test",
		RequestTimeout:         time.Second,
	}
	store := phase6.NewMemoryStore()
	server := NewServerWithDependencies(cfg, observability.New(io.Discard), Dependencies{Phase6Store: store})
	defer server.Close()
	session := &Session{
		Context:          context.Background(),
		ID:               "session-phase6-grpc",
		TraceID:          "trace-phase6-grpc",
		TenantID:         cfg.Binding.TenantID,
		ProductID:        cfg.Binding.ProductID,
		DeviceID:         cfg.Binding.DeviceID,
		RobotDeviceID:    cfg.Binding.RobotDeviceID,
		ConnectedAt:      time.Unix(1, 0).UTC(),
		server:           server,
		param:            robot.InteractionParam{PlaybackFeedback: true},
		agentQueue:       make(chan agentDelivery, 1),
		agentPlayback:    make(map[string]*agentPlaybackDelivery),
		deliveredTTS:     make(map[string]struct{}),
		consumerTTSSpeed: 1.3,
	}
	coordinator := newPhase6SessionCoordinator(session)

	result, err := coordinator.ProcessFinalASR(context.Background(), phase6FinalASRInput{
		RequestID:    "request-phase6-grpc",
		ClientTurnID: "turn-phase6-grpc",
		UtteranceID:  "utterance-phase6-grpc",
		Text:         "用户最终输入",
		AudioEpoch:   3,
		Revision:     2,
		EOUReason:    "semantic_eou_final",
	})
	if err != nil {
		t.Fatalf("ProcessFinalASR() error = %v", err)
	}
	select {
	case turn := <-runtime.turns:
		if turn.GetFinalTurnId() == "" || turn.GetInputSha256() == "" || len(turn.GetInput()) != 1 ||
			turn.GetInput()[0].GetText() != "用户最终输入" ||
			turn.GetDeviceCapabilitySnapshot().GetConnectionEpoch() == "" || turn.GetSurfaceRevision() != 5 {
			t.Fatalf("GatewayTurn = %+v, want typed final text and capability snapshot only", turn)
		}
	case <-time.After(time.Second):
		t.Fatal("canonical GatewayRuntimeService did not receive GatewayTurn")
	}
	select {
	case text := <-synthesis.texts:
		if text != "合成回复" {
			t.Fatalf("Speech Synthesis text = %q, want Runtime TTS request text", text)
		}
	case <-time.After(time.Second):
		t.Fatal("Speech Synthesis gRPC service was not called")
	}
	select {
	case rate := <-synthesis.rates:
		if rate != 1.3 {
			t.Fatalf("Speech Synthesis rate = %v, want 1.3", rate)
		}
	case <-time.After(time.Second):
		t.Fatal("Speech Synthesis gRPC service did not receive a rate")
	}
	assertPhase6Terminal(t, result.AgentTerminals, phase6.TerminalKindAgent, phase6.TerminalStatusCompleted)
	assertPhase6Terminal(t, result.TTSTerminals, phase6.TerminalKindTTS, phase6.TerminalStatusCompleted)
	assertPhase6Terminal(t, result.PlaybackTerminals, phase6.TerminalKindPlayback, phase6.TerminalStatusAccepted)
	if result.PlaybackTerminals[0].RunID != "runtime-run-canonical" {
		t.Fatalf("playback terminal run_id = %q, want Runtime canonical run id", result.PlaybackTerminals[0].RunID)
	}
	cursor, err := store.CurrentRuntimeEventCursor(context.Background(), session.ID, "turn-phase6-grpc")
	if err != nil || cursor.RuntimeRunID != "runtime-run-canonical" || cursor.DeliverySequence != 257 {
		t.Fatalf("Runtime event cursor = %+v, error=%v", cursor, err)
	}
	select {
	case delivery := <-session.agentQueue:
		if delivery.tts.GetText() != "合成回复" || string(delivery.pcm) != string([]byte{1, 2, 3, 4}) ||
			delivery.sampleRate != 24000 || delivery.channels != 1 {
			t.Fatalf("queued playback delivery = %+v, want synthesized PCM on Session queue", delivery)
		}
	case <-time.After(time.Second):
		t.Fatal("Phase6 playback adapter did not queue synthesized audio")
	}
}

func TestPhase6SynthesisEOFWithoutCompletedIsUnevaluable(t *testing.T) {
	synthesis := &phase6SynthesisContractFake{
		texts:         make(chan string, 1),
		omitCompleted: true,
	}
	cfg := testConfig()
	cfg.Phase6Gateway = config.Phase6Gateway{
		Mode:                   config.Phase6GatewayModeShadow,
		SpeechSynthesisAddress: startPhase6SynthesisServer(t, synthesis),
		GatewayInstanceID:      "gateway-test",
		RequestTimeout:         time.Second,
	}
	server := NewServerWithDependencies(cfg, observability.New(io.Discard), Dependencies{Phase6Store: phase6.NewMemoryStore()})
	defer server.Close()
	session := &Session{Context: context.Background(), ID: "session-synthesis-eof", server: server}

	terminal, err := (phase6GRPCSynthesisPort{session: session}).Synthesize(
		context.Background(),
		phase6.SpeechIntent{
			Scope: phase6.Scope{
				RequestID: "request-synthesis-eof", TraceID: "trace-synthesis-eof",
				DeviceID: "device-synthesis-eof", SessionID: session.ID,
				RunID: "run-synthesis-eof", TurnID: "turn-synthesis-eof",
			},
			OutputID: "output-synthesis-eof", OutputSegmentID: "segment-synthesis-eof",
			DeliveryID: "delivery-synthesis-eof", SynthesisID: "synthesis-eof",
			Text: "不能把传输结束当成合成完成", PlaybackGeneration: 1,
		},
		func(phase6.PCMFrame) error { return nil },
	)
	if err != nil {
		t.Fatalf("Synthesize() error = %v", err)
	}
	if terminal.Status != phase6.TerminalStatusUnevaluable || !terminal.Unevaluable ||
		terminal.ReasonCode != "speech_synthesis_stream_ended_without_terminal" {
		t.Fatalf("terminal = %+v, want explicit UNEVALUABLE terminal for EOF without completed", terminal)
	}
}

func TestPhase6SpeechIdentitySendPreservesProviderInitializationFailure(t *testing.T) {
	speech := &phase6SpeechIdentityContractFake{initializationErr: status.Error(codes.Unavailable, "provider DNS unavailable")}
	cfg := testConfig()
	cfg.Phase6Gateway = config.Phase6Gateway{
		Mode:                  config.Phase6GatewayModeShadow,
		SpeechIdentityAddress: startPhase6SpeechIdentityServer(t, speech),
		GatewayInstanceID:     "gateway-test",
		RequestTimeout:        time.Second,
	}
	server := NewServerWithDependencies(cfg, observability.New(io.Discard), Dependencies{Phase6Store: phase6.NewMemoryStore()})
	defer server.Close()
	session := &Session{Context: context.Background(), ID: "session-speech-provider-error", server: server}

	_, err := (phase6GRPCSpeechIdentityPort{session: session}).FinalTurn(context.Background(), phase6.SpeechRequest{
		Scope: phase6.Scope{
			RequestID: "request-speech-provider-error", TraceID: "trace-speech-provider-error",
			DeviceID: "device-speech-provider-error", SessionID: session.ID,
			RunID: "run-speech-provider-error", TurnID: "turn-speech-provider-error",
		},
		AudioEpoch: 1,
		Frames: []phase6.PCMFrame{{
			Seq: 1, CapturedUnixMS: time.Now().UTC().UnixMilli(), PCM: []byte{1, 2},
			Codec: "pcm_s16le", SampleRate: 16000, Channels: 1,
		}},
	})
	if status.Code(err) != codes.Unavailable || !strings.Contains(err.Error(), "provider DNS unavailable") {
		t.Fatalf("FinalTurn() error = %v, want authoritative provider Unavailable status", err)
	}
}

func TestPhase6PlaybackTerminalSubmitsCanonicalRuntimeTerminal(t *testing.T) {
	runtime := &phase6RuntimeContractFake{
		turns:             make(chan *gatewayv1.GatewayTurn, 1),
		playbackTerminals: make(chan *gatewayv1.PlaybackTerminal, 1),
	}
	runtimeAddress := startPhase6GatewayRuntimeServer(t, runtime)
	cfg := testConfig()
	cfg.AgentRuntime.Enabled = true
	cfg.AgentRuntime.Address = runtimeAddress
	cfg.AgentRuntime.WorkloadID = config.DefaultAgentWorkloadID
	cfg.Phase6Gateway = config.Phase6Gateway{
		Mode:              config.Phase6GatewayModeShadow,
		GatewayInstanceID: "gateway-test",
		RequestTimeout:    time.Second,
	}
	store := phase6.NewMemoryStore()
	server := NewServerWithDependencies(cfg, observability.New(io.Discard), Dependencies{Phase6Store: store})
	defer server.Close()
	session := &Session{
		Context:       context.Background(),
		ID:            "session-phase6-playback-terminal",
		TraceID:       "trace-phase6-playback-terminal",
		TenantID:      cfg.Binding.TenantID,
		DeviceID:      cfg.Binding.DeviceID,
		RobotDeviceID: cfg.Binding.RobotDeviceID,
		ConnectedAt:   time.Unix(4, 0).UTC(),
		server:        server,
		agentTurnID:   "turn-phase6-playback-terminal",
	}
	coordinator := newPhase6SessionCoordinator(session).(*phase6SessionCoordinator)
	acceptedScope := phase6.Scope{
		RequestID: "request-terminal", TraceID: session.TraceID,
		DeviceID: session.DeviceID, SessionID: session.ID,
		RunID: "run-terminal", TurnID: "turn-terminal",
		GatewayInstanceID: "gateway-test", IdempotencyKey: "idem-terminal",
		ConnectionEpoch: phase6SessionConnectionEpoch(session),
	}
	if _, _, err := store.Record(context.Background(), phase6.TerminalRecord{
		Kind: phase6.TerminalKindPlayback, Status: phase6.TerminalStatusAccepted,
		ReasonCode: "playback_accepted_by_session", DeliveryID: "delivery-terminal",
		PlaybackID: "playback-terminal", Generation: 4, AudioEpoch: 11,
		StartedUnixMS: time.Now().UTC().Add(-time.Second).UnixMilli(),
	}.WithScope(acceptedScope)); err != nil {
		t.Fatal(err)
	}

	recorded, err := coordinator.RecordPlaybackTerminal(context.Background(), phase6PlaybackTerminalInput{
		DeliveryID:         "delivery-terminal",
		State:              "completed",
		OccurredAt:         time.Now().UTC(),
		PlaybackGeneration: 4,
		TTS: &agentv1.TtsText{
			UtteranceId:        "utterance-terminal",
			OutputId:           "output-terminal",
			DeliveryId:         "delivery-terminal",
			AudioEpoch:         11,
			PlaybackGeneration: 4,
			Execution: &agentv1.ExecutionRef{
				RunId:      "run-terminal",
				TurnId:     "turn-terminal",
				Generation: 4,
			},
		},
	})
	if err != nil {
		t.Fatalf("RecordPlaybackTerminal() error = %v", err)
	}
	if recorded.Status != phase6.TerminalStatusCompleted {
		t.Fatalf("recorded terminal = %+v, want completed", recorded)
	}
	select {
	case terminal := <-runtime.playbackTerminals:
		if terminal.GetPlaybackId() == "" || terminal.GetSynthesisId() == "" ||
			terminal.GetTerminal().GetStatus() != commonv1.ActionStatus_ACTION_STATUS_SUCCEEDED ||
			!terminal.GetTerminal().GetTerminal() {
			t.Fatalf("canonical playback terminal = %+v, want final succeeded terminal", terminal)
		}
	case <-time.After(time.Second):
		t.Fatal("canonical Runtime did not receive playback terminal")
	}
}

func TestPhase6ControlReconnectAdvancesEpochAndIsolatesLatePlaybackTerminal(t *testing.T) {
	cfg := testConfig()
	cfg.WebSocketResumeGrace = 500 * time.Millisecond
	cfg.Phase6Gateway = config.Phase6Gateway{
		Mode:              config.Phase6GatewayModeShadow,
		GatewayInstanceID: "gateway-test",
		RequestTimeout:    time.Second,
	}
	store := phase6.NewMemoryStore()
	server := NewServerWithDependencies(cfg, observability.New(io.Discard), Dependencies{Phase6Store: store})
	defer server.Close()
	httpServer := httptest.NewServer(server.Routes())
	defer httpServer.Close()

	token := issueTokenForTest(t)
	first := dialRobotWS(t, httpServer.URL, token)
	firstConnected := first.readJSON(t)
	expectAction(t, firstConnected, "connected")
	sessionID, _ := firstConnected["control_session_id"].(string)
	session := server.sessionByID(sessionID)
	if session == nil {
		t.Fatal("initial Phase6 session was not registered")
	}
	coordinator, ok := session.phase6.(*phase6SessionCoordinator)
	if !ok {
		t.Fatalf("Phase6 coordinator type = %T, want *phase6SessionCoordinator", session.phase6)
	}

	input := phase6FinalASRInput{
		RequestID: "request-before-reconnect", ClientTurnID: "turn-before-reconnect",
		UtteranceID: "utterance-before-reconnect", Text: "重连前输入", AudioEpoch: 1, Revision: 1,
		RuntimeRunID: "run-before-reconnect", RuntimeTurnID: "turn-before-reconnect",
	}
	beforeScope := coordinator.scope(input, 1)
	stableScope := coordinator.scope(input, 1)
	if beforeScope.ConnectionEpoch == 0 || stableScope.ConnectionEpoch != beforeScope.ConnectionEpoch {
		t.Fatalf("same connection epochs = %d/%d, want one stable non-zero epoch",
			beforeScope.ConnectionEpoch, stableScope.ConnectionEpoch)
	}
	if firstConnected["connection_epoch"] != float64(beforeScope.ConnectionEpoch) {
		t.Fatalf("initial connected epoch = %v, want %d", firstConnected["connection_epoch"], beforeScope.ConnectionEpoch)
	}
	if sameEpoch, replaced := session.replaceControlConnection(session.controlConnection()); !replaced || sameEpoch != beforeScope.ConnectionEpoch {
		t.Fatalf("same socket replacement = (%d, %v), want stable epoch %d",
			sameEpoch, replaced, beforeScope.ConnectionEpoch)
	}
	beforeSnapshot, err := (phase6SessionCapabilities{session: session}).Resolve(context.Background(), beforeScope)
	if err != nil {
		t.Fatal(err)
	}
	if beforeSnapshot.ConnectionEpoch != beforeScope.ConnectionEpoch {
		t.Fatalf("initial capability epoch = %d, want scope epoch %d",
			beforeSnapshot.ConnectionEpoch, beforeScope.ConnectionEpoch)
	}
	if _, _, err := store.Record(context.Background(), phase6.TerminalRecord{
		Kind: phase6.TerminalKindPlayback, Status: phase6.TerminalStatusAccepted,
		ReasonCode: "playback_accepted_by_session", DeliveryID: "delivery-before-reconnect",
		PlaybackID: "playback-before-reconnect", Generation: 4, AudioEpoch: 1,
		StartedUnixMS: time.Now().UTC().Add(-time.Second).UnixMilli(),
	}.WithScope(beforeScope)); err != nil {
		t.Fatal(err)
	}

	first.close()
	second := dialRobotWS(t, httpServer.URL, token)
	defer second.close()
	secondConnected := second.readJSON(t)
	expectAction(t, secondConnected, "connected")
	if secondConnected["resumed"] != true || secondConnected["control_session_id"] != sessionID {
		t.Fatalf("replacement did not resume the logical session: %+v", secondConnected)
	}

	afterScope := coordinator.scope(input, 1)
	stableAfterScope := coordinator.scope(input, 1)
	if afterScope.ConnectionEpoch <= beforeScope.ConnectionEpoch {
		t.Fatalf("reconnect epoch = %d, want greater than %d",
			afterScope.ConnectionEpoch, beforeScope.ConnectionEpoch)
	}
	if stableAfterScope.ConnectionEpoch != afterScope.ConnectionEpoch {
		t.Fatalf("replacement connection epochs = %d/%d, want stable epoch",
			afterScope.ConnectionEpoch, stableAfterScope.ConnectionEpoch)
	}
	if secondConnected["connection_epoch"] != float64(afterScope.ConnectionEpoch) {
		t.Fatalf("replacement connected epoch = %v, want %d", secondConnected["connection_epoch"], afterScope.ConnectionEpoch)
	}
	afterSnapshot, err := (phase6SessionCapabilities{session: session}).Resolve(context.Background(), afterScope)
	if err != nil {
		t.Fatal(err)
	}
	if afterSnapshot.ConnectionEpoch != afterScope.ConnectionEpoch || afterSnapshot.SnapshotID == beforeSnapshot.SnapshotID {
		t.Fatalf("replacement capability snapshot = %+v, want epoch %d and a new snapshot ID",
			afterSnapshot, afterScope.ConnectionEpoch)
	}

	late, err := coordinator.RecordPlaybackTerminal(context.Background(), phase6PlaybackTerminalInput{
		DeliveryID:         "delivery-before-reconnect",
		State:              "completed",
		OccurredAt:         time.Now().UTC(),
		PlaybackGeneration: 4,
		TTS: &agentv1.TtsText{
			UtteranceId: "utterance-before-reconnect", OutputId: "output-before-reconnect",
			DeliveryId: "delivery-before-reconnect", AudioEpoch: 1, PlaybackGeneration: 4,
			Execution: &agentv1.ExecutionRef{
				RunId: "run-before-reconnect", TurnId: "turn-before-reconnect", Generation: 4,
			},
		},
	})
	if err != nil {
		t.Fatalf("late RecordPlaybackTerminal() error = %v, want isolated acknowledgement", err)
	}
	if late.ConnectionEpoch != beforeScope.ConnectionEpoch {
		t.Fatalf("late terminal epoch = %d, want original epoch %d", late.ConnectionEpoch, beforeScope.ConnectionEpoch)
	}
	terminals, err := store.Terminals(context.Background(), phase6.TerminalKindPlayback)
	if err != nil {
		t.Fatal(err)
	}
	if len(terminals) != 1 || terminals[0].Status != phase6.TerminalStatusAccepted {
		t.Fatalf("playback terminals after late result = %+v, want only original accepted terminal", terminals)
	}
}

func TestPhase6BrowserControlReconnectAdvancesEpoch(t *testing.T) {
	cfg := testConfig()
	cfg.Environment = config.EnvironmentDev
	cfg.DevConsoleEnabled = true
	cfg.WebSocketResumeGrace = 500 * time.Millisecond
	cfg.Phase6Gateway = config.Phase6Gateway{
		Mode:              config.Phase6GatewayModeShadow,
		GatewayInstanceID: "gateway-test",
		RequestTimeout:    time.Second,
	}
	server := NewServerWithDependencies(cfg, observability.New(io.Discard), Dependencies{Phase6Store: phase6.NewMemoryStore()})
	defer server.Close()
	httpServer := httptest.NewServer(server.Routes())
	defer httpServer.Close()

	consoleSessionID, cookie := issuePhase6DevConsoleCredential(t, httpServer.URL)
	first := dialPhase6DevConsoleWS(t, httpServer.URL, consoleSessionID, cookie)
	firstConnected := first.readJSON(t)
	expectAction(t, firstConnected, "connected")
	logicalSessionID, _ := firstConnected["control_session_id"].(string)
	session := server.sessionByID(logicalSessionID)
	if session == nil || session.sessionKind != "browser-dev-console" {
		t.Fatalf("initial browser Phase6 session = %#v", session)
	}
	beforeEpoch := phase6SessionConnectionEpoch(session)
	if firstConnected["connection_epoch"] != float64(beforeEpoch) {
		t.Fatalf("initial browser connected epoch = %v, want %d", firstConnected["connection_epoch"], beforeEpoch)
	}

	first.close()
	second := dialPhase6DevConsoleWS(t, httpServer.URL, consoleSessionID, cookie)
	defer second.close()
	secondConnected := second.readJSON(t)
	expectAction(t, secondConnected, "connected")
	afterEpoch := phase6SessionConnectionEpoch(session)
	if secondConnected["resumed"] != true || secondConnected["control_session_id"] != logicalSessionID {
		t.Fatalf("browser replacement did not resume the logical session: %+v", secondConnected)
	}
	if afterEpoch <= beforeEpoch || secondConnected["connection_epoch"] != float64(afterEpoch) {
		t.Fatalf("browser reconnect epoch = %d (wire %v), want greater than %d",
			afterEpoch, secondConnected["connection_epoch"], beforeEpoch)
	}
}

func issuePhase6DevConsoleCredential(t *testing.T, serverURL string) (string, *http.Cookie) {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, serverURL+devConsoleBasePath+"/api/session", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Origin", serverURL)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusCreated || len(response.Cookies()) != 1 {
		t.Fatalf("browser session status/cookies = %d/%d", response.StatusCode, len(response.Cookies()))
	}
	var created struct {
		ConsoleSessionID string `json:"console_session_id"`
	}
	if err := json.NewDecoder(response.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	if created.ConsoleSessionID == "" {
		t.Fatal("browser session response has no console_session_id")
	}
	return created.ConsoleSessionID, response.Cookies()[0]
}

func dialPhase6DevConsoleWS(t *testing.T, serverURL, consoleSessionID string, cookie *http.Cookie) *testWSClient {
	t.Helper()
	parsed, err := url.Parse(serverURL)
	if err != nil {
		t.Fatal(err)
	}
	connection, err := net.Dial("tcp", parsed.Host)
	if err != nil {
		t.Fatal(err)
	}
	keyBytes := make([]byte, 16)
	if _, err := rand.Read(keyBytes); err != nil {
		_ = connection.Close()
		t.Fatal(err)
	}
	key := base64.StdEncoding.EncodeToString(keyBytes)
	_, _ = fmt.Fprintf(connection, "GET %s/ws?%s=%s HTTP/1.1\r\n", devConsoleBasePath, devConsoleSessionQuery, url.QueryEscape(consoleSessionID))
	_, _ = fmt.Fprintf(connection, "Host: %s\r\n", parsed.Host)
	_, _ = fmt.Fprintf(connection, "Origin: %s\r\n", serverURL)
	_, _ = fmt.Fprintf(connection, "Upgrade: websocket\r\n")
	_, _ = fmt.Fprintf(connection, "Connection: Upgrade\r\n")
	_, _ = fmt.Fprintf(connection, "Sec-WebSocket-Key: %s\r\n", key)
	_, _ = fmt.Fprintf(connection, "Sec-WebSocket-Version: 13\r\n")
	_, _ = fmt.Fprintf(connection, "Cookie: %s=%s\r\n\r\n", cookie.Name, cookie.Value)
	reader := bufio.NewReader(connection)
	upgrade, err := http.ReadResponse(reader, &http.Request{Method: http.MethodGet})
	if err != nil {
		_ = connection.Close()
		t.Fatal(err)
	}
	if upgrade.StatusCode != http.StatusSwitchingProtocols {
		_ = connection.Close()
		t.Fatalf("browser websocket status = %d, want 101", upgrade.StatusCode)
	}
	return &testWSClient{conn: connection, reader: reader}
}

func TestPhase6RuntimeTerminalConflictMovesOutboxToDeadLetter(t *testing.T) {
	runtime := &phase6RuntimeContractFake{playbackTerminalErr: status.Error(codes.AlreadyExists, "idempotency conflict")}
	runtimeAddress := startPhase6GatewayRuntimeServer(t, runtime)
	cfg := testConfig()
	cfg.AgentRuntime.Enabled = true
	cfg.AgentRuntime.Address = runtimeAddress
	cfg.Phase6Gateway = config.Phase6Gateway{
		Mode: config.Phase6GatewayModeShadow, GatewayInstanceID: "gateway-test", RequestTimeout: time.Second,
	}
	store := phase6.NewMemoryStore()
	server := NewServerWithDependencies(cfg, observability.New(io.Discard), Dependencies{Phase6Store: store})
	defer server.Close()
	terminal := phase6.TerminalRecord{
		Kind: phase6.TerminalKindPlayback, Status: phase6.TerminalStatusCompleted,
		ReasonCode: "device_playback_completed", DeliveryID: "delivery-conflict",
		PlaybackID: "playback-conflict", Generation: 1,
	}.WithScope(phase6.Scope{
		RequestID: "request-conflict", TraceID: "trace-conflict", DeviceID: "device-conflict",
		SessionID: "session-conflict", RunID: "run-conflict", TurnID: "turn-conflict",
		IdempotencyKey: "idem-conflict", ConnectionEpoch: 1,
	})
	if _, _, err := store.Record(context.Background(), terminal); err != nil {
		t.Fatal(err)
	}
	err := server.submitPhase6RuntimeTerminal(context.Background(), terminal)
	if !errors.Is(err, errPhase6RuntimeTerminalDeadLettered) || status.Code(err) != codes.AlreadyExists {
		t.Fatalf("submitPhase6RuntimeTerminal() error = %v", err)
	}
	pending, pendingErr := store.PendingRuntimeTerminals(context.Background(), 10)
	if pendingErr != nil || len(pending) != 0 {
		t.Fatalf("PendingRuntimeTerminals(after conflict) = %+v, error=%v", pending, pendingErr)
	}
}

func TestPhase6PlaybackTerminalRejectsUnacceptedDelivery(t *testing.T) {
	cfg := testConfig()
	cfg.Phase6Gateway = config.Phase6Gateway{
		Mode: config.Phase6GatewayModeShadow, GatewayInstanceID: "gateway-test", RequestTimeout: time.Second,
	}
	store := phase6.NewMemoryStore()
	server := NewServerWithDependencies(cfg, observability.New(io.Discard), Dependencies{Phase6Store: store})
	defer server.Close()
	session := &Session{
		Context: context.Background(), ID: "session-unaccepted-playback",
		TraceID: "trace-unaccepted-playback", DeviceID: cfg.Binding.DeviceID,
		ConnectedAt: time.Now().UTC(), server: server,
	}
	coordinator := newPhase6SessionCoordinator(session).(*phase6SessionCoordinator)
	_, err := coordinator.RecordPlaybackTerminal(context.Background(), phase6PlaybackTerminalInput{
		DeliveryID: "unknown-delivery", State: "completed", PlaybackGeneration: 1,
		TTS: &agentv1.TtsText{
			DeliveryId: "unknown-delivery", OutputId: "unknown-output", PlaybackGeneration: 1,
			Execution: &agentv1.ExecutionRef{RunId: "run", TurnId: "turn", Generation: 1},
		},
	})
	if !errors.Is(err, phase6.ErrInvalidScope) {
		t.Fatalf("RecordPlaybackTerminal() error = %v, want unaccepted delivery rejected", err)
	}
}

func TestPhase6DeviceEffectTerminalSubmitsCanonicalRuntimeTerminal(t *testing.T) {
	runtime := &phase6RuntimeContractFake{
		turns:                 make(chan *gatewayv1.GatewayTurn, 1),
		deviceEffectTerminals: make(chan *gatewayv1.DeviceEffectTerminal, 1),
	}
	runtimeAddress := startPhase6GatewayRuntimeServer(t, runtime)
	cfg := testConfig()
	cfg.AgentRuntime.Enabled = true
	cfg.AgentRuntime.Address = runtimeAddress
	cfg.Phase6Gateway = config.Phase6Gateway{
		Mode:              config.Phase6GatewayModeShadow,
		GatewayInstanceID: "gateway-test",
		RequestTimeout:    time.Second,
	}
	store := phase6.NewMemoryStore()
	server := NewServerWithDependencies(cfg, observability.New(io.Discard), Dependencies{Phase6Store: store})
	defer server.Close()
	session := &Session{
		Context:     context.Background(),
		ID:          "session-phase6-device-terminal",
		TraceID:     "trace-phase6-device-terminal",
		DeviceID:    cfg.Binding.DeviceID,
		ConnectedAt: time.Unix(5, 0).UTC(),
		server:      server,
	}
	scope := phase6.Scope{
		RequestID:         "request-device-terminal",
		TraceID:           "trace-device-terminal",
		DeviceID:          cfg.Binding.DeviceID,
		SessionID:         session.ID,
		RunID:             "run-device-terminal",
		TurnID:            "turn-device-terminal",
		GatewayInstanceID: "gateway-test",
		IdempotencyKey:    "idem-device-terminal",
		ConnectionEpoch:   phase6SessionConnectionEpoch(session),
	}

	result, err := (phase6SessionProductAdapter{session: session, terminals: store}).ExecutePresentation(
		context.Background(),
		phase6.CapabilitySnapshot{
			SnapshotID:              "snapshot-device-terminal",
			Version:                 phase6.CapabilitySnapshotVersion,
			DeviceID:                scope.DeviceID,
			SessionID:               scope.SessionID,
			Product:                 "speaker",
			ConnectionEpoch:         scope.ConnectionEpoch,
			RealDeviceEvidenceState: "UNEVALUABLE",
		},
		phase6.PresentationIntent{ScreenExpression: "SCREEN_EXPRESSION_HAPPY"},
		phase6.ExecutionRef{
			Scope:           scope,
			OutputID:        "output-device-terminal",
			OutputSegmentID: "segment-device-terminal",
			Generation:      1,
			AudioEpoch:      12,
			StartedUnixMS:   time.Now().UTC().UnixMilli(),
		},
	)
	if err != nil {
		t.Fatalf("ExecutePresentation() error = %v", err)
	}
	if result.Terminal.Status != phase6.TerminalStatusDowngraded {
		t.Fatalf("device terminal = %+v, want deterministic downgrade", result.Terminal)
	}
	recorded, _, err := store.Record(context.Background(), result.Terminal)
	if err != nil {
		t.Fatalf("Record() error = %v", err)
	}
	if err := (phase6RuntimeDeviceEffectTerminalPort{session: session}).SubmitDeviceEffectTerminal(context.Background(), recorded); err != nil {
		t.Fatalf("SubmitDeviceEffectTerminal() error = %v", err)
	}
	select {
	case terminal := <-runtime.deviceEffectTerminals:
		if terminal.GetEffectId() == "" || terminal.GetOutputSegmentId() != "segment-device-terminal" ||
			!terminal.GetTerminal().GetTerminal() {
			t.Fatalf("canonical device-effect terminal = %+v, want final terminal", terminal)
		}
	case <-time.After(time.Second):
		t.Fatal("canonical Runtime did not receive device-effect terminal")
	}
}

func TestPhase6GatewayTTSMappingDoesNotDuplicateRuntimeSurface(t *testing.T) {
	turn := phase6.RuntimeTurn{RunID: "run-1", TurnID: "turn-1"}
	event := &gatewayv1.GatewayRuntimeEvent{
		RuntimeSeq: 7,
		Body: &gatewayv1.GatewayRuntimeEvent_TtsRequest{TtsRequest: &gatewayv1.TtsSynthesisRequest{
			SynthesisId: "tts-1", OutputSegmentId: "segment-1", Text: "已经由 SurfaceEvent 投影的正文",
		}},
	}
	mapped, ok, err := phase6RuntimeEventFromGateway(event, turn)
	if err != nil || !ok {
		t.Fatalf("phase6RuntimeEventFromGateway() = %+v, %v, %v", mapped, ok, err)
	}
	if mapped.Type != phase6.RuntimeEventOutput || !mapped.Output.SuppressSurface || !mapped.Output.SuppressDeviceEffect {
		t.Fatalf("mapped output = %+v, want speech-only output", mapped.Output)
	}
}

func TestPhase6GatewaySurfaceMappingUsesCanonicalRuntimeContext(t *testing.T) {
	event := &gatewayv1.GatewayRuntimeEvent{
		Context: &commonv1.RequestContext{RunId: "runtime-run", TurnId: "runtime-turn"},
		Body: &gatewayv1.GatewayRuntimeEvent_SurfaceEvent{SurfaceEvent: &gatewayv1.SurfaceEvent{
			SurfaceEventId: "surface-event-1", SurfaceId: "surface-1",
			Kind: gatewayv1.SurfaceKind_SURFACE_KIND_TEXT, Operation: gatewayv1.SurfaceOperation_SURFACE_OPERATION_APPEND,
			OutputSegmentId: "segment-1", SegmentRevision: 2, UserVisible: true,
			Content: []*commonv1.ContentPart{{Value: &commonv1.ContentPart_Text{Text: "runtime delta"}}},
		}},
	}
	turn := phase6.RuntimeTurn{
		RequestID: "request-1", TraceID: "trace-1", DeviceID: "device-1", SessionID: "session-1",
		RunID: "pre-runtime-run", TurnID: "pre-runtime-turn",
	}

	mapped, ok, err := phase6RuntimeEventFromGateway(event, turn)
	if err != nil || !ok {
		t.Fatalf("phase6RuntimeEventFromGateway() = %+v, %v, %v", mapped, ok, err)
	}
	if mapped.RunID != "runtime-run" || mapped.TurnID != "runtime-turn" || mapped.Surface == nil ||
		mapped.Surface.RunID != "runtime-run" || mapped.Surface.TurnID != "runtime-turn" {
		t.Fatalf("mapped surface = %+v, want canonical Runtime context throughout", mapped)
	}
}

func TestPhase6PresentationSurfaceDebugPayloadKeepsCorrelationWithoutText(t *testing.T) {
	surface := phase6.SurfaceEvent{
		Version: phase6.SurfaceEventVersion, Type: phase6.SurfaceEventPresentation,
		SurfaceEventID: "presentation-event-1", SurfaceID: "surface-1",
		SurfaceKind: "SURFACE_KIND_DEVICE", Operation: "SURFACE_OPERATION_APPEND",
		Revision: 12, SegmentRevision: 3, UserVisible: true,
		RequestID: "request-1", TraceID: "trace-1", DeviceID: "device-1", SessionID: "session-1",
		RunID: "runtime-run", TurnID: "runtime-turn", OutputID: "output-1", OutputSegmentID: "segment-1",
		Presentation: &phase6.PresentationIntent{
			IntentID: "presentation-event-1", ScreenExpression: "SCREEN_EXPRESSION_HAPPY",
			MotionCue: "MOTION_CUE_ATTEND", Confidence: 0.9, PolicyVersion: phase6.GatewayPolicyVersion,
			SourceOutputID: "output-1", SourceSegmentID: "segment-1",
		},
	}

	payload := phase6SurfaceEventPayload(surface)
	if payload["version"] != surface.Version || payload["surface_event_id"] != surface.SurfaceEventID ||
		payload["event_type"] != string(phase6.SurfaceEventPresentation) ||
		payload["request_id"] != surface.RequestID || payload["trace_id"] != surface.TraceID ||
		payload["device_id"] != surface.DeviceID || payload["session_id"] != surface.SessionID ||
		payload["run_id"] != surface.RunID || payload["turn_id"] != surface.TurnID ||
		payload["output_segment_id"] != surface.OutputSegmentID || payload["surface_revision"] != surface.Revision {
		t.Fatalf("surface payload = %#v, want complete correlation", payload)
	}
	intent, ok := payload["presentation_intent"].(map[string]any)
	if !ok || intent["intent_id"] != surface.Presentation.IntentID ||
		intent["screen_expression"] != surface.Presentation.ScreenExpression ||
		intent["motion_cue"] != surface.Presentation.MotionCue {
		t.Fatalf("presentation payload = %#v, want semantic intent", payload["presentation_intent"])
	}
	if _, exists := payload["text"]; exists {
		t.Fatalf("presentation payload unexpectedly contains text: %#v", payload)
	}
}

func TestPhase6PresentationSurfaceReachesDebugControlStreamWithoutText(t *testing.T) {
	cfg := testConfig()
	cfg.Environment = config.EnvironmentDev
	cfg.DevConsoleEnabled = true
	cfg.Phase6Gateway = config.Phase6Gateway{
		Mode: config.Phase6GatewayModeShadow, GatewayInstanceID: "gateway-test", RequestTimeout: time.Second,
	}
	server := NewServerWithDependencies(cfg, observability.New(io.Discard), Dependencies{Phase6Store: phase6.NewMemoryStore()})
	defer server.Close()
	httpServer := httptest.NewServer(server.Routes())
	defer httpServer.Close()

	consoleSessionID, cookie := issuePhase6DevConsoleCredential(t, httpServer.URL)
	client := dialPhase6DevConsoleWS(t, httpServer.URL, consoleSessionID, cookie)
	defer client.close()
	connected := client.readJSON(t)
	expectAction(t, connected, "connected")
	logicalSessionID, _ := connected["control_session_id"].(string)
	session := server.sessionByID(logicalSessionID)
	if session == nil {
		t.Fatal("browser debug session was not registered")
	}

	surface := phase6.SurfaceEvent{
		Version: phase6.SurfaceEventVersion, Type: phase6.SurfaceEventPresentation,
		SurfaceEventID: "presentation-event-live", SurfaceID: "surface-live",
		SurfaceKind: "SURFACE_KIND_DEVICE", Operation: "SURFACE_OPERATION_APPEND",
		Revision: 8, SegmentRevision: 2, UserVisible: true,
		RequestID: "request-live", TraceID: "trace-live", DeviceID: session.DeviceID, SessionID: session.ID,
		RunID: "run-live", TurnID: "turn-live", OutputID: "output-live", OutputSegmentID: "segment-live",
		Presentation: &phase6.PresentationIntent{
			IntentID: "presentation-event-live", ScreenExpression: "SCREEN_EXPRESSION_HAPPY",
			PolicyVersion: phase6.GatewayPolicyVersion,
		},
	}
	if err := (phase6SessionSurfaceOutput{session: session}).Deliver(context.Background(), surface); err != nil {
		t.Fatalf("Deliver() error = %v", err)
	}
	frame := client.readJSON(t)
	if frame["action"] != "debug" {
		t.Fatalf("control frame = %#v, want debug action", frame)
	}
	data, ok := frame["data"].(map[string]any)
	if !ok || data["kind"] != "surface_event" || data["event_type"] != "presentation" ||
		data["run_id"] != surface.RunID || data["turn_id"] != surface.TurnID ||
		data["surface_event_id"] != surface.SurfaceEventID {
		t.Fatalf("surface control payload = %#v, want correlated presentation event", frame)
	}
	intent, ok := data["presentation_intent"].(map[string]any)
	if !ok || intent["intent_id"] != surface.Presentation.IntentID ||
		intent["screen_expression"] != surface.Presentation.ScreenExpression {
		t.Fatalf("presentation control payload = %#v", data["presentation_intent"])
	}
}

func TestPhase6OutputSurfaceProjectsIToyAgentReply(t *testing.T) {
	cfg := testConfig()
	cfg.Environment = config.EnvironmentDev
	cfg.DevConsoleEnabled = true
	cfg.Phase6Gateway = config.Phase6Gateway{
		Mode: config.Phase6GatewayModeShadow, GatewayInstanceID: "gateway-test", RequestTimeout: time.Second,
	}
	server := NewServerWithDependencies(cfg, observability.New(io.Discard), Dependencies{Phase6Store: phase6.NewMemoryStore()})
	defer server.Close()
	httpServer := httptest.NewServer(server.Routes())
	defer httpServer.Close()

	consoleSessionID, cookie := issuePhase6DevConsoleCredential(t, httpServer.URL)
	client := dialPhase6DevConsoleWS(t, httpServer.URL, consoleSessionID, cookie)
	defer client.close()
	connected := client.readJSON(t)
	expectAction(t, connected, "connected")
	logicalSessionID, _ := connected["control_session_id"].(string)
	session := server.sessionByID(logicalSessionID)
	if session == nil {
		t.Fatal("browser session was not registered")
	}
	session.sessionKind = itoyPreviewSessionKind

	surface := phase6.SurfaceEvent{
		Version: phase6.SurfaceEventVersion, Type: phase6.SurfaceEventOutput,
		SurfaceEventID: "output-event-live", SurfaceID: "surface-live",
		SurfaceKind: "SURFACE_KIND_TEXT", Operation: "SURFACE_OPERATION_APPEND",
		Revision: 9, SegmentRevision: 3, UserVisible: true,
		RequestID: "request-live", TraceID: "trace-live", DeviceID: session.DeviceID, SessionID: session.ID,
		RunID: "run-live", TurnID: "turn-live", OutputID: "output-live", OutputSegmentID: "segment-live",
		Text: "你好，我是林志玲。",
	}
	if err := (phase6SessionSurfaceOutput{session: session}).Deliver(context.Background(), surface); err != nil {
		t.Fatalf("Deliver() error = %v", err)
	}
	frame := client.readJSON(t)
	if frame["action"] != "conversation_event" {
		t.Fatalf("control frame = %#v, want conversation_event action", frame)
	}
	data, ok := frame["data"].(map[string]any)
	if !ok || data["kind"] != "agent_reply" || data["run_id"] != surface.RunID ||
		data["output_segment_id"] != surface.OutputSegmentID || data["text"] != surface.Text {
		t.Fatalf("iToy reply payload = %#v, want correlated Phase 6 text", frame)
	}
}

func TestPhase6RuntimeAcceptanceProjectsIToyUserTurn(t *testing.T) {
	runtimeAddress := startPhase6GatewayRuntimeServer(t, &phase6AcceptedOnlyRuntimeFake{})
	cfg := testConfig()
	cfg.Environment = config.EnvironmentDev
	cfg.DevConsoleEnabled = true
	cfg.AgentRuntime.Enabled = true
	cfg.AgentRuntime.Address = runtimeAddress
	cfg.AgentRuntime.WorkloadID = config.DefaultAgentWorkloadID
	cfg.Phase6Gateway = config.Phase6Gateway{
		Mode: config.Phase6GatewayModeShadow, GatewayInstanceID: "gateway-test", RequestTimeout: time.Second,
	}
	store := phase6.NewMemoryStore()
	server := NewServerWithDependencies(cfg, observability.New(io.Discard), Dependencies{Phase6Store: store})
	defer server.Close()
	httpServer := httptest.NewServer(server.Routes())
	defer httpServer.Close()

	consoleSessionID, cookie := issuePhase6DevConsoleCredential(t, httpServer.URL)
	client := dialPhase6DevConsoleWS(t, httpServer.URL, consoleSessionID, cookie)
	defer client.close()
	connected := client.readJSON(t)
	expectAction(t, connected, "connected")
	logicalSessionID, _ := connected["control_session_id"].(string)
	session := server.sessionByID(logicalSessionID)
	if session == nil {
		t.Fatal("browser session was not registered")
	}
	session.sessionKind = itoyPreviewSessionKind

	turn := phase6.RuntimeTurn{
		SessionID: logicalSessionID, ClientTurnID: "client-turn-live", FinalTurnID: "final-turn-live",
		RunID: "provisional-run-live", TurnID: "final-turn-live", Text: "这句用户语音需要显示",
		TextSHA256: phase6TextHash("这句用户语音需要显示"), AudioEpoch: 1, InputRevision: 1,
		ConnectionEpoch: phase6SessionConnectionEpoch(session),
	}
	port := phase6CanonicalRuntimePort{session: session, surfaces: store}
	if err := port.RunFinalTurn(context.Background(), turn, func(phase6.RuntimeEvent) error { return nil }); err != nil {
		t.Fatalf("RunFinalTurn() error = %v", err)
	}
	frame := client.readJSON(t)
	if frame["action"] != "conversation_event" {
		t.Fatalf("control frame = %#v, want conversation_event action", frame)
	}
	data, ok := frame["data"].(map[string]any)
	if !ok || data["kind"] != "turn_accepted" || data["run_id"] != "canonical-run-live" ||
		data["client_turn_id"] != turn.ClientTurnID || data["turn_id"] != turn.FinalTurnID || data["text"] != turn.Text {
		t.Fatalf("iToy user turn payload = %#v, want canonical accepted text", frame)
	}
}

func TestPhase6ExpiredDeviceToolRequestSkipsPhysicalExecution(t *testing.T) {
	store := phase6.NewMemoryStore()
	server := &Server{config: testConfig(), logger: observability.New(io.Discard), phase6Store: store}
	session := &Session{
		Context: context.Background(), ID: "session-expired-device-tool", ProductID: "product-test",
		DeviceID: "device-test", server: server,
	}
	turn := phase6.RuntimeTurn{
		RequestID: "request-expired-device-tool", TraceID: "trace-expired-device-tool",
		DeviceID: session.DeviceID, SessionID: session.ID, RunID: "run-expired-device-tool",
		TurnID: "turn-expired-device-tool", IdempotencyKey: "idem-expired-device-tool",
		ConnectionEpoch: 1, ConnectionEpochToken: "1", GatewayInstanceID: "gateway-test",
		DeviceCapabilitySnapshot: phase6.CapabilitySnapshot{
			SnapshotID: "snapshot-expired-device-tool", ContentSHA256: "snapshot-sha",
			ProductID: session.ProductID, DeviceCatalogVersion: "catalog-v1",
			ConnectionEpoch: 1, ConnectionEpochToken: "1",
			DeviceTools: []phase6.DeviceToolDescriptor{{Name: "screen_show_emoji", Version: "v1"}},
		},
	}
	arguments, err := structpb.NewStruct(map[string]any{"name": "happy"})
	if err != nil {
		t.Fatal(err)
	}
	request := &gatewayv1.DeviceToolRequest{
		ActionId: "action-expired-device-tool", CallId: "call-expired-device-tool",
		ToolName: "screen_show_emoji", ToolVersion: "v1", Arguments: arguments,
		CapabilitySnapshotId:     turn.DeviceCapabilitySnapshot.SnapshotID,
		CapabilitySnapshotSha256: turn.DeviceCapabilitySnapshot.ContentSHA256,
		DeviceCatalogVersion:     turn.DeviceCapabilitySnapshot.DeviceCatalogVersion,
		DeadlineUnixMs:           time.Now().Add(-time.Second).UnixMilli(),
		Execution: &commonv1.ExecutionRef{
			RunId: turn.RunID, TurnId: turn.TurnID, ExecutionId: "execution-expired-device-tool", Generation: 1,
		},
		RequestFence: &commonv1.RevisionFence{
			ExpectedRevision: 1, ObservedRevision: 1, Generation: 1,
			FenceToken: "fence-expired-device-tool", ReasonCode: "device_tool_requested",
		},
	}

	terminal, err := (phase6CanonicalRuntimePort{session: session}).executeDeviceTool(context.Background(), turn, request)
	if err != nil {
		t.Fatalf("executeDeviceTool() error = %v", err)
	}
	if terminal.GetTerminal().GetStatus() != commonv1.ActionStatus_ACTION_STATUS_TIMED_OUT ||
		terminal.GetError().GetCode() != commonv1.ErrorCode_ERROR_CODE_DEADLINE_EXCEEDED {
		t.Fatalf("expired terminal = %+v, want durable timeout without device dispatch", terminal)
	}
}

func TestPhase6PersistedDeviceToolTerminalUsesRuntimeAck(t *testing.T) {
	runtime := &phase6RuntimeContractFake{deviceToolTerminals: make(chan *gatewayv1.DeviceToolTerminal, 1)}
	runtimeAddress := startPhase6GatewayRuntimeServer(t, runtime)
	cfg := testConfig()
	cfg.AgentRuntime.Enabled = true
	cfg.AgentRuntime.Address = runtimeAddress
	cfg.Phase6Gateway = config.Phase6Gateway{
		Mode: config.Phase6GatewayModeShadow, GatewayInstanceID: "gateway-test", RequestTimeout: time.Second,
	}
	store := phase6.NewMemoryStore()
	server := &Server{config: cfg, logger: observability.New(io.Discard), phase6Store: store}
	session := &Session{Context: context.Background(), ID: "session-device-tool-ack", server: server}
	turn := phase6.RuntimeTurn{
		RequestID: "request-device-tool-ack", TraceID: "trace-device-tool-ack", DeviceID: "device-tool-ack",
		SessionID: session.ID, RunID: "run-device-tool-ack", TurnID: "turn-device-tool-ack",
		IdempotencyKey: "idem-device-tool-ack", ConnectionEpoch: 1,
	}
	resultJSON := []byte(`{"ok":true}`)
	recorded, _, err := store.Record(context.Background(), phase6.TerminalRecord{
		Kind: phase6.TerminalKindDeviceTool, Status: phase6.TerminalStatusCompleted,
		ReasonCode: "device_tool_acknowledged", ActionID: "action-device-tool-ack",
		CommandID: "action-device-tool-ack", CallID: "call-device-tool-ack",
		ExecutionID: "execution-device-tool-ack", ToolName: "screen_show_emoji", ToolVersion: "v1",
		CapabilitySnapshotID: "snapshot-device-tool-ack", CapabilitySnapshotSHA256: "snapshot-sha",
		DeviceCatalogVersion: "catalog-v1", GatewayInstanceID: "gateway-test",
		ConnectionEpochToken: "1", RequestExpectedRevision: 1, RequestObservedRevision: 1,
		RequestFenceToken: "fence-device-tool-ack", RequestFenceReasonCode: "device_tool_requested",
		ResultJSON: resultJSON, ResultSHA256: phase6TextHash(string(resultJSON)), Generation: 1,
		CompletedUnixMS: time.Now().UTC().UnixMilli(),
	}.WithScope(runtimeTurnScope(turn)))
	if err != nil {
		t.Fatal(err)
	}
	port := phase6CanonicalRuntimePort{session: session}
	if err := port.submitPersistedDeviceToolTerminal(context.Background(), turn, phase6DeviceToolTerminalPB(recorded)); err != nil {
		t.Fatalf("submitPersistedDeviceToolTerminal() error = %v", err)
	}
	select {
	case terminal := <-runtime.deviceToolTerminals:
		if terminal.GetActionId() != recorded.ActionID || !terminal.GetTerminal().GetTerminal() {
			t.Fatalf("Runtime device terminal = %+v", terminal)
		}
	case <-time.After(time.Second):
		t.Fatal("Runtime did not acknowledge the persisted device tool terminal")
	}
	if pending, err := store.PendingRuntimeTerminals(context.Background(), 10); err != nil || len(pending) != 0 {
		t.Fatalf("pending terminal after Runtime ACK = %+v, error=%v", pending, err)
	}
}

func TestPhase6PresentationUsesAdvertisedDeviceExpressionCandidates(t *testing.T) {
	session := &Session{}
	session.setMCPCatalog(map[string]MCPTool{
		deviceEmotionToolName: {
			Name: deviceEmotionToolName,
			InputSchema: map[string]any{"properties": map[string]any{
				"emotion": map[string]any{"enum": []any{"伤心", "等待", "生气", "大笑"}},
			}},
		},
	}, time.Now())

	tests := []struct {
		expression string
		want       string
		ok         bool
	}{
		{expression: "SCREEN_EXPRESSION_STRESS", want: "伤心", ok: true},
		{expression: "SCREEN_EXPRESSION_ANGRY", want: "生气", ok: true},
		{expression: "SCREEN_EXPRESSION_CURIOUS", want: "等待", ok: true},
		{expression: "SCREEN_EXPRESSION_SURPRISED", want: "大笑", ok: true},
		{expression: "SCREEN_EXPRESSION_NEUTRAL", ok: false},
	}
	for _, test := range tests {
		t.Run(test.expression, func(t *testing.T) {
			got, ok := phase6DeviceExpression(session, phase6.PresentationIntent{ScreenExpression: test.expression})
			if got != test.want || ok != test.ok {
				t.Fatalf("phase6DeviceExpression() = %q, %v; want %q, %v", got, ok, test.want, test.ok)
			}
		})
	}
	if !phase6PresentationNeutral(phase6.PresentationIntent{
		ScreenExpression: "SCREEN_EXPRESSION_NEUTRAL", MotionCue: "MOTION_CUE_NONE",
	}) {
		t.Fatal("typed neutral presentation was treated as an unsupported effect")
	}
}

func TestPhase6PresentationAdaptsBrowserScreenEmojiContract(t *testing.T) {
	session := &Session{}
	session.setMCPCatalog(map[string]MCPTool{
		deviceScreenEmojiToolName: {
			Name: deviceScreenEmojiToolName,
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"name": map[string]any{"type": "string"},
				},
			},
		},
	}, time.Now())

	expression, ok := phase6DeviceExpression(session, phase6.PresentationIntent{
		ScreenExpression: "SCREEN_EXPRESSION_HAPPY",
	})
	if !ok || expression != "开心" {
		t.Fatalf("phase6DeviceExpression() = %q, %v; want 开心, true", expression, ok)
	}
	toolName, tool, ok := session.deviceExpressionTool()
	if !ok || toolName != deviceScreenEmojiToolName {
		t.Fatalf("deviceExpressionTool() = %q, %v; want %q, true", toolName, ok, deviceScreenEmojiToolName)
	}
	arguments := deviceExpressionArguments(tool, expression, deviceEmotionDefaultDuration)
	if arguments["name"] != "开心" {
		t.Fatalf("arguments = %#v, want browser name parameter", arguments)
	}
	if _, exists := arguments["emotion"]; exists {
		t.Fatalf("arguments = %#v, browser contract must not receive hardware-only emotion parameter", arguments)
	}
}

func TestPhase6PresentationUsesSemanticMCPMetadataWithoutKnownToolNames(t *testing.T) {
	session := &Session{}
	session.setMCPCatalog(map[string]MCPTool{
		"robot.pose": {
			Name: "robot.pose",
			InputSchema: map[string]any{"properties": map[string]any{
				"pose":        map[string]any{"type": "string"},
				"duration_ms": map[string]any{"type": "integer"},
				"strength":    map[string]any{"type": "number"},
			}},
			Meta: map[string]any{devicePresentationMetaKey: map[string]any{
				"kind": "motion_cue", "argument": "pose",
				"cooldown_ms": 120000, "repeat_window_ms": 8000,
				"duration_argument": "duration_ms", "intensity_argument": "strength",
				"values": map[string]any{
					"MOTION_CUE_CELEBRATE": "happy_bounce",
					"MOTION_CUE_ATTEND":    "look_at_user",
				},
			}},
		},
	}, time.Now())

	if got := phase6SupportedMotionEffects(session); !slices.Equal(got, []string{"MOTION_CUE_ATTEND", "MOTION_CUE_CELEBRATE"}) {
		t.Fatalf("supported motion effects = %#v", got)
	}
	action, ok := session.presentationAction("motion_cue", "MOTION_CUE_CELEBRATE", 0.7, 2500*time.Millisecond)
	if !ok || action.ToolName != "robot.pose" || action.Arguments["pose"] != "happy_bounce" ||
		action.Arguments["duration_ms"] != int64(2500) || action.Arguments["strength"] != 0.7 {
		t.Fatalf("presentation action = %#v, %v", action, ok)
	}
	if action.Cooldown != 2*time.Minute || action.RepeatWindow != 8*time.Second {
		t.Fatalf("device cadence was ignored or shortened: %#v", action)
	}
	actions, unsupported := phase6PresentationActions(session, phase6.CapabilitySnapshot{SupportsMotion: true}, phase6.PresentationIntent{
		MotionCue: "MOTION_CUE_ATTEND", Confidence: 0.8,
	})
	if len(actions) != 1 || len(unsupported) != 0 || actions[0].ToolName != "robot.pose" {
		t.Fatalf("actions=%#v unsupported=%#v", actions, unsupported)
	}
}

func TestPhase6PresentationMetadataRejectsArgumentsOutsideToolSchema(t *testing.T) {
	tool := MCPTool{
		Name:        "robot.pose",
		InputSchema: map[string]any{"properties": map[string]any{"pose": map[string]any{"type": "string"}}},
		Meta: map[string]any{devicePresentationMetaKey: map[string]any{
			"kind": "motion_cue", "argument": "unadvertised_argument",
			"values": map[string]any{"MOTION_CUE_ATTEND": "look_at_user"},
		}},
	}
	if bindings := presentationBindingsFromTool(tool); len(bindings) != 0 {
		t.Fatalf("invalid presentation metadata produced bindings: %#v", bindings)
	}
}

func TestPhase6PresentationEventIdentitySurvivesGatewayMapping(t *testing.T) {
	event := &gatewayv1.GatewayRuntimeEvent{
		RuntimeSeq: 9,
		EventId:    "evt-presentation-final",
		Body: &gatewayv1.GatewayRuntimeEvent_DeviceEffectCommand{
			DeviceEffectCommand: &gatewayv1.DeviceEffectCommand{
				OutputSegmentId: "assistant:turn-1",
				PresentationIntent: &affectivev1.PresentationIntent{
					Screen: &affectivev1.ScreenPresentation{
						Expression: affectivev1.ScreenExpression_SCREEN_EXPRESSION_HAPPY,
					},
				},
			},
		},
	}

	mapped, ok, err := phase6RuntimeEventFromGateway(event, phase6.RuntimeTurn{RunID: "run-1", TurnID: "turn-1"})
	if err != nil || !ok {
		t.Fatalf("phase6RuntimeEventFromGateway() = %+v, %v, %v", mapped, ok, err)
	}
	if got := mapped.Presentation.IntentID; got != "evt-presentation-final" {
		t.Fatalf("presentation intent ID = %q, want canonical event identity", got)
	}
	if got := mapped.Presentation.SourceSegmentID; got != "assistant:turn-1" {
		t.Fatalf("presentation source segment = %q, want assistant:turn-1", got)
	}
}

func TestPhase6PresentationRevisionsUseDistinctEffectIdentity(t *testing.T) {
	adapter := phase6SessionProductAdapter{}
	exec := phase6.ExecutionRef{
		Scope:    phase6.Scope{SessionID: "session-1", RunID: "run-1", TurnID: "turn-1"},
		OutputID: "output-1", OutputSegmentID: "assistant:turn-1", Generation: 1,
		StartedUnixMS: time.Now().UTC().UnixMilli(),
	}

	first, err := adapter.ExecutePresentation(context.Background(), phase6.CapabilitySnapshot{}, phase6.PresentationIntent{
		IntentID: "evt-neutral", ScreenExpression: "SCREEN_EXPRESSION_NEUTRAL",
	}, exec)
	if err != nil {
		t.Fatalf("first ExecutePresentation() error = %v", err)
	}
	second, err := adapter.ExecutePresentation(context.Background(), phase6.CapabilitySnapshot{}, phase6.PresentationIntent{
		IntentID: "evt-happy", ScreenExpression: "SCREEN_EXPRESSION_HAPPY",
	}, exec)
	if err != nil {
		t.Fatalf("second ExecutePresentation() error = %v", err)
	}
	if first.Terminal.EffectID == second.Terminal.EffectID || first.Terminal.CommandID == second.Terminal.CommandID {
		t.Fatalf("presentation revisions collided: first=%+v second=%+v", first.Terminal, second.Terminal)
	}
	if second.Terminal.Status != phase6.TerminalStatusDowngraded || second.Terminal.ReasonCode != "unsupported_effect_downgraded" {
		t.Fatalf("second terminal = %+v, want explicit unsupported-effect downgrade", second.Terminal)
	}
}

func TestPhase6DowngradedTerminalPreservesReasonForRuntime(t *testing.T) {
	terminal := phase6.TerminalRecord{
		Status:     phase6.TerminalStatusDowngraded,
		ReasonCode: "unsupported_effect_downgraded",
	}

	fence := phase6TerminalFencePB(terminal)
	if got := fence.GetStatus(); got != commonv1.ActionStatus_ACTION_STATUS_UNKNOWN {
		t.Fatalf("status = %s, want UNKNOWN because the canonical enum has no DOWNGRADED value", got)
	}
	if got := fence.GetError().GetReasonCode(); got != "unsupported_effect_downgraded" {
		t.Fatalf("reason_code = %q, want unsupported_effect_downgraded", got)
	}
	if !fence.GetError().GetFallbackable() {
		t.Fatal("downgraded terminal error must be fallbackable")
	}
}

func TestPhase6CutoverPCMUsesSpeechIdentityGRPCAndSkipsLegacyAudio(t *testing.T) {
	speech := &phase6SpeechIdentityContractFake{
		finalText: "从语音识别来的最终输入",
		events:    make(chan *speechidentityv1.AudioFrame, 1),
	}
	speechAddress := startPhase6SpeechIdentityServer(t, speech)

	cfg := testConfig()
	cfg.Phase6Gateway = config.Phase6Gateway{
		Mode:                  config.Phase6GatewayModeCutover,
		SpeechIdentityAddress: speechAddress,
		GatewayInstanceID:     "gateway-test",
		RequestTimeout:        time.Second,
	}
	spy := &recordingPhase6Coordinator{calls: make(chan phase6FinalASRInput, 1)}
	server := NewServerWithDependencies(cfg, observability.New(io.Discard), Dependencies{
		Phase6Factory: func(*Session) phase6FinalTurnCoordinator { return spy },
	})
	defer server.Close()
	session := newSessionWithProtocolAndAgentID(
		context.Background(),
		server,
		cfg.Binding,
		nil,
		robot.InteractionParam{},
		"",
		"",
		sessionProtocolAIUI,
	)
	voice := &idleVoiceSession{audio: make(chan []byte, 1)}
	session.agent = voice
	session.agentStateMu.Lock()
	session.audioAwaiting = true
	session.audioEpoch = 9
	session.agentStateMu.Unlock()

	session.forwardPCMToAgent("pcm_s16le", []byte{1, 0, 2, 0})

	select {
	case audio := <-speech.events:
		if audio.GetSequence() == 0 || len(audio.GetPcm()) != 4 {
			t.Fatalf("Speech Identity audio frame = %+v, want PCM forwarded to real gRPC stream", audio)
		}
	case <-time.After(time.Second):
		t.Fatal("Speech Identity gRPC stream did not receive PCM")
	}
	select {
	case call := <-spy.calls:
		if call.Text != "从语音识别来的最终输入" || call.AudioEpoch != 9 ||
			call.EOUReason != "semantic_eou_unconfigured" || call.Revision == 0 {
			t.Fatalf("coordinator call = %+v, want Speech Identity final admission", call)
		}
	case <-time.After(time.Second):
		t.Fatal("Speech Identity final did not call the Phase6 coordinator")
	}
	select {
	case pcm := <-voice.audio:
		t.Fatalf("legacy Runtime audio received cutover PCM: %v", pcm)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestPhase6CaptureEndWaitsForSpeechIdentityFinal(t *testing.T) {
	speech := &phase6SpeechIdentityContractFake{
		finalText:   "停流后返回的最终输入",
		finalOnStop: true,
		events:      make(chan *speechidentityv1.AudioFrame, 1),
	}
	cfg := testConfig()
	cfg.Phase6Gateway = config.Phase6Gateway{
		Mode:                  config.Phase6GatewayModeCutover,
		SpeechIdentityAddress: startPhase6SpeechIdentityServer(t, speech),
		GatewayInstanceID:     "gateway-test",
		RequestTimeout:        time.Second,
	}
	spy := &recordingPhase6Coordinator{calls: make(chan phase6FinalASRInput, 1)}
	server := NewServerWithDependencies(cfg, observability.New(io.Discard), Dependencies{
		Phase6Factory: func(*Session) phase6FinalTurnCoordinator { return spy },
	})
	defer server.Close()
	session := newSessionWithProtocolAndAgentID(
		context.Background(), server, cfg.Binding, nil, robot.InteractionParam{}, "", "", sessionProtocolAIUI,
	)
	session.agentStateMu.Lock()
	session.audioAwaiting = true
	session.audioStarted = true
	session.audioEpoch = 10
	session.agentStateMu.Unlock()

	session.forwardPCMToAgent("pcm_s16le", []byte{1, 0, 2, 0})
	select {
	case <-speech.events:
	case <-time.After(time.Second):
		t.Fatal("Speech Identity did not receive PCM")
	}
	select {
	case call := <-spy.calls:
		t.Fatalf("final arrived before capture end: %+v", call)
	case <-time.After(30 * time.Millisecond):
	}

	session.stopAgentAudio("GATEWAY_CAPTURE_STOPPED")
	select {
	case call := <-spy.calls:
		if call.Text != "停流后返回的最终输入" || call.AudioEpoch != 10 {
			t.Fatalf("coordinator call = %+v", call)
		}
	case <-time.After(time.Second):
		t.Fatal("capture end canceled Speech Identity before its final")
	}
}

func TestPhase6MissingCanonicalRuntimeEndpointIsUnevaluableInShadow(t *testing.T) {
	cfg := testConfig()
	cfg.AgentRuntime.Address = ""
	cfg.Phase6Gateway = config.Phase6Gateway{
		Mode:              config.Phase6GatewayModeShadow,
		GatewayInstanceID: "gateway-test",
		RequestTimeout:    time.Second,
	}
	server := NewServerWithDependencies(cfg, observability.New(io.Discard), Dependencies{Phase6Store: phase6.NewMemoryStore()})
	defer server.Close()
	session := &Session{
		Context:       context.Background(),
		ID:            "session-phase6-unevaluable",
		TraceID:       "trace-phase6-unevaluable",
		TenantID:      cfg.Binding.TenantID,
		ProductID:     cfg.Binding.ProductID,
		DeviceID:      cfg.Binding.DeviceID,
		RobotDeviceID: cfg.Binding.RobotDeviceID,
		ConnectedAt:   time.Unix(2, 0).UTC(),
		server:        server,
		agentQueue:    make(chan agentDelivery, 1),
	}
	coordinator := newPhase6SessionCoordinator(session)

	result, err := coordinator.ProcessFinalASR(context.Background(), phase6FinalASRInput{
		RequestID:    "request-phase6-unevaluable",
		ClientTurnID: "turn-phase6-unevaluable",
		UtteranceID:  "utterance-phase6-unevaluable",
		Text:         "最终输入",
		AudioEpoch:   4,
		Revision:     1,
	})
	if err != nil {
		t.Fatalf("ProcessFinalASR() error = %v", err)
	}
	terminal := assertPhase6Terminal(t, result.AgentTerminals, phase6.TerminalKindAgent, phase6.TerminalStatusUnevaluable)
	if !terminal.Unevaluable || !strings.Contains(result.RealDeviceEvidenceNote, "UNEVALUABLE") {
		t.Fatalf("terminal=%+v evidence_note=%q, want unevaluable external endpoint evidence", terminal, result.RealDeviceEvidenceNote)
	}
	if len(result.TTSTerminals) != 0 || len(result.PlaybackTerminals) != 0 {
		t.Fatalf("tts=%+v playback=%+v, want no synthesis/playback after unevaluable Runtime endpoint", result.TTSTerminals, result.PlaybackTerminals)
	}
}

func TestValidatePhase6CutoverReadinessFailsClosedOnMissingGatewayRuntimeContract(t *testing.T) {
	healthOnlyRuntime := startPhase6HealthOnlyServer(t)
	speech := startPhase6SpeechIdentityServer(t, &phase6SpeechIdentityContractFake{events: make(chan *speechidentityv1.AudioFrame, 1)})
	synthesis := startPhase6SynthesisServer(t, &phase6SynthesisContractFake{texts: make(chan string, 1)})
	cfg := testConfig()
	cfg.AgentRuntime.Enabled = true
	cfg.AgentRuntime.Address = healthOnlyRuntime
	cfg.Phase6Gateway = config.Phase6Gateway{
		Mode:                    config.Phase6GatewayModeCutover,
		SpeechIdentityAddress:   speech,
		SpeechIdentitySecurity:  config.Phase6GRPCSecurity{Mode: config.Phase6GRPCSecurityMesh},
		SpeechSynthesisAddress:  synthesis,
		SpeechSynthesisSecurity: config.Phase6GRPCSecurity{Mode: config.Phase6GRPCSecurityMesh},
		GatewayInstanceID:       "gateway-test",
		RequestTimeout:          time.Second,
		SemanticEOUURL:          startPhase6SemanticEOUHealthServer(t),
	}

	err := ValidatePhase6CutoverReadiness(context.Background(), cfg)
	if err == nil || !strings.Contains(err.Error(), "GatewayRuntimeService") {
		t.Fatalf("ValidatePhase6CutoverReadiness() error = %v, want fail-closed missing canonical runtime contract", err)
	}
}

func TestValidatePhase6CutoverReadinessFailsClosedOnInsecureSpeechGRPC(t *testing.T) {
	cfg := testConfig()
	cfg.AgentRuntime.Enabled = true
	cfg.AgentRuntime.Address = startPhase6GatewayRuntimeServer(t, &phase6RuntimeContractFake{turns: make(chan *gatewayv1.GatewayTurn, 1)})
	cfg.Phase6Gateway = config.Phase6Gateway{
		Mode:                   config.Phase6GatewayModeCutover,
		SpeechIdentityAddress:  startPhase6SpeechIdentityServer(t, &phase6SpeechIdentityContractFake{events: make(chan *speechidentityv1.AudioFrame, 1)}),
		SpeechSynthesisAddress: startPhase6SynthesisServer(t, &phase6SynthesisContractFake{texts: make(chan string, 1)}),
		GatewayInstanceID:      "gateway-test",
		RequestTimeout:         time.Second,
		SemanticEOUURL:         startPhase6SemanticEOUHealthServer(t),
	}

	err := ValidatePhase6CutoverReadiness(context.Background(), cfg)
	if err == nil {
		t.Fatal("ValidatePhase6CutoverReadiness() error = nil, want insecure Speech gRPC rejected in cutover")
	}
	if !strings.Contains(err.Error(), "tls, mtls, or mesh") {
		t.Fatalf("ValidatePhase6CutoverReadiness() error = %v, want security mode rejection", err)
	}
}

func TestValidatePhase6CutoverReadinessAcceptsRegisteredGRPCContracts(t *testing.T) {
	cfg := testConfig()
	cfg.AgentRuntime.Enabled = true
	cfg.AgentRuntime.Address = startPhase6GatewayRuntimeServer(t, &phase6RuntimeContractFake{turns: make(chan *gatewayv1.GatewayTurn, 1)})
	cfg.Phase6Gateway = config.Phase6Gateway{
		Mode:                    config.Phase6GatewayModeCutover,
		SpeechIdentityAddress:   startPhase6SpeechIdentityServer(t, &phase6SpeechIdentityContractFake{events: make(chan *speechidentityv1.AudioFrame, 1)}),
		SpeechIdentitySecurity:  config.Phase6GRPCSecurity{Mode: config.Phase6GRPCSecurityMesh},
		SpeechSynthesisAddress:  startPhase6SynthesisServer(t, &phase6SynthesisContractFake{texts: make(chan string, 1)}),
		SpeechSynthesisSecurity: config.Phase6GRPCSecurity{Mode: config.Phase6GRPCSecurityMesh},
		GatewayInstanceID:       "gateway-test",
		RequestTimeout:          time.Second,
		SemanticEOUURL:          startPhase6SemanticEOUHealthServer(t),
	}

	if err := ValidatePhase6CutoverReadiness(context.Background(), cfg); err != nil {
		t.Fatalf("ValidatePhase6CutoverReadiness() error = %v", err)
	}
}

func TestPhase6LiveSpeechDependencyContracts(t *testing.T) {
	identityAddress := strings.TrimSpace(os.Getenv("DEVICE_GATEWAY_PHASE6_SPEECH_IDENTITY_GRPC_ADDRESS"))
	synthesisAddress := strings.TrimSpace(os.Getenv("DEVICE_GATEWAY_PHASE6_SPEECH_SYNTHESIS_GRPC_ADDRESS"))
	semanticEOUURL := strings.TrimSpace(os.Getenv("DEVICE_GATEWAY_PHASE6_SEMANTIC_EOU_URL"))
	if semanticEOUURL == "" {
		semanticEOUURL = strings.TrimSpace(os.Getenv("DEVICE_GATEWAY_AUDIO_VAD_URL"))
	}
	if identityAddress == "" || synthesisAddress == "" || semanticEOUURL == "" {
		t.Skip("set real Phase6 Speech Identity, Speech Synthesis, and semantic EOU addresses to run the live contract gate")
	}
	security := config.Phase6GRPCSecurity{Mode: config.Phase6GRPCSecurityMesh}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := phase6ProbeSpeechIdentity(ctx, identityAddress, security); err != nil {
		t.Fatalf("real Speech Identity gRPC contract gate failed: %v", err)
	}
	if err := phase6ProbeSpeechSynthesis(ctx, synthesisAddress, security); err != nil {
		t.Fatalf("real Speech Synthesis gRPC contract gate failed: %v", err)
	}
	if err := phase6ProbeSemanticEOU(ctx, semanticEOUURL, strings.TrimSpace(os.Getenv("DEVICE_GATEWAY_PHASE6_SEMANTIC_EOU_API_TOKEN"))); err != nil {
		t.Fatalf("real semantic EOU health contract gate failed: %v", err)
	}
	client := newPhase6SemanticEOUHTTPClient(
		semanticEOUURL,
		strings.TrimSpace(os.Getenv("DEVICE_GATEWAY_PHASE6_SEMANTIC_EOU_API_TOKEN")),
	)
	incomplete, err := client.Classify(ctx, "我想", 600, false)
	if err != nil {
		t.Fatalf("real semantic EOU incomplete-sentence gate failed: %v", err)
	}
	if incomplete.IsComplete {
		t.Fatalf("real semantic EOU classified an incomplete sentence as complete: %+v", incomplete)
	}
	complete, err := client.Classify(ctx, "帮我看看明天哈尔滨的天气。", 600, false)
	if err != nil {
		t.Fatalf("real semantic EOU complete-sentence gate failed: %v", err)
	}
	if !complete.IsComplete {
		t.Fatalf("real semantic EOU classified a complete sentence as incomplete: %+v", complete)
	}
}

func startPhase6SemanticEOUHealthServer(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func TestPhase6LiveSpeechSynthesisBusinessTerminal(t *testing.T) {
	if strings.TrimSpace(os.Getenv("DEVICE_GATEWAY_PHASE6_LIVE_SYNTHESIS")) != "1" {
		t.Skip("set DEVICE_GATEWAY_PHASE6_LIVE_SYNTHESIS=1 to call the real Speech Synthesis provider")
	}
	address := strings.TrimSpace(os.Getenv("DEVICE_GATEWAY_PHASE6_SPEECH_SYNTHESIS_GRPC_ADDRESS"))
	if address == "" {
		t.Skip("set the real Speech Synthesis gRPC address")
	}
	now := time.Now().UTC().UnixNano()
	id := fmt.Sprintf("phase6-live-synthesis-%d", now)
	cfg := testConfig()
	cfg.Phase6Gateway = config.Phase6Gateway{
		Mode:                    config.Phase6GatewayModeShadow,
		SpeechSynthesisAddress:  address,
		SpeechSynthesisSecurity: config.Phase6GRPCSecurity{Mode: config.Phase6GRPCSecurityMesh},
		GatewayInstanceID:       "phase6-live-synthesis-gate",
		RequestTimeout:          15 * time.Second,
	}
	server := NewServerWithDependencies(cfg, observability.New(io.Discard), Dependencies{Phase6Store: phase6.NewMemoryStore()})
	defer server.Close()
	session := &Session{Context: context.Background(), ID: id, server: server}
	var chunks uint64
	var totalBytes int
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	terminal, err := (phase6GRPCSynthesisPort{session: session}).Synthesize(ctx, phase6.SpeechIntent{
		Scope: phase6.Scope{
			RequestID: id, TraceID: id, DeviceID: "phase6-live-device", SessionID: id,
			RunID: id, TurnID: id,
		},
		OutputID: id, OutputSegmentID: id, DeliveryID: id, SynthesisID: id,
		VoiceKey: "default", Text: "你好，这是语音链路验收。", PlaybackGeneration: 1,
	}, func(frame phase6.PCMFrame) error {
		chunks++
		totalBytes += len(frame.PCM)
		return nil
	})
	if err != nil {
		t.Fatalf("real Speech Synthesis call failed: %v", err)
	}
	if terminal.Status != phase6.TerminalStatusCompleted || terminal.ReasonCode != "speech_synthesis_grpc_completed" ||
		chunks == 0 || totalBytes == 0 || terminal.TotalChunks != chunks || terminal.TotalBytes != totalBytes {
		t.Fatalf("real Speech Synthesis terminal=%+v emitted_chunks=%d emitted_bytes=%d", terminal, chunks, totalBytes)
	}
	t.Logf("real Speech Synthesis completed: synthesis_id=%s chunks=%d bytes=%d", id, chunks, totalBytes)
}

func TestPhase6LiveCanonicalVoiceChainToPlaybackAccepted(t *testing.T) {
	pcmPath := strings.TrimSpace(os.Getenv("DEVICE_GATEWAY_PHASE6_LIVE_PCM_FILE"))
	tenantID := strings.TrimSpace(os.Getenv("DEVICE_GATEWAY_PHASE6_LIVE_TENANT_ID"))
	deviceID := strings.TrimSpace(os.Getenv("DEVICE_GATEWAY_PHASE6_LIVE_DEVICE_ID"))
	mysqlDSN := strings.TrimSpace(os.Getenv("DEVICE_GATEWAY_TEST_MYSQL_DSN"))
	runtimeAddress := strings.TrimSpace(os.Getenv("DEVICE_GATEWAY_AGENT_GRPC_ADDRESS"))
	identityAddress := strings.TrimSpace(os.Getenv("DEVICE_GATEWAY_PHASE6_SPEECH_IDENTITY_GRPC_ADDRESS"))
	synthesisAddress := strings.TrimSpace(os.Getenv("DEVICE_GATEWAY_PHASE6_SPEECH_SYNTHESIS_GRPC_ADDRESS"))
	if pcmPath == "" || tenantID == "" || deviceID == "" || mysqlDSN == "" || runtimeAddress == "" || identityAddress == "" || synthesisAddress == "" {
		t.Skip("set a published tenant, provisioned device ID, and real PCM, MySQL, Runtime, Speech Identity, and Speech Synthesis inputs to run the live voice-chain gate")
	}
	pcm, err := os.ReadFile(pcmPath)
	if err != nil {
		t.Fatalf("read live PCM input: %v", err)
	}
	if len(pcm) == 0 {
		t.Fatal("live PCM input is empty")
	}

	id := fmt.Sprintf("phase6-live-chain-%d", time.Now().UTC().UnixNano())
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	final := recognizePhase6LivePCM(t, ctx, identityAddress, id, pcm)
	if !final.GetShouldSubmit() || strings.TrimSpace(final.GetText()) == "" {
		t.Fatalf("Speech Identity final = %+v, want admitted non-empty final", final)
	}

	store, err := phase6.OpenMySQLStore(ctx, mysqlDSN)
	if err != nil {
		t.Fatalf("open real Phase6 MySQL store: %v", err)
	}
	cfg := testConfig()
	cfg.AgentRuntime.Enabled = true
	cfg.AgentRuntime.Address = runtimeAddress
	cfg.AgentRuntime.WorkloadID = config.DefaultAgentWorkloadID
	cfg.Phase6Gateway = config.Phase6Gateway{
		Mode:                    config.Phase6GatewayModeCutover,
		MySQLDSN:                mysqlDSN,
		SpeechIdentityAddress:   identityAddress,
		SpeechIdentitySecurity:  config.Phase6GRPCSecurity{Mode: config.Phase6GRPCSecurityMesh},
		SpeechSynthesisAddress:  synthesisAddress,
		SpeechSynthesisSecurity: config.Phase6GRPCSecurity{Mode: config.Phase6GRPCSecurityMesh},
		GatewayInstanceID:       "phase6-live-chain-gate",
		RequestTimeout:          30 * time.Second,
	}
	server := NewServerWithDependencies(cfg, observability.New(io.Discard), Dependencies{Phase6Store: store})
	defer server.Close()
	session := &Session{
		Context: context.Background(), ID: id, TraceID: id,
		TenantID: tenantID, ProductID: "listenai", DeviceID: deviceID,
		ConnectedAt: time.Now().UTC(), server: server,
		param:         robot.InteractionParam{PlaybackFeedback: true, FirmwareInfo: robot.FirmwareInfo{Type: "listenai", Version: "phase6-live-gate"}},
		agentQueue:    make(chan agentDelivery, 2),
		agentPlayback: make(map[string]*agentPlaybackDelivery),
		deliveredTTS:  make(map[string]struct{}),
	}
	coordinator := newPhase6SessionCoordinator(session).(*phase6SessionCoordinator)
	result, err := coordinator.ProcessFinalASR(ctx, phase6FinalASRInput{
		RequestID: id, ClientTurnID: id, UtteranceID: final.GetUtteranceId(),
		Text: final.GetText(), AudioEpoch: 1, Revision: final.GetRevision(),
		EOUReason: final.GetDecisionReason(), SpeechIdentityFinal: final, ReceivedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("real canonical voice chain failed: %v", err)
	}
	agentTerminal := assertPhase6Terminal(t, result.AgentTerminals, phase6.TerminalKindAgent, phase6.TerminalStatusCompleted)
	ttsTerminal := assertPhase6Terminal(t, result.TTSTerminals, phase6.TerminalKindTTS, phase6.TerminalStatusCompleted)
	playbackTerminal := assertPhase6Terminal(t, result.PlaybackTerminals, phase6.TerminalKindPlayback, phase6.TerminalStatusAccepted)
	select {
	case delivery := <-session.agentQueue:
		if len(delivery.pcm) == 0 || delivery.tts.GetExecution().GetRunId() != agentTerminal.RunID {
			t.Fatalf("queued real playback delivery = %+v, want non-empty PCM for the canonical run", delivery)
		}
	case <-time.After(time.Second):
		t.Fatal("real canonical voice chain did not enqueue playback")
	}
	if !strings.Contains(result.RealDeviceEvidenceNote, "UNEVALUABLE") {
		t.Fatalf("real-device note = %q, want physical playback left UNEVALUABLE", result.RealDeviceEvidenceNote)
	}
	t.Logf("real voice chain reached playback acceptance: trace_id=%s run_id=%s turn_id=%s synthesis_id=%s playback_id=%s pcm_bytes=%d physical_terminal=UNEVALUABLE",
		agentTerminal.TraceID, agentTerminal.RunID, agentTerminal.TurnID, ttsTerminal.SynthesisID, playbackTerminal.PlaybackID, ttsTerminal.TotalBytes)
}

func TestPhase6SpeechIdentityCommitted(t *testing.T) {
	for _, test := range []struct {
		name     string
		typeName string
		want     bool
	}{
		{name: "canonical committed event", typeName: "utterance_committed", want: true},
		{name: "legacy final event", typeName: "final", want: true},
		{name: "transcript final is not the admission event", typeName: "transcript_final", want: false},
		{name: "late correction is not admitted", typeName: "utterance_correction", want: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := phase6SpeechIdentityCommitted(&speechidentityv1.RecognizeEvent{Type: test.typeName}); got != test.want {
				t.Fatalf("phase6SpeechIdentityCommitted(%q) = %t, want %t", test.typeName, got, test.want)
			}
		})
	}
}

func TestPhase6SpeechIdentityASRPayloadPreservesAdmissionEvidence(t *testing.T) {
	event := &speechidentityv1.RecognizeEvent{
		Type: "final", Text: "  我的口令是绿色。  ", Revision: 7,
		UtteranceId: "utterance-7", ShouldSubmit: true,
		DecisionReason: "semantic_eou", QualityStatus: "ACCEPTED",
		QualityReason: "clear_transcript", Identity: "owner",
		IdentityEvidenceMode: "voiceprint", VoiceprintScore: 0.91,
		OwnerScore: 0.88, EffectiveThreshold: 0.72,
	}
	payload := phase6SpeechIdentityASRPayload(event)
	if payload["asr_type"] != "final" || payload["text"] != "我的口令是绿色。" {
		t.Fatalf("ASR identity payload = %#v, want normalized final transcript", payload)
	}
	if payload["should_submit"] != true || payload["utterance_id"] != "utterance-7" || payload["revision"] != uint64(7) {
		t.Fatalf("ASR admission payload = %#v, want one submitted revision", payload)
	}
	if payload["decision_reason"] != "semantic_eou" || payload["identity"] != "owner" || payload["identity_mode"] != "voiceprint" {
		t.Fatalf("ASR decision payload = %#v, want Speech Identity evidence", payload)
	}
}

func TestPhase6RuntimeOutgoingContextCarriesWorkloadIdentity(t *testing.T) {
	ctx := phase6RuntimeOutgoingContext(context.Background(), " device-gateway ")
	ctx = phase6RuntimeOutgoingContext(ctx, " device-gateway ")
	outgoing, ok := metadata.FromOutgoingContext(ctx)
	if !ok {
		t.Fatal("outgoing workload metadata is missing")
	}
	values := outgoing.Get(phase6RuntimeWorkloadMetadataKey)
	if len(values) != 1 || values[0] != "device-gateway" {
		t.Fatalf("workload metadata = %v, want [device-gateway]", values)
	}
}

func TestPhase6RuntimeSurfaceMissingOnlyAcceptsNotFound(t *testing.T) {
	if !phase6RuntimeSurfaceMissing(&commonv1.ErrorStatus{Code: commonv1.ErrorCode_ERROR_CODE_NOT_FOUND}) {
		t.Fatal("NOT_FOUND must initialize a first-turn surface")
	}
	if phase6RuntimeSurfaceMissing(&commonv1.ErrorStatus{Code: commonv1.ErrorCode_ERROR_CODE_INTERNAL}) {
		t.Fatal("INTERNAL must remain a Runtime failure")
	}
}

func recognizePhase6LivePCM(t *testing.T, ctx context.Context, address, id string, pcm []byte) *speechidentityv1.RecognizeEvent {
	t.Helper()
	conn, err := phase6DependencyClientConn(address, config.Phase6GRPCSecurity{Mode: config.Phase6GRPCSecurityMesh})
	if err != nil {
		t.Fatalf("connect real Speech Identity: %v", err)
	}
	defer conn.Close()
	stream, err := speechidentityv1.NewRealtimeSpeechServiceClient(conn).Recognize(ctx)
	if err != nil {
		t.Fatalf("open real Speech Identity stream: %v", err)
	}
	if err := stream.Send(&speechidentityv1.RecognizeRequest{Payload: &speechidentityv1.RecognizeRequest_Start{Start: &speechidentityv1.Start{
		SessionId: id, DeviceId: "phase6-live-device", StreamId: id, TraceId: id,
		Codec: "pcm_s16le", SampleRate: 16000, Channels: 1, EnableVoiceprint: false, MaxSentenceSilenceMs: 1200,
	}}}); err != nil {
		t.Fatalf("send real Speech Identity start: %v", err)
	}
	type receivedEvent struct {
		event *speechidentityv1.RecognizeEvent
		err   error
	}
	events := make(chan receivedEvent, 32)
	go func() {
		for {
			event, receiveErr := stream.Recv()
			events <- receivedEvent{event: event, err: receiveErr}
			if receiveErr != nil {
				return
			}
		}
	}()
	const frameBytes = 3200
	capturedAt := time.Now().UTC()
	for offset, seq := 0, uint64(1); offset < len(pcm); offset, seq = offset+frameBytes, seq+1 {
		end := min(offset+frameBytes, len(pcm))
		if err := stream.Send(&speechidentityv1.RecognizeRequest{Payload: &speechidentityv1.RecognizeRequest_Audio{Audio: &speechidentityv1.AudioFrame{
			Sequence: seq, CapturedAtMs: capturedAt.Add(time.Duration(seq-1) * 100 * time.Millisecond).UnixMilli(), Pcm: pcm[offset:end],
		}}}); err != nil {
			select {
			case received := <-events:
				if received.err != nil {
					t.Fatalf("send real Speech Identity frame %d: %v (server status: %v)", seq, err, received.err)
				}
			default:
			}
			t.Fatalf("send real Speech Identity frame %d: %v", seq, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err := stream.Send(&speechidentityv1.RecognizeRequest{Payload: &speechidentityv1.RecognizeRequest_Control{Control: &speechidentityv1.Control{Type: "stop"}}}); err != nil {
		t.Fatalf("send real Speech Identity stop: %v", err)
	}
	if err := stream.CloseSend(); err != nil {
		t.Fatalf("close real Speech Identity input: %v", err)
	}
	for {
		select {
		case <-ctx.Done():
			t.Fatalf("wait for real Speech Identity final: %v", ctx.Err())
		case received := <-events:
			if received.err != nil {
				t.Fatalf("receive real Speech Identity final: %v", received.err)
			}
			if phase6SpeechIdentityCommitted(received.event) && received.event.GetShouldSubmit() {
				return received.event
			}
			if received.event.GetType() == "completed" {
				t.Fatal("real Speech Identity completed without an admitted final")
			}
		}
	}
}

func TestPhase6LiveCutoverDependencyContracts(t *testing.T) {
	runtimeAddress := strings.TrimSpace(os.Getenv("DEVICE_GATEWAY_AGENT_GRPC_ADDRESS"))
	identityAddress := strings.TrimSpace(os.Getenv("DEVICE_GATEWAY_PHASE6_SPEECH_IDENTITY_GRPC_ADDRESS"))
	synthesisAddress := strings.TrimSpace(os.Getenv("DEVICE_GATEWAY_PHASE6_SPEECH_SYNTHESIS_GRPC_ADDRESS"))
	if runtimeAddress == "" || identityAddress == "" || synthesisAddress == "" {
		t.Skip("set real Runtime and Speech gRPC addresses to run the live cutover dependency gate")
	}
	cfg := testConfig()
	cfg.AgentRuntime.Enabled = true
	cfg.AgentRuntime.Address = runtimeAddress
	cfg.AgentRuntime.WorkloadID = config.DefaultAgentWorkloadID
	cfg.Phase6Gateway = config.Phase6Gateway{
		Mode:                    config.Phase6GatewayModeCutover,
		SpeechIdentityAddress:   identityAddress,
		SpeechIdentitySecurity:  config.Phase6GRPCSecurity{Mode: config.Phase6GRPCSecurityMesh},
		SpeechSynthesisAddress:  synthesisAddress,
		SpeechSynthesisSecurity: config.Phase6GRPCSecurity{Mode: config.Phase6GRPCSecurityMesh},
		GatewayInstanceID:       "phase6-live-contract-gate",
		RequestTimeout:          5 * time.Second,
	}
	ctx, cancel := context.WithTimeout(context.Background(), cfg.Phase6Gateway.RequestTimeout)
	defer cancel()
	if err := ValidatePhase6CutoverReadiness(ctx, cfg); err != nil {
		t.Fatalf("real Phase6 cutover dependency gate failed: %v", err)
	}
}

func TestPhase6DependencyCredentialsBuildMTLSClientCredentials(t *testing.T) {
	certFile, keyFile := writePhase6TestCertificate(t)

	creds, err := phase6DependencyCredentials(config.Phase6GRPCSecurity{
		Mode:            config.Phase6GRPCSecurityMTLS,
		CAFile:          certFile,
		CertificateFile: certFile,
		PrivateKeyFile:  keyFile,
		ServerName:      "localhost",
	})
	if err != nil {
		t.Fatal(err)
	}
	if creds == nil {
		t.Fatal("phase6DependencyCredentials() = nil, want mTLS transport credentials")
	}
}

func TestPhase6DependencyCredentialsRejectUnsafeConfigurations(t *testing.T) {
	certFile, _ := writePhase6TestCertificate(t)
	tests := []struct {
		name     string
		security config.Phase6GRPCSecurity
		want     string
	}{
		{
			name: "mtls without client certificate",
			security: config.Phase6GRPCSecurity{
				Mode:       config.Phase6GRPCSecurityMTLS,
				CAFile:     certFile,
				ServerName: "localhost",
			},
			want: "mtls requires client certificate",
		},
		{
			name: "mesh with app tls fields",
			security: config.Phase6GRPCSecurity{
				Mode:   config.Phase6GRPCSecurityMesh,
				CAFile: certFile,
			},
			want: "mesh mode must not also set app TLS fields",
		},
		{
			name: "tls without server name",
			security: config.Phase6GRPCSecurity{
				Mode:   config.Phase6GRPCSecurityTLS,
				CAFile: certFile,
			},
			want: "requires ca_file and server_name",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := phase6DependencyCredentials(tt.security)
			if err == nil {
				t.Fatal("phase6DependencyCredentials() error = nil, want fail-closed")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("phase6DependencyCredentials() error = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestPhase6CancelUsesSessionConnectionEpochFence(t *testing.T) {
	cfg := testConfig()
	cfg.Phase6Gateway = config.Phase6Gateway{
		Mode:              config.Phase6GatewayModeShadow,
		GatewayInstanceID: "gateway-test",
		RequestTimeout:    time.Second,
	}
	server := NewServerWithDependencies(cfg, observability.New(io.Discard), Dependencies{Phase6Store: phase6.NewMemoryStore()})
	defer server.Close()
	session := &Session{
		Context:       context.Background(),
		ID:            "session-phase6-cancel",
		TraceID:       "trace-phase6-cancel",
		TenantID:      cfg.Binding.TenantID,
		ProductID:     cfg.Binding.ProductID,
		DeviceID:      cfg.Binding.DeviceID,
		RobotDeviceID: cfg.Binding.RobotDeviceID,
		ConnectedAt:   time.Unix(3, 0).UTC(),
		server:        server,
		agentTurnID:   "turn-phase6-cancel",
		audioEpoch:    5,
		agentRevision: 7,
	}
	coordinator := newPhase6SessionCoordinator(session)

	terminals, err := coordinator.CancelActive(context.Background(), "DEVICE_CANCELLED")
	if err != nil {
		t.Fatalf("CancelActive() error = %v", err)
	}
	if len(terminals) != 1 || terminals[0].Kind != phase6.TerminalKindAgent {
		t.Fatalf("cancel terminals = %+v, want only the addressable agent terminal before Runtime admission", terminals)
	}
	for _, terminal := range terminals {
		if terminal.Status != phase6.TerminalStatusCancelled ||
			terminal.ConnectionEpoch != phase6SessionConnectionEpoch(session) ||
			terminal.ReasonCode != "DEVICE_CANCELLED" {
			t.Fatalf("cancel terminal = %+v, want session epoch fence and cancel reason", terminal)
		}
	}
}

func TestPhase6SynthesisCancelStopsOnlyMatchingRunDelivery(t *testing.T) {
	matchingCtx, matchingCancel := context.WithCancel(context.Background())
	defer matchingCancel()
	otherCtx, otherCancel := context.WithCancel(context.Background())
	defer otherCancel()
	session := &Session{phase6SynthesisCancels: map[string]phase6SynthesisCancellation{
		"delivery-1": {runID: "run-1", cancel: matchingCancel},
		"delivery-2": {runID: "run-2", cancel: otherCancel},
	}}
	if err := (phase6GRPCSynthesisPort{session: session}).Cancel(context.Background(), phase6.CancelRequest{
		Scope: phase6.Scope{RunID: "run-1"}, DeliveryID: "delivery-1",
	}); err != nil {
		t.Fatalf("Cancel() error = %v", err)
	}
	select {
	case <-matchingCtx.Done():
	case <-time.After(time.Second):
		t.Fatal("matching synthesis context was not cancelled")
	}
	select {
	case <-otherCtx.Done():
		t.Fatal("non-matching synthesis context was cancelled")
	default:
	}
}

type recordingPhase6Coordinator struct {
	calls chan phase6FinalASRInput
	err   error
}

func (c *recordingPhase6Coordinator) ProcessFinalASR(_ context.Context, input phase6FinalASRInput) (phase6.ProcessResult, error) {
	c.calls <- input
	if c.err != nil {
		return phase6.ProcessResult{}, c.err
	}
	return phase6.ProcessResult{
		TypedTurn: phase6.RuntimeTurn{FinalTurnID: "final-turn-test"},
		AgentTerminals: []phase6.TerminalRecord{{
			Kind:   phase6.TerminalKindAgent,
			Status: phase6.TerminalStatusAccepted,
		}},
		SurfaceEvents: []phase6.SurfaceEvent{{Revision: 1}},
	}, nil
}

func (c *recordingPhase6Coordinator) CancelActive(context.Context, string) ([]phase6.TerminalRecord, error) {
	return nil, nil
}

type phase6RuntimeContractFake struct {
	gatewayv1.UnimplementedGatewayRuntimeServiceServer
	turns                 chan *gatewayv1.GatewayTurn
	playbackTerminals     chan *gatewayv1.PlaybackTerminal
	deviceEffectTerminals chan *gatewayv1.DeviceEffectTerminal
	deviceToolTerminals   chan *gatewayv1.DeviceToolTerminal
	surfaceRevision       uint64
	surfaceEvents         []*gatewayv1.SurfaceEvent
	canonicalRunID        string
	playbackTerminalErr   error
}

type phase6AcceptedOnlyRuntimeFake struct {
	phase6RuntimeContractFake
}

func (s *phase6AcceptedOnlyRuntimeFake) OpenRuntimeTurn(stream gatewayv1.GatewayRuntimeService_OpenRuntimeTurnServer) error {
	command, err := stream.Recv()
	if err != nil {
		return err
	}
	turn := command.GetTurn()
	return stream.Send(&gatewayv1.GatewayRuntimeEvent{
		Context: &commonv1.RequestContext{RunId: "canonical-run-live", TurnId: turn.GetFinalTurnId()},
		Body: &gatewayv1.GatewayRuntimeEvent_RuntimeAccepted{RuntimeAccepted: &gatewayv1.RuntimeAccepted{
			RunId: "canonical-run-live", TurnId: turn.GetFinalTurnId(), Generation: 1,
		}},
	})
}

func (s *phase6RuntimeContractFake) GetSurfaceState(_ context.Context, request *gatewayv1.GetSurfaceStateRequest) (*gatewayv1.SurfaceStateResponse, error) {
	events := append([]*gatewayv1.SurfaceEvent(nil), s.surfaceEvents...)
	return &gatewayv1.SurfaceStateResponse{
		SurfaceId: request.GetSurfaceId(), Revision: s.surfaceRevision, Events: events,
	}, nil
}

func (s *phase6RuntimeContractFake) OpenRuntimeTurn(stream gatewayv1.GatewayRuntimeService_OpenRuntimeTurnServer) error {
	command, err := stream.Recv()
	if errors.Is(err, io.EOF) {
		return status.Error(codes.InvalidArgument, "missing GatewayTurn")
	}
	if err != nil {
		return err
	}
	turn := command.GetTurn()
	if turn == nil {
		return status.Error(codes.InvalidArgument, "missing GatewayTurn")
	}
	if len(turn.GetInput()) == 0 || strings.TrimSpace(turn.GetInputSha256()) == "" ||
		turn.GetDeviceCapabilitySnapshot() == nil {
		return status.Error(codes.InvalidArgument, "invalid GatewayTurn")
	}
	if s.turns != nil {
		select {
		case s.turns <- turn:
		default:
		}
	}
	responseContext := command.GetContext()
	if strings.TrimSpace(s.canonicalRunID) != "" {
		responseContext = &commonv1.RequestContext{
			RequestId: responseContext.GetRequestId(), TraceId: responseContext.GetTraceId(),
			DeviceId: responseContext.GetDeviceId(), SessionId: responseContext.GetSessionId(),
			RunId: s.canonicalRunID, TurnId: turn.GetFinalTurnId(),
		}
	}
	return stream.Send(&gatewayv1.GatewayRuntimeEvent{
		Context:     responseContext,
		RuntimeSeq:  1,
		EventId:     "runtime-event-tts",
		DeliverySeq: 257,
		Body: &gatewayv1.GatewayRuntimeEvent_TtsRequest{TtsRequest: &gatewayv1.TtsSynthesisRequest{
			SynthesisId:     "synthesis-canonical",
			OutputSegmentId: "segment-canonical",
			Text:            "合成回复",
			VoiceKey:        "voice-test",
			PresentationIntent: &affectivev1.PresentationIntent{
				Voice:         &affectivev1.VoicePresentation{Style: affectivev1.VoiceStyle_VOICE_STYLE_NEUTRAL},
				PolicyVersion: phase6.GatewayPolicyVersion,
				Confidence:    1,
			},
		}},
	})
}

func (s *phase6RuntimeContractFake) SubmitPlaybackTerminal(_ context.Context, request *gatewayv1.SubmitPlaybackTerminalRequest) (*commonv1.Ack, error) {
	if s.playbackTerminalErr != nil {
		return nil, s.playbackTerminalErr
	}
	if request.GetTerminal() == nil || request.GetTerminal().GetTerminal() == nil {
		return &commonv1.Ack{Accepted: false, Error: &commonv1.ErrorStatus{ReasonCode: "missing_playback_terminal"}}, nil
	}
	if s.playbackTerminals != nil {
		select {
		case s.playbackTerminals <- request.GetTerminal():
		default:
		}
	}
	return &commonv1.Ack{Accepted: true, ResourceId: request.GetTerminal().GetPlaybackId(), Version: 1}, nil
}

func (s *phase6RuntimeContractFake) SubmitDeviceEffectTerminal(_ context.Context, request *gatewayv1.SubmitDeviceEffectTerminalRequest) (*commonv1.Ack, error) {
	if request.GetTerminal() == nil || request.GetTerminal().GetTerminal() == nil {
		return &commonv1.Ack{Accepted: false, Error: &commonv1.ErrorStatus{ReasonCode: "missing_device_terminal"}}, nil
	}
	if s.deviceEffectTerminals != nil {
		select {
		case s.deviceEffectTerminals <- request.GetTerminal():
		default:
		}
	}
	return &commonv1.Ack{Accepted: true, ResourceId: request.GetTerminal().GetEffectId(), Version: 1}, nil
}

func (s *phase6RuntimeContractFake) SubmitDeviceToolTerminal(_ context.Context, request *gatewayv1.SubmitDeviceToolTerminalRequest) (*commonv1.Ack, error) {
	if request.GetTerminal() == nil || request.GetTerminal().GetTerminal() == nil {
		return &commonv1.Ack{Accepted: false, Error: &commonv1.ErrorStatus{ReasonCode: "missing_device_tool_terminal"}}, nil
	}
	if s.deviceToolTerminals != nil {
		select {
		case s.deviceToolTerminals <- request.GetTerminal():
		default:
		}
	}
	return &commonv1.Ack{Accepted: true, ResourceId: request.GetTerminal().GetActionId(), Version: 1}, nil
}

type phase6SpeechIdentityContractFake struct {
	speechidentityv1.UnimplementedRealtimeSpeechServiceServer
	finalText         string
	finalOnStop       bool
	events            chan *speechidentityv1.AudioFrame
	initializationErr error
}

func (s *phase6SpeechIdentityContractFake) Recognize(stream speechidentityv1.RealtimeSpeechService_RecognizeServer) error {
	started := false
	for {
		request, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			if !started {
				return status.Error(codes.InvalidArgument, "missing start")
			}
			return nil
		}
		if err != nil {
			return err
		}
		if start := request.GetStart(); start != nil {
			if strings.TrimSpace(start.GetDeviceId()) == "" || start.GetCodec() != "pcm_s16le" ||
				start.GetSampleRate() != 16000 || start.GetChannels() != 1 {
				return status.Error(codes.InvalidArgument, "invalid speech start")
			}
			started = true
			if s.initializationErr != nil {
				return s.initializationErr
			}
			continue
		}
		if audio := request.GetAudio(); audio != nil {
			if !started {
				return status.Error(codes.InvalidArgument, "audio before start")
			}
			if s.events != nil {
				select {
				case s.events <- audio:
				default:
				}
			}
			if s.finalOnStop {
				continue
			}
			return s.sendFinal(stream)
		}
		if control := request.GetControl(); control != nil {
			if control.GetType() != "stop" {
				return status.Error(codes.InvalidArgument, "unsupported control")
			}
			if s.finalOnStop {
				return s.sendFinal(stream)
			}
		}
	}
}

func (s *phase6SpeechIdentityContractFake) sendFinal(stream speechidentityv1.RealtimeSpeechService_RecognizeServer) error {
	text := firstNonEmpty(s.finalText, "speech identity final")
	if err := stream.Send(&speechidentityv1.RecognizeEvent{
		Type: "final", SessionId: "session", DeviceId: "device", SentenceId: 1, Revision: 1,
		Text: text, Identity: "accepted", ShouldSubmit: true, DecisionReason: "semantic_eou",
		UtteranceId: "utterance-speech-grpc", ObservedUnixMs: time.Now().UTC().UnixMilli(),
	}); err != nil {
		return err
	}
	return stream.Send(&speechidentityv1.RecognizeEvent{Type: "completed"})
}

type phase6SynthesisContractFake struct {
	speechsynthesisv1.UnimplementedSpeechSynthesisServiceServer
	texts         chan string
	rates         chan float64
	omitCompleted bool
	beforePCM     <-chan struct{}
	afterPCM      <-chan struct{}
}

func (s *phase6SynthesisContractFake) Synthesize(stream speechsynthesisv1.SpeechSynthesisService_SynthesizeServer) error {
	started := false
	var text string
	for {
		request, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			if !started {
				return status.Error(codes.InvalidArgument, "missing synthesis start")
			}
			break
		}
		if err != nil {
			return err
		}
		if start := request.GetStart(); start != nil {
			if strings.TrimSpace(start.GetRequestId()) == "" {
				return status.Error(codes.InvalidArgument, "missing synthesis request id")
			}
			if s.rates != nil {
				select {
				case s.rates <- start.GetRate():
				default:
				}
			}
			started = true
			continue
		}
		if part := request.GetText(); part != nil {
			text += part.GetText()
			continue
		}
		if request.GetFinish() != nil {
			break
		}
	}
	if !started || strings.TrimSpace(text) == "" {
		return status.Error(codes.InvalidArgument, "missing synthesis text")
	}
	if s.texts != nil {
		select {
		case s.texts <- text:
		default:
		}
	}
	if s.beforePCM != nil {
		select {
		case <-s.beforePCM:
		case <-stream.Context().Done():
			return stream.Context().Err()
		}
	}
	if err := stream.Send(&speechsynthesisv1.SynthesizeEvent{
		Type:       "audio",
		Pcm:        []byte{1, 2, 3, 4},
		SampleRate: 24000,
		Channels:   1,
		Codec:      "pcm_s16le",
	}); err != nil {
		return err
	}
	if s.afterPCM != nil {
		select {
		case <-s.afterPCM:
		case <-stream.Context().Done():
			return stream.Context().Err()
		}
	}
	if s.omitCompleted {
		return nil
	}
	return stream.Send(&speechsynthesisv1.SynthesizeEvent{Type: "completed"})
}

func startPhase6GatewayRuntimeServer(t *testing.T, service gatewayv1.GatewayRuntimeServiceServer) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer()
	health := healthgrpc.NewServer()
	health.SetServingStatus("", healthpb.HealthCheckResponse_SERVING)
	healthpb.RegisterHealthServer(server, health)
	gatewayv1.RegisterGatewayRuntimeServiceServer(server, service)
	go func() {
		_ = server.Serve(listener)
	}()
	t.Cleanup(func() {
		server.Stop()
		_ = listener.Close()
	})
	return listener.Addr().String()
}

func startPhase6SpeechIdentityServer(t *testing.T, service speechidentityv1.RealtimeSpeechServiceServer) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer()
	health := healthgrpc.NewServer()
	health.SetServingStatus("", healthpb.HealthCheckResponse_SERVING)
	healthpb.RegisterHealthServer(server, health)
	speechidentityv1.RegisterRealtimeSpeechServiceServer(server, service)
	go func() {
		_ = server.Serve(listener)
	}()
	t.Cleanup(func() {
		server.Stop()
		_ = listener.Close()
	})
	return listener.Addr().String()
}

func startPhase6SynthesisServer(t *testing.T, service speechsynthesisv1.SpeechSynthesisServiceServer) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer()
	health := healthgrpc.NewServer()
	health.SetServingStatus("", healthpb.HealthCheckResponse_SERVING)
	healthpb.RegisterHealthServer(server, health)
	speechsynthesisv1.RegisterSpeechSynthesisServiceServer(server, service)
	go func() {
		_ = server.Serve(listener)
	}()
	t.Cleanup(func() {
		server.Stop()
		_ = listener.Close()
	})
	return listener.Addr().String()
}

func startPhase6HealthOnlyServer(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer()
	health := healthgrpc.NewServer()
	health.SetServingStatus("", healthpb.HealthCheckResponse_SERVING)
	healthpb.RegisterHealthServer(server, health)
	go func() {
		_ = server.Serve(listener)
	}()
	t.Cleanup(func() {
		server.Stop()
		_ = listener.Close()
	})
	return listener.Addr().String()
}

func writePhase6TestCertificate(t *testing.T) (string, string) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "localhost"},
		NotBefore:             time.Now().Add(-time.Minute),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		IsCA:                  true,
		BasicConstraintsValid: true,
	}
	certDER, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certFile := filepath.Join(dir, "cert.pem")
	keyFile := filepath.Join(dir, "key.pem")
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}), 0o600); err != nil {
		t.Fatal(err)
	}
	return certFile, keyFile
}

func assertPhase6Terminal(t *testing.T, terminals []phase6.TerminalRecord, kind phase6.TerminalKind, status phase6.TerminalStatus) phase6.TerminalRecord {
	t.Helper()
	for _, terminal := range terminals {
		if terminal.Kind == kind && terminal.Status == status {
			return terminal
		}
	}
	t.Fatalf("terminals = %+v, want %s/%s", terminals, kind, status)
	return phase6.TerminalRecord{}
}

func TestPhase6DeviceToolBudgetDoesNotUseRPCDialTimeout(t *testing.T) {
	cfg := testConfig()
	cfg.AgentRuntime.DialTimeout = 5 * time.Second
	cfg.Phase6Gateway.RequestTimeout = 90 * time.Second
	session := &Session{ID: "budget-session", DeviceID: "budget-device", ProductID: "product", server: &Server{config: cfg}}
	session.setMCPCatalog(map[string]MCPTool{"bounded_motion": {Name: "bounded_motion", InputSchema: map[string]any{"type": "object"}}}, time.Now())
	snapshot, err := (phase6SessionCapabilities{session: session}).Resolve(context.Background(), phase6.Scope{SessionID: session.ID, DeviceID: session.DeviceID, ConnectionEpoch: 1})
	if err != nil || len(snapshot.DeviceTools) != 1 {
		t.Fatalf("snapshot: %+v, err=%v", snapshot, err)
	}
	tool := snapshot.DeviceTools[0]
	if tool.DefaultTimeoutMS != 90000 || tool.MaximumTimeoutMS != 90000 {
		t.Fatalf("operation budget unexpectedly clamped by dial timeout: %+v", tool)
	}
	session.server.config.Phase6Gateway.RequestTimeout = 0
	if session.server.deviceToolExecutionTimeout() != config.DefaultPhase6RequestTimeout {
		t.Fatal("missing operation budget must retain bounded default")
	}
}

func TestPhase6GatewayTTSPlaybackBoundary(t *testing.T) {
	yes, no := true, false
	for _, tc := range []struct {
		name      string
		final     *bool
		wantFinal bool
	}{
		{"legacy", nil, true}, {"continuation", &no, false}, {"last", &yes, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			event := &gatewayv1.GatewayRuntimeEvent{Body: &gatewayv1.GatewayRuntimeEvent_TtsRequest{TtsRequest: &gatewayv1.TtsSynthesisRequest{Text: "一句话。", FinalSentence: tc.final}}}
			mapped, ok, err := phase6RuntimeEventFromGateway(event, phase6.RuntimeTurn{RunID: "run-1", TurnID: "turn-1"})
			if err != nil || !ok || !mapped.Output.Final {
				t.Fatalf("map: %+v %v %v", mapped, ok, err)
			}
			wire := phase6PlaybackTTS(phase6.PlaybackRequest{ContinuePlayback: mapped.Output.ContinuePlayback})
			if wire.FinalSentence != tc.wantFinal {
				t.Fatalf("final_sentence = %v, want %v", wire.FinalSentence, tc.wantFinal)
			}
		})
	}
}
