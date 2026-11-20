package robot

import (
	"encoding/json"
	"testing"
	"time"
)

func TestBuildEventRecordMCPActionResult(t *testing.T) {
	now := time.Date(2026, time.July, 22, 12, 0, 0, 0, time.UTC)
	event := BuildEventRecord(HostData{
		Type: "EVENT_MCP_ACTION_RESULT",
		Msg:  `{"call_id":"mcp_00001234_00000001","trace_token":1834572910,"action_index":7,"joint_id":3,"target_angle":135.5,"move_time_ms":500,"wait_time_ms":150,"status":"failed","error_code":-1,"completed_at_tick":123456,"trace_id":"must-not-leak","extra":"raw-only"}`,
	}, now)

	if event.ReceivedAt != now || event.RawType != "EVENT_MCP_ACTION_RESULT" || event.MessageFamily != "event" {
		t.Fatalf("unexpected event envelope: %+v", event)
	}
	want := map[string]any{
		"raw_event_type":    "EVENT_MCP_ACTION_RESULT",
		"call_id":           "mcp_00001234_00000001",
		"trace_token":       json.Number("1834572910"),
		"action_index":      json.Number("7"),
		"joint_id":          json.Number("3"),
		"target_angle":      json.Number("135.5"),
		"move_time_ms":      json.Number("500"),
		"wait_time_ms":      json.Number("150"),
		"status":            "failed",
		"error_code":        json.Number("-1"),
		"completed_at_tick": json.Number("123456"),
	}
	for key, wantValue := range want {
		if got := event.TypedPayload[key]; got != wantValue {
			t.Fatalf("typed payload %q = %#v, want %#v; payload=%+v", key, got, wantValue, event.TypedPayload)
		}
	}
	if _, exists := event.TypedPayload["extra"]; exists {
		t.Fatalf("unexpected field copied into typed payload: %+v", event.TypedPayload)
	}
	if _, exists := event.TypedPayload["trace_id"]; exists {
		t.Fatalf("identity field leaked into typed payload: %+v", event.TypedPayload)
	}
	rawMsg, ok := event.RawPayload["msg"].(map[string]any)
	if !ok {
		t.Fatalf("raw msg was not parsed as an object: %+v", event.RawPayload)
	}
	if rawMsg["extra"] != "raw-only" {
		t.Fatalf("raw payload did not preserve extension fields: %+v", rawMsg)
	}
	if _, exists := rawMsg["trace_id"]; exists {
		t.Fatalf("identity field leaked into raw payload: %+v", rawMsg)
	}
}

func TestBuildEventRecordMCPActionResultMalformedJSON(t *testing.T) {
	event := BuildEventRecord(HostData{
		Type: "EVENT_MCP_ACTION_RESULT",
		Msg:  `{"call_id":`,
	}, time.Now())

	if event.TypedPayload["message"] != `{"call_id":` {
		t.Fatalf("malformed action result was not retained as a message: %+v", event.TypedPayload)
	}
}

func TestBuildStatusReportedSpeakerVolume(t *testing.T) {
	tests := []struct {
		name       string
		value      string
		wantVolume any
	}{
		{name: "minimum", value: "0", wantVolume: 0},
		{name: "typical", value: "30", wantVolume: 30},
		{name: "maximum", value: "100", wantVolume: 100},
		{name: "below minimum", value: "-1"},
		{name: "above maximum", value: "101"},
		{name: "not an integer", value: "30.5"},
		{name: "not a number", value: "loud"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			reported := BuildStatusReported(HostData{Type: "STATUS_SPEAKER_VOLUME", Value: test.value})
			volume, found := reported["volume"]
			if test.wantVolume == nil {
				if found {
					t.Fatalf("out-of-range volume %q was accepted as %v", test.value, volume)
				}
				return
			}
			if !found || volume != test.wantVolume {
				t.Fatalf("volume for %q = %v (found=%v), want %v", test.value, volume, found, test.wantVolume)
			}
		})
	}
}

func TestBuildStatusReportedGesture(t *testing.T) {
	reported := BuildStatusReported(HostData{Type: "STATUS_GESTURE", Value: "  LIKE  "})
	if reported["gesture"] != "LIKE" {
		t.Fatalf("gesture = %#v, want LIKE; reported=%+v", reported["gesture"], reported)
	}
	if reported["raw_status_type"] != "STATUS_GESTURE" || reported["raw_status_value"] != "LIKE" {
		t.Fatalf("raw gesture status was not preserved: %+v", reported)
	}
}
