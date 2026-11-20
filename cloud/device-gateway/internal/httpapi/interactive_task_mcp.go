package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
	"device-gateway/internal/agentclient"
	"device-gateway/internal/robot"

	"google.golang.org/protobuf/types/known/structpb"
)

const interactiveTaskMCPMethod = "interactive_task/event"

func (s *Session) handleInteractiveTaskMCPRequest(requestID string, params map[string]any) {
	request, eventID, err := decodeInteractiveTaskMCPRequest(params)
	if strings.TrimSpace(requestID) == "" || err != nil {
		s.writeInteractiveTaskMCPResponse(requestID, nil, errors.New("invalid interactive task event"))
		return
	}
	if s == nil || s.server == nil || s.server.agentControl == nil {
		s.writeInteractiveTaskMCPResponse(requestID, nil, errors.New("Agent Service is unavailable"))
		return
	}
	go func() {
		ack, reportErr := s.server.agentControl.ReportInteractiveTaskEvent(
			s.Context,
			agentclient.Scope{DeviceID: s.DeviceID, SessionID: s.ID, TraceID: s.TraceID},
			request,
			"interactive-task-event:"+eventID,
		)
		if reportErr != nil {
			s.server.warn(s.Context, "device_gateway.interactive_task.event_rejected", s.ID, map[string]any{
				"task_id": request.GetTaskId(), "event_id": eventID, "error": reportErr.Error(),
			})
		}
		s.writeInteractiveTaskMCPResponse(requestID, ack, reportErr)
	}()
}

func decodeInteractiveTaskMCPRequest(params map[string]any) (*agentv1.ReportInteractiveTaskEventRequest, string, error) {
	if params == nil {
		return nil, "", errors.New("params are required")
	}
	taskID := strings.TrimSpace(robot.StringFromAny(params["task_id"]))
	eventID := normalizeInteractiveTaskEventID(robot.StringFromAny(params["event_id"]))
	eventType, ok := interactiveTaskEventType(robot.StringFromAny(params["event_type"]))
	planGeneration, planOK := uint64MCPField(params["expected_plan_generation"])
	stateRevision, revisionOK := uint64MCPField(params["expected_state_revision"])
	if taskID == "" || eventID == "" || !ok || !planOK || !revisionOK {
		return nil, "", errors.New("interactive task event fences are incomplete")
	}
	payloadValue := map[string]any{}
	if supplied, exists := params["payload"]; exists {
		var payloadOK bool
		payloadValue, payloadOK = supplied.(map[string]any)
		if !payloadOK {
			return nil, "", errors.New("payload must be an object")
		}
	}
	payload, err := structpb.NewStruct(payloadValue)
	if err != nil {
		return nil, "", err
	}
	occurredUnixMS, _ := int64MCPField(params["occurred_unix_ms"])
	if occurredUnixMS <= 0 {
		occurredUnixMS = time.Now().UnixMilli()
	}
	return &agentv1.ReportInteractiveTaskEventRequest{
		TaskId: taskID, EventId: eventID, EventType: eventType,
		ExpectedPlanGeneration: planGeneration, ExpectedStateRevision: stateRevision,
		Payload: payload, Instruction: strings.TrimSpace(robot.StringFromAny(params["instruction"])),
		FailureCode:    strings.TrimSpace(robot.StringFromAny(params["failure_code"])),
		FailureReason:  strings.TrimSpace(robot.StringFromAny(params["failure_reason"])),
		OccurredUnixMs: occurredUnixMS,
	}, eventID, nil
}

func normalizeInteractiveTaskEventID(value string) string {
	value = strings.TrimSpace(value)
	if len(value) <= 64 {
		return value
	}
	digest := sha256.Sum256([]byte(value))
	return hex.EncodeToString(digest[:])
}

func interactiveTaskEventType(value string) (agentv1.InteractiveTaskEventType, bool) {
	switch strings.ToUpper(strings.TrimSpace(value)) {
	case "PROGRESS":
		return agentv1.InteractiveTaskEventType_INTERACTIVE_TASK_PROGRESS, true
	case "COMPLETED":
		return agentv1.InteractiveTaskEventType_INTERACTIVE_TASK_COMPLETED, true
	case "FAILED":
		return agentv1.InteractiveTaskEventType_INTERACTIVE_TASK_FAILED, true
	default:
		return agentv1.InteractiveTaskEventType_INTERACTIVE_TASK_EVENT_TYPE_UNSPECIFIED, false
	}
}

func uint64MCPField(value any) (uint64, bool) {
	parsed, err := strconv.ParseUint(strings.TrimSpace(robot.StringFromAny(value)), 10, 64)
	return parsed, err == nil && parsed > 0
}

func int64MCPField(value any) (int64, bool) {
	parsed, err := strconv.ParseInt(strings.TrimSpace(robot.StringFromAny(value)), 10, 64)
	return parsed, err == nil
}

func (s *Session) writeInteractiveTaskMCPResponse(requestID string, ack *agentv1.Ack, reportErr error) {
	if s == nil {
		return
	}
	result := map[string]any(nil)
	var mcpError map[string]any
	if reportErr != nil {
		mcpError = interactiveTaskMCPError(reportErr)
	} else {
		result = map[string]any{
			"accepted": ack.GetAccepted(), "task_id": ack.GetResourceId(),
			"state_revision": ack.GetVersion(), "duplicate": ack.GetDuplicate(),
		}
		if next := ack.GetNextInteractiveTaskOperation(); next != nil {
			arguments := map[string]any{}
			if next.GetArguments() != nil {
				arguments = next.GetArguments().AsMap()
			}
			result["next_operation"] = map[string]any{
				"operation_id": next.GetOperationId(), "stage_id": next.GetStageId(),
				"tool": next.GetToolName(), "arguments": arguments,
				"ack_timeout_ms":          next.GetAckTimeoutMs(),
				"plan_generation":         next.GetPlanGeneration(),
				"state_revision":          next.GetStateRevision(),
				"callback_state_revision": next.GetCallbackStateRevision(),
			}
		}
	}
	var frame map[string]any
	if s.protocol == sessionProtocolXiaozhi {
		payload := map[string]any{"jsonrpc": "2.0", "id": requestID}
		if reportErr != nil {
			payload["error"] = mcpError
		} else {
			payload["result"] = result
		}
		frame = map[string]any{"type": "mcp", "session_id": s.ID, "payload": payload}
	} else {
		frame = map[string]any{"action": "mcp", "id": requestID, "method": interactiveTaskMCPMethod}
		if reportErr != nil {
			frame["error"] = mcpError
		} else {
			frame["result"] = result
		}
	}
	if err := s.writeJSON(frame); err != nil && !errors.Is(err, context.Canceled) && s.server != nil {
		s.server.warn(s.Context, "device_gateway.interactive_task.response_failed", s.ID, map[string]any{
			"request_id": requestID, "error": err.Error(),
		})
	}
}

// interactiveTaskMCPError retains the safe Agent-side reason so a device can
// distinguish an obsolete callback from a transport failure. In particular,
// stale revisions must be dropped immediately instead of retried as though the
// Agent Service were unavailable.
func interactiveTaskMCPError(reportErr error) map[string]any {
	message := "interactive task event was rejected"
	if reportErr != nil && strings.TrimSpace(reportErr.Error()) != "" {
		message = strings.TrimSpace(reportErr.Error())
	}
	return map[string]any{"code": -32001, "message": message}
}
