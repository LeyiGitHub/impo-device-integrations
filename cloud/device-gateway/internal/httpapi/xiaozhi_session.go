package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"device-gateway/internal/audio"
	"device-gateway/internal/robot"
)

type sessionProtocol string

const (
	sessionProtocolAIUI    sessionProtocol = "aiui"
	sessionProtocolXiaozhi sessionProtocol = "xiaozhi"
)

func xiaozhiInteractionParam() robot.InteractionParam {
	return robot.InteractionParam{
		Scene: "main",
		Type:  "simplex",
	}
}

func (s *Session) handleXiaozhiText(data []byte) {
	message, err := robot.DecodeXiaozhiMessage(data)
	if err != nil {
		s.writeXiaozhiError("invalid_message", "invalid Xiaozhi protocol message")
		return
	}
	if message.Type == "hello" {
		s.handleXiaozhiHello(message)
		return
	}
	s.mu.Lock()
	helloComplete := s.xiaozhiHello
	s.mu.Unlock()
	if !helloComplete {
		s.writeXiaozhiError("hello_required", "hello must be completed before other messages")
		return
	}
	switch message.Type {
	case "listen":
		s.handleXiaozhiListen(message)
	case "abort":
		s.handleXiaozhiAbort(message.Reason)
	case "mcp":
		s.handleXiaozhiMCP(message.Payload)
	default:
		s.writeXiaozhiError("unsupported_message", "unsupported Xiaozhi message type")
	}
}

func (s *Session) handleXiaozhiHello(message robot.XiaozhiMessage) {
	if message.Version != robot.XiaozhiProtocolVersion ||
		!strings.EqualFold(strings.TrimSpace(message.Transport), robot.XiaozhiTransportWebSocket) ||
		!strings.EqualFold(strings.TrimSpace(message.AudioParams.Format), robot.XiaozhiAudioFormat) ||
		message.AudioParams.SampleRate != robot.XiaozhiInputSampleRate ||
		message.AudioParams.Channels != robot.XiaozhiChannelCount ||
		message.AudioParams.FrameDuration != robot.XiaozhiFrameDurationMS {
		s.writeXiaozhiError("unsupported_hello", "unsupported Xiaozhi protocol or audio parameters")
		return
	}
	decoder, err := audio.NewOpusDecoder(robot.XiaozhiInputSampleRate, robot.XiaozhiChannelCount)
	if err != nil {
		s.server.warn(s.Context, "device_gateway.xiaozhi.opus_unavailable", s.ID, map[string]any{"error": err.Error()})
		s.writeXiaozhiError("opus_unavailable", "gateway Opus support is unavailable")
		return
	}
	s.mu.Lock()
	if s.xiaozhiHello {
		s.mu.Unlock()
		decoder.Close()
		s.writeXiaozhiError("duplicate_hello", "hello has already been completed")
		return
	}
	s.xiaozhiHello = true
	s.xiaozhiDecoder = decoder
	if message.Features.MCP {
		s.param.MCP = "true"
	}
	s.mu.Unlock()
	if err := s.writeJSON(robot.XiaozhiServerHelloFrame(s.ID)); err != nil {
		s.server.warn(s.Context, "device_gateway.xiaozhi.hello_write_failed", s.ID, map[string]any{"error": err.Error()})
		s.shutdown()
		return
	}
	s.server.log(s.Context, "device_gateway.xiaozhi.hello_completed", s.ID, map[string]any{
		"mcp_enabled": message.Features.MCP,
		"input_codec": robot.XiaozhiAudioFormat,
	})
	if message.Features.MCP {
		s.prewarmMCPCatalog()
	}
}

