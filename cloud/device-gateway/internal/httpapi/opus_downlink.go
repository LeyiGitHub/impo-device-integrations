package httpapi

import (
	"device-gateway/internal/audio"
	"time"
)

// Follow V1's negotiated 24kHz/mono/20ms streaming contract. Explicit PCM
// preference and clients without an Opus decoder retain the PCM path.
func (s *Session) useOpusDownlink(rate, channels uint32) bool {
	return s != nil && s.server != nil && s.server.config.DownlinkOpusEnabled &&
		s.useWebSocketPCMStream() && s.param.OpusStreamPlayback &&
		(s.param.DownlinkCodecPreference == "" || s.param.DownlinkCodecPreference == "opus") &&
		rate == 24000 && channels == 1 && audio.OpusAvailable()
}

func (s *Session) deliverOpusStreamWrite(write *pendingPCMStreamWrite) (bool, error) {
	s.agentStateMu.Lock()
	active := s.activePCMStream
	if active == nil || active.streamID != write.streamID || active.deliveryID != write.tts.GetDeliveryId() || active.opusEncoder == nil {
		s.agentStateMu.Unlock()
		return false, nil
	}
	encoder := active.opusEncoder
	s.agentStateMu.Unlock()
	packets, err := encoder.EncodePCM(write.pcm)
	if err != nil {
		s.failPendingPCMStream(write, "ROBOT_OPUS_ENCODE_FAILED", err)
		return true, err
	}
	for _, packet := range packets {
		sent, err := s.deliverPCMStreamWireFrame(write, packet, pcmStreamFrameBytes(write.sampleRate, write.channels), true, 20*time.Millisecond)
		if !sent || err != nil {
			return true, err
		}
	}
	if s.cancelInvalidActivePCMStream(write, "before_playback_record") {
		return true, nil
	}
	s.recordPCMStreamPlaybackAudio(write, pcm16PlaybackDuration(write.pcm, write.sampleRate, write.channels))
	return true, nil
}

func (s *Session) flushOpusStream(end *pendingPCMStreamEnd) error {
	s.agentStateMu.Lock()
	active := s.activePCMStream
	if active == nil || active.cancelling || active.streamID != end.streamID || active.deliveryID != end.tts.GetDeliveryId() || active.opusEncoder == nil {
		s.agentStateMu.Unlock()
		return nil
	}
	encoder := active.opusEncoder
	write := &pendingPCMStreamWrite{tts: end.tts, streamID: end.streamID, pending: end.pending,
		sampleRate: active.sampleRate, channels: active.channels,
		ownerRunID: end.tts.GetExecution().GetRunId(), ownerAudioEpoch: end.tts.GetAudioEpoch(),
		ownerPlaybackGeneration: end.tts.GetPlaybackGeneration(), ownerControlEpoch: active.ownerControlEpoch}
	s.agentStateMu.Unlock()
	packet, err := encoder.Flush()
	if err != nil {
		s.failPendingPCMStream(write, "ROBOT_OPUS_ENCODE_FAILED", err)
		return err
	}
	if len(packet) == 0 {
		return nil
	}
	_, err = s.deliverPCMStreamWireFrame(write, packet, pcmStreamFrameBytes(write.sampleRate, write.channels), true, 20*time.Millisecond)
	return err
}
