package httpapi

import (
	"math"
	"strconv"
	"strings"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
	"device-gateway/internal/robot"
)

const (
	agentExpressionMinConfidence = 0.55
	agentExpressionMaxDuration   = 5 * time.Second
)

var agentExpressionCandidates = map[string][]string{
	"HAPPY":     {"开心", "大笑"},
	"SAD":       {"伤心", "撒娇"},
	"STRESS":    {"撒娇", "伤心", "等待"},
	"ANGRY":     {"生气", "伤心"},
	"CONFUSED":  {"等待", "聆听"},
	"CURIOUS":   {"等待", "聆听"},
	"SURPRISED": {"大笑", "开心"},
}

var knownDeviceExpressions = []string{
	"开心", "大笑", "伤心", "撒娇", "等待", "生气", "聆听", "说话", "休眠",
}

func (s *Session) handleAgentBodyIntent(intent *agentv1.BodyIntent) {
	if s == nil || s.server == nil {
		return
	}
	parameters := map[string]any{}
	if intent != nil && intent.GetParameters() != nil {
		parameters = intent.GetParameters().AsMap()
	}
	if s.handleAgentSkillPresentation(intent, parameters, time.Now()) {
		return
	}
	emotion, duration, reason, ok := s.resolveAgentExpression(intent, parameters, time.Now())
	if !ok {
		s.server.log(s.Context, "device_gateway.agent_runtime.body_intent_ignored", s.ID, map[string]any{
			"run_id": bodyIntentRunID(intent), "intent": bodyIntentName(intent), "reason": reason,
		})
		return
	}
	s.server.log(s.Context, "device_gateway.agent_runtime.expression_selected", s.ID, map[string]any{
		"run_id": bodyIntentRunID(intent), "emotion": emotion, "duration_ms": duration.Milliseconds(),
		"semantic_expression": strings.TrimSpace(robot.StringFromAny(parameters["semantic_expression"])),
		"confidence":          intent.GetConfidence(),
	})
	s.setDeviceEmotionLease(emotion, duration, deviceEmotionPriorityDialog, "agent_body_intent")
}

func (s *Session) resolveAgentExpression(intent *agentv1.BodyIntent, parameters map[string]any, now time.Time) (string, time.Duration, string, bool) {
	if intent == nil || intent.GetExecution() == nil {
		return "", 0, "missing_execution", false
	}
	execution := intent.GetExecution()
	runID := strings.TrimSpace(execution.GetRunId())
	s.agentStateMu.Lock()
	currentRunID, currentGeneration := strings.TrimSpace(s.agentRunID), s.agentGeneration
	s.agentStateMu.Unlock()
	if runID == "" || runID != currentRunID {
		return "", 0, "stale_run", false
	}
	if execution.GetGeneration() == 0 || execution.GetGeneration() != currentGeneration {
		return "", 0, "stale_generation", false
	}
	validUntil := time.UnixMilli(intent.GetValidUntilUnixMs())
	if intent.GetValidUntilUnixMs() <= 0 || !now.Before(validUntil) {
		return "", 0, "expired", false
	}
	if intent.GetConfidence() < agentExpressionMinConfidence {
		return "", 0, "low_confidence", false
	}
	if !strings.EqualFold(strings.TrimSpace(robot.StringFromAny(parameters["kind"])), "expression") {
		return "", 0, "unsupported_kind", false
	}
	semantic := strings.ToUpper(strings.TrimSpace(robot.StringFromAny(parameters["semantic_expression"])))
	if semantic == "" {
		semantic = strings.ToUpper(strings.TrimSpace(robot.StringFromAny(parameters["mood"])))
	}
	candidates := agentExpressionCandidates[semantic]
	if len(candidates) == 0 {
		return "", 0, "unsupported_semantic_expression", false
	}
	emotion, ok := s.firstSupportedDeviceExpression(candidates)
	if !ok {
		return "", 0, "no_supported_device_expression", false
	}
	duration := agentExpressionDuration(parameters)
	return emotion, duration, "", true
}

