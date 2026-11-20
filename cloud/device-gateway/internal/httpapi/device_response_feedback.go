package httpapi

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
	"device-gateway/internal/robot"
)

const (
	deviceResponseFeedbackToolName    = "ls.built_in.present_feedback"
	deviceResponseFeedbackSemantic    = "ACKNOWLEDGED_SILENCE"
	deviceResponseFeedbackProfile     = "silent_ack.v1"
	deviceResponseFeedbackPolicy      = "acknowledged-silence.v1"
	deviceResponseFeedbackText        = "听到了，我先不接话"
	deviceResponseFeedbackTextStyle   = "CENTER_TOAST"
	deviceResponseFeedbackMinDuration = 500 * time.Millisecond
	deviceResponseFeedbackMaxDuration = 5 * time.Second
	deviceResponseFeedbackMCPTimeout  = 500 * time.Millisecond
	deviceResponseFeedbackRetryDelay  = 80 * time.Millisecond
	deviceResponseFeedbackDedupeTTL   = 30 * time.Second
	deviceResponseFeedbackDedupeLimit = 128
)

type deviceResponseFeedbackPlan struct {
	feedbackID         string
	runID              string
	generation         uint64
	playbackGeneration uint64
	logicalSessionID   string
	sessionGeneration  uint64
	coordinatorEpoch   uint64
	stateVersion       uint64
	sequence           uint64
	duration           time.Duration
	expiresAt          time.Time
	modalities         []string
}

// handleResponseDecisionFeedback is deliberately non-blocking. Run settlement
// and the TTS publication path never wait for the optional device MCP action.
func (s *Session) handleResponseDecisionFeedback(decision *agentv1.ResponseDecisionEvent) {
	plan, reason, ok := s.planResponseDecisionFeedback(decision, time.Now())
	if !ok {
		s.logDeviceResponseFeedback("planned", "skipped", reason, decisionFeedbackID(decision), decision.GetRunId(), decision.GetExecution().GetGeneration(), nil)
		return
	}
	s.logDeviceResponseFeedback("planned", "success", "", plan.feedbackID, plan.runID, plan.generation, map[string]any{
		"duration_ms": plan.duration.Milliseconds(), "valid_until_unix_ms": plan.expiresAt.UnixMilli(),
		"modalities": plan.modalities,
	})
	go s.dispatchDeviceResponseFeedback(plan)
}

