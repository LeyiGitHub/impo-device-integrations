package httpapi

import (
	"strings"
	"sync"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
)

// Realtime transcript delivery and local VAD callbacks are independent streams,
// so either one can arrive first. Keep only a very recent, scope-bound
// transcript while waiting for VAD; the complete playback scope still fences
// evidence from another run, generation, audio epoch, or playback window.
const playbackBargeInPreVADTranscriptMaxAge = 500 * time.Millisecond

type playbackBargeInEvidenceScope struct {
	WindowID           int64
	PlaybackGeneration uint64
	AgentGeneration    uint64
	AudioEpoch         int64
	RunID              string
}

type playbackBargeInASREvidence struct {
	Scope              playbackBargeInEvidenceScope
	UtteranceID        string
	Text               string
	Reason             string
	Type               string
	Revision           uint64
	Identity           string
	IdentityMode       string
	VoiceprintScore    float64
	OwnerScore         float64
	EffectiveThreshold float64
	ObservedAt         time.Time
}

type playbackBargeInEvidenceUpdate struct {
	ASR   *playbackBargeInASREvidence
	VADAt time.Time
}

type playbackBargeInEvidenceCoordinator struct {
	mu             sync.Mutex
	scope          playbackBargeInEvidenceScope
	hasScope       bool
	asr            *playbackBargeInASREvidence
	vadAt          time.Time
	asrAwaitingVAD bool
	consumed       bool
}

func (c *playbackBargeInEvidenceCoordinator) observe(
	scope playbackBargeInEvidenceScope,
	now time.Time,
	update playbackBargeInEvidenceUpdate,
) *playbackBargeInASREvidence {
	if c == nil || scope.WindowID <= 0 || now.IsZero() {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.hasScope || c.scope != scope {
		c.scope = scope
		c.hasScope = true
		c.asr = nil
		c.vadAt = time.Time{}
		c.asrAwaitingVAD = false
		c.consumed = false
	}
	if update.ASR != nil {
		copied := *update.ASR
		copied.Scope = scope
		if copied.ObservedAt.IsZero() {
			copied.ObservedAt = now
		}
		switch {
		case !c.vadAt.IsZero():
			c.asr = &copied
			c.asrAwaitingVAD = false
		case playbackBargeInASREvidenceCanWaitForVAD(&copied):
			c.asr = &copied
			c.asrAwaitingVAD = true
		case playbackBargeInASREvidenceIsRealtimeTranscript(&copied):
			c.asr = nil
			c.asrAwaitingVAD = false
		}
	}
	if !update.VADAt.IsZero() {
		c.vadAt = update.VADAt
	}
	acousticsSatisfied := !c.vadAt.IsZero()
	if c.consumed || c.asr == nil || !acousticsSatisfied {
		return nil
	}
	// VAD-first evidence retains the established behavior: the next eligible
	// transcript interrupts immediately. Only the newly supported ASR-first
	// arrival order is bounded, preventing an old endpoint from borrowing later
	// speech even if acoustic timestamps were delivered out of order.
	if c.asrAwaitingVAD {
		age := now.Sub(c.asr.ObservedAt)
		if age < 0 || age > playbackBargeInPreVADTranscriptMaxAge {
			c.asr = nil
			c.asrAwaitingVAD = false
			return nil
		}
	}
	c.consumed = true
	c.asrAwaitingVAD = false
	candidate := *c.asr
	return &candidate
}

func playbackBargeInASREvidenceIsRealtimeTranscript(evidence *playbackBargeInASREvidence) bool {
	if evidence == nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(evidence.Type)) {
	case "transcript_partial", "transcript_final", "identity_evidence", "identity_final":
		return true
	default:
		return false
	}
}

func playbackBargeInASREvidenceCanWaitForVAD(evidence *playbackBargeInASREvidence) bool {
	// Realtime ASR providers are allowed to omit utterance_id on partials. The
	// enclosing playback scope (run, generation, audio epoch, and window) is
	// the ownership fence here; requiring an optional provider field otherwise
	// turns an ASR-first/VAD-second delivery race into avoidable interruption
	// latency.
	if evidence == nil || strings.TrimSpace(evidence.Text) == "" {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(evidence.Type)) {
	case "transcript_partial", "transcript_final":
		return true
	default:
		return false
	}
}

func (c *playbackBargeInEvidenceCoordinator) acousticsQualified(scope playbackBargeInEvidenceScope) bool {
	if c == nil || scope.WindowID <= 0 {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.hasScope && c.scope == scope && !c.consumed && !c.vadAt.IsZero()
}

func (c *playbackBargeInEvidenceCoordinator) discard(scope playbackBargeInEvidenceScope) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.hasScope || c.scope != scope {
		return
	}
	c.asr = nil
	c.vadAt = time.Time{}
	c.asrAwaitingVAD = false
	c.consumed = false
}