func agentExpressionDuration(parameters map[string]any) time.Duration {
	duration, ok := durationFromMilliseconds(parameters["duration_ms"])
	if !ok {
		duration, ok = durationFromMilliseconds(parameters["ttl_ms"])
	}
	if !ok {
		duration = 3 * time.Second
	}
	if duration < deviceEmotionMinDuration {
		return deviceEmotionMinDuration
	}
	if duration > agentExpressionMaxDuration {
		return agentExpressionMaxDuration
	}
	return duration
}

func durationFromMilliseconds(value any) (time.Duration, bool) {
	raw := strings.TrimSpace(robot.StringFromAny(value))
	if raw == "" {
		return 0, false
	}
	milliseconds, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(milliseconds) || math.IsInf(milliseconds, 0) || milliseconds <= 0 {
		return 0, false
	}
	if milliseconds > float64(deviceEmotionMaxDuration.Milliseconds()) {
		milliseconds = float64(deviceEmotionMaxDuration.Milliseconds())
	}
	return time.Duration(milliseconds * float64(time.Millisecond)), true
}

func (s *Session) firstSupportedDeviceExpression(candidates []string) (string, bool) {
	_, tool, exists := s.deviceExpressionTool()
	if !exists {
		return "", false
	}
	supported, advertised := advertisedDeviceExpressions(tool)
	if !advertised {
		return candidates[0], true
	}
	for _, candidate := range candidates {
		if _, ok := supported[candidate]; ok {
			return candidate, true
		}
	}
	return "", false
}

func (s *Session) deviceExpressionTool() (string, MCPTool, bool) {
	for _, name := range []string{deviceEmotionToolName, deviceScreenEmojiToolName} {
		if tool, ok := s.mcpTool(name); ok {
			return name, tool, true
		}
	}
	return "", MCPTool{}, false
}

func deviceExpressionArguments(tool MCPTool, expression string, duration time.Duration) map[string]any {
	arguments := map[string]any{}
	properties, _ := tool.InputSchema["properties"].(map[string]any)
	switch {
	case schemaHasProperty(properties, "emotion"):
		arguments["emotion"] = expression
	case schemaHasProperty(properties, "name"):
		arguments["name"] = expression
	case schemaHasProperty(properties, "expression"):
		arguments["expression"] = expression
	default:
		arguments["emotion"] = expression
	}
	if schemaHasProperty(properties, "duration_ms") {
		arguments["duration_ms"] = duration.Milliseconds()
	}
	return arguments
}

func schemaHasProperty(properties map[string]any, name string) bool {
	if len(properties) == 0 {
		return false
	}
	_, ok := properties[name]
	return ok
}

func (s *Session) mcpTool(name string) (MCPTool, bool) {
	if s == nil {
		return MCPTool{}, false
	}
	s.mcpMu.Lock()
	defer s.mcpMu.Unlock()
	tool, ok := s.mcpCatalog.tools[strings.TrimSpace(name)]
	return cloneMCPTool(tool), ok
}

func advertisedDeviceExpressions(tool MCPTool) (map[string]struct{}, bool) {
	supported := map[string]struct{}{}
	if properties, ok := tool.InputSchema["properties"].(map[string]any); ok {
		for _, propertyName := range []string{"emotion", "name", "expression"} {
			if property, ok := properties[propertyName].(map[string]any); ok {
				if values, ok := property["enum"].([]any); ok {
					for _, value := range values {
						if name := strings.TrimSpace(robot.StringFromAny(value)); name != "" {
							supported[name] = struct{}{}
						}
					}
					return supported, true
				}
			}
		}
	}
	for _, name := range knownDeviceExpressions {
		if strings.Contains(tool.Description, name) {
			supported[name] = struct{}{}
		}
	}
	return supported, len(supported) > 0
}

func bodyIntentRunID(intent *agentv1.BodyIntent) string {
	if intent == nil || intent.GetExecution() == nil {
		return ""
	}
	return intent.GetExecution().GetRunId()
}

func bodyIntentName(intent *agentv1.BodyIntent) string {
	if intent == nil {
		return ""
	}
	return intent.GetIntent().String()
}