func (s *Session) planResponseDecisionFeedback(decision *agentv1.ResponseDecisionEvent, now time.Time) (deviceResponseFeedbackPlan, string, bool) {
	if !deviceResponseFeedbackEnabled() {
		return deviceResponseFeedbackPlan{}, "disabled", false
	}
	if s == nil || decision == nil || decision.GetFeedback() == nil {
		return deviceResponseFeedbackPlan{}, "missing_feedback", false
	}
	feedback := decision.GetFeedback()
	execution := decision.GetExecution()
	runID := strings.TrimSpace(decision.GetRunId())
	if decision.GetAppliedDisposition() != agentv1.ResponseDisposition_RESPONSE_DISPOSITION_SILENT ||
		decision.GetMode() != agentv1.ResponseDecisionMode_RESPONSE_DECISION_ENFORCE ||
		!strings.EqualFold(strings.TrimSpace(decision.GetReasonCode()), "FAST_DECIDE_OK") {
		return deviceResponseFeedbackPlan{}, "ineligible_decision", false
	}
	if execution == nil || runID == "" || runID != strings.TrimSpace(execution.GetRunId()) ||
		strings.TrimSpace(execution.GetExecutionId()) == "" || execution.GetGeneration() == 0 {
		return deviceResponseFeedbackPlan{}, "invalid_execution_fence", false
	}
	trigger := feedback.GetTrigger()
	if feedback.GetCode() != agentv1.ResponseFeedbackCode_RESPONSE_FEEDBACK_ACKNOWLEDGED_SILENCE ||
		(trigger != agentv1.ResponseFeedbackTrigger_RESPONSE_FEEDBACK_TURN_SILENT &&
			trigger != agentv1.ResponseFeedbackTrigger_RESPONSE_FEEDBACK_PLAYBACK_INTERRUPTED_AND_SILENT) ||
		strings.TrimSpace(feedback.GetPresentationProfile()) != deviceResponseFeedbackProfile ||
		strings.TrimSpace(feedback.GetPolicyVersion()) != deviceResponseFeedbackPolicy {
		return deviceResponseFeedbackPlan{}, "unsupported_feedback_profile", false
	}
	feedbackID := strings.TrimSpace(feedback.GetFeedbackId())
	if feedbackID == "" || len(feedbackID) > 160 {
		return deviceResponseFeedbackPlan{}, "invalid_feedback_id", false
	}
	expiresAt := time.UnixMilli(feedback.GetValidUntilUnixMs())
	if feedback.GetValidUntilUnixMs() <= 0 || !now.Before(expiresAt) {
		return deviceResponseFeedbackPlan{}, "expired", false
	}
	tool, exists := s.mcpTool(deviceResponseFeedbackToolName)
	if !exists {
		return deviceResponseFeedbackPlan{}, "tool_unavailable", false
	}
	semantics, modalities, advertised := advertisedResponseFeedbackCapabilities(tool)
	if !advertised {
		return deviceResponseFeedbackPlan{}, "capability_not_advertised", false
	}
	if _, supported := semantics[deviceResponseFeedbackSemantic]; !supported {
		return deviceResponseFeedbackPlan{}, "semantic_not_supported", false
	}
	preferred := make(map[string]struct{}, len(feedback.GetPreferredModalities()))
	for _, modality := range feedback.GetPreferredModalities() {
		switch modality {
		case agentv1.ResponseFeedbackModality_RESPONSE_FEEDBACK_TEXT:
			preferred["TEXT"] = struct{}{}
		case agentv1.ResponseFeedbackModality_RESPONSE_FEEDBACK_EXPRESSION:
			preferred["EXPRESSION"] = struct{}{}
		case agentv1.ResponseFeedbackModality_RESPONSE_FEEDBACK_MOTION:
			preferred["MOTION"] = struct{}{}
		}
	}
	applied := make([]string, 0, 3)
	for _, modality := range []string{"TEXT", "EXPRESSION", "MOTION"} {
		if _, wanted := preferred[modality]; !wanted {
			continue
		}
		if _, supported := modalities[modality]; supported {
			applied = append(applied, modality)
		}
	}
	if len(applied) == 0 {
		return deviceResponseFeedbackPlan{}, "no_supported_modality", false
	}
	duration := time.Duration(feedback.GetDurationMs()) * time.Millisecond
	if duration < deviceResponseFeedbackMinDuration {
		duration = deviceResponseFeedbackMinDuration
	}
	if duration > deviceResponseFeedbackMaxDuration {
		duration = deviceResponseFeedbackMaxDuration
	}

	s.agentStateMu.Lock()
	defer s.agentStateMu.Unlock()
	currentRunID, currentGeneration := strings.TrimSpace(s.agentRunID), s.agentGeneration
	if currentRunID != runID || currentGeneration != execution.GetGeneration() {
		return deviceResponseFeedbackPlan{}, "stale_generation", false
	}
	playbackGeneration := s.playbackGeneration
	if s.deviceFeedbackSeen == nil {
		s.deviceFeedbackSeen = make(map[string]time.Time)
	}
	pruneDeviceResponseFeedbackSeen(s.deviceFeedbackSeen, now)
	if _, duplicate := s.deviceFeedbackSeen[feedbackID]; duplicate {
		return deviceResponseFeedbackPlan{}, "duplicate", false
	}
	s.deviceFeedbackSeen[feedbackID] = now.Add(deviceResponseFeedbackDedupeTTL)
	trimDeviceResponseFeedbackSeen(s.deviceFeedbackSeen, deviceResponseFeedbackDedupeLimit)
	s.deviceFeedbackSequence++
	s.deviceFeedbackCurrentID = feedbackID
	s.deviceFeedbackExpiresAt = expiresAt
	return deviceResponseFeedbackPlan{
		feedbackID: feedbackID, runID: runID, generation: execution.GetGeneration(),
		playbackGeneration: playbackGeneration, sequence: s.deviceFeedbackSequence,
		duration: duration, expiresAt: expiresAt, modalities: applied,
	}, "", true
}

