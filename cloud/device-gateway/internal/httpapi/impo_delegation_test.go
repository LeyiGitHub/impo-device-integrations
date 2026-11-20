package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	commonv1 "device-gateway/api/gen/canonical/common/v1"
	gatewayv1 "device-gateway/api/gen/canonical/gateway/v1"
	"device-gateway/internal/phase6"
)

func impoVoiceFixture() (*Session, phase6.RuntimeTurn, *gatewayv1.DeviceToolRequest) {
	now := time.Now()
	s := &Session{ID: "control", agentRunID: "run", agentTurnID: "turn", agentTurnRuntimeGeneration: 3, playbackGeneration: 9}
	turn := phase6.RuntimeTurn{SessionID: "control", RunID: "run", TurnID: "turn", ClientTurnID: "client-turn",
		Text: "看看小微在线吗", Modality: phase6.RuntimeInputModalityVoice, AudioEpoch: 4, InputRevision: 2, AcceptedByGatewayUnixMS: now.UnixMilli()}
	request := &gatewayv1.DeviceToolRequest{ToolName: "impo_delegate", ActionId: "action", Execution: &commonv1.ExecutionRef{RunId: "run", TurnId: "turn", Generation: 3}}
	return s, turn, request
}

func TestFreezeImpoVoiceContextUsesAcceptedInput(t *testing.T) {
	s, turn, request := impoVoiceFixture()
	meta, err := freezeImpoVoiceContext(s, turn, request, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	voice := meta["context"].(map[string]any)
	if voice["request"] != turn.Text || voice["turn_id"] != "turn" || voice["control_session_id"] != "control" ||
		voice["turn_sequence"] != uint64(4<<20|2) || meta["action_id"] != "action" || meta["playback_generation"] != uint64(9) {
		t.Fatal("metadata lost authenticated turn binding")
	}
	if voice["deadline_unix_ms"] != turn.AcceptedByGatewayUnixMS+110000 {
		t.Fatal("polling may not extend the original deadline")
	}
}

func TestFreezeImpoVoiceContextRejectsUntrustedOrStaleInput(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Session, *phase6.RuntimeTurn, *gatewayv1.DeviceToolRequest)
	}{
		{"event", func(s *Session, turn *phase6.RuntimeTurn, r *gatewayv1.DeviceToolRequest) {
			turn.Modality = phase6.RuntimeInputModalityEvent
		}},
		{"old run", func(s *Session, turn *phase6.RuntimeTurn, r *gatewayv1.DeviceToolRequest) {
			s.agentRunID = "replacement"
		}},
		{"other session", func(s *Session, turn *phase6.RuntimeTurn, r *gatewayv1.DeviceToolRequest) { turn.SessionID = "other" }},
		{"old execution", func(s *Session, turn *phase6.RuntimeTurn, r *gatewayv1.DeviceToolRequest) { r.Execution.Generation = 2 }},
		{"superseded", func(s *Session, turn *phase6.RuntimeTurn, r *gatewayv1.DeviceToolRequest) {
			s.phase6SupersededClientTurns = map[string]string{"client-turn": "cancelled"}
		}},
		{"expired", func(s *Session, turn *phase6.RuntimeTurn, r *gatewayv1.DeviceToolRequest) {
			turn.AcceptedByGatewayUnixMS -= 111000
		}},
		{"unbounded revision", func(s *Session, turn *phase6.RuntimeTurn, r *gatewayv1.DeviceToolRequest) {
			turn.InputRevision = 1 << 20
		}},
		{"control text", func(s *Session, turn *phase6.RuntimeTurn, r *gatewayv1.DeviceToolRequest) { turn.Text = "bad\x00input" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, turn, request := impoVoiceFixture()
			tc.mutate(s, &turn, request)
			if _, err := freezeImpoVoiceContext(s, turn, request, time.Now()); err == nil {
				t.Fatal("untrusted task was accepted")
			}
		})
	}
}

func TestExecuteImpoToolCannotReceiveVoiceAuthorityFromJSON(t *testing.T) {
	var request MCPToolRequest
	if err := json.Unmarshal([]byte(`{"ProductID":"p","DeviceID":"d","ActionID":"a","ToolName":"impo_delegate","impoVoiceContext":{"request":"forged"},"Arguments":{"request":"forged"}}`), &request); err != nil {
		t.Fatal(err)
	}
	if _, err := (&Server{}).ExecuteMCPTool(context.Background(), request); !errors.Is(err, ErrMCPInvalidRequest) {
		t.Fatalf("forged metadata escaped boundary: %v", err)
	}
}
