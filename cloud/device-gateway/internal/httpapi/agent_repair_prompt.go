package httpapi

import (
	"context"
	"strings"
	"sync/atomic"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
	"device-gateway/internal/agentclient"
	"device-gateway/internal/audio"
)

const (
	playbackRepairPromptTimeout              = 8 * time.Second
	playbackHumanSpeechRepairPromptDebounce  = 2 * time.Second
	playbackHumanSpeechRepairPromptRecheck   = 400 * time.Millisecond
	playbackHumanSpeechRepairSpeechFreshness = 500 * time.Millisecond
)

var playbackRepairPrompts = []string{
	"我没听清，再说一次吧。",
	"你刚刚说什么？我没听清。",
	"刚才没听清，你再说一下吧。",
}

var playbackRepairPromptSequence atomic.Uint64

type repairPromptJob struct {
	sequence    uint64
	audioEpoch  int64
	utteranceID string
	cancel      context.CancelFunc
}

func (s *Session) maybeSpeakHumanSpeechGateRepairPrompt(result *agentv1.ASRResult, reason string) bool {
	if s == nil || s.server == nil || result == nil || !result.GetShouldSubmit() ||
		strings.TrimSpace(result.GetText()) == "" || !humanSpeechDetectorInfrastructureFailure(reason) ||
		s.suppressingPlaybackAudio() {
		return false
	}
	now := time.Now()
	key := humanSpeechDecisionKey(s.currentAudioEpoch(), result.GetUtteranceId())
	s.audioVADMu.Lock()
	for promptKey, promptedAt := range s.humanSpeechRepairPrompted {
		if now.Sub(promptedAt) > humanSpeechDecisionTTL {
			delete(s.humanSpeechRepairPrompted, promptKey)
		}
	}
	if _, exists := s.humanSpeechRepairPrompted[key]; exists {
		s.audioVADMu.Unlock()
		return false
	}
	if s.humanSpeechRepairPrompted == nil {
		s.humanSpeechRepairPrompted = make(map[string]time.Time)
	}
	s.humanSpeechRepairPrompted[key] = now
	s.audioVADMu.Unlock()
	s.server.warn(s.Context, "device_gateway.agent_audio.human_speech_detector_repair_prompt_scheduled", s.ID, map[string]any{
		"reason": reason, "audio_epoch": s.currentAudioEpoch(), "utterance_id": result.GetUtteranceId(),
	})
	s.startRepairPrompt(reason, s.currentAudioEpoch(), result.GetUtteranceId())
	return true
}

func humanSpeechDetectorInfrastructureFailure(reason string) bool {
	switch strings.TrimSpace(reason) {
	case "human_speech_vad_unavailable",
		"human_speech_detector_unavailable",
		"human_speech_detector_unresponsive",
		"human_speech_detector_lagging",
		"human_speech_detector_backpressure":
		return true
	default:
		return false
	}
}

// schedulePCMNearHumanSpeechRepairPrompt closes the only unsafe terminal gap
// in low-latency barge-in: near-field ASR may already have stopped playback,
// while the mandatory Turn Detector gate can still reject the same utterance.
// ASR providers often commit an early endpoint and then keep correcting it, so
// the prompt is tied to audio epoch + utterance id and debounced on every
// revision. It therefore cannot speak over a user who is still extending the
// utterance, and it cannot be consumed by an unrelated later transcript.
func (s *Session) schedulePCMNearHumanSpeechRepairPrompt(result *agentv1.ASRResult, reason string) bool {
	if s == nil || s.server == nil || result == nil || strings.TrimSpace(result.GetText()) == "" {
		return false
	}
	audioEpoch := s.currentAudioEpoch()
	utteranceID := strings.TrimSpace(result.GetUtteranceId())
	if audioEpoch <= 0 || utteranceID == "" {
		return false
	}
	now := time.Now()
	s.agentStateMu.Lock()
	if !s.playbackPCMNearRepairPending || s.playbackPCMNearBargeInUntil.IsZero() ||
		now.After(s.playbackPCMNearBargeInUntil) ||
		(s.playbackPCMNearAudioEpoch > 0 && s.playbackPCMNearAudioEpoch != audioEpoch) ||
		(s.playbackPCMNearUtteranceID != "" && s.playbackPCMNearUtteranceID != utteranceID) {
		s.agentStateMu.Unlock()
		return false
	}
	if s.playbackPCMNearAudioEpoch == 0 {
		s.playbackPCMNearAudioEpoch = audioEpoch
	}
	if s.playbackPCMNearUtteranceID == "" {
		s.playbackPCMNearUtteranceID = utteranceID
	}
	// A long utterance may legitimately outlive the initial correlation window.
	// Matching revisions roll the deadline forward; a silent/stale latch cannot.
	s.playbackPCMNearBargeInUntil = now.Add(playbackPCMNearBargeInCommitWindow)
	if s.playbackPCMNearRepairTimer != nil {
		s.playbackPCMNearRepairTimer.Stop()
	}
	s.playbackPCMNearRepairSequence++
	sequence := s.playbackPCMNearRepairSequence
	s.playbackPCMNearRepairTimer = time.AfterFunc(playbackHumanSpeechRepairPromptDebounce, func() {
		s.firePCMNearHumanSpeechRepairPrompt(sequence, audioEpoch, utteranceID, reason)
	})
	s.agentStateMu.Unlock()
	s.server.log(s.Context, "device_gateway.agent_audio.human_speech_barge_in_repair_debounced", s.ID, map[string]any{
		"reason": reason, "audio_epoch": audioEpoch, "utterance_id": utteranceID,
		"revision": result.GetRevision(), "asr_type": result.GetType(),
		"debounce_ms": playbackHumanSpeechRepairPromptDebounce.Milliseconds(),
	})
	return true
}

