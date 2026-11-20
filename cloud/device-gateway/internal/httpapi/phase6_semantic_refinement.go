package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"
)

// A refinement can only shorten an existing HOLD, never replace its timer.
// Admission is fenced by the same generation as the primary detector.
func (s *Session) refinePhase6SemanticEOU(turnID string, generation uint64, text string) {
	base := strings.TrimRight(strings.TrimSpace(s.server.config.AgentRuntime.ManagementURL), "/")
	if base == "" || s.server.config.InternalToken == "" {
		return
	}
	timeout := s.server.config.Phase6Gateway.SemanticEOUTimeout
	if timeout <= 0 {
		timeout = 250 * time.Millisecond
	}
	budget := min(650*time.Millisecond, s.phase6SemanticEOUWeakHold()-timeout-50*time.Millisecond)
	if budget <= 0 {
		return
	}
	state := &s.phase6SemanticEOU
	state.mu.Lock()
	if state.closed || state.admitted || state.clientTurnID != turnID || state.generation != generation {
		state.mu.Unlock()
		return
	}
	deadline := time.Now().Add(budget)
	if !state.hardDeadline.IsZero() && deadline.After(state.hardDeadline) {
		deadline = state.hardDeadline
	}
	if !state.holdDeadline.IsZero() && deadline.After(state.holdDeadline) {
		deadline = state.holdDeadline
	}
	state.mu.Unlock()
	ctx, cancel := context.WithDeadline(s.Context, deadline)
	defer cancel()
	body, _ := json.Marshal(map[string]any{"text": text, "device_id": s.DeviceID, "session_id": s.ID, "turn_id": turnID, "deadline_unix_ms": deadline.UnixMilli()})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/internal/gateway/v1/semantic-eou/refine", bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Gateway-Media-Token", s.server.config.InternalToken)
	started := time.Now()
	response, err := http.DefaultClient.Do(req)
	complete := false
	if err == nil {
		defer response.Body.Close()
		if response.StatusCode == http.StatusOK {
			var result struct {
				Complete bool `json:"is_complete"`
			}
			if json.NewDecoder(io.LimitReader(response.Body, 1024)).Decode(&result) == nil {
				complete = result.Complete
			}
		}
	}
	s.server.trace(s.Context, "device_gateway.phase6.semantic_eou.refinement", s.ID, map[string]any{"client_turn_id": turnID, "generation": generation, "is_complete": complete, "duration_ms": time.Since(started).Milliseconds(), "deadline_expired": ctx.Err() != nil})
	if complete && ctx.Err() == nil {
		s.admitPhase6SemanticEOU(turnID, generation, "semantic_eou_refined_complete")
	}
}
