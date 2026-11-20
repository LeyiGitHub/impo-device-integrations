package robot

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
)

type InteractionParam struct {
	Presentation PresentationAdvertisement `json:"presentation,omitempty"`

	MCPCancellation      bool   `json:"mcp_cancellation,omitempty"`
	Scene                string `json:"scene"`
	Type                 string `json:"type,omitempty"`
	MCP                  string `json:"mcp,omitempty"`
	ToolProtocolVersion  string `json:"tool_protocol_version,omitempty"`
	ASRRejectionFeedback bool   `json:"asr_rejection_feedback,omitempty"`
	PlaybackFeedback     bool   `json:"playback_feedback,omitempty"`
	// PlaybackFeedbackControl declares that optional Player telemetry is
	// returned on Control. It is never an Output/Turn/Session acknowledgement.
	PlaybackFeedbackControl bool   `json:"playback_feedback_control,omitempty"`
	PCMStreamPlayback       bool   `json:"pcm_stream_playback,omitempty"`
	OpusStreamPlayback      bool   `json:"opus_stream_playback,omitempty"`
	DownlinkCodecPreference string `json:"downlink_codec_preference,omitempty"`
	// PCMStreamControl declares that latency-critical PCM generation commands,
	// currently cancel, are received on the control WebSocket. PCM
	// start/end remain on media because they must stay ordered with binary data.
	PCMStreamControl bool `json:"pcm_stream_control,omitempty"`
	// PCMStreamOutputLane declares that the client accepts the optional
	// output_lane field on pcm_stream start frames. Keep this independently
	// negotiated so existing direct-PCM clients retain their original wire
	// payload even if they reject unknown JSON fields.
	PCMStreamOutputLane bool `json:"pcm_stream_output_lane,omitempty"`
	// UrgentPlaybackStop declares support for the dedicated control-plane
	// playback interrupt. Unlike MCP and pcm_stream cancel, this signal is
	// handled by a high-priority device path and is fenced by generation.
	UrgentPlaybackStop bool `json:"urgent_playback_stop,omitempty"`
	// UrgentPlaybackDuck declares support for reversible attenuation on the
	// same high-priority control path while speech is a provisional barge-in
	// candidate. Current admission does not distinguish near/far field.
	UrgentPlaybackDuck bool `json:"urgent_playback_duck,omitempty"`
	// MediaWebSocket declares that microphone audio and PCM playback use the
	// dedicated /v1/media WebSocket rather than the control connection.
	MediaWebSocket bool `json:"media_websocket,omitempty"`
	// MediaWindowFlowControl declares absolute, epoch-scoped PCM receive
	// windows. It replaces playback acknowledgements as the memory-safety
	// mechanism for direct PCM streaming.
	MediaWindowFlowControl bool `json:"media_window_flow_control,omitempty"`
	// VoiceStateSnapshot declares support for periodic, versioned business-state
	// projections. The device derives UI locally and never acknowledges these
	// frames; a missing snapshot is handled by its own bounded Control lease.
	VoiceStateSnapshot      bool         `json:"voice_state_snapshot,omitempty"`
	DeviceIdleWindow        bool         `json:"device_idle_window,omitempty"`
	DeviceApplicationEvents bool         `json:"device_application_events,omitempty"`
	FirmwareInfo            FirmwareInfo `json:"firmware_info,omitempty"`
}

type FirmwareInfo struct {
	Type    string `json:"type,omitempty"`
	Version string `json:"version,omitempty"`
}

