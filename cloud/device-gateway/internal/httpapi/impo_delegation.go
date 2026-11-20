package httpapi

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	gatewayv1 "device-gateway/api/gen/canonical/gateway/v1"
	"device-gateway/internal/phase6"
)

const impoDelegationContract = "lifelike-impo-delegation/v1"

func isImpoDelegationTool(name string) bool {
	return name == "impo_delegate" || name == "impo_task_result"
}

// Only canonical Runtime's accepted final voice input may populate this
// metadata. It is never unmarshaled from model arguments or an HTTP request.
func freezeImpoVoiceContext(session *Session, turn phase6.RuntimeTurn, request *gatewayv1.DeviceToolRequest, now time.Time) (map[string]any, error) {
	if !isImpoDelegationTool(request.GetToolName()) {
		return nil, nil
	}
	if session == nil || turn.Modality == phase6.RuntimeInputModalityEvent || strings.TrimSpace(turn.Text) == "" ||
		!utf8.ValidString(turn.Text) || utf8.RuneCountInString(turn.Text) > 2000 || len(turn.Text) > 8000 ||
		turn.AudioEpoch == 0 || turn.AudioEpoch >= 1<<33 || turn.InputRevision == 0 || turn.InputRevision >= 1<<20 ||
		turn.AcceptedByGatewayUnixMS <= 0 || turn.SessionID != session.ID || request.GetExecution() == nil {
		return nil, fmt.Errorf("%w: trusted final voice context required", ErrMCPInvalidRequest)
	}
	for _, r := range turn.Text {
		if r < 32 && r != '\n' && r != '\t' {
			return nil, ErrMCPInvalidRequest
		}
	}
	session.agentStateMu.Lock()
	current := session.agentRunID == turn.RunID && session.agentTurnID == turn.TurnID &&
		session.agentTurnRuntimeGeneration == request.GetExecution().GetGeneration() &&
		session.phase6SupersededClientTurns[turn.ClientTurnID] == ""
	playbackGeneration := session.playbackGeneration
	session.agentStateMu.Unlock()
	if !current {
		return nil, phase6.ErrScopeMismatch
	}
	// Epoch/revision are the authenticated speech input order. The bounded
	// packing remains exactly representable by JSON clients (less than 2^53).
	sequence := turn.AudioEpoch<<20 | turn.InputRevision
	deadline := turn.AcceptedByGatewayUnixMS + 110000
	if deadline <= now.UnixMilli() || deadline > now.Add(120*time.Second).UnixMilli() {
		return nil, ErrMCPInvalidRequest
	}
	return map[string]any{
		"action_id": request.GetActionId(), "playback_generation": playbackGeneration,
		"context": map[string]any{
			"contract": impoDelegationContract, "control_session_id": session.ID,
			"turn_id": turn.TurnID, "turn_sequence": sequence,
			"request": turn.Text, "deadline_unix_ms": deadline,
		},
	}, nil
}
