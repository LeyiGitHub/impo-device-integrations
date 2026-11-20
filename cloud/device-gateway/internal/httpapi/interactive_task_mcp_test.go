package httpapi

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	agentv1 "device-gateway/api/gen/agent/v1"
)

func TestDecodeInteractiveTaskMCPRequest(t *testing.T) {
	request, eventID, err := decodeInteractiveTaskMCPRequest(map[string]any{
		"task_id":                  "task-1",
		"event_id":                 "event-7",
		"event_type":               "progress",
		"expected_plan_generation": json.Number("3"),
		"expected_state_revision":  json.Number("8"),
		"occurred_unix_ms":         json.Number("1786579200123"),
		"instruction":              "left half completed",
		"payload":                  map[string]any{"percent": json.Number("45")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if eventID != "event-7" || request.GetTaskId() != "task-1" ||
		request.GetEventType() != agentv1.InteractiveTaskEventType_INTERACTIVE_TASK_PROGRESS ||
		request.GetExpectedPlanGeneration() != 3 || request.GetExpectedStateRevision() != 8 ||
		request.GetOccurredUnixMs() != 1786579200123 || request.GetPayload().GetFields()["percent"].GetNumberValue() != 45 {
		t.Fatalf("decoded request = %+v", request)
	}
}

func TestDecodeInteractiveTaskMCPRequestNormalizesLongEventID(t *testing.T) {
	longID := "itask-stage:" + strings.Repeat("task-and-callback-", 8)
	first, eventID, err := decodeInteractiveTaskMCPRequest(map[string]any{
		"task_id": "task-1", "event_id": longID, "event_type": "COMPLETED",
		"expected_plan_generation": 1, "expected_state_revision": 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	second, repeatedID, err := decodeInteractiveTaskMCPRequest(map[string]any{
		"task_id": "task-1", "event_id": longID, "event_type": "COMPLETED",
		"expected_plan_generation": 1, "expected_state_revision": 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(eventID) != 64 || eventID == longID || repeatedID != eventID ||
		first.GetEventId() != eventID || second.GetEventId() != eventID {
		t.Fatalf("normalized event IDs = %q, %q", eventID, repeatedID)
	}
}

func TestInteractiveTaskMCPErrorPreservesStaleReason(t *testing.T) {
	result := interactiveTaskMCPError(errors.New("interactive task revision is stale"))
	if result["code"] != -32001 || result["message"] != "interactive task revision is stale" {
		t.Fatalf("interactive task MCP error = %#v", result)
	}
}

func TestDecodeInteractiveTaskMCPRequestRequiresConcurrencyFences(t *testing.T) {
	base := map[string]any{
		"task_id": "task-1", "event_id": "event-1", "event_type": "COMPLETED",
		"expected_plan_generation": 1, "expected_state_revision": 2,
	}
	for _, field := range []string{"task_id", "event_id", "event_type", "expected_plan_generation", "expected_state_revision"} {
		params := make(map[string]any, len(base))
		for key, value := range base {
			params[key] = value
		}
		delete(params, field)
		if _, _, err := decodeInteractiveTaskMCPRequest(params); err == nil {
			t.Fatalf("missing %s was accepted", field)
		}
	}
}
