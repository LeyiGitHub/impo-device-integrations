package httpapi

import (
	"strings"
	"time"

	"device-gateway/internal/robot"
)

// The Agent TTS lane currently emits 24 kHz mono PCM. Prewarming is an
// optimization only: if a future voice uses another format, the following
// stream start remains the authoritative format declaration.
const (
	directPCMPrewarmSampleRateHz uint32 = 24000
	directPCMPrewarmChannels     uint32 = 1
)

// prewarmDirectPCMPlaybackAsync overlaps the device player cold start with
// Agent/LLM work. It never waits for acknowledgement and cannot block turn
// admission or TTS generation.
func (s *Session) prewarmDirectPCMPlaybackAsync(trigger string) {
	if s == nil || !s.useWebSocketPCMStream() || !s.mediaWebSocketRequired() {
		return
	}
	go s.prewarmDirectPCMPlayback(trigger)
}

func (s *Session) prewarmDirectPCMPlayback(trigger string) {
	if s == nil || !s.useWebSocketPCMStream() || !s.mediaWebSocketRequired() {
		return
	}
	trigger = strings.TrimSpace(trigger)

	// The device exposes one PCM player. An active/cancelling delivery owns it
	// until terminal feedback, so a speculative prewarm must never touch it.
	s.agentStateMu.Lock()
	active := s.activePCMStream
	s.agentStateMu.Unlock()
	if active != nil {
		if s.server != nil {
			s.server.trace(s.Context, "device_gateway.agent_tts.pcm_prewarm_skipped", s.ID, map[string]any{
				"trigger": trigger, "reason": "active_pcm_stream",
				"stream_id": active.streamID, "delivery_id": active.deliveryID,
			})
		}
		return
	}

	cid, rid := s.currentInteractionIDs()
	startedAt := time.Now()
	err := s.writeMediaJSON(robot.PCMStreamPrewarmFrame(
		cid, rid, directPCMPrewarmSampleRateHz, directPCMPrewarmChannels,
	))
	duration := time.Since(startedAt)
	if err != nil {
		// Prewarm is strictly best-effort. The real PCM start frame retains the
		// existing cold-start fallback and must remain unaffected.
		if s.server != nil {
			s.server.warn(s.Context, "device_gateway.agent_tts.pcm_prewarm_unavailable", s.ID, map[string]any{
				"trigger": trigger, "error": err.Error(), "duration_ms": durationMS(duration),
			})
		}
		return
	}
	if s.server != nil {
		s.server.latency(s.Context, "playback", "pcm_player_prewarm_requested", s.ID, map[string]any{
			"trigger": trigger, "sample_rate_hz": directPCMPrewarmSampleRateHz,
			"channel_count": directPCMPrewarmChannels, "duration_ms": durationMS(duration),
		})
	}
}
