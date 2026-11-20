package httpapi

import (
	"fmt"
	"strings"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
	"device-gateway/internal/audio"
	"device-gateway/internal/robot"
)

const xiaozhiTTSPrebufferPackets = 6
const xiaozhiTTSPacketInterval = time.Duration(robot.XiaozhiFrameDurationMS) * time.Millisecond
const xiaozhiTTSSentenceGap = xiaozhiTTSPacketInterval

func (s *Session) deliverXiaozhiTTS(tts *agentv1.TtsText, pcm []byte, sampleRate, channels uint32) time.Duration {
	if sampleRate != robot.XiaozhiOutputSampleRate || channels != robot.XiaozhiChannelCount {
		s.server.warn(s.Context, "device_gateway.xiaozhi.tts_invalid_format", s.ID, map[string]any{
			"sample_rate_hz": sampleRate, "channel_count": channels,
		})
		s.closeXiaozhiTTSAfterTerminalFailure(tts, "XIAOZHI_TTS_FORMAT_UNSUPPORTED")
		s.sendAgentPlayback(tts, agentv1.PlaybackState_PLAYBACK_FAILED, "XIAOZHI_TTS_FORMAT_UNSUPPORTED")
		return 0
	}
	finalDelivery := xiaozhiFinalTTSDelivery(tts)
	encodedPCM := pcm
	sentenceGap := time.Duration(0)
	if !finalDelivery {
		// Xiaozhi configures its downlink decoder for fixed 60 ms Opus frames.
		// One silent frame is the closest safe representation of the requested
		// roughly 50 ms pause and preserves the continuous packet timeline.
		gapBytes := int(sampleRate) * int(channels) * 2 * robot.XiaozhiFrameDurationMS / 1000
		encodedPCM = make([]byte, len(pcm)+gapBytes)
		copy(encodedPCM, pcm)
		sentenceGap = xiaozhiTTSSentenceGap
	}
	packets, err := audio.EncodeOpusPCM(
		encodedPCM,
		int(sampleRate),
		int(channels),
		robot.XiaozhiFrameDurationMS,
	)
	if err != nil {
		s.server.warn(s.Context, "device_gateway.xiaozhi.tts_encode_failed", s.ID, map[string]any{"error": err.Error()})
		s.closeXiaozhiTTSAfterTerminalFailure(tts, "XIAOZHI_TTS_OPUS_ENCODE_FAILED")
		s.sendAgentPlayback(tts, agentv1.PlaybackState_PLAYBACK_FAILED, "XIAOZHI_TTS_OPUS_ENCODE_FAILED")
		return 0
	}
	if err := s.beginXiaozhiTTSSession(tts); err != nil {
		s.failXiaozhiTTSDelivery(tts, "start", err)
		return 0
	}
	if err := s.writeJSON(robot.XiaozhiTTSFrame(s.ID, "sentence_start", tts.GetText())); err != nil {
		s.failXiaozhiTTSDelivery(tts, "sentence_start", err)
		return 0
	}
	duration := pcm16PlaybackDuration(pcm, sampleRate, channels)
	playbackDuration := duration + sentenceGap
	s.markPlaybackAudioWindow(playbackDuration, tts.GetText())
	s.sendAgentPlayback(tts, agentv1.PlaybackState_PLAYBACK_ACCEPTED, "")

	streamStartedAt := time.Now()
	packetScheduleAt, previousDrainUntil, prebufferPackets := s.xiaozhiTTSPacketScheduleStart(streamStartedAt)
	generationChanged := s.playbackGenerationChangeSignal()
	for index, packet := range packets {
		if readyAt := xiaozhiTTSPacketReadyAt(packetScheduleAt, index, prebufferPackets); !readyAt.IsZero() {
			if !s.waitForXiaozhiTTSPacket(readyAt, generationChanged) {
				_ = s.closeXiaozhiTTSSession()
				if s.Context.Err() == nil {
					s.server.log(s.Context, "device_gateway.xiaozhi.tts_stream_interrupted", s.ID, map[string]any{
						"delivery_id": tts.GetDeliveryId(), "packet_index": index,
					})
					s.sendAgentPlayback(tts, agentv1.PlaybackState_PLAYBACK_CANCELLED, "PLAYBACK_INTERRUPTED")
				}
				return 0
			}
		}
		if err := s.writeBinary(packet); err != nil {
			s.failXiaozhiTTSDelivery(tts, fmt.Sprintf("audio_packet_%d", index), err)
			return 0
		}
	}
	drainUntil := xiaozhiTTSPlaybackDrainUntil(
		streamStartedAt,
		previousDrainUntil,
		time.Duration(len(packets))*xiaozhiTTSPacketInterval,
		prebufferPackets,
	)
	remainingPlayback := max(time.Until(drainUntil), 0)
	s.updateXiaozhiTTSPlaybackTail(
		tts,
		xiaozhiTTSNextPacketAt(packetScheduleAt, len(packets), prebufferPackets),
		drainUntil,
	)
	if finalDelivery {
		if err := s.closeXiaozhiTTSSession(); err != nil {
			s.failXiaozhiTTSDelivery(tts, "stop", err)
			return 0
		}
	}
	s.server.log(s.Context, "device_gateway.xiaozhi.tts_delivered", s.ID, map[string]any{
		"run_id": tts.GetExecution().GetRunId(), "output_id": tts.GetOutputId(),
		"delivery_id": tts.GetDeliveryId(), "pcm_bytes": len(pcm),
		"opus_packets": len(packets), "audio_duration_ms": durationMS(duration),
		"stream_duration_ms":    durationMS(time.Since(streamStartedAt)),
		"remaining_playback_ms": durationMS(remainingPlayback),
		"prebuffer_packets":     prebufferPackets,
		"sentence_gap_ms":       durationMS(sentenceGap),
		"tts_session_final":     finalDelivery,
	})
	s.server.latency(s.Context, "playback", "xiaozhi_opus_sent", s.ID, ttsTextLatencyFields(tts, map[string]any{
		"pcm_bytes": len(pcm), "opus_packets": len(packets), "audio_duration_ms": durationMS(duration),
		"stream_duration_ms":    durationMS(time.Since(streamStartedAt)),
		"remaining_playback_ms": durationMS(remainingPlayback),
		"sentence_gap_ms":       durationMS(sentenceGap),
	}))
	// Xiaozhi's websocket protocol reports listening state but does not include
	// the delivery_id needed for Agent playback completion feedback. Complete
	// this delivery from the paced Opus duration even if interaction parameters
	// from a previous mode advertised generic playback feedback support.
	s.forceEstimatedPlaybackCompletion(tts, remainingPlayback+ttsPlaybackDispatchGuard)
	return remainingPlayback
}