func (s *Session) cancelPCMNearHumanSpeechRepairPrompt(result *agentv1.ASRResult) {
	if s == nil || result == nil {
		return
	}
	audioEpoch := s.currentAudioEpoch()
	utteranceID := strings.TrimSpace(result.GetUtteranceId())
	s.agentStateMu.Lock()
	// Any newly accepted human speech makes a pending "没听清" prompt unsafe.
	// Do not require the current audio epoch or utterance id here: an empty
	// endpoint can re-arm capture before its late correction arrives, and a new
	// accepted utterance is equally sufficient evidence that we must not speak
	// a diagnostic prompt over the user.
	matches := s.playbackPCMNearRepairPending
	if matches && s.playbackPCMNearRepairTimer != nil {
		s.playbackPCMNearRepairTimer.Stop()
		s.playbackPCMNearRepairTimer = nil
		s.playbackPCMNearRepairSequence++
	}
	s.agentStateMu.Unlock()
	// The debounce callback consumes the PCM latch before synthesis starts. A
	// later accepted revision must therefore also cancel the independently
	// tracked synthesis/delivery job; consulting only the consumed latch leaves
	// a race in which the repair prompt is delivered over a valid user turn.
	s.cancelRepairPrompt(audioEpoch, utteranceID, "accepted_human_speech")
}

func (s *Session) firePCMNearHumanSpeechRepairPrompt(sequence uint64, audioEpoch int64, utteranceID, reason string) {
	if s == nil || s.server == nil {
		return
	}
	now := time.Now()
	speechActive, speechAge := s.pcmNearRepairSpeechStillActive(now)
	s.agentStateMu.Lock()
	matches := s.playbackPCMNearRepairPending && s.playbackPCMNearRepairSequence == sequence &&
		s.playbackPCMNearAudioEpoch == audioEpoch && s.playbackPCMNearUtteranceID == utteranceID
	valid := matches && !s.playbackPCMNearBargeInUntil.IsZero() && !now.After(s.playbackPCMNearBargeInUntil)
	if matches && !valid {
		s.clearPCMNearBargeInLocked()
		s.agentStateMu.Unlock()
		return
	}
	if valid && speechActive {
		s.playbackPCMNearRepairSequence++
		nextSequence := s.playbackPCMNearRepairSequence
		s.playbackPCMNearRepairTimer = time.AfterFunc(playbackHumanSpeechRepairPromptRecheck, func() {
			s.firePCMNearHumanSpeechRepairPrompt(nextSequence, audioEpoch, utteranceID, reason)
		})
		s.agentStateMu.Unlock()
		s.server.trace(s.Context, "device_gateway.agent_audio.human_speech_barge_in_repair_deferred", s.ID, map[string]any{
			"reason": reason, "audio_epoch": audioEpoch, "utterance_id": utteranceID,
			"vad_age_ms": speechAge.Milliseconds(),
			"recheck_ms": playbackHumanSpeechRepairPromptRecheck.Milliseconds(),
		})
		return
	}
	if valid {
		s.clearPCMNearBargeInLocked()
	}
	s.agentStateMu.Unlock()
	if !valid {
		return
	}
	s.server.warn(s.Context, "device_gateway.agent_audio.human_speech_barge_in_repair_prompt_scheduled", s.ID, map[string]any{
		"reason": reason, "audio_epoch": audioEpoch, "utterance_id": utteranceID,
	})
	s.startRepairPrompt(reason, audioEpoch, utteranceID)
}

