package httpapi

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
)

const (
	chatAudioSampleRateHz = 16000
	chatAudioChannelCount = 1
	chatAudioClipLeadMS   = 120
	chatAudioClipTrailMS  = 200
)

type chatAudioSample struct {
	PCM        []byte
	DurationMS int64
}

func (s *Session) appendChatAudioPCM(pcm []byte) {
	if len(pcm) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.chatAudioStartedAt.IsZero() {
		s.chatAudioStartedAt = time.Now().UTC()
	}
	limit := s.server.config.ChatAudioMaxPCMBytes
	if limit <= 0 {
		limit = 8 << 20
	}
	remaining := limit - len(s.chatAudioPCM)
	if remaining <= 0 {
		return
	}
	if len(pcm) > remaining {
		pcm = pcm[:remaining]
	}
	s.chatAudioPCM = append(s.chatAudioPCM, pcm...)
}

func (s *Session) noteChatAudioStreamStart(firstFrameBytes int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	base := len(s.chatAudioPCM) - firstFrameBytes
	if base < 0 {
		base = 0
	}
	s.chatAudioStreamBase = evenPCMOffset(base)
}

func (s *Session) snapshotChatAudioSample(words []*agentv1.WordTiming, windows []*agentv1.SpeakerWindow) chatAudioSample {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.chatAudioSampleLocked(words, windows, true)
}

// copyChatAudioSample returns the PCM that belongs to one ASR result without
// advancing the archive cursor. Human-speech verification is read-only: a
// verifier must never consume audio that the normal snapshot uploader still
// needs to archive.
func (s *Session) copyChatAudioSample(words []*agentv1.WordTiming, windows []*agentv1.SpeakerWindow) chatAudioSample {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.chatAudioSampleLocked(words, windows, false)
}

func (s *Session) chatAudioSampleLocked(
	words []*agentv1.WordTiming,
	windows []*agentv1.SpeakerWindow,
	advanceArchiveOffset bool,
) chatAudioSample {
	if len(s.chatAudioPCM) == 0 {
		return chatAudioSample{}
	}
	// ASR offsets share the audio stream's timeline. Do not reset the continuous
	// capture after one sentence; select only the accepted utterance's PCM range.
	startMS, endMS, timed := chatAudioTimingBounds(words, windows)
	startByte, endByte := s.chatAudioOffset, len(s.chatAudioPCM)
	if timed {
		startMS = maxInt64(0, startMS-chatAudioClipLeadMS)
		endMS += chatAudioClipTrailMS
		startByte = s.chatAudioStreamBase + pcmByteOffset(startMS)
		endByte = minInt(s.chatAudioStreamBase+pcmByteOffset(endMS), len(s.chatAudioPCM))
		if startByte >= len(s.chatAudioPCM) {
			return chatAudioSample{}
		}
	}
	startByte = evenPCMOffset(maxInt(0, startByte))
	endByte = evenPCMOffset(minInt(endByte, len(s.chatAudioPCM)))
	if endByte <= startByte {
		return chatAudioSample{}
	}
	if advanceArchiveOffset {
		s.chatAudioOffset = maxInt(s.chatAudioOffset, endByte)
	}
	pcm := append([]byte(nil), s.chatAudioPCM[startByte:endByte]...)
	return chatAudioSample{PCM: pcm, DurationMS: durationMSFromPCM(len(pcm))}
}

func (s *Session) resetChatAudioCaptureLocked() {
	s.chatAudioPCM = nil
	s.chatAudioStartedAt = time.Time{}
	s.chatAudioOffset = 0
	s.chatAudioStreamBase = 0
}