func (s *Session) beginXiaozhiTTSSession(tts *agentv1.TtsText) error {
	runID := strings.TrimSpace(tts.GetExecution().GetRunId())
	generation := tts.GetPlaybackGeneration()
	s.agentStateMu.Lock()
	alreadyOpen := s.xiaozhiTTSOpen &&
		s.xiaozhiTTSRunID == runID &&
		s.xiaozhiTTSPlaybackGeneration == generation
	if !alreadyOpen {
		s.xiaozhiTTSOpen = true
		s.xiaozhiTTSRunID = runID
		s.xiaozhiTTSPlaybackGeneration = generation
		s.xiaozhiTTSNextPacketAt = time.Time{}
		s.xiaozhiTTSDrainUntil = time.Time{}
	}
	s.agentStateMu.Unlock()
	if alreadyOpen {
		return nil
	}
	if err := s.writeJSON(robot.XiaozhiTTSFrame(s.ID, "start", "")); err != nil {
		s.agentStateMu.Lock()
		if s.xiaozhiTTSRunID == runID && s.xiaozhiTTSPlaybackGeneration == generation {
			s.clearXiaozhiTTSSessionLocked()
		}
		s.agentStateMu.Unlock()
		return err
	}
	return nil
}

func (s *Session) closeXiaozhiTTSSession() error {
	s.agentStateMu.Lock()
	if !s.xiaozhiTTSOpen {
		s.agentStateMu.Unlock()
		return nil
	}
	s.clearXiaozhiTTSSessionLocked()
	s.agentStateMu.Unlock()
	return s.writeJSON(robot.XiaozhiTTSFrame(s.ID, "stop", ""))
}