// maybeSpeakPCMNearRepairPrompt arms exactly one delayed fallback for a
// confirmed PCM barge-in whose committed ASR produced no usable user turn.
// The delay gives late ASR corrections and continuing speech time to cancel it.
// It never resumes the old sentence and never submits the repair phrase to the
// conversational model.
func (s *Session) maybeSpeakPCMNearRepairPrompt(reason string) bool {
	if s == nil || s.server == nil {
		return false
	}
	now := time.Now()
	s.agentStateMu.Lock()
	pending := s.playbackPCMNearRepairPending
	until := s.playbackPCMNearBargeInUntil
	audioEpoch := s.playbackPCMNearAudioEpoch
	utteranceID := s.playbackPCMNearUtteranceID
	armed := false
	if pending && !until.IsZero() && !now.After(until) {
		if s.playbackPCMNearRepairTimer == nil {
			s.playbackPCMNearRepairSequence++
			sequence := s.playbackPCMNearRepairSequence
			s.playbackPCMNearRepairTimer = time.AfterFunc(playbackHumanSpeechRepairPromptDebounce, func() {
				s.firePCMNearHumanSpeechRepairPrompt(sequence, audioEpoch, utteranceID, reason)
			})
			armed = true
		}
	} else {
		if pending {
			s.clearPCMNearBargeInLocked()
		}
		pending = false
	}
	s.agentStateMu.Unlock()
	if !pending {
		return false
	}
	if armed {
		s.server.log(s.Context, "device_gateway.agent_audio.human_speech_barge_in_empty_repair_debounced", s.ID, map[string]any{
			"reason": reason, "audio_epoch": audioEpoch, "utterance_id": utteranceID,
			"debounce_ms": playbackHumanSpeechRepairPromptDebounce.Milliseconds(),
		})
	}
	return true
}

func (s *Session) pcmNearRepairSpeechStillActive(now time.Time) (bool, time.Duration) {
	if s == nil {
		return false, 0
	}
	s.audioVADMu.Lock()
	observation := s.audioVADLatest
	s.audioVADMu.Unlock()
	if !observation.IsSpeech || observation.ObservedAt.IsZero() {
		return false, 0
	}
	age := now.Sub(observation.ObservedAt)
	return age >= 0 && age <= playbackHumanSpeechRepairSpeechFreshness, age
}

func (s *Session) startRepairPrompt(reason string, audioEpoch int64, utteranceID string) {
	if s == nil {
		return
	}
	base := s.Context
	if base == nil {
		base = context.Background()
	}
	ctx, cancel := context.WithCancel(base)
	s.repairPromptMu.Lock()
	if s.coordinatorSnapshot().ExternalOwnerID != "" {
		s.repairPromptMu.Unlock()
		cancel()
		return
	}
	if active := s.repairPromptActive; active != nil && active.cancel != nil {
		active.cancel()
	}
	s.repairPromptJobSequence++
	job := &repairPromptJob{
		sequence: s.repairPromptJobSequence, audioEpoch: audioEpoch,
		utteranceID: strings.TrimSpace(utteranceID), cancel: cancel,
	}
	s.repairPromptActive = job
	s.repairPromptMu.Unlock()
	go s.synthesizeAndPlayRepairPrompt(ctx, job, reason)
}

func (s *Session) cancelRepairPrompt(audioEpoch int64, utteranceID, reason string) bool {
	if s == nil {
		return false
	}
	utteranceID = strings.TrimSpace(utteranceID)
	s.repairPromptMu.Lock()
	active := s.repairPromptActive
	// This is only called for accepted human speech or an explicit lifecycle
	// cancellation. Never let a diagnostic repair prompt overlap either one,
	// including when capture has already advanced to a new audio epoch.
	matches := active != nil
	if matches {
		if active.cancel != nil {
			active.cancel()
		}
		s.repairPromptActive = nil
	}
	s.repairPromptMu.Unlock()
	if matches && s.server != nil {
		s.server.log(s.Context, "device_gateway.agent_audio.repair_prompt_cancelled", s.ID, map[string]any{
			"reason": reason, "audio_epoch": audioEpoch, "utterance_id": utteranceID,
		})
	}
	return matches
}