func (p *InteractionParam) UnmarshalJSON(data []byte) error {
	var raw struct {
		Presentation PresentationAdvertisement `json:"presentation"`

		MCPCancellation         bool            `json:"mcp_cancellation"`
		Scene                   string          `json:"scene"`
		Type                    string          `json:"type"`
		MCP                     json.RawMessage `json:"mcp"`
		ToolProtocolVersion     string          `json:"tool_protocol_version"`
		ASRRejectionFeedback    bool            `json:"asr_rejection_feedback"`
		PlaybackFeedback        bool            `json:"playback_feedback"`
		PlaybackFeedbackControl bool            `json:"playback_feedback_control"`
		PCMStreamPlayback       bool            `json:"pcm_stream_playback"`
		OpusStreamPlayback      bool            `json:"opus_stream_playback"`
		DownlinkCodecPreference string          `json:"downlink_codec_preference"`
		PCMStreamControl        bool            `json:"pcm_stream_control"`
		PCMStreamOutputLane     bool            `json:"pcm_stream_output_lane"`
		UrgentPlaybackStop      bool            `json:"urgent_playback_stop"`
		UrgentPlaybackDuck      bool            `json:"urgent_playback_duck"`
		MediaWebSocket          bool            `json:"media_websocket"`
		MediaWindowFlowControl  bool            `json:"media_window_flow_control"`
		VoiceStateSnapshot      bool            `json:"voice_state_snapshot"`
		DeviceIdleWindow        bool            `json:"device_idle_window"`
		DeviceApplicationEvents bool            `json:"device_application_events"`
		FirmwareInfo            FirmwareInfo    `json:"firmware_info"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	p.Scene = raw.Scene
	p.Presentation = raw.Presentation
	p.Type = raw.Type
	p.ToolProtocolVersion = raw.ToolProtocolVersion
	p.ASRRejectionFeedback = raw.ASRRejectionFeedback
	p.MCPCancellation = raw.MCPCancellation
	p.PlaybackFeedback = raw.PlaybackFeedback
	p.PlaybackFeedbackControl = raw.PlaybackFeedbackControl
	p.PCMStreamPlayback = raw.PCMStreamPlayback
	p.OpusStreamPlayback = raw.OpusStreamPlayback
	p.DownlinkCodecPreference = strings.ToLower(strings.TrimSpace(raw.DownlinkCodecPreference))
	p.PCMStreamControl = raw.PCMStreamControl
	p.PCMStreamOutputLane = raw.PCMStreamOutputLane
	p.UrgentPlaybackStop = raw.UrgentPlaybackStop
	p.UrgentPlaybackDuck = raw.UrgentPlaybackDuck
	p.MediaWebSocket = raw.MediaWebSocket
	p.MediaWindowFlowControl = raw.MediaWindowFlowControl
	p.VoiceStateSnapshot = raw.VoiceStateSnapshot
	p.DeviceIdleWindow = raw.DeviceIdleWindow
	p.DeviceApplicationEvents = raw.DeviceApplicationEvents
	p.FirmwareInfo = raw.FirmwareInfo
	if len(raw.MCP) == 0 || string(raw.MCP) == "null" {
		p.MCP = ""
		return nil
	}
	var mcpString string
	if err := json.Unmarshal(raw.MCP, &mcpString); err == nil {
		p.MCP = strings.TrimSpace(mcpString)
		return nil
	}
	var mcpBool bool
	if err := json.Unmarshal(raw.MCP, &mcpBool); err == nil {
		p.MCP = strconv.FormatBool(mcpBool)
		return nil
	}
	return errors.New("mcp must be string or bool")
}

type AIUIAction struct {
	Transport            string         `json:"-"`
	Action               string         `json:"action"`
	CID                  string         `json:"cid,omitempty"`
	RID                  string         `json:"rid,omitempty"`
	Tag                  string         `json:"tag,omitempty"`
	FID                  string         `json:"fid,omitempty"`
	Method               string         `json:"method,omitempty"`
	ID                   string         `json:"id,omitempty"`
	Event                string         `json:"event,omitempty"`
	DeliveryID           string         `json:"delivery_id,omitempty"`
	FeedbackID           string         `json:"feedback_id,omitempty"`
	ControlSessionID     string         `json:"control_session_id,omitempty"`
	PlayerState          string         `json:"player_state,omitempty"`
	State                string         `json:"state,omitempty"`
	ReasonCode           string         `json:"reason_code,omitempty"`
	ErrorCode            string         `json:"error_code,omitempty"`
	ErrorMessage         string         `json:"error_message,omitempty"`
	MediaEpoch           uint64         `json:"media_epoch,omitempty"`
	PlaybackGeneration   uint64         `json:"playback_generation,omitempty"`
	DisconnectDiagnostic map[string]any `json:"-"`
	WindowUpdateSeq      uint64         `json:"window_update_seq,omitempty"`
	ConsumedSeq          uint64         `json:"consumed_seq,omitempty"`
	ConsumedBytesTotal   uint64         `json:"consumed_bytes_total,omitempty"`
	BufferedMS           uint64         `json:"buffered_ms,omitempty"`
	AvailableWindowBytes uint64         `json:"available_window_bytes,omitempty"`
	OccurredUnixMS       int64          `json:"occurred_unix_ms,omitempty"`
	PrepareMS            int64          `json:"prepare_ms,omitempty"`
	Data                 map[string]any `json:"data,omitempty"`
	Params               AIUIParams     `json:"params,omitempty"`
	Result               map[string]any `json:"result,omitempty"`
	Error                *MCPError      `json:"error,omitempty"`
}

type AIUIParams struct {
	DataType string         `json:"data_type,omitempty"`
	AUE      string         `json:"aue,omitempty"`
	Raw      map[string]any `json:"-"`
}

type MCPError struct {
	Code          int64  `json:"code"`
	Message       string `json:"message,omitempty"`
	Tool          string `json:"tool,omitempty"`
	ExecutionTime int64  `json:"executionTime,omitempty"`
}

func DecodeInteractionParam(encoded string) (InteractionParam, error) {
	encoded = strings.TrimSpace(encoded)
	if encoded == "" {
		return InteractionParam{}, errors.New("param is required")
	}
	var raw []byte
	var err error
	decoders := []*base64.Encoding{
		base64.StdEncoding,
		base64.RawStdEncoding,
		base64.URLEncoding,
		base64.RawURLEncoding,
	}
	for _, decoder := range decoders {
		raw, err = decoder.DecodeString(encoded)
		if err == nil {
			break
		}
	}
	if err != nil {
		return InteractionParam{}, err
	}
	var param InteractionParam
	if err := json.Unmarshal(raw, &param); err != nil {
		return InteractionParam{}, err
	}
	if strings.TrimSpace(param.Scene) == "" {
		return InteractionParam{}, errors.New("scene is required")
	}
	return param, nil
}

func DecodeAIUIAction(data []byte) (AIUIAction, error) {
	var raw map[string]any
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.UseNumber()
	if err := decoder.Decode(&raw); err != nil {
		return AIUIAction{}, err
	}

	action := AIUIAction{
		Action:           StringFromAny(raw["action"]),
		CID:              StringFromAny(raw["cid"]),
		RID:              StringFromAny(raw["rid"]),
		Tag:              StringFromAny(raw["tag"]),
		FID:              StringFromAny(raw["fid"]),
		Method:           StringFromAny(raw["method"]),
		ID:               StringFromAny(raw["id"]),
		Event:            StringFromAny(raw["event"]),
		DeliveryID:       StringFromAny(raw["delivery_id"]),
		FeedbackID:       StringFromAny(raw["feedback_id"]),
		ControlSessionID: StringFromAny(raw["control_session_id"]),
		PlayerState:      StringFromAny(raw["player_state"]),
		State:            StringFromAny(raw["state"]),
		ReasonCode:       StringFromAny(raw["reason_code"]),
		ErrorCode:        StringFromAny(raw["error_code"]),
		ErrorMessage:     StringFromAny(raw["error_message"]),
	}
	action.DisconnectDiagnostic, _ = raw["disconnect_diagnostic"].(map[string]any)
	if action.ErrorMessage == "" {
		action.ErrorMessage = StringFromAny(raw["message"])
	}
	if mediaEpoch := StringFromAny(raw["media_epoch"]); mediaEpoch != "" {
		action.MediaEpoch, _ = strconv.ParseUint(mediaEpoch, 10, 64)
	}
	if generation := StringFromAny(raw["playback_generation"]); generation != "" {
		action.PlaybackGeneration, _ = strconv.ParseUint(generation, 10, 64)
	}
	if seq := StringFromAny(raw["window_update_seq"]); seq != "" {
		action.WindowUpdateSeq, _ = strconv.ParseUint(seq, 10, 64)
	}
	if seq := StringFromAny(raw["consumed_seq"]); seq != "" {
		action.ConsumedSeq, _ = strconv.ParseUint(seq, 10, 64)
	}
	if consumed := StringFromAny(raw["consumed_bytes_total"]); consumed != "" {
		action.ConsumedBytesTotal, _ = strconv.ParseUint(consumed, 10, 64)
	}
	if buffered := StringFromAny(raw["buffered_ms"]); buffered != "" {
		action.BufferedMS, _ = strconv.ParseUint(buffered, 10, 64)
	}
	if available := StringFromAny(raw["available_window_bytes"]); available != "" {
		action.AvailableWindowBytes, _ = strconv.ParseUint(available, 10, 64)
	}
	if occurred := StringFromAny(raw["occurred_unix_ms"]); occurred != "" {
		action.OccurredUnixMS, _ = strconv.ParseInt(occurred, 10, 64)
	}
	if prepare := StringFromAny(raw["prepare_ms"]); prepare != "" {
		action.PrepareMS, _ = strconv.ParseInt(prepare, 10, 64)
	}
	if dataMap, ok := raw["data"].(map[string]any); ok {
		action.Data = dataMap
		if action.ReasonCode == "" {
			action.ReasonCode = StringFromAny(dataMap["reason_code"])
		}
		if action.ErrorCode == "" {
			action.ErrorCode = StringFromAny(dataMap["error_code"])
		}
		action.DisconnectDiagnostic, _ = raw["disconnect_diagnostic"].(map[string]any)
		if action.ErrorMessage == "" {
			action.ErrorMessage = StringFromAny(dataMap["error_message"])
			action.DisconnectDiagnostic, _ = raw["disconnect_diagnostic"].(map[string]any)
			if action.ErrorMessage == "" {
				action.ErrorMessage = StringFromAny(dataMap["message"])
			}
		}
	}
	if resultMap, ok := raw["result"].(map[string]any); ok {
		action.Result = resultMap
	}
	if rawError, ok := raw["error"]; ok && rawError != nil {
		remarshal, _ := json.Marshal(rawError)
		var mcpError MCPError
		if err := json.Unmarshal(remarshal, &mcpError); err != nil {
			return AIUIAction{}, err
		}
		action.Error = &mcpError
	}
	if params, ok := raw["params"].(map[string]any); ok {
		action.Params.Raw = params
		action.Params.DataType = StringFromAny(params["data_type"])
		action.Params.AUE = StringFromAny(params["aue"])
		if action.RID == "" {
			action.RID = nestedString(params, "nlu_properties", "custom", "rid")
		}
	}
	action.Action = strings.TrimSpace(action.Action)
	if action.Action == "" {
		return AIUIAction{}, errors.New("action is required")
	}
	return action, nil
}

func ConnectedFrame() map[string]any {
	return map[string]any{"action": "connected"}
}

// VoiceStateFrame is a complete, idempotent projection of Gateway business
// state. It is deliberately telemetry-like: delivery is never acknowledged and
// can never gate ASR, Agent, TTS, playback, or Session progress.
func VoiceStateFrame(data map[string]any) map[string]any {
	if data == nil {
		data = map[string]any{}
	}
	return map[string]any{"action": "voice_state", "data": data}
}

// StandbyGuidanceFrame updates the rotating prompts shown below the standby
// expression. The mp_guide fields keep compatibility with already-deployed
// firmware that parsed theme.frontend.banner only after the legacy QR payload.
func StandbyGuidanceFrame(prompts []string, intervalMS int) map[string]any {
	resources := make([]map[string]any, 0, 10)
	seen := make(map[string]struct{}, len(prompts))
	for _, value := range prompts {
		prompt := strings.TrimSpace(value)
		if prompt == "" || len(prompt) > 120 {
			continue
		}
		if _, exists := seen[prompt]; exists {
			continue
		}
		seen[prompt] = struct{}{}
		resources = append(resources, map[string]any{"text": prompt})
		if len(resources) == 10 {
			break
		}
	}
	if len(resources) == 0 {
		resources = append(resources, map[string]any{"text": "#唤醒词#，你的梦想是什么"})
	}
	if intervalMS <= 0 {
		intervalMS = 5000
	}
	return map[string]any{
		"action": "result",
		"from":   "pushup",
		"pushup": true,
		"data": map[string]any{
			"sub": "theme",
			"mp_guide": map[string]any{
				"role_config": map[string]any{"image_url": ""},
			},
			"theme": map[string]any{
				"frontend": map[string]any{
					"banner": map[string]any{
						"interval_ms": intervalMS,
						"resources":   resources,
					},
				},
			},
		},
	}
}

// ResourceConfigRefreshFrame asks compatible firmware to re-query the
// authenticated device configurations endpoint. Delivery is intentionally
// idempotent: firmware still compares the resource size and MD5 before writing.
func ResourceConfigRefreshFrame(commandID, resource string, revision int64) map[string]any {
	return map[string]any{
		"action": "result",
		"from":   "pushup",
		"pushup": true,
		"data": map[string]any{
			"device_control": map[string]any{
				"command":    "refresh_resources",
				"command_id": commandID,
				"resource":   resource,
				"revision":   revision,
			},
		},
	}
}

func StartedFrame(cid, rid, tag string) map[string]any {
	frame := map[string]any{"action": "started"}
	if cid != "" {
		frame["cid"] = cid
	}
	if rid != "" {
		frame["rid"] = rid
	}
	if tag != "" {
		frame["tag"] = tag
	}
	return frame
}

func FinishFrame(cid, rid string) map[string]any {
	frame := map[string]any{"action": "finish"}
	if cid != "" {
		frame["cid"] = cid
	}
	if rid != "" {
		frame["rid"] = rid
	}
	return frame
}

func ErrorFrame(code, message string) map[string]any {
	return map[string]any{
		"action":  "error",
		"code":    code,
		"message": message,
	}
}

func VADFrame() map[string]any {
	return map[string]any{"action": "vad"}
}

// ASRRejectedFrame is an opt-in extension for clients that can keep capturing
// after a low-quality utterance. Legacy firmware never receives this frame.
func ASRRejectedFrame(cid, rid, reason string) map[string]any {
	frame := VADFrame()
	frame["reason"] = reason
	frame["retryable"] = true
	if cid != "" {
		frame["cid"] = cid
	}
	if rid != "" {
		frame["rid"] = rid
	}
	return frame
}

func TTSResultFrame(cid, rid, url string) map[string]any {
	return TTSResultFrameWithDelivery(cid, rid, url, "")
}

// TTSResultFrameWithDelivery adds the Agent delivery correlation only for
// clients that explicitly advertise playback_feedback support.
func TTSResultFrameWithDelivery(cid, rid, url, deliveryID string) map[string]any {
	frame := map[string]any{
		"action": "result",
		"data": map[string]any{
			"sub":     "tts",
			"is_last": true,
			"content": base64.StdEncoding.EncodeToString([]byte(url)),
		},
	}
	if cid != "" {
		frame["cid"] = cid
	}
	if rid != "" {
		frame["rid"] = rid
	}
	if deliveryID != "" {
		frame["delivery_id"] = deliveryID
	}
	return frame
}

func PCMStreamStartFrame(cid, rid, streamID, deliveryID string, sampleRateHz, channelCount uint32,
	playbackGeneration uint64, finalSentence bool, includeOutputLane bool, outputLane uint32) map[string]any {
	frame := map[string]any{
		"action":              "pcm_stream",
		"event":               "start",
		"stream_id":           streamID,
		"delivery_id":         deliveryID,
		"playback_generation": playbackGeneration,
		"final_sentence":      finalSentence,
		"format": map[string]any{
			"encoding":        "PCM_S16LE",
			"sample_rate_hz":  sampleRateHz,
			"channel_count":   channelCount,
			"bits_per_sample": 16,
		},
	}
	if includeOutputLane {
		frame["output_lane"] = outputLane
	}
	if cid != "" {
		frame["cid"] = cid
	}
	if rid != "" {
		frame["rid"] = rid
	}
	return frame
}

// PCMStreamPrewarmFrame asks a direct-PCM capable device to prepare its
// existing player for the declared format. It deliberately carries no stream
// or delivery id: prewarming must not reserve the serialized playback slot or
// report that audible speech has begun.
func PCMStreamPrewarmFrame(cid, rid string, sampleRateHz, channelCount uint32) map[string]any {
	frame := map[string]any{
		"action": "pcm_stream",
		"event":  "prewarm",
		"format": map[string]any{
			"encoding":        "PCM_S16LE",
			"sample_rate_hz":  sampleRateHz,
			"channel_count":   channelCount,
			"bits_per_sample": 16,
		},
	}
	if cid != "" {
		frame["cid"] = cid
	}
	if rid != "" {
		frame["rid"] = rid
	}
	return frame
}

// UrgentPlaybackStopFrame is the latency-critical control-plane interrupt.
// playbackGeneration is the first generation that must be preserved: device
// playback from an older generation is stopped, while a delayed duplicate
// cannot stop a newly-started stream in this generation.
func UrgentPlaybackStopFrame(cid, rid, interruptID, reasonCode string, playbackGeneration uint64) map[string]any {
	data := map[string]any{
		"intent":              "STOP",
		"interrupt_id":        interruptID,
		"playback_generation": playbackGeneration,
	}
	if reasonCode != "" {
		data["reason_code"] = reasonCode
	}
	frame := map[string]any{
		"action": "playback_interrupt",
		"data":   data,
	}
	if cid != "" {
		frame["cid"] = cid
	}
	if rid != "" {
		frame["rid"] = rid
	}
	return frame
}

// UrgentPlaybackDuckFrame attenuates or restores exactly one active playback
// generation without advancing its irreversible STOP fence.
func UrgentPlaybackDuckFrame(cid, rid, candidateID, reasonCode string, targetPlaybackGeneration uint64, duck bool) map[string]any {
	intent := "UNDUCK"
	if duck {
		intent = "DUCK"
	}
	frame := map[string]any{
		"action": "playback_interrupt",
		"data": map[string]any{
			"intent":                     intent,
			"candidate_id":               strings.TrimSpace(candidateID),
			"reason_code":                strings.TrimSpace(reasonCode),
			"target_playback_generation": targetPlaybackGeneration,
		},
	}
	if cid != "" {
		frame["cid"] = cid
	}
	if rid != "" {
		frame["rid"] = rid
	}
	return frame
}

func PCMStreamEndFrame(streamID, deliveryID string, finalSentence bool) map[string]any {
	return map[string]any{
		"action":         "pcm_stream",
		"event":          "end",
		"stream_id":      streamID,
		"delivery_id":    deliveryID,
		"final_sentence": finalSentence,
	}
}

func PCMStreamCancelFrame(streamID, deliveryID, reasonCode string) map[string]any {
	frame := map[string]any{
		"action":      "pcm_stream",
		"event":       "cancel",
		"stream_id":   streamID,
		"delivery_id": deliveryID,
	}
	if reasonCode != "" {
		frame["reason_code"] = reasonCode
	}
	return frame
}

// PCMStreamCancelControlFrame moves the latency-critical player cancellation
// off the PCM data plane. Unlike start/end, cancellation does not need FIFO
// ordering with binary audio; it must bypass queued media frames instead.
func PCMStreamCancelControlFrame(streamID, deliveryID, reasonCode string,
	playbackGeneration uint64) map[string]any {
	data := map[string]any{
		"event":               "cancel",
		"stream_id":           streamID,
		"delivery_id":         deliveryID,
		"playback_generation": playbackGeneration,
	}
	if reasonCode != "" {
		data["reason_code"] = reasonCode
	}
	return map[string]any{
		"action": "pcm_stream_control",
		"data":   data,
	}
}

// IATResultFrame emits a non-final recognition result. The deployed robot
// treats any numbered non-final IAT result as an instruction to stop the
// current TTS player, so this can interrupt playback without enqueueing a
// synthetic silence URL.
func IATResultFrame(cid, rid, text string, resultID int64) map[string]any {
	frame := map[string]any{
		"action": "result",
		"data": map[string]any{
			"sub":       "iat",
			"is_last":   false,
			"text":      text,
			"result_id": resultID,
		},
	}
	if cid != "" {
		frame["cid"] = cid
	}
	if rid != "" {
		frame["rid"] = rid
	}
	return frame
}

func MCPRequestFrame(id, method string, params map[string]any) map[string]any {
	return map[string]any{
		"action": "mcp",
		"data": map[string]any{
			"id":     id,
			"method": method,
			"params": params,
		},
	}
}

func StringFromAny(value any) string {
	switch typed := value.(type) {
	case string:
		return strings.TrimSpace(typed)
	case json.Number:
		return strings.TrimSpace(typed.String())
	case float64:
		return strconv.FormatFloat(typed, 'f', -1, 64)
	case float32:
		return strconv.FormatFloat(float64(typed), 'f', -1, 32)
	case int:
		return strconv.Itoa(typed)
	case int64:
		return strconv.FormatInt(typed, 10)
	case uint64:
		return strconv.FormatUint(typed, 10)
	default:
		return ""
	}
}

func nestedString(root map[string]any, path ...string) string {
	var current any = root
	for _, key := range path {
		object, ok := current.(map[string]any)
		if !ok {
			return ""
		}
		current = object[key]
	}
	return StringFromAny(current)
}

func OpusStreamStartFrame(cid, rid, streamID, deliveryID string, sampleRateHz, channelCount uint32,
	playbackGeneration uint64, finalSentence bool, includeOutputLane bool, outputLane uint32,
	frameDurationMS uint32) map[string]any {
	frame := map[string]any{
		"action":              "pcm_stream",
		"event":               "start",
		"stream_id":           streamID,
		"delivery_id":         deliveryID,
		"playback_generation": playbackGeneration,
		"final_sentence":      finalSentence,
		"format": map[string]any{
			"encoding":                "OPUS",
			"sample_rate_hz":          sampleRateHz,
			"channel_count":           channelCount,
			"frame_duration_ms":       frameDurationMS,
			"decoded_bits_per_sample": 16,
		},
	}
	if includeOutputLane {
		frame["output_lane"] = outputLane
	}
	if cid != "" {
		frame["cid"] = cid
	}
	if rid != "" {
		frame["rid"] = rid
	}
	return frame
}
