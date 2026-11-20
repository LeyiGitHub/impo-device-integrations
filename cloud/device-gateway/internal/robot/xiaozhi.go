package robot

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
)

const (
	XiaozhiProtocolVersion    = 1
	XiaozhiInputSampleRate    = 16000
	XiaozhiOutputSampleRate   = 24000
	XiaozhiChannelCount       = 1
	XiaozhiFrameDurationMS    = 60
	XiaozhiAudioFormat        = "opus"
	XiaozhiTransportWebSocket = "websocket"
)

type XiaozhiAudioParams struct {
	Format        string `json:"format"`
	SampleRate    int    `json:"sample_rate"`
	Channels      int    `json:"channels"`
	FrameDuration int    `json:"frame_duration"`
}

type XiaozhiFeatures struct {
	MCP bool `json:"mcp"`
}

type XiaozhiMessage struct {
	Type        string             `json:"type"`
	Version     int                `json:"version,omitempty"`
	Features    XiaozhiFeatures    `json:"features,omitempty"`
	Transport   string             `json:"transport,omitempty"`
	AudioParams XiaozhiAudioParams `json:"audio_params,omitempty"`
	SessionID   string             `json:"session_id,omitempty"`
	State       string             `json:"state,omitempty"`
	Mode        string             `json:"mode,omitempty"`
	Reason      string             `json:"reason,omitempty"`
	Text        string             `json:"text,omitempty"`
	Payload     json.RawMessage    `json:"payload,omitempty"`
}

type XiaozhiMCPPayload struct {
	JSONRPC string         `json:"jsonrpc"`
	ID      string         `json:"id,omitempty"`
	Method  string         `json:"method,omitempty"`
	Params  map[string]any `json:"params,omitempty"`
	Result  map[string]any `json:"result,omitempty"`
	Error   *MCPError      `json:"error,omitempty"`
}

func DecodeXiaozhiMessage(data []byte) (XiaozhiMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	var message XiaozhiMessage
	if err := decoder.Decode(&message); err != nil {
		return XiaozhiMessage{}, err
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return XiaozhiMessage{}, errors.New("multiple JSON values are not allowed")
	}
	message.Type = strings.ToLower(strings.TrimSpace(message.Type))
	if message.Type == "" {
		return XiaozhiMessage{}, errors.New("type is required")
	}
	return message, nil
}

func XiaozhiServerHelloFrame(sessionID string) map[string]any {
	return map[string]any{
		"type":       "hello",
		"version":    XiaozhiProtocolVersion,
		"transport":  XiaozhiTransportWebSocket,
		"session_id": strings.TrimSpace(sessionID),
		"audio_params": map[string]any{
			"format":         XiaozhiAudioFormat,
			"sample_rate":    XiaozhiOutputSampleRate,
			"channels":       XiaozhiChannelCount,
			"frame_duration": XiaozhiFrameDurationMS,
		},
	}
}

func XiaozhiSTTFrame(sessionID, text string) map[string]any {
	return map[string]any{
		"type":       "stt",
		"session_id": strings.TrimSpace(sessionID),
		"text":       text,
	}
}

func XiaozhiPingFrame(sessionID string) map[string]any {
	return map[string]any{
		"type":       "ping",
		"session_id": strings.TrimSpace(sessionID),
	}
}

func XiaozhiTTSFrame(sessionID, state, text string) map[string]any {
	frame := map[string]any{
		"type":       "tts",
		"session_id": strings.TrimSpace(sessionID),
		"state":      strings.TrimSpace(state),
	}
	if strings.TrimSpace(text) != "" {
		frame["text"] = text
	}
	return frame
}

func XiaozhiMCPRequestFrame(sessionID, id, method string, params map[string]any) map[string]any {
	return map[string]any{
		"type":       "mcp",
		"session_id": strings.TrimSpace(sessionID),
		"payload": map[string]any{
			"jsonrpc": "2.0",
			"id":      strings.TrimSpace(id),
			"method":  strings.TrimSpace(method),
			"params":  params,
		},
	}
}

func XiaozhiErrorFrame(sessionID, code, message string) map[string]any {
	return map[string]any{
		"type":       "error",
		"session_id": strings.TrimSpace(sessionID),
		"code":       strings.TrimSpace(code),
		"message":    message,
	}
}