func deviceResponseFeedbackEnabled() bool {
	value, configured := os.LookupEnv("DEVICE_RESPONSE_FEEDBACK_ENABLED")
	if !configured || strings.TrimSpace(value) == "" {
		return true
	}
	enabled, err := strconv.ParseBool(strings.TrimSpace(value))
	return err == nil && enabled
}

func (s *Session) dispatchDeviceResponseFeedback(plan deviceResponseFeedbackPlan) {
	baseContext := s.Context
	if baseContext == nil {
		baseContext = context.Background()
	}
	commandID := newID("response_feedback")
	arguments := deviceResponseFeedbackArguments(plan)
	for attempt := 1; attempt <= 2; attempt++ {
		if attempt > 1 {
			select {
			case <-time.After(deviceResponseFeedbackRetryDelay):
			case <-baseContext.Done():
				return
			}
		}
		if reason, current := s.deviceResponseFeedbackPlanCurrent(plan, time.Now()); !current {
			s.logDeviceResponseFeedback("dispatch", "skipped", reason, plan.feedbackID, plan.runID, plan.generation, map[string]any{"attempt": attempt})
			return
		}
		if plan.logicalSessionID != "" {
			if err := s.writeVoiceStateSnapshot(s.controlConnection(), 0); err != nil {
				return
			}
		}
		ctx, cancel := context.WithTimeout(baseContext, deviceResponseFeedbackMCPTimeout)
		_, err := s.server.dispatchMCPAndAwait(ctx, s, commandID, "tools/call", map[string]any{
			"name": deviceResponseFeedbackToolName, "arguments": arguments,
		})
		cancel()
		if err == nil {
			s.logDeviceResponseFeedback("ack", "success", "", plan.feedbackID, plan.runID, plan.generation, map[string]any{
				"attempt": attempt, "command_id": commandID, "modalities": plan.modalities,
			})
			return
		}
		if errors.Is(err, ErrMCPActionInProgress) && attempt == 1 {
			continue
		}
		s.logDeviceResponseFeedback("ack", "failed", "mcp_error", plan.feedbackID, plan.runID, plan.generation, map[string]any{
			"attempt": attempt, "command_id": commandID, "error": err.Error(),
		})
		return
	}
}

func deviceResponseFeedbackArguments(plan deviceResponseFeedbackPlan) map[string]any {
	arguments := map[string]any{
		"feedback_id": plan.feedbackID,
		"semantic":    deviceResponseFeedbackSemantic,
		"profile":     deviceResponseFeedbackProfile,
		"modalities":  append([]string(nil), plan.modalities...),
		"duration_ms": plan.duration.Milliseconds(),
	}
	if plan.logicalSessionID != "" && plan.sessionGeneration > 0 && plan.coordinatorEpoch > 0 && plan.stateVersion > 0 {
		arguments["logical_session_id"] = plan.logicalSessionID
		arguments["session_generation"] = plan.sessionGeneration
		arguments["coordinator_epoch"] = plan.coordinatorEpoch
		arguments["state_version"] = plan.stateVersion
	}
	if plan.playbackGeneration > 0 {
		arguments["playback_generation"] = plan.playbackGeneration
	}
	if containsString(plan.modalities, "TEXT") {
		arguments["text"] = deviceResponseFeedbackText
		arguments["text_style"] = deviceResponseFeedbackTextStyle
	}
	return arguments
}

