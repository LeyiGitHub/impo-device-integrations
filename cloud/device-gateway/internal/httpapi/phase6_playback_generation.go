package httpapi

import (
	agentv1 "device-gateway/api/gen/agent/v1"
	"device-gateway/internal/phase6"
	"fmt"
)

// V1 obtains the speaker fence from DevicePlaybackFence, not the Run revision.
// Pin each Run so late old output cannot be relabelled after interruption.
func (s *Session) phase6PhysicalPlaybackTTS(request phase6.PlaybackRequest) (*agentv1.TtsText, error) {
	if isExternalSpeechRun(request.Scope.RunID) && !s.externalSpeechCurrent(request.Scope.RunID) {
		return nil, fmt.Errorf("external speech owner changed")
	}
	if s.quietKWSActive() {
		return nil, fmt.Errorf("phase6 playback rejected: kws_quiet")
	}
	s.agentStateMu.Lock()
	defer s.agentStateMu.Unlock()
	runID := request.Scope.RunID
	if owner := s.coordinatorSnapshot(); owner.ExternalOwnerID != "" && owner.ExternalRunID != runID {
		return nil, fmt.Errorf("phase6 playback rejected: external_speech_owner_busy")
	}
	if reason := s.outputFailureReasonLocked(runID, request.DeliveryID); reason != "" {
		return nil, &phase6SpeechOutputFailure{reason: reason}
	}
	if s.stalePlaybackAudioEpochLocked(runID, int64(request.AudioEpoch)) {
		return nil, fmt.Errorf("phase6 playback rejected: stale_audio_epoch")
	}
	if s.phase6RecalledRuns[runID] || s.isInterruptedPlaybackRunLocked(runID) {
		return nil, fmt.Errorf("phase6 playback rejected: interrupted_run")
	}
	if s.phase6PlaybackGenerations == nil {
		s.phase6PlaybackGenerations = make(map[string]uint64)
	}
	generation := s.phase6PlaybackGenerations[runID]
	newRun := generation == 0
	if generation == 0 {
		generation = s.nextPhase6DeviceFenceLocked()
		s.phase6PlaybackGenerations[runID] = generation
	}
	if s.isStalePlaybackGenerationLocked(generation) {
		return nil, fmt.Errorf("phase6 playback rejected: stale_playback_generation")
	}
	// V1 clears this on PlaybackInterrupt for the superseding turn. Here
	// the local adapter owns the fence and acknowledges the replacement Run.
	if newRun && runID != "" {
		s.playbackLocalInterruptPending = false
		s.playbackEarlySilenced = false
	}
	tts := phase6PlaybackTTS(request)
	tts.PlaybackGeneration = generation
	return tts, nil
}

func (s *Session) validatePhase6PhysicalPlayback(tts *agentv1.TtsText) error {
	s.agentStateMu.Lock()
	defer s.agentStateMu.Unlock()
	if reason := s.outputFailureReasonLocked(tts.GetExecution().GetRunId(), tts.GetDeliveryId()); reason != "" {
		return &phase6SpeechOutputFailure{reason: reason}
	}
	if s.stalePlaybackAudioEpochLocked(tts.GetExecution().GetRunId(), tts.GetAudioEpoch()) {
		return fmt.Errorf("phase6 playback rejected: stale_audio_epoch")
	}
	if s.phase6RecalledRuns[tts.GetExecution().GetRunId()] || s.isInterruptedPlaybackRunLocked(tts.GetExecution().GetRunId()) || s.isStalePlaybackGenerationLocked(tts.GetPlaybackGeneration()) {
		return fmt.Errorf("phase6 playback interrupted before PCM delivery")
	}
	return nil
}

// New physical output and silent acknowledgement share one monotonic fence.
// Runtime generations and coordinator state versions are separate domains.
// Caller holds agentStateMu. A Run keeps its allocated fence for all segments.
func (s *Session) nextPhase6DeviceFenceLocked() uint64 {
	next := max(s.phase6DeviceFence, s.playbackGeneration, s.playbackGenerationSeen, s.coordinatorSnapshot().OutputGeneration) + 1
	s.phase6DeviceFence = next
	s.playbackGeneration = next
	s.signalPlaybackGenerationChangedLocked()
	return next
}
