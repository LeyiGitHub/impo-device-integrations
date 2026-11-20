package httpapi

import (
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
	"device-gateway/internal/robot"
)

const (
	agentSkillPresentationKind          = "skill_presentation"
	agentSkillPresentationTool          = "ui.activity_present"
	agentSkillPresentationMinConfidence = 0.5
	agentSkillPresentationMinTTL        = 500 * time.Millisecond
	agentSkillPresentationMaxTTL        = 5 * time.Second
)

var agentSkillPresentationValuePattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)
var agentSkillPresentationIDPattern = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)

// handleAgentSkillPresentation delivers an ephemeral, product-neutral visual
// cue. It deliberately has no result callback: only the later MCP task action
// represents real work. The fixed ui.activity_present capability prevents a
// presentation plan from becoming an arbitrary device tool invocation.
func (s *Session) handleAgentSkillPresentation(intent *agentv1.BodyIntent, parameters map[string]any, now time.Time) bool {
	if !strings.EqualFold(strings.TrimSpace(robot.StringFromAny(parameters["kind"])), agentSkillPresentationKind) {
		return false
	}
	presentationID, target, state, ttl, reason, ok := s.resolveAgentSkillPresentation(intent, parameters, now)
	if !ok {
		s.server.log(s.Context, "device_gateway.agent_runtime.skill_presentation_ignored", s.ID, map[string]any{
			"run_id": bodyIntentRunID(intent), "reason": reason,
			"presentation_id": strings.TrimSpace(robot.StringFromAny(parameters["presentation_id"])),
			"target":          strings.TrimSpace(robot.StringFromAny(parameters["target"])),
		})
		return true
	}
	if !s.hasMCPTool(agentSkillPresentationTool) {
		s.server.log(s.Context, "device_gateway.agent_runtime.skill_presentation_ignored", s.ID, map[string]any{
			"run_id": bodyIntentRunID(intent), "reason": "capability_unavailable", "target": target,
		})
		return true
	}
	commandID := newID("skill_presentation")
	if _, _, err := s.server.dispatchMCP(s, commandID, "tools/call", map[string]any{
		"name": agentSkillPresentationTool,
		"arguments": map[string]any{
			"presentation_id": presentationID,
			"target":          target,
			"state":           state,
			"ttl_ms":          ttl.Milliseconds(),
		},
	}); err != nil {
		s.server.warn(s.Context, "device_gateway.agent_runtime.skill_presentation_dispatch_failed", s.ID, map[string]any{
			"run_id": bodyIntentRunID(intent), "presentation_id": presentationID, "target": target, "error": err.Error(),
		})
		return true
	}
	s.server.log(s.Context, "device_gateway.agent_runtime.skill_presentation_dispatched", s.ID, map[string]any{
		"run_id": bodyIntentRunID(intent), "presentation_id": presentationID, "target": target,
		"state": state, "ttl_ms": ttl.Milliseconds(), "confidence": intent.GetConfidence(),
	})
	s.writeDevConsoleRuntimeEvent("skill_presentation", map[string]any{
		"run_id": bodyIntentRunID(intent), "presentation_id": presentationID, "target": target,
		"state": state, "ttl_ms": ttl.Milliseconds(),
	})
	return true
}

func (s *Session) resolveAgentSkillPresentation(intent *agentv1.BodyIntent, parameters map[string]any, now time.Time) (string, string, string, time.Duration, string, bool) {
	if intent == nil || intent.GetExecution() == nil {
		return "", "", "", 0, "missing_execution", false
	}
	execution := intent.GetExecution()
	runID := strings.TrimSpace(execution.GetRunId())
	s.agentStateMu.Lock()
	currentRunID, currentGeneration := strings.TrimSpace(s.agentRunID), s.agentGeneration
	s.agentStateMu.Unlock()
	if runID == "" || runID != currentRunID {
		return "", "", "", 0, "stale_run", false
	}
	if execution.GetGeneration() == 0 || execution.GetGeneration() != currentGeneration {
		return "", "", "", 0, "stale_generation", false
	}
	validUntil := time.UnixMilli(intent.GetValidUntilUnixMs())
	if intent.GetValidUntilUnixMs() <= 0 || !now.Before(validUntil) {
		return "", "", "", 0, "expired", false
	}
	if intent.GetConfidence() < agentSkillPresentationMinConfidence {
		return "", "", "", 0, "low_confidence", false
	}
	presentationID := strings.TrimSpace(robot.StringFromAny(parameters["presentation_id"]))
	target := strings.TrimSpace(robot.StringFromAny(parameters["target"]))
	state := strings.TrimSpace(robot.StringFromAny(parameters["state"]))
	if !agentSkillPresentationIDPattern.MatchString(presentationID) {
		return "", "", "", 0, "invalid_presentation_id", false
	}
	if !agentSkillPresentationValuePattern.MatchString(target) {
		return "", "", "", 0, "invalid_target", false
	}
	if !agentSkillPresentationValuePattern.MatchString(state) {
		return "", "", "", 0, "invalid_state", false
	}
	ttl, ok := skillPresentationDuration(parameters["ttl_ms"])
	if !ok {
		return "", "", "", 0, "invalid_ttl", false
	}
	return presentationID, target, state, ttl, "", true
}

func skillPresentationDuration(value any) (time.Duration, bool) {
	raw := strings.TrimSpace(robot.StringFromAny(value))
	if raw == "" {
		return 0, false
	}
	milliseconds, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(milliseconds) || math.IsInf(milliseconds, 0) {
		return 0, false
	}
	duration := time.Duration(milliseconds * float64(time.Millisecond))
	if duration < agentSkillPresentationMinTTL || duration > agentSkillPresentationMaxTTL {
		return 0, false
	}
	return duration, true
}
