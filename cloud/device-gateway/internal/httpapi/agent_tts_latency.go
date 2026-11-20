package httpapi

import (
	"strings"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
)

func (s *Session) ttsStreamTraceForPlan(tts *agentv1.TtsText) ttsStreamTrace {
	fields := ttsTextFields(tts)
	return ttsStreamTrace{
		SessionID:          s.ID,
		DeviceID:           s.DeviceID,
		RunID:              stringField(fields, "run_id"),
		TurnID:             stringField(fields, "turn_id"),
		OutputID:           stringField(fields, "output_id"),
		DeliveryID:         stringField(fields, "delivery_id"),
		Lane:               stringField(fields, "lane"),
		AudioEpoch:         int64Field(fields, "audio_epoch"),
		PlaybackGeneration: uint64Field(fields, "playback_generation"),
	}
}

func ttsTextLatencyFields(tts *agentv1.TtsText, extra map[string]any) map[string]any {
	fields := ttsTextFields(tts)
	for key, value := range extra {
		fields[key] = value
	}
	return fields
}

func ttsStartedLatencyFields(started *agentv1.TtsAudioStarted, plan *agentv1.TtsText) map[string]any {
	fields := ttsTextFields(plan)
	if started != nil {
		fields["delivery_id"] = firstNonEmpty(started.GetDeliveryId(), stringField(fields, "delivery_id"))
		fields["output_id"] = firstNonEmpty(started.GetOutputId(), stringField(fields, "output_id"))
		fields["sentence_seq"] = started.GetSentenceSeq()
		fields["audio_epoch"] = started.GetAudioEpoch()
		fields["sample_rate_hz"] = started.GetSampleRateHz()
		fields["channel_count"] = started.GetChannelCount()
		if execution := started.GetExecution(); execution != nil {
			fields["run_id"] = firstNonEmpty(execution.GetRunId(), stringField(fields, "run_id"))
			fields["turn_id"] = firstNonEmpty(execution.GetTurnId(), stringField(fields, "turn_id"))
		}
	}
	return fields
}

func ttsChunkLatencyFields(chunk *agentv1.TtsAudioChunk, plan *agentv1.TtsText, started *agentv1.TtsAudioStarted, audioDuration time.Duration) map[string]any {
	fields := ttsStartedLatencyFields(started, plan)
	if chunk != nil {
		fields["delivery_id"] = firstNonEmpty(chunk.GetDeliveryId(), stringField(fields, "delivery_id"))
		fields["chunk_seq"] = chunk.GetChunkSeq()
		fields["pcm_bytes"] = len(chunk.GetPcm())
		fields["playback_generation"] = chunk.GetPlaybackGeneration()
	}
	fields["audio_duration_ms"] = durationMS(audioDuration)
	return fields
}

func ttsTerminalLatencyFields(terminal *agentv1.TtsAudioTerminal, plan *agentv1.TtsText, started *agentv1.TtsAudioStarted, audioDuration time.Duration) map[string]any {
	fields := ttsStartedLatencyFields(started, plan)
	if terminal != nil {
		fields["delivery_id"] = firstNonEmpty(terminal.GetDeliveryId(), stringField(fields, "delivery_id"))
		fields["terminal_state"] = terminal.GetState().String()
		fields["total_chunks"] = terminal.GetTotalChunks()
		fields["reason_code"] = terminal.GetReasonCode()
	}
	fields["audio_duration_ms"] = durationMS(audioDuration)
	return fields
}

func ttsTextFields(tts *agentv1.TtsText) map[string]any {
	fields := map[string]any{}
	if tts == nil {
		return fields
	}
	fields["utterance_id"] = tts.GetUtteranceId()
	fields["output_id"] = tts.GetOutputId()
	fields["sentence_seq"] = tts.GetSentenceSeq()
	fields["delivery_id"] = tts.GetDeliveryId()
	fields["lane"] = tts.GetLane().String()
	fields["audio_epoch"] = tts.GetAudioEpoch()
	fields["playback_generation"] = tts.GetPlaybackGeneration()
	fields["final_sentence"] = tts.GetFinalSentence()
	fields["text_bytes"] = len(tts.GetText())
	if execution := tts.GetExecution(); execution != nil {
		fields["run_id"] = execution.GetRunId()
		fields["turn_id"] = execution.GetTurnId()
		fields["execution_id"] = execution.GetExecutionId()
		fields["generation"] = execution.GetGeneration()
	}
	return fields
}

func stringField(fields map[string]any, key string) string {
	value, _ := fields[key].(string)
	return strings.TrimSpace(value)
}

func int64Field(fields map[string]any, key string) int64 {
	switch value := fields[key].(type) {
	case int64:
		return value
	case int:
		return int64(value)
	case uint64:
		return int64(value)
	default:
		return 0
	}
}

func uint64Field(fields map[string]any, key string) uint64 {
	switch value := fields[key].(type) {
	case uint64:
		return value
	case int64:
		if value > 0 {
			return uint64(value)
		}
	case int:
		if value > 0 {
			return uint64(value)
		}
	}
	return 0
}