func (s *Session) archiveChatAudioSample(
	text string,
	clientTurnID string,
	words []*agentv1.WordTiming,
	windows []*agentv1.SpeakerWindow,
) {
	startMS, endMS, timed := chatAudioTimingBounds(words, windows)
	sample := s.snapshotChatAudioSample(words, windows)
	if len(sample.PCM) == 0 {
		s.server.log(s.Context, "device_gateway.chat_audio.snapshot_empty", s.ID, map[string]any{
			"client_turn_id": clientTurnID,
			"text_bytes":     len(strings.TrimSpace(text)),
			"timed":          timed,
			"start_ms":       startMS,
			"end_ms":         endMS,
		})
		return
	}
	if sample.DurationMS < 200 {
		s.server.log(s.Context, "device_gateway.chat_audio.snapshot_short", s.ID, map[string]any{
			"client_turn_id":     clientTurnID,
			"text_bytes":         len(strings.TrimSpace(text)),
			"timed":              timed,
			"start_ms":           startMS,
			"end_ms":             endMS,
			"sample_duration_ms": sample.DurationMS,
			"pcm_bytes":          len(sample.PCM),
		})
	}
	s.emitUtteranceAudioLevelSummary(clientTurnID, len(strings.TrimSpace(text)), sample)
	go func() {
		ctx, cancel := context.WithTimeout(s.Context, 10*time.Second)
		defer cancel()
		s.submitChatAudioSample(ctx, text, clientTurnID, sample)
	}()
}

func (s *Session) emitUtteranceAudioLevelSummary(clientTurnID string, textBytes int, sample chatAudioSample) {
	if s == nil || s.server == nil || len(sample.PCM) == 0 {
		return
	}
	fields := map[string]any{
		"tenant_id":          s.TenantID,
		"product_id":         s.ProductID,
		"device_id":          s.DeviceID,
		"robot_device_id":    s.RobotDeviceID,
		"audio_epoch":        s.currentAudioEpoch(),
		"client_turn_id":     clientTurnID,
		"text_bytes":         textBytes,
		"sample_duration_ms": sample.DurationMS,
		"pcm_bytes":          len(sample.PCM),
	}
	addPCMLevelLogFields(fields, summarizePCM16(sample.PCM))
	s.server.trace(s.Context, "device_gateway.chat_audio.level_summary", s.ID, fields)
	s.writeDevConsoleRuntimeEvent("audio_level_summary", fields)
}

func chatAudioTimingBounds(words []*agentv1.WordTiming, windows []*agentv1.SpeakerWindow) (int64, int64, bool) {
	startMS, endMS, ok := timingBounds(
		len(words),
		func(index int) (int64, int64) {
			return words[index].GetStartTimeMs(), words[index].GetEndTimeMs()
		},
	)
	if ok {
		return startMS, endMS, true
	}
	return timingBounds(
		len(windows),
		func(index int) (int64, int64) {
			return windows[index].GetStartTimeMs(), windows[index].GetEndTimeMs()
		},
	)
}

func timingBounds(length int, value func(int) (int64, int64)) (int64, int64, bool) {
	var startMS, endMS int64
	found := false
	for index := 0; index < length; index++ {
		start, end := value(index)
		if start < 0 || end <= start {
			continue
		}
		if !found || start < startMS {
			startMS = start
		}
		if !found || end > endMS {
			endMS = end
		}
		found = true
	}
	return startMS, endMS, found
}

func pcmByteOffset(milliseconds int64) int {
	if milliseconds <= 0 {
		return 0
	}
	bytesPerSecond := int64(chatAudioSampleRateHz * chatAudioChannelCount * 2)
	return int((milliseconds*bytesPerSecond + 999) / 1000)
}

func evenPCMOffset(offset int) int {
	return offset - offset%2
}

func maxInt(left, right int) int {
	if left > right {
		return left
	}
	return right
}

func minInt(left, right int) int {
	if left < right {
		return left
	}
	return right
}

func maxInt64(left, right int64) int64 {
	if left > right {
		return left
	}
	return right
}

