package httpapi

import (
	"context"
	"io"
	"testing"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
	gatewayv1 "device-gateway/api/gen/canonical/gateway/v1"
	"device-gateway/internal/config"
	"device-gateway/internal/observability"
	"device-gateway/internal/phase6"
	"device-gateway/internal/robot"
	"google.golang.org/protobuf/proto"
)

func TestPhase6CanonicalSpeechBoundariesReachDevice(t *testing.T) {
	for _, tc := range []struct {
		lane       gatewayv1.SpeechOutputLane
		final      *bool
		physical   bool
		deviceLane agentv1.OutputLane
	}{
		{gatewayv1.SpeechOutputLane_SPEECH_OUTPUT_LANE_QUICK_BRIDGE, proto.Bool(true), false, agentv1.OutputLane_OUTPUT_QUICK_BRIDGE},
		{gatewayv1.SpeechOutputLane_SPEECH_OUTPUT_LANE_MAIN, proto.Bool(false), false, agentv1.OutputLane_OUTPUT_MAIN},
		{gatewayv1.SpeechOutputLane_SPEECH_OUTPUT_LANE_MAIN, proto.Bool(true), true, agentv1.OutputLane_OUTPUT_MAIN},
		{gatewayv1.SpeechOutputLane_SPEECH_OUTPUT_LANE_UNSPECIFIED, nil, true, agentv1.OutputLane_OUTPUT_LANE_UNSPECIFIED},
	} {
		event := &gatewayv1.GatewayRuntimeEvent{Body: &gatewayv1.GatewayRuntimeEvent_TtsRequest{TtsRequest: &gatewayv1.TtsSynthesisRequest{Text: "收到。", OutputSegmentId: "segment", OutputLane: tc.lane, FinalSentence: tc.final}}}
		mapped, ok, err := phase6RuntimeEventFromGateway(event, phase6.RuntimeTurn{RunID: "run", TurnID: "turn"})
		if err != nil || !ok {
			t.Fatal(err)
		}
		tts := phase6PlaybackTTS(phase6.PlaybackRequest{OutputLane: mapped.Output.OutputLane, ContinuePlayback: mapped.Output.ContinuePlayback, Generation: 7})
		if devicePCMFinalSentence(tts) != tc.physical || tts.GetLane() != tc.deviceLane || tts.GetPlaybackGeneration() != 7 {
			t.Fatalf("boundary lost: %+v", tts)
		}
	}
}

func TestPhase6SentenceTransitionPreservesLogicalOutput(t *testing.T) {
	mapOutput := func(output, segment, run string) phase6.TextOutput {
		t.Helper()
		e := &gatewayv1.GatewayRuntimeEvent{Body: &gatewayv1.GatewayRuntimeEvent_TtsRequest{TtsRequest: &gatewayv1.TtsSynthesisRequest{Text: "正文", OutputId: output, OutputSegmentId: segment}}}
		v, ok, err := phase6RuntimeEventFromGateway(e, phase6.RuntimeTurn{RunID: run, TurnID: "turn"})
		if err != nil || !ok {
			t.Fatal(err)
		}
		return v.Output
	}
	a, b := mapOutput("main", "sentence1", "run"), mapOutput("main", "sentence2", "run")
	if a.OutputID != b.OutputID || a.OutputSegmentID == b.OutputSegmentID {
		t.Fatal("same-output continuation lost ownership")
	}
	if a.OutputID == mapOutput("quick", "sentence1", "run").OutputID || a.OutputID == mapOutput("main", "sentence1", "other-run").OutputID {
		t.Fatal("ownership leaked across output/run")
	}
	if mapOutput("", "sentence1", "run").OutputID == mapOutput("", "sentence2", "run").OutputID {
		t.Fatal("invented legacy continuation")
	}
}

type budgetPhase6Coordinator struct {
	deadline time.Time
	err      error
}

func (b *budgetPhase6Coordinator) ProcessFinalASR(ctx context.Context, _ phase6FinalASRInput) (phase6.ProcessResult, error) {
	b.deadline, _ = ctx.Deadline()
	b.err = ctx.Err()
	return phase6.ProcessResult{}, nil
}
func (*budgetPhase6Coordinator) CancelActive(context.Context, string) ([]phase6.TerminalRecord, error) {
	return nil, nil
}

func TestPhase6StreamingTurnBudgetIndependentOfRPC(t *testing.T) {
	for _, parentBudget := range []time.Duration{0, 2 * time.Second} {
		cfg := testConfig()
		cfg.Phase6Gateway = config.Phase6Gateway{Mode: config.Phase6GatewayModeShadow, RequestTimeout: time.Second, TurnTimeout: 60 * time.Second}
		spy := &budgetPhase6Coordinator{}
		server := NewServerWithDependencies(cfg, observability.New(io.Discard), Dependencies{Phase6Factory: func(*Session) phase6FinalTurnCoordinator { return spy }})
		parent := context.Background()
		cancel := func() {}
		if parentBudget > 0 {
			parent, cancel = context.WithTimeout(parent, parentBudget)
		}
		session := newSessionWithProtocolAndAgentID(parent, server, cfg.Binding, nil, robot.InteractionParam{}, "", "", sessionProtocolAIUI)
		started := time.Now()
		session.processPhase6FinalASR(parent, phase6FinalASRInput{ClientTurnID: "turn", AudioEpoch: 1, Revision: 1, Text: "hello"})
		want := 60 * time.Second
		if parentBudget > 0 {
			want = parentBudget
		}
		remaining := spy.deadline.Sub(started)
		if spy.err != nil || remaining < want-time.Second || remaining > want+time.Second {
			t.Fatalf("budget=%s err=%v", remaining, spy.err)
		}
		cancel()
		server.Close()
	}
}