func (c *playbackBargeInEvidenceCoordinator) discardASR(scope playbackBargeInEvidenceScope) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.hasScope && c.scope == scope && !c.consumed {
		c.asr = nil
		c.asrAwaitingVAD = false
	}
}

func (s *Session) advancePlaybackBargeInWindowLocked() int64 {
	s.playbackBargeInWindowID++
	if s.playbackBargeInWindowID <= 0 {
		s.playbackBargeInWindowID = 1
	}
	s.playbackBargeInWindowRunID = strings.TrimSpace(s.agentRunID)
	s.playbackBargeInWindowRunGen = s.agentGeneration
	s.playbackBargeInWindowPlayGen = s.playbackGeneration
	return s.playbackBargeInWindowID
}

func (s *Session) ensurePlaybackBargeInWindowLocked() int64 {
	if s.playbackBargeInWindowID <= 0 ||
		s.playbackBargeInWindowRunID != strings.TrimSpace(s.agentRunID) ||
		s.playbackBargeInWindowRunGen != s.agentGeneration ||
		s.playbackBargeInWindowPlayGen != s.playbackGeneration {
		return s.advancePlaybackBargeInWindowLocked()
	}
	return s.playbackBargeInWindowID
}

func (s *Session) currentPlaybackBargeInEvidenceScope(now time.Time) (playbackBargeInEvidenceScope, bool) {
	if s == nil {
		return playbackBargeInEvidenceScope{}, false
	}
	s.agentStateMu.Lock()
	if !s.playbackActiveLocked(now) || s.playbackEarlySilenced || s.playbackLocalInterruptPending {
		s.agentStateMu.Unlock()
		return playbackBargeInEvidenceScope{}, false
	}
	scope := playbackBargeInEvidenceScope{
		WindowID:           s.ensurePlaybackBargeInWindowLocked(),
		PlaybackGeneration: s.playbackGeneration,
		AgentGeneration:    s.agentGeneration,
		AudioEpoch:         s.audioEpoch,
		RunID:              strings.TrimSpace(s.agentRunID),
	}
	s.agentStateMu.Unlock()
	return scope, true
}

func (s *Session) playbackBargeInAcousticsQualified(now time.Time) bool {
	scope, active := s.currentPlaybackBargeInEvidenceScope(now)
	return active && s.playbackBargeInEvidence.acousticsQualified(scope)
}

func (s *Session) discardPendingPlaybackBargeInASR(now time.Time) {
	scope, active := s.currentPlaybackBargeInEvidenceScope(now)
	if active {
		s.playbackBargeInEvidence.discardASR(scope)
	}
}

func (s *Session) observePlaybackBargeInASR(result *agentv1.ASRResult, text, reason string, now time.Time) bool {
	scope, active := s.currentPlaybackBargeInEvidenceScope(now)
	if !active {
		return false
	}
	evidence := &playbackBargeInASREvidence{
		UtteranceID: strings.TrimSpace(result.GetUtteranceId()),
		Text:        strings.TrimSpace(text), Reason: reason, Type: result.GetType(), Revision: result.GetRevision(),
		Identity: result.GetIdentity(), IdentityMode: result.GetIdentityEvidenceMode(),
		VoiceprintScore: result.GetVoiceprintScore(), OwnerScore: result.GetOwnerScore(),
		EffectiveThreshold: result.GetEffectiveThreshold(), ObservedAt: now,
	}
	candidate := s.playbackBargeInEvidence.observe(scope, now, playbackBargeInEvidenceUpdate{ASR: evidence})
	return s.commitSatisfiedPlaybackBargeIn(candidate)
}