func (s *Session) deliverXiaozhiTTSFinalMarker(tts *agentv1.TtsText) {
	if !xiaozhiFinalTTSDelivery(tts) {
		return
	}
	runID := strings.TrimSpace(tts.GetExecution().GetRunId())
	generation := tts.GetPlaybackGeneration()
	s.agentStateMu.Lock()
	matchesOpenSession := s.xiaozhiTTSOpen &&
		s.xiaozhiTTSRunID == runID &&
		s.xiaozhiTTSPlaybackGeneration == generation
	if matchesOpenSession {
		s.clearXiaozhiTTSSessionLocked()
	}
	s.agentStateMu.Unlock()
	if !matchesOpenSession {
		s.server.log(s.Context, "device_gateway.xiaozhi.tts_final_marker_ignored", s.ID, map[string]any{
			"run_id": runID, "delivery_id": tts.GetDeliveryId(),
			"playback_generation": generation,
		})
		return
	}
	if err := s.writeJSON(robot.XiaozhiTTSFrame(s.ID, "stop", "")); err != nil {
		s.server.warn(s.Context, "device_gateway.xiaozhi.tts_final_marker_failed", s.ID, map[string]any{
			"run_id": runID, "delivery_id": tts.GetDeliveryId(),
			"playback_generation": generation, "error": err.Error(),
		})
		return
	}
	s.server.log(s.Context, "device_gateway.xiaozhi.tts_final_marker_applied", s.ID, map[string]any{
		"run_id": runID, "delivery_id": tts.GetDeliveryId(),
		"playback_generation": generation,
	})
}

func (s *Session) clearXiaozhiTTSSessionLocked() {
	s.xiaozhiTTSOpen = false
	s.xiaozhiTTSRunID = ""
	s.xiaozhiTTSPlaybackGeneration = 0
	s.xiaozhiTTSNextPacketAt = time.Time{}
	s.xiaozhiTTSDrainUntil = time.Time{}
}

// A device listen/start transitions Xiaozhi firmware out of the speaking
// state. Forget the server-side TTS session as well so a continuation from the
// preserved Agent run sends a fresh tts/start before its audio packets.
func (s *Session) resetXiaozhiTTSSessionAfterListenStart() bool {
	s.agentStateMu.Lock()
	defer s.agentStateMu.Unlock()
	if !s.xiaozhiTTSOpen {
		return false
	}
	s.clearXiaozhiTTSSessionLocked()
	return true
}

func xiaozhiFinalTTSDelivery(tts *agentv1.TtsText) bool {
	return tts != nil &&
		tts.GetLane() == agentv1.OutputLane_OUTPUT_MAIN &&
		tts.GetFinalSentence()
}

func (s *Session) failXiaozhiTTSDelivery(tts *agentv1.TtsText, stage string, err error) {
	if closeErr := s.closeXiaozhiTTSSession(); closeErr != nil {
		s.server.warn(s.Context, "device_gateway.xiaozhi.tts_stop_failed", s.ID, map[string]any{
			"stage": stage, "error": closeErr.Error(),
		})
	}
	s.server.warn(s.Context, "device_gateway.xiaozhi.tts_delivery_failed", s.ID, map[string]any{
		"stage": stage, "error": err.Error(),
	})
	s.sendAgentPlayback(tts, agentv1.PlaybackState_PLAYBACK_FAILED, "ROBOT_DELIVERY_FAILED")
}

func (s *Session) closeXiaozhiTTSAfterTerminalFailure(tts *agentv1.TtsText, reason string) {
	if !xiaozhiFinalTTSDelivery(tts) {
		return
	}
	runID := strings.TrimSpace(tts.GetExecution().GetRunId())
	generation := tts.GetPlaybackGeneration()
	s.agentStateMu.Lock()
	matchesOpenSession := s.xiaozhiTTSOpen &&
		s.xiaozhiTTSRunID == runID &&
		s.xiaozhiTTSPlaybackGeneration == generation
	drainUntil := s.xiaozhiTTSDrainUntil
	s.agentStateMu.Unlock()
	if !matchesOpenSession {
		return
	}
	drainDelay := time.Until(drainUntil)
	maxDrainDelay := time.Duration(xiaozhiTTSPrebufferPackets) * xiaozhiTTSPacketInterval
	if drainDelay > maxDrainDelay {
		drainDelay = maxDrainDelay
	}
	if drainDelay > 0 {
		timer := time.NewTimer(drainDelay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-s.Context.Done():
			return
		}
	}
	s.agentStateMu.Lock()
	matchesOpenSession = s.xiaozhiTTSOpen &&
		s.xiaozhiTTSRunID == runID &&
		s.xiaozhiTTSPlaybackGeneration == generation
	if matchesOpenSession {
		s.clearXiaozhiTTSSessionLocked()
	}
	s.agentStateMu.Unlock()
	if !matchesOpenSession {
		return
	}
	if err := s.writeJSON(robot.XiaozhiTTSFrame(s.ID, "stop", "")); err != nil {
		s.server.warn(s.Context, "device_gateway.xiaozhi.tts_terminal_failure_stop_failed", s.ID, map[string]any{
			"delivery_id": tts.GetDeliveryId(), "reason_code": reason, "error": err.Error(),
		})
		return
	}
	s.server.log(s.Context, "device_gateway.xiaozhi.tts_terminal_failure_closed", s.ID, map[string]any{
		"delivery_id": tts.GetDeliveryId(), "reason_code": reason,
		"drain_wait_ms": durationMS(max(drainDelay, 0)),
	})
}