func (s *Session) synthesizeAndPlayRepairPrompt(ctx context.Context, job *repairPromptJob, reason string) {
	defer s.finishRepairPromptJob(job)
	if s == nil || s.server == nil || (s.server.agentControl == nil && reason != phase6InputLimitReason) {
		if s != nil && s.server != nil {
			s.server.warn(s.Context, "device_gateway.agent_audio.repair_prompt_unavailable", s.ID, map[string]any{
				"reason": reason, "error": "agent_control_unavailable",
			})
		}
		return
	}
	index := (playbackRepairPromptSequence.Add(1) + uint64(time.Now().UnixNano())) %
		uint64(len(playbackRepairPrompts))
	text := playbackRepairPrompts[index]
	if reason == phase6InputLimitReason {
		text = phase6InputLimitPrompt
	}
	voiceID := s.currentSelectedTTSVoiceID()
	ctx, cancel := context.WithTimeout(ctx, playbackRepairPromptTimeout)
	defer cancel()
	var response *agentv1.SynthesizePromptResponse
	var err error
	if reason == phase6InputLimitReason {
		response, err = s.synthesizePhase6OwnerPrompt(ctx, text, newID("input_limit_prompt"))
	} else {
		response, err = s.server.agentControl.SynthesizePrompt(ctx, agentclient.Scope{
			DeviceID: s.DeviceID, SessionID: s.ID, TraceID: s.TraceID, Locale: "zh-CN",
		}, text, voiceID, newID("repair_prompt"))
	}
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		s.server.warn(s.Context, "device_gateway.agent_audio.repair_prompt_synthesis_failed", s.ID, map[string]any{
			"reason": reason, "voice_id_present": voiceID != "", "error": err.Error(),
		})
		return
	}
	if !strings.EqualFold(strings.TrimSpace(response.GetEncoding()), "PCM_S16LE") ||
		response.GetSampleRateHz() == 0 || response.GetChannelCount() == 0 ||
		len(response.GetPcm()) == 0 {
		s.server.warn(s.Context, "device_gateway.agent_audio.repair_prompt_invalid_audio", s.ID, map[string]any{
			"reason": reason,
		})
		return
	}
	wav, err := audio.PCM16WAV(response.GetPcm(), int(response.GetSampleRateHz()), int(response.GetChannelCount()))
	if err != nil {
		s.server.warn(s.Context, "device_gateway.agent_audio.repair_prompt_wav_failed", s.ID, map[string]any{
			"reason": reason, "error": err.Error(),
		})
		return
	}
	if reason == phase6InputLimitReason {
		s.phase6AdmissionMu.Lock()
		defer s.phase6AdmissionMu.Unlock()
		s.agentStateMu.Lock()
		current := s.audioEpoch == job.audioEpoch && !s.phase6TurnInFlight
		s.agentStateMu.Unlock()
		if !current || s.quietKWSActive() || s.followupConversationEndFenced() {
			return
		}
	}
	// Serialize the final validity check with cancellation. If accepted ASR got
	// here first, no device frame can escape. If delivery got here first, the
	// frame was already committed before that acceptance and is not this race.
	s.repairPromptMu.Lock()
	if s.repairPromptActive != job || ctx.Err() != nil {
		s.repairPromptMu.Unlock()
		return
	}
	_, err = s.server.SendTTSResult(s.ID, "", wav, "audio/wav")
	if s.repairPromptActive == job {
		s.repairPromptActive = nil
	}
	s.repairPromptMu.Unlock()
	if err != nil {
		s.server.warn(s.Context, "device_gateway.agent_audio.repair_prompt_delivery_failed", s.ID, map[string]any{
			"reason": reason, "error": err.Error(),
		})
		return
	}
	bytesPerSecond := int64(response.GetSampleRateHz()) * int64(response.GetChannelCount()) * 2
	duration := time.Duration(int64(len(response.GetPcm())) * int64(time.Second) / bytesPerSecond)
	s.markPlaybackAudioWindow(duration, text)
	s.server.log(s.Context, "device_gateway.agent_audio.repair_prompt_sent", s.ID, map[string]any{
		"reason": reason, "text": text, "voice_id_present": voiceID != "",
		"audio_bytes": len(response.GetPcm()), "duration_ms": duration.Milliseconds(),
	})
}

func (s *Session) finishRepairPromptJob(job *repairPromptJob) {
	if s == nil || job == nil {
		return
	}
	s.repairPromptMu.Lock()
	if s.repairPromptActive == job {
		s.repairPromptActive = nil
	}
	s.repairPromptMu.Unlock()
}

func (s *Session) currentSelectedTTSVoiceID() string {
	if s == nil {
		return ""
	}
	s.agentStateMu.Lock()
	override := strings.TrimSpace(s.devConsoleTTSVoiceID)
	s.agentStateMu.Unlock()
	if override != "" {
		return override
	}
	s.mu.Lock()
	selected := strings.TrimSpace(s.consumerTTSVoiceID)
	s.mu.Unlock()
	if selected != "" {
		return selected
	}
	if s.server != nil {
		return strings.TrimSpace(s.server.config.DefaultTTSVoiceID)
	}
	return ""
}