func (s *Session) deviceResponseFeedbackPlanCurrent(plan deviceResponseFeedbackPlan, now time.Time) (string, bool) {
	if s == nil {
		return "missing_session", false
	}
	s.agentStateMu.Lock()
	defer s.agentStateMu.Unlock()
	if plan.logicalSessionID != "" && s.playbackGeneration > plan.playbackGeneration {
		return "superseded_playback", false
	}
	if s.deviceFeedbackSequence != plan.sequence || s.deviceFeedbackCurrentID != plan.feedbackID {
		return "preempted", false
	}
	if !now.Before(plan.expiresAt) || !now.Before(s.deviceFeedbackExpiresAt) {
		return "expired", false
	}
	return "", true
}

func (s *Session) preemptDeviceResponseFeedback(reason string) {
	if s == nil {
		return
	}
	s.agentStateMu.Lock()
	feedbackID := s.deviceFeedbackCurrentID
	if feedbackID != "" {
		s.deviceFeedbackSequence++
		s.deviceFeedbackCurrentID = ""
		s.deviceFeedbackExpiresAt = time.Time{}
	}
	s.agentStateMu.Unlock()
	if feedbackID != "" {
		s.logDeviceResponseFeedback("preempt", "success", reason, feedbackID, "", 0, nil)
	}
}

func advertisedResponseFeedbackCapabilities(tool MCPTool) (map[string]struct{}, map[string]struct{}, bool) {
	semantics := map[string]struct{}{}
	modalities := map[string]struct{}{}
	properties, ok := tool.InputSchema["properties"].(map[string]any)
	if !ok {
		return semantics, modalities, false
	}
	if property, ok := properties["semantic"].(map[string]any); ok {
		for _, value := range schemaStringList(property["enum"]) {
			semantics[strings.ToUpper(value)] = struct{}{}
		}
	}
	if property, ok := properties["modalities"].(map[string]any); ok {
		if items, ok := property["items"].(map[string]any); ok {
			for _, value := range schemaStringList(items["enum"]) {
				modalities[strings.ToUpper(value)] = struct{}{}
			}
		}
	}
	return semantics, modalities, len(semantics) > 0 && len(modalities) > 0
}

func schemaStringList(value any) []string {
	var raw []any
	switch values := value.(type) {
	case []any:
		raw = values
	case []string:
		result := make([]string, 0, len(values))
		for _, item := range values {
			if item = strings.TrimSpace(item); item != "" {
				result = append(result, item)
			}
		}
		return result
	default:
		return nil
	}
	result := make([]string, 0, len(raw))
	for _, item := range raw {
		if text := strings.TrimSpace(robot.StringFromAny(item)); text != "" {
			result = append(result, text)
		}
	}
	return result
}

func containsString(values []string, expected string) bool {
	for _, value := range values {
		if value == expected {
			return true
		}
	}
	return false
}

func pruneDeviceResponseFeedbackSeen(seen map[string]time.Time, now time.Time) {
	for feedbackID, expiresAt := range seen {
		if !now.Before(expiresAt) {
			delete(seen, feedbackID)
		}
	}
}

func trimDeviceResponseFeedbackSeen(seen map[string]time.Time, limit int) {
	for len(seen) > limit {
		oldestID := ""
		var oldest time.Time
		for feedbackID, expiresAt := range seen {
			if oldestID == "" || expiresAt.Before(oldest) {
				oldestID, oldest = feedbackID, expiresAt
			}
		}
		delete(seen, oldestID)
	}
}

func decisionFeedbackID(decision *agentv1.ResponseDecisionEvent) string {
	if decision == nil || decision.GetFeedback() == nil {
		return ""
	}
	return strings.TrimSpace(decision.GetFeedback().GetFeedbackId())
}

func (s *Session) logDeviceResponseFeedback(phase, outcome, reason, feedbackID, runID string, generation uint64, extra map[string]any) {
	if s == nil || s.server == nil {
		return
	}
	fields := map[string]any{
		"keyword": "SILENT_ACK_TRACE", "phase": phase, "outcome": outcome,
		"reason": reason, "feedback_id": feedbackID, "run_id": runID, "generation": generation,
	}
	for key, value := range extra {
		fields[key] = value
	}
	s.server.log(s.Context, "device_gateway.silent_ack.trace", s.ID, fields)
}
