package robot

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"
)

type HostMessage struct {
	Type string   `json:"type"`
	Data HostData `json:"data"`
}

type HostData struct {
	Type    string         `json:"type,omitempty"`
	Msg     string         `json:"msg,omitempty"`
	Value   string         `json:"value,omitempty"`
	Detail  map[string]any `json:"detail,omitempty"`
	Details map[string]any `json:"details,omitempty"`
}

type EventRecord struct {
	ReceivedAt    time.Time      `json:"received_at"`
	RawType       string         `json:"raw_type"`
	RawPayload    map[string]any `json:"raw_payload"`
	TypedPayload  map[string]any `json:"typed_payload"`
	MessageFamily string         `json:"message_family"`
}

func DecodeHostMessage(data []byte) (HostMessage, bool, error) {
	var probe struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return HostMessage{}, false, nil
	}
	messageType := strings.ToLower(strings.TrimSpace(probe.Type))
	switch messageType {
	case "event", "status", "ping", "pong", "operation":
	default:
		return HostMessage{}, false, nil
	}
	var message HostMessage
	if err := json.Unmarshal(data, &message); err != nil {
		return HostMessage{}, true, err
	}
	message.Type = messageType
	if (message.Type == "event" || message.Type == "status" || message.Type == "operation") && strings.TrimSpace(message.Data.Type) == "" {
		return HostMessage{}, true, errors.New("host data.type is required")
	}
	return message, true, nil
}

func BuildEventRecord(data HostData, now time.Time) EventRecord {
	rawPayload := map[string]any{}
	if data.Msg != "" {
		rawPayload["msg"] = data.Msg
	}
	if data.Value != "" {
		rawPayload["value"] = data.Value
	}
	typed := map[string]any{"raw_event_type": data.Type}
	msg := strings.TrimSpace(data.Msg)

	switch data.Type {
	case "EVENT_IAT_UPDATE_TEXT":
		if parsed, ok := parseJSONObjectString(msg); ok {
			if text := StringFromAny(parsed["text"]); text != "" {
				typed["text"] = text
			}
			if isLast, ok := BoolFromAny(parsed["is_last"]); ok {
				typed["is_last"] = isLast
			}
			// Keep only the provider correlation identifiers needed to bind
			// legacy IAT revisions to streaming human-speech evidence.
			if utteranceID := StringFromAny(parsed["utterance_id"]); utteranceID != "" {
				typed["utterance_id"] = utteranceID
			}
			if resultID := StringFromAny(parsed["result_id"]); resultID != "" {
				typed["result_id"] = resultID
			}
			rawPayload["msg"] = StripIdentityFields(parsed)
		} else if msg != "" {
			typed["message"] = msg
		}
	case "EVENT_MCP":
		if parsed, ok := parseJSONObjectString(msg); ok {
			copyMap(typed, StripIdentityFields(parsed))
			rawPayload["msg"] = StripIdentityFields(parsed)
		} else if msg != "" {
			typed["message"] = msg
		}
	case "EVENT_MCP_ACTION_RESULT":
		if parsed, ok := parseJSONObjectString(msg); ok {
			clean := StripIdentityFields(parsed)
			for _, key := range []string{
				"call_id",
				"trace_token",
				"action_index",
				"joint_id",
				"target_angle",
				"move_time_ms",
				"wait_time_ms",
				"status",
				"error_code",
				"completed_at_tick",
			} {
				if value, exists := clean[key]; exists {
					typed[key] = value
				}
			}
			rawPayload["msg"] = clean
		} else if msg != "" {
			typed["message"] = msg
		}
	case "EVENT_INTERACTIVE_MODE":
		if msg != "" {
			typed["mode"] = msg
		}
	case "EVENT_EMOTION":
		if parsed, ok := parseJSONObjectString(msg); ok {
			clean := StripIdentityFields(parsed)
			if name := StringFromAny(clean["name"]); name != "" {
				typed["name"] = name
			}
			if url := StringFromAny(clean["url"]); url != "" {
				typed["url"] = url
			}
			rawPayload["msg"] = clean
		}
	case "EVENT_PHOTO_URL":
		if msg != "" {
			typed["url"] = msg
		}
	case "EVENT_IMG":
		delete(rawPayload, "msg")
		rawPayload["image_base64_redacted"] = true
		rawPayload["image_base64_chars"] = len(msg)
		rawPayload["image_bytes_estimate"] = base64.StdEncoding.DecodedLen(len(msg))
		typed["image_base64_redacted"] = true
		typed["image_base64_chars"] = len(msg)
		typed["image_bytes_estimate"] = base64.StdEncoding.DecodedLen(len(msg))
	default:
		if msg != "" {
			typed["message"] = msg
		}
	}

	return EventRecord{
		ReceivedAt:    now,
		RawType:       data.Type,
		RawPayload:    StripIdentityFields(rawPayload),
		TypedPayload:  StripIdentityFields(typed),
		MessageFamily: "event",
	}
}

func BuildStatusReported(data HostData) map[string]any {
	value := strings.TrimSpace(firstNonEmpty(data.Value, data.Msg))
	reported := map[string]any{
		"raw_status_type": data.Type,
	}
	if value != "" {
		reported["raw_status_value"] = value
	}
	switch data.Type {
	case "STATUS_BODY_TRACK":
		if parsed, ok := BoolFromAny(value); ok {
			reported["body_track"] = parsed
		}
	case "STATUS_BODY_COUNT":
		if parsed, err := strconv.Atoi(value); err == nil {
			reported["body_count"] = parsed
		}
	case "STATUS_MIC_MUTE":
		if parsed, ok := BoolFromAny(value); ok {
			reported["mic_mute"] = parsed
		}
	case "STATUS_SPEAKER_VOLUME":
		if parsed, err := strconv.Atoi(value); err == nil && parsed >= 0 && parsed <= 100 {
			reported["volume"] = parsed
		}
	case "STATUS_GESTURE":
		if value != "" {
			reported["gesture"] = value
		}
	}
	return StripIdentityFields(reported)
}

func StripIdentityFields(input map[string]any) map[string]any {
	out := map[string]any{}
	for key, value := range input {
		if _, blocked := identityKeys[strings.ToLower(key)]; blocked {
			continue
		}
		if nested, ok := value.(map[string]any); ok {
			out[key] = StripIdentityFields(nested)
			continue
		}
		out[key] = value
	}
	return out
}

func BoolFromAny(value any) (bool, bool) {
	switch typed := value.(type) {
	case bool:
		return typed, true
	case string:
		switch strings.ToLower(strings.TrimSpace(typed)) {
		case "true", "1", "yes", "on":
			return true, true
		case "false", "0", "no", "off":
			return false, true
		}
	}
	return false, false
}

func parseJSONObjectString(text string) (map[string]any, bool) {
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	var out map[string]any
	if err := decoder.Decode(&out); err != nil {
		return nil, false
	}
	return out, true
}

func copyMap(dst, src map[string]any) {
	for key, value := range src {
		dst[key] = value
	}
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

var identityKeys = map[string]struct{}{
	"tenant_id":       {},
	"tenantid":        {},
	"product_id":      {},
	"productid":       {},
	"device_id":       {},
	"deviceid":        {},
	"robot_device_id": {},
	"session_id":      {},
	"trace_id":        {},
}