func (s *Session) handleXiaozhiListen(message robot.XiaozhiMessage) {
	switch strings.ToLower(strings.TrimSpace(message.State)) {
	case "start":
		mode := strings.ToLower(strings.TrimSpace(message.Mode))
		var deviceContinuous bool
		switch mode {
		case "", "manual":
			mode = "manual"
		case "auto", "realtime":
			deviceContinuous = true
		default:
			s.writeXiaozhiError("unsupported_listen_mode", "unsupported Xiaozhi listen mode")
			return
		}
		s.flushAcceptedAudioLog("capture_restarted")
		s.disarmAgentAudioIdle()
		s.disarmFollowupIdle()
		s.mu.Lock()
		s.currentCodec = robot.XiaozhiAudioFormat
		forceContinuous := s.server != nil && s.server.config.ForceContinuousInteraction
		if !s.interactionRuntimeConfigured {
			s.interactionKnown = true
			s.interactionContinuous = deviceContinuous || forceContinuous
			s.interactionMode = "simplex"
			if s.interactionContinuous {
				s.interactionMode = "full_duplex"
			}
			s.playbackBargeInEnabled = s.interactionContinuous
		}
		continuous := s.interactionKnown && s.interactionContinuous
		preservedAgentTurn := continuous && s.rotateContinuousAgentCapture()
		s.resetChatAudioCaptureLocked()
		s.mu.Unlock()
		ttsSessionReset := s.resetXiaozhiTTSSessionAfterListenStart()
		if !preservedAgentTurn {
			s.resetAgentTurnState()
		}
		s.agentStateMu.Lock()
		s.captureActive = true
		s.audioAwaiting = true
		if !preservedAgentTurn || s.voiceConversationContextID == "" {
			s.voiceConversationContextID = fmt.Sprintf("voice:%s:%d", s.ID, time.Now().UnixNano())
			s.voiceConversationTurnCount = 0
		}
		s.agentStateMu.Unlock()
		s.server.trace(s.Context, "device_gateway.xiaozhi.listen_started", s.ID, map[string]any{
			"listen_mode": mode, "interaction_continuous": continuous,
			"interaction_device_continuous": deviceContinuous, "interaction_force_continuous": forceContinuous,
			"agent_turn_preserved": preservedAgentTurn, "tts_session_reset": ttsSessionReset,
		})
	case "stop":
		s.agentStateMu.Lock()
		s.captureActive = false
		s.agentStateMu.Unlock()
		awaitingAudio := s.stopAgentAudio("GATEWAY_CAPTURE_STOPPED")
		if !awaitingAudio && !s.hasActiveAgentTurn() {
			s.finishOrRearmAgentAudio("xiaozhi_listen_stopped_without_turn")
		}
		s.server.log(s.Context, "device_gateway.xiaozhi.listen_stopped", s.ID, nil)
	case "detect":
		s.server.log(s.Context, "device_gateway.xiaozhi.wake_word_detected", s.ID, map[string]any{
			"text_bytes": len(message.Text),
		})
	default:
		s.writeXiaozhiError("unsupported_listen_state", "unsupported Xiaozhi listen state")
	}
}

func (s *Session) handleXiaozhiAbort(reason string) {
	s.interruptPlaybackFromDevice("DEVICE_CANCELLED")
	_ = s.stopAgentAudio("DEVICE_CANCELLED")
	if s.hasActiveAgentTurn() {
		s.cancelAgentTurn("DEVICE_CANCELLED")
	}
	s.server.log(s.Context, "device_gateway.xiaozhi.aborted", s.ID, map[string]any{
		"reason": strings.TrimSpace(reason),
	})
}

func (s *Session) handleXiaozhiMCP(raw json.RawMessage) {
	var payload robot.XiaozhiMCPPayload
	if len(raw) == 0 || json.Unmarshal(raw, &payload) != nil || strings.TrimSpace(payload.ID) == "" {
		s.writeXiaozhiError("invalid_mcp_response", "invalid Xiaozhi MCP response")
		return
	}
	s.handleMCP(robot.AIUIAction{
		Action: "mcp",
		ID:     payload.ID,
		Method: payload.Method,
		Params: robot.AIUIParams{Raw: payload.Params},
		Result: payload.Result,
		Error:  payload.Error,
	})
}

func (s *Session) handleXiaozhiBinary(data []byte) {
	s.server.audioFramesSeen.Add(1)
	s.agentStateMu.Lock()
	captureActive := s.captureActive
	s.agentStateMu.Unlock()
	if !captureActive {
		s.writeXiaozhiError("listen_required", "listen start is required before audio")
		return
	}
	s.mu.Lock()
	decoder := s.xiaozhiDecoder
	if decoder == nil {
		s.mu.Unlock()
		s.writeXiaozhiError("hello_required", "hello must be completed before audio")
		return
	}
	pcm, err := decoder.Decode(data)
	s.mu.Unlock()
	if err != nil {
		s.server.warn(s.Context, "device_gateway.xiaozhi.opus_decode_failed", s.ID, map[string]any{
			"audio_bytes": len(data), "error": err.Error(),
		})
		s.writeXiaozhiError("invalid_audio", "invalid Opus audio packet")
		return
	}
	s.handlePCM(robot.XiaozhiAudioFormat, len(data), pcm)
}

func (s *Session) writeXiaozhiError(code, message string) {
	if err := s.writeJSON(robot.XiaozhiErrorFrame(s.ID, code, message)); err != nil && !errors.Is(err, s.Context.Err()) {
		s.server.warn(s.Context, "device_gateway.xiaozhi.error_write_failed", s.ID, map[string]any{
			"error_code": code, "error": err.Error(),
		})
	}
}

func (s *Session) xiaozhiMCPRequestFrame(commandID, method string, params map[string]any) (map[string]any, error) {
	if s == nil || s.protocol != sessionProtocolXiaozhi {
		return nil, fmt.Errorf("session is not using the Xiaozhi protocol")
	}
	return robot.XiaozhiMCPRequestFrame(s.ID, commandID, method, params), nil
}
