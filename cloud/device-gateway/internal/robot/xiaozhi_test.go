package robot

import (
	"encoding/json"
	"testing"
)

func TestDecodeXiaozhiHello(t *testing.T) {
	message, err := DecodeXiaozhiMessage([]byte(`{
		"type":"hello",
		"version":1,
		"features":{"mcp":true},
		"transport":"websocket",
		"audio_params":{"format":"opus","sample_rate":16000,"channels":1,"frame_duration":60}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if message.Type != "hello" || !message.Features.MCP || message.AudioParams.SampleRate != XiaozhiInputSampleRate {
		t.Fatalf("unexpected hello: %+v", message)
	}
}

func TestDecodeXiaozhiMessageIgnoresForwardCompatibleFields(t *testing.T) {
	message, err := DecodeXiaozhiMessage([]byte(`{"type":"hello","device_id":"untrusted","text_font":{"bundle":"noto-v1"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if message.Type != "hello" {
		t.Fatalf("unexpected message: %+v", message)
	}
}

func TestXiaozhiPingFrame(t *testing.T) {
	encoded, err := json.Marshal(XiaozhiPingFrame(" session-1 "))
	if err != nil {
		t.Fatal(err)
	}
	var message XiaozhiMessage
	if err := json.Unmarshal(encoded, &message); err != nil {
		t.Fatal(err)
	}
	if message.Type != "ping" || message.SessionID != "session-1" {
		t.Fatalf("unexpected ping: %+v", message)
	}
}

func TestXiaozhiMCPRequestFrame(t *testing.T) {
	encoded, err := json.Marshal(XiaozhiMCPRequestFrame("session-1", "command-1", "tools/call", map[string]any{"name": "light.set"}))
	if err != nil {
		t.Fatal(err)
	}
	var message XiaozhiMessage
	if err := json.Unmarshal(encoded, &message); err != nil {
		t.Fatal(err)
	}
	var payload XiaozhiMCPPayload
	if err := json.Unmarshal(message.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.JSONRPC != "2.0" || payload.ID != "command-1" || payload.Method != "tools/call" {
		t.Fatalf("unexpected MCP payload: %+v", payload)
	}
}