func (s *Session) submitChatAudioSample(ctx context.Context, text, clientTurnID string, sample chatAudioSample) {
	if len(sample.PCM) == 0 || strings.TrimSpace(text) == "" {
		return
	}
	baseURL := strings.TrimRight(strings.TrimSpace(s.server.config.AgentServiceURL), "/")
	if baseURL == "" {
		return
	}
	wav, err := pcm16ToWAV(sample.PCM, chatAudioSampleRateHz, chatAudioChannelCount)
	if err != nil {
		s.server.warn(s.Context, "device_gateway.chat_audio.wav_failed", s.ID, map[string]any{"error": err.Error()})
		return
	}
	target := baseURL + "/internal/gateway/v1/devices/" + url.PathEscape(s.DeviceID) + "/voice-audio-samples"
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	_ = writer.WriteField("session_id", s.ID)
	_ = writer.WriteField("client_turn_id", clientTurnID)
	_ = writer.WriteField("transcript", text)
	_ = writer.WriteField("sample_rate_hz", strconv.Itoa(chatAudioSampleRateHz))
	_ = writer.WriteField("channel_count", strconv.Itoa(chatAudioChannelCount))
	_ = writer.WriteField("duration_ms", strconv.FormatInt(sample.DurationMS, 10))
	part, err := writer.CreateFormFile("audio", "chat-audio.wav")
	if err != nil {
		s.server.warn(s.Context, "device_gateway.chat_audio.multipart_failed", s.ID, map[string]any{"error": err.Error()})
		return
	}
	if _, err := part.Write(wav); err != nil {
		s.server.warn(s.Context, "device_gateway.chat_audio.multipart_failed", s.ID, map[string]any{"error": err.Error()})
		return
	}
	if err := writer.Close(); err != nil {
		s.server.warn(s.Context, "device_gateway.chat_audio.multipart_failed", s.ID, map[string]any{"error": err.Error()})
		return
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body.Bytes()))
	if err != nil {
		s.server.warn(s.Context, "device_gateway.chat_audio.request_failed", s.ID, map[string]any{"error": err.Error()})
		return
	}
	request.Header.Set("Content-Type", writer.FormDataContentType())
	if s.TraceID != "" {
		request.Header.Set("X-Trace-ID", s.TraceID)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		s.server.warn(s.Context, "device_gateway.chat_audio.submit_failed", s.ID, map[string]any{"error": err.Error()})
		return
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 64<<10))
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		s.server.warn(s.Context, "device_gateway.chat_audio.rejected", s.ID, map[string]any{"status": response.StatusCode})
		return
	}
	s.server.trace(s.Context, "device_gateway.chat_audio.submitted", s.ID, map[string]any{
		"client_turn_id": clientTurnID,
		"duration_ms":    sample.DurationMS,
		"wav_bytes":      len(wav),
	})
}

func pcm16ToWAV(pcm []byte, sampleRateHz int, channelCount int) ([]byte, error) {
	if len(pcm) == 0 || len(pcm)%2 != 0 || sampleRateHz <= 0 || channelCount <= 0 {
		return nil, errInvalidChatAudio
	}
	byteRate := uint32(sampleRateHz * channelCount * 2)
	blockAlign := uint16(channelCount * 2)
	var out bytes.Buffer
	out.Grow(44 + len(pcm))
	_, _ = out.WriteString("RIFF")
	_ = binary.Write(&out, binary.LittleEndian, uint32(36+len(pcm)))
	_, _ = out.WriteString("WAVE")
	_, _ = out.WriteString("fmt ")
	_ = binary.Write(&out, binary.LittleEndian, uint32(16))
	_ = binary.Write(&out, binary.LittleEndian, uint16(1))
	_ = binary.Write(&out, binary.LittleEndian, uint16(channelCount))
	_ = binary.Write(&out, binary.LittleEndian, uint32(sampleRateHz))
	_ = binary.Write(&out, binary.LittleEndian, byteRate)
	_ = binary.Write(&out, binary.LittleEndian, blockAlign)
	_ = binary.Write(&out, binary.LittleEndian, uint16(16))
	_, _ = out.WriteString("data")
	_ = binary.Write(&out, binary.LittleEndian, uint32(len(pcm)))
	_, _ = out.Write(pcm)
	return out.Bytes(), nil
}

func durationMSFromPCM(bytes int) int64 {
	if bytes <= 0 {
		return 0
	}
	frames := bytes / (2 * chatAudioChannelCount)
	return int64(frames) * 1000 / chatAudioSampleRateHz
}

var errInvalidChatAudio = errors.New("invalid chat audio")