func (s *Session) xiaozhiTTSPacketScheduleStart(now time.Time) (time.Time, time.Time, int) {
	s.agentStateMu.Lock()
	nextPacketAt := s.xiaozhiTTSNextPacketAt
	drainUntil := s.xiaozhiTTSDrainUntil
	s.agentStateMu.Unlock()
	if nextPacketAt.IsZero() {
		return now, time.Time{}, xiaozhiTTSPrebufferPackets
	}
	if now.Sub(nextPacketAt) >= time.Duration(xiaozhiTTSPrebufferPackets)*xiaozhiTTSPacketInterval {
		// Synthesis arrived after the inherited buffer must already have
		// drained. Rebuild the bounded initial buffer instead of bursting an
		// arbitrarily large number of overdue packets.
		return now, time.Time{}, xiaozhiTTSPrebufferPackets
	}
	return nextPacketAt, drainUntil, 0
}

func (s *Session) updateXiaozhiTTSPlaybackTail(tts *agentv1.TtsText, nextPacketAt, drainUntil time.Time) {
	runID := strings.TrimSpace(tts.GetExecution().GetRunId())
	generation := tts.GetPlaybackGeneration()
	s.agentStateMu.Lock()
	if s.xiaozhiTTSOpen &&
		s.xiaozhiTTSRunID == runID &&
		s.xiaozhiTTSPlaybackGeneration == generation {
		s.xiaozhiTTSNextPacketAt = nextPacketAt
		s.xiaozhiTTSDrainUntil = drainUntil
	}
	s.agentStateMu.Unlock()
}

func xiaozhiTTSPacketReadyAt(start time.Time, index, prebufferPackets int) time.Time {
	if prebufferPackets > 0 {
		if index < prebufferPackets {
			return time.Time{}
		}
		return start.Add(time.Duration(index-prebufferPackets+1) * xiaozhiTTSPacketInterval)
	}
	return start.Add(time.Duration(index) * xiaozhiTTSPacketInterval)
}

func xiaozhiTTSNextPacketAt(start time.Time, packetCount, prebufferPackets int) time.Time {
	if prebufferPackets > 0 {
		pacedPackets := packetCount - prebufferPackets
		if pacedPackets < 0 {
			pacedPackets = 0
		}
		return start.Add(time.Duration(pacedPackets+1) * xiaozhiTTSPacketInterval)
	}
	return start.Add(time.Duration(packetCount) * xiaozhiTTSPacketInterval)
}

func (s *Session) waitForXiaozhiTTSPacket(readyAt time.Time, generationChanged <-chan struct{}) bool {
	delay := time.Until(readyAt)
	if delay <= 0 {
		return true
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-generationChanged:
		return false
	case <-s.Context.Done():
		return false
	}
}

func xiaozhiTTSPlaybackDrainUntil(
	streamStartedAt time.Time,
	previousDrainUntil time.Time,
	encodedDuration time.Duration,
	prebufferPackets int,
) time.Time {
	playbackStartsAt := streamStartedAt
	if prebufferPackets == 0 && previousDrainUntil.After(playbackStartsAt) {
		// A continuation is appended behind the audio that is already queued on
		// the device. Preserve that inherited tail even when this sentence has
		// fewer packets than the six-packet target buffer.
		playbackStartsAt = previousDrainUntil
	}
	return playbackStartsAt.Add(encodedDuration)
}