func (s *Session) observePlaybackBargeInVAD(observation audioVADObservation) {
	if s == nil || s.server == nil || !validStableHumanSpeechObservation(observation) {
		return
	}
	now := time.Now()
	scope, active := s.currentPlaybackBargeInEvidenceScope(now)
	if !active || observation.WindowID != scope.WindowID {
		return
	}
	s.agentStateMu.Lock()
	valid := s.playbackActiveLocked(now) && !s.playbackEarlySilenced && !s.playbackLocalInterruptPending &&
		s.playbackBargeInWindowID == scope.WindowID &&
		s.playbackGeneration == scope.PlaybackGeneration &&
		s.agentGeneration == scope.AgentGeneration &&
		s.audioEpoch == scope.AudioEpoch && strings.TrimSpace(s.agentRunID) == scope.RunID
	if !valid {
		s.agentStateMu.Unlock()
		return
	}
	// This is observation only. Do not activate the post-interrupt dialogue
	// latch until a meaningful transcript has actually committed STOP; filler
	// speech must be invisible to the normal ASR/semantic flow.
	s.playbackVADBargeInObservation = observation
	s.agentStateMu.Unlock()

	candidate := s.playbackBargeInEvidence.observe(scope, now, playbackBargeInEvidenceUpdate{VADAt: observation.ObservedAt})
	fields := map[string]any{
		"reason": playbackPCMNearBargeInReason, "evidence_window_id": scope.WindowID,
		"speech_probability": observation.SpeechProbability, "speech_run_ms": observation.SpeechRunMS,
		"vad_connection": observation.Connection, "vad_sequence": observation.Sequence,
		"waiting_for_non_filler_transcript": candidate == nil,
	}
	s.addPlaybackDistanceLogFields(fields)
	s.server.log(s.Context, "device_gateway.agent_audio.playback_barge_in_vad_qualified", s.ID, fields)
	s.commitSatisfiedPlaybackBargeIn(candidate)
}

func (s *Session) commitSatisfiedPlaybackBargeIn(candidate *playbackBargeInASREvidence) bool {
	if s == nil || candidate == nil {
		return false
	}
	now := time.Now()
	s.agentStateMu.Lock()
	valid := s.playbackActiveLocked(now) && !s.playbackEarlySilenced && !s.playbackLocalInterruptPending &&
		s.playbackBargeInWindowID == candidate.Scope.WindowID &&
		s.playbackGeneration == candidate.Scope.PlaybackGeneration &&
		s.agentGeneration == candidate.Scope.AgentGeneration &&
		s.audioEpoch == candidate.Scope.AudioEpoch &&
		strings.TrimSpace(s.agentRunID) == candidate.Scope.RunID
	if !valid {
		s.agentStateMu.Unlock()
		return false
	}
	// Reserved future capability: identity may strengthen an interruption only
	// after the separately reviewed voiceprint policy is enabled. In the current
	// release it remains telemetry and cannot change admission.
	if s.voiceprintEnabledForSession() && playbackBargeInASREvidenceHasStrongIdentity(candidate) {
		s.playbackTrustedBargeInUntil = now.Add(playbackTrustedBargeInCommitWindow)
		s.playbackTrustedBargeInReason = candidate.Reason
	}
	// Activate the existing post-interrupt ASR correlation only after STOP has
	// real evidence behind it. This keeps the filler filter wholly inside the
	// interruption policy rather than modifying normal dialogue admission.
	s.playbackVADBargeInUntil = now.Add(playbackPCMNearBargeInCommitWindow)
	s.playbackVADBargeInAudioEpoch = candidate.Scope.AudioEpoch
	// The first committed endpoint binds the latch. A partial can omit an
	// utterance ID, so binding it here would reject its own later final.
	s.playbackVADBargeInUtteranceID = ""
	duckCandidateID := s.playbackPCMCandidateID
	s.clearPlaybackPCMCandidateLocked()
	s.agentStateMu.Unlock()
	fields := map[string]any{
		"reason": candidate.Reason, "type": candidate.Type, "revision": candidate.Revision,
		"text_bytes": len(candidate.Text), "identity": candidate.Identity,
		"identity_mode": candidate.IdentityMode, "voiceprint_score": candidate.VoiceprintScore,
		"owner_score": candidate.OwnerScore, "effective_threshold": candidate.EffectiveThreshold,
		"asr_evidence_age_ms": now.Sub(candidate.ObservedAt).Milliseconds(),
		"evidence_window_id":  candidate.Scope.WindowID,
		"duck_candidate_id":   duckCandidateID,
	}
	s.addPlaybackDistanceLogFields(fields)
	s.addPlaybackAudioVADLogFields(fields, now)
	s.server.log(s.Context, "device_gateway.agent_audio.playback_barge_in_early_interrupt", s.ID, fields)
	s.commitConfirmedPlaybackBargeIn(candidate.Text, candidate.Scope.RunID, candidate.Scope.AgentGeneration,
		candidate.Scope.AudioEpoch, candidate.UtteranceID, "asr_early_speech")
	return true
}

func playbackBargeInASREvidenceHasStrongIdentity(candidate *playbackBargeInASREvidence) bool {
	if candidate == nil {
		return false
	}
	identity := strings.ToUpper(strings.TrimSpace(candidate.Identity))
	if identity == "OWNER" || identity == "OWNER_CONFIRMED" {
		return true
	}
	return candidate.EffectiveThreshold > 0 &&
		(candidate.VoiceprintScore >= candidate.EffectiveThreshold || candidate.OwnerScore >= candidate.EffectiveThreshold)
}
