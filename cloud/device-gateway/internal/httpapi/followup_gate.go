package httpapi

import (
	"crypto/sha256"
	"device-gateway/internal/voicecoord"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	agentv1 "device-gateway/api/gen/agent/v1"
	"device-gateway/internal/robot"
)

const (
	followupPolicyOff                     = "off"
	followupPolicyStagedWakeWord          = "staged_wake_word"
	defaultFollowupOpenPercent            = 75
	defaultResponseDecisionTargetSpeaker  = "智能体"
	defaultInterruptSilentCooldownSeconds = 30
	minInterruptSilentCooldownSeconds     = 15
	maxInterruptSilentCooldownSeconds     = 60
	// ASR final normally trails the physical stop by hundreds of milliseconds.
	// Keep ambiguous short commands tied to that just-ended playback, without
	// treating them as control commands during ordinary idle conversation.
	followupAmbiguousStopPlaybackGrace = 2 * time.Second
	// Audio frames are normally emitted every 20 ms. Coalesce their sliding
	// window updates so a long utterance or TTS stream does not recreate a timer
	// for every frame, while still keeping the user-visible deadline accurate.
	followupAudioActivityRefreshInterval = time.Second
)

type followupWindowConfig struct {
	Enabled                       bool
	StagedAdmissionEnabled        bool
	ResponseDecisionEnabled       bool
	Revision                      int64
	TotalDuration                 time.Duration
	OpenPercent                   int
	WakeWords                     []string
	WakeWordSource                string
	WakeWordHash                  string
	PersonaRevision               uint64
	ResponseDecisionMode          string
	ResponseDecisionPolicy        string
	ResponseDecisionTargetSpeaker string
	ResponseDecisionTargetAliases []string
	ResponseDecisionTargetSource  string
}

type followupWindow struct {
	ID            uint64
	Generation    uint64
	Config        followupWindowConfig
	StartedAt     time.Time
	OpenUntil     time.Time
	ExpiresAt     time.Time
	InFlight      bool
	InFlightPhase string
	ForcedGuarded bool
}

type followupCompletedPlayback struct {
	At     time.Time
	Config followupWindowConfig
}

// followupUtteranceBoundary tracks the unfinished ASR utterance that may race
// a sliding-window timer callback. Ordinary non-empty partials refresh the
// window first; this boundary is the final fence that prevents capture from
// closing before an already-started utterance reaches a terminal decision.
type followupUtteranceBoundary struct {
	AudioEpoch       int64
	WindowID         uint64
	WindowGeneration uint64
	UtteranceID      string
	StartedAt        time.Time
	LastActivityAt   time.Time
	ExpiryDeferred   bool
}

// followupPlaybackInterruption correlates an Easy-Turn-confirmed playback stop
// with the old Run, the replacement follow-up window, and the matching ASR
// endpoint. The three events are asynchronous and may arrive in any order.
type followupPlaybackInterruption struct {
	EasyTurnWindowID  int64
	AudioEpoch        int64
	RunID             string
	WindowID          uint64
	WindowGeneration  uint64
	OriginPhase       string
	ProvisionalAt     time.Time
	ConfirmedAt       time.Time
	ASRHandled        bool
	PlaybackConfirmed bool
	RunSettled        bool
}

type followupGateAction uint8

const (
	followupGateBypass followupGateAction = iota
	followupGateAdmit
	followupGateSilent
	followupGateEscalate
	followupGateEnd
)

type followupGateDecision struct {
	Action                    followupGateAction
	ModelText                 string
	Reason                    string
	Phase                     string
	WakeWordMatched           bool
	WakeWordMatchForm         string
	WakeWordLeadingFillers    int
	WakeWordTrailingParticles int
	AcquiredInFlight          bool
	ResponseDecision          *agentv1.ResponseDecisionContext
}

func (s *Session) applyLatestFollowupRuntimeConfig(
	revision int64,
	interaction normalizedConsumerInteractionConfig,
	wake consumerRuntimeResolvedWakeWord,
) {
	if s == nil {
		return
	}
	config := followupWindowConfig{
		Revision:               revision,
		TotalDuration:          time.Duration(interaction.FollowupIdleSeconds) * time.Second,
		OpenPercent:            interaction.FollowupOpenPercent,
		WakeWordSource:         strings.TrimSpace(wake.Source),
		PersonaRevision:        wake.PersonaRevision,
		ResponseDecisionMode:   interaction.ResponseDecisionMode,
		ResponseDecisionPolicy: interaction.ResponseDecisionPolicy,
	}
	wakeRevisionMatches := wake.ConfigRevision <= 0 || revision <= 0 || wake.ConfigRevision == revision
	if wake.Enabled && wakeRevisionMatches {
		config.WakeWords = normalizeFollowupWakeWords(append([]string{wake.Primary}, wake.Aliases...))
		if len(config.WakeWords) > 0 {
			config.WakeWordHash = followupWakeWordHash(config.WakeWords)
			config.ResponseDecisionTargetSpeaker = config.WakeWords[0]
			config.ResponseDecisionTargetAliases = append([]string(nil), config.WakeWords[1:]...)
			config.ResponseDecisionTargetSource = config.WakeWordSource
		}
	}
	stagedAdmissionRequested := interaction.FollowupPolicyMode == followupPolicyStagedWakeWord
	responseDecisionRequested := interaction.ResponseDecisionPolicy == "FAST_DECIDE_V1" &&
		(interaction.ResponseDecisionMode == "SHADOW" || interaction.ResponseDecisionMode == "ENFORCE")
	reason := "policy_disabled"
	switch {
	case !interaction.Continuous():
		reason = "interaction_not_continuous"
	case !stagedAdmissionRequested && !responseDecisionRequested:
		reason = "policy_disabled"
	case config.TotalDuration <= 0:
		reason = "invalid_total_window"
	case config.OpenPercent < 1 || config.OpenPercent > 99:
		reason = "invalid_open_percent"
	default:

		// Fast Decide remains available when Consumer's identity projection is
		// temporarily absent. Agent resolves the authoritative platform Persona
		// from its process-local cache before calling the model; this value is only
		// the final transport fallback and is explicitly observable.
		config.ResponseDecisionEnabled = responseDecisionRequested
		if responseDecisionRequested && config.ResponseDecisionTargetSpeaker == "" {
			config.ResponseDecisionTargetSpeaker = defaultResponseDecisionTargetSpeaker
			config.ResponseDecisionTargetSource = "generic_fallback"
		}
		if stagedAdmissionRequested && wake.Enabled && wakeRevisionMatches && len(config.WakeWords) > 0 {
			config.StagedAdmissionEnabled = true
		}
		config.Enabled = config.StagedAdmissionEnabled || config.ResponseDecisionEnabled

		switch {
		case config.StagedAdmissionEnabled && config.ResponseDecisionEnabled:
			reason = "configured"
		case config.StagedAdmissionEnabled:
			reason = "staged_admission_configured"
		case config.ResponseDecisionEnabled && config.ResponseDecisionTargetSource == "generic_fallback":
			reason = "response_decision_configured_generic_target"
		case config.ResponseDecisionEnabled:
			reason = "response_decision_configured"
		case stagedAdmissionRequested && !wake.Enabled:
			reason = "wake_word_disabled"
		case stagedAdmissionRequested && !wakeRevisionMatches:
			reason = "wake_word_revision_mismatch"
		case stagedAdmissionRequested:
			reason = "wake_word_unavailable"
		}
	}

	s.followupGateMu.Lock()
	if revision > 0 && s.followupLatest.Revision > revision {
		currentRevision := s.followupLatest.Revision
		s.followupGateMu.Unlock()
		if s.server != nil {
			s.server.warn(s.Context, "device_gateway.followup.config_rejected", s.ID, map[string]any{
				"reason": "stale_revision", "revision": revision, "current_revision": currentRevision,
			})
		}
		return
	}
	s.followupLatest = config
	s.followupGateMu.Unlock()
	if !interaction.Continuous() {
		s.clearFollowupGate()
	}

	if s.server != nil {
		event := "device_gateway.followup.config_refreshed"
		if !config.Enabled && (stagedAdmissionRequested || responseDecisionRequested) {
			event = "device_gateway.followup.config_rejected"
		}
		s.server.log(s.Context, event, s.ID, map[string]any{
			"reason": reason, "revision": revision, "enabled": config.Enabled,
			"staged_admission_enabled":        config.StagedAdmissionEnabled,
			"response_decision_enabled":       config.ResponseDecisionEnabled,
			"followup_idle_seconds":           interaction.FollowupIdleSeconds,
			"followup_open_percent":           config.OpenPercent,
			"wake_word_source":                config.WakeWordSource,
			"wake_word_hash":                  config.WakeWordHash,
			"response_decision_target":        config.ResponseDecisionTargetSpeaker,
			"response_decision_target_source": config.ResponseDecisionTargetSource,
		})
	}
}

func (s *Session) noteFollowupPlaybackCompleted(tts *agentv1.TtsText, occurredAt time.Time) {
	s.noteFollowupPlaybackTerminal(tts, agentv1.PlaybackState_PLAYBACK_COMPLETED, occurredAt)
}

// expectFollowupLocalDrain registers a bounded, local completion source for a
// delivery. It is called synchronously when EOS schedules the PCM-duration
// timer, before a Run terminal can race past it.
func (s *Session) expectFollowupLocalDrain(tts *agentv1.TtsText) {
	if s == nil || tts == nil || tts.GetExecution() == nil || !s.currentInteractionContinuous() {
		return
	}
	runID := strings.TrimSpace(tts.GetExecution().GetRunId())
	deliveryID := strings.TrimSpace(tts.GetDeliveryId())
	if runID == "" || deliveryID == "" {
		return
	}
	s.followupGateMu.Lock()
	if s.followupLocalDrainPending == nil {
		s.followupLocalDrainPending = make(map[string]map[string]struct{})
	}
	pending := s.followupLocalDrainPending[runID]
	if pending == nil {
		pending = make(map[string]struct{})
		s.followupLocalDrainPending[runID] = pending
	}
	pending[deliveryID] = struct{}{}
	s.followupGateMu.Unlock()
}

// completeFollowupLocalDrain joins two independent local facts: Agent Run
// terminal and every delivery's bounded drain estimate. Either may arrive
// first; only the final fact starts the next continuous-conversation window.
func (s *Session) completeFollowupLocalDrain(tts *agentv1.TtsText, occurredAt time.Time) {
	if s == nil || tts == nil || tts.GetExecution() == nil {
		return
	}
	runID := strings.TrimSpace(tts.GetExecution().GetRunId())
	deliveryID := strings.TrimSpace(tts.GetDeliveryId())
	if runID == "" || deliveryID == "" {
		return
	}
	s.followupGateMu.Lock()
	if pending := s.followupLocalDrainPending[runID]; pending != nil {
		delete(pending, deliveryID)
		if len(pending) == 0 {
			delete(s.followupLocalDrainPending, runID)
		}
	}
	_, runCompleted := s.followupRunCompleted[runID]
	stillPending := len(s.followupLocalDrainPending[runID]) > 0
	s.followupGateMu.Unlock()
	if stillPending {
		return
	}
	s.noteFollowupPlaybackCompleted(tts, occurredAt)
	if runCompleted && s.startFollowupWindowAfterRun(runID) {
		s.rearmFollowupIdleAfterWindowChange("local_output_drained")
	}
}

func (s *Session) markFollowupRunCompleted(runID string, occurredAt time.Time) {
	if s == nil || strings.TrimSpace(runID) == "" {
		return
	}
	if occurredAt.IsZero() {
		occurredAt = time.Now()
	}
	runID = strings.TrimSpace(runID)
	s.followupGateMu.Lock()
	if s.followupRunCompleted == nil {
		s.followupRunCompleted = make(map[string]time.Time)
	}
	s.followupRunCompleted[runID] = occurredAt
	for len(s.followupRunCompleted) > 24 {
		oldestID := ""
		var oldest time.Time
		for candidateID, candidateAt := range s.followupRunCompleted {
			if oldestID == "" || candidateAt.Before(oldest) {
				oldestID, oldest = candidateID, candidateAt
			}
		}
		delete(s.followupRunCompleted, oldestID)
		delete(s.followupLocalDrainPending, oldestID)
	}
	s.followupGateMu.Unlock()
}

func (s *Session) followupRunAwaitingLocalDrain(runID string) bool {
	if s == nil || strings.TrimSpace(runID) == "" {
		return false
	}
	s.followupGateMu.Lock()
	defer s.followupGateMu.Unlock()
	return len(s.followupLocalDrainPending[strings.TrimSpace(runID)]) > 0
}

func (s *Session) noteFollowupPlaybackTerminal(tts *agentv1.TtsText, state agentv1.PlaybackState, occurredAt time.Time) {
	if s == nil || tts == nil {
		return
	}
	runID := strings.TrimSpace(tts.GetExecution().GetRunId())
	if runID == "" {
		return
	}
	if occurredAt.IsZero() {
		occurredAt = time.Now()
	}
	if state == agentv1.PlaybackState_PLAYBACK_CANCELLED {
		s.confirmFollowupPlaybackInterruption(runID, occurredAt)
	}
	s.followupGateMu.Lock()
	if s.followupConversationEnded {
		s.followupGateMu.Unlock()
		return
	}
	if !s.followupLatest.Enabled && !s.followupWindow.Config.Enabled {
		s.followupGateMu.Unlock()
		return
	}
	if s.followupPlaybackCompleted == nil {
		s.followupPlaybackCompleted = make(map[string]followupCompletedPlayback)
	}
	if s.followupPlaybackInvalid == nil {
		s.followupPlaybackInvalid = make(map[string]time.Time)
	}
	if state == agentv1.PlaybackState_PLAYBACK_COMPLETED {
		if _, invalid := s.followupPlaybackInvalid[runID]; !invalid {
			if previous := s.followupPlaybackCompleted[runID]; occurredAt.After(previous.At) {
				s.followupPlaybackCompleted[runID] = followupCompletedPlayback{
					At: occurredAt, Config: cloneFollowupWindowConfig(s.followupLatest),
				}
			}
		}
	} else if playbackTerminalFailureState(state) {
		delete(s.followupPlaybackCompleted, runID)
		s.followupPlaybackInvalid[runID] = occurredAt
	}
	for len(s.followupPlaybackCompleted)+len(s.followupPlaybackInvalid) > 24 {
		oldestID := ""
		var oldest time.Time
		for candidateID, candidate := range s.followupPlaybackCompleted {
			if oldestID == "" || candidate.At.Before(oldest) {
				oldestID, oldest = candidateID, candidate.At
			}
		}
		for candidateID, candidateAt := range s.followupPlaybackInvalid {
			if oldestID == "" || candidateAt.Before(oldest) {
				oldestID, oldest = candidateID, candidateAt
			}
		}
		delete(s.followupPlaybackCompleted, oldestID)
		delete(s.followupPlaybackInvalid, oldestID)
	}
	s.followupGateMu.Unlock()
}

// startFollowupWindowAfterRun creates a fresh staged window after the same
// successful Run reaches a local playback-drain estimate. Optional device
// callbacks can never open, close, or invalidate this business window.
func (s *Session) startFollowupWindowAfterRun(runID string) bool {
	if s.deviceOwnsIdleWindow() {
		return false
	}
	if s == nil || !s.currentInteractionContinuous() || s.currentGroupModeActive() {
		return false
	}
	runID = strings.TrimSpace(runID)
	s.followupGateMu.Lock()
	if s.followupConversationEnded {
		delete(s.followupPlaybackCompleted, runID)
		delete(s.followupPlaybackInvalid, runID)
		s.followupGateMu.Unlock()
		return false
	}
	if s.followupPlaybackInterruption.matchesRunAndWindow(runID, s.followupWindow) {
		delete(s.followupPlaybackCompleted, runID)
		delete(s.followupPlaybackInvalid, runID)
		s.followupPlaybackInterruption.RunSettled = true
		s.followupGateMu.Unlock()
		return false
	}
	completedPlayback, completed := s.followupPlaybackCompleted[runID]
	_, invalid := s.followupPlaybackInvalid[runID]
	delete(s.followupPlaybackCompleted, runID)
	delete(s.followupPlaybackInvalid, runID)
	delete(s.followupRunCompleted, runID)
	delete(s.followupLocalDrainPending, runID)
	config := cloneFollowupWindowConfig(completedPlayback.Config)
	if !completed || invalid || !config.Enabled {
		if s.followupWindow.Config.Enabled {
			s.followupWindow.InFlight = false
			s.followupWindow.InFlightPhase = ""
		}
		s.followupGateMu.Unlock()
		return false
	}
	s.followupWindowSequence++
	if s.followupWindowSequence == 0 {
		s.followupWindowSequence = 1
	}
	openDuration := config.TotalDuration * time.Duration(config.OpenPercent) / 100
	window := followupWindow{
		ID: s.followupWindowSequence, Generation: s.followupWindow.Generation + 1,
		Config: config, StartedAt: completedPlayback.At,
		OpenUntil: completedPlayback.At.Add(openDuration), ExpiresAt: completedPlayback.At.Add(config.TotalDuration),
	}
	s.followupWindow = window
	s.followupPlaybackInterruption = followupPlaybackInterruption{}
	s.followupGateMu.Unlock()

	if s.server != nil {
		s.server.log(s.Context, "device_gateway.followup.window_started", s.ID, map[string]any{
			"window_id": window.ID, "generation": window.Generation,
			"config_revision": config.Revision, "followup_idle_ms": config.TotalDuration.Milliseconds(),
			"followup_open_percent": config.OpenPercent, "open_until": window.OpenUntil.UnixMilli(),
			"expires_at": window.ExpiresAt.UnixMilli(), "wake_word_source": config.WakeWordSource,
			"wake_word_hash": config.WakeWordHash,
		})
	}
	return true
}

func (interruption followupPlaybackInterruption) matchesWindow(window followupWindow) bool {
	return interruption.WindowID != 0 && interruption.WindowID == window.ID &&
		interruption.WindowGeneration == window.Generation
}

func (interruption followupPlaybackInterruption) matchesRunAndWindow(runID string, window followupWindow) bool {
	runID = strings.TrimSpace(runID)
	return runID != "" && interruption.RunID == runID && interruption.matchesWindow(window)
}

// resetFollowupWindowAfterPlaybackInterruption creates the next listening
// window at the instant an authoritative Easy-Turn decision stops playback.
// Device PLAYBACK_CANCELLED feedback can arrive after the matching ASR final,
// so this provisional anchor must exist before the physical stop is dispatched.
func (s *Session) resetFollowupWindowAfterPlaybackInterruption(
	occurredAt time.Time,
	easyTurnWindowID int64,
	audioEpoch int64,
	runID string,
) bool {
	if s.deviceOwnsIdleWindow() {
		return false
	}
	if s == nil || !s.currentInteractionContinuous() || s.currentGroupModeActive() {
		return false
	}
	if occurredAt.IsZero() {
		occurredAt = time.Now()
	}
	runID = strings.TrimSpace(runID)

	s.followupGateMu.Lock()
	previous := s.followupWindow
	config := cloneFollowupWindowConfig(previous.Config)
	if !config.Enabled {
		config = cloneFollowupWindowConfig(s.followupLatest)
	}
	if s.followupConversationEnded || !config.Enabled {
		s.followupGateMu.Unlock()
		return false
	}
	originPhase := "OPEN"
	if previous.Config.Enabled && !previous.ExpiresAt.IsZero() {
		originPhase = followupStopCommandPhase(previous, occurredAt)
	}
	s.followupWindowSequence++
	if s.followupWindowSequence == 0 {
		s.followupWindowSequence = 1
	}
	openDuration := config.TotalDuration * time.Duration(config.OpenPercent) / 100
	window := followupWindow{
		ID: s.followupWindowSequence, Generation: previous.Generation + 1,
		Config: config, StartedAt: occurredAt,
		OpenUntil: occurredAt.Add(openDuration), ExpiresAt: occurredAt.Add(config.TotalDuration),
	}
	s.followupWindow = window
	s.followupPlaybackInterruption = followupPlaybackInterruption{
		EasyTurnWindowID: easyTurnWindowID,
		AudioEpoch:       audioEpoch,
		RunID:            runID,
		WindowID:         window.ID,
		WindowGeneration: window.Generation,
		OriginPhase:      originPhase,
		ProvisionalAt:    occurredAt,
		RunSettled:       runID == "",
	}
	s.followupGateMu.Unlock()

	if s.server != nil {
		s.server.log(s.Context, "device_gateway.followup.window_started", s.ID, map[string]any{
			"trigger": "playback_interrupted", "provisional": true,
			"window_id": window.ID, "generation": window.Generation,
			"origin_window_id": previous.ID, "origin_phase": originPhase,
			"config_revision": config.Revision, "followup_idle_ms": config.TotalDuration.Milliseconds(),
			"followup_open_percent": config.OpenPercent, "started_at": window.StartedAt.UnixMilli(),
			"open_until": window.OpenUntil.UnixMilli(), "expires_at": window.ExpiresAt.UnixMilli(),
			"wake_word_source": config.WakeWordSource, "wake_word_hash": config.WakeWordHash,
		})
	}
	s.rearmFollowupIdleAfterWindowChange("playback_interrupted")
	return true
}

// confirmFollowupPlaybackInterruption replaces the provisional stop-dispatch
// anchor with the device's actual final playback timestamp. It preserves any
// ASR admission already attached to the replacement window.
func (s *Session) confirmFollowupPlaybackInterruption(runID string, occurredAt time.Time) {
	if s == nil || strings.TrimSpace(runID) == "" || occurredAt.IsZero() {
		return
	}
	runID = strings.TrimSpace(runID)
	s.followupGateMu.Lock()
	interruption := &s.followupPlaybackInterruption
	if !interruption.matchesRunAndWindow(runID, s.followupWindow) ||
		(!interruption.ConfirmedAt.IsZero() && !occurredAt.After(interruption.ConfirmedAt)) {
		s.followupGateMu.Unlock()
		return
	}
	openDuration := s.followupWindow.Config.TotalDuration * time.Duration(s.followupWindow.Config.OpenPercent) / 100
	s.followupWindow.StartedAt = occurredAt
	s.followupWindow.OpenUntil = occurredAt.Add(openDuration)
	s.followupWindow.ExpiresAt = occurredAt.Add(s.followupWindow.Config.TotalDuration)
	interruption.ConfirmedAt = occurredAt
	interruption.PlaybackConfirmed = true
	window := s.followupWindow
	s.followupGateMu.Unlock()

	if s.server != nil {
		s.server.log(s.Context, "device_gateway.followup.window_anchor_confirmed", s.ID, map[string]any{
			"trigger": "playback_cancelled", "window_id": window.ID, "generation": window.Generation,
			"started_at": window.StartedAt.UnixMilli(), "open_until": window.OpenUntil.UnixMilli(),
			"expires_at": window.ExpiresAt.UnixMilli(),
		})
	}
	s.rearmFollowupIdleAfterWindowChange("playback_cancelled")
}

func (s *Session) markFollowupPlaybackInterruptionASRHandled(easyTurnWindowID, audioEpoch int64) {
	if s == nil {
		return
	}
	s.followupGateMu.Lock()
	interruption := &s.followupPlaybackInterruption
	if interruption.matchesWindow(s.followupWindow) && interruption.EasyTurnWindowID == easyTurnWindowID &&
		interruption.AudioEpoch == audioEpoch {
		interruption.ASRHandled = true
	}
	s.followupGateMu.Unlock()
}

func (s *Session) rearmFollowupIdleAfterWindowChange(reason string) {
	s.agentStateMu.Lock()
	audioEpoch := s.audioEpoch
	active := s.captureActive || s.audioAwaiting
	s.agentStateMu.Unlock()
	if active && audioEpoch > 0 {
		s.armFollowupIdle(audioEpoch, reason)
	}
}

// refreshFollowupWindowForAudio turns the configured continuous-conversation
// window into a sliding activity window. Only real acoustic activity calls
// this method: stable upstream speech/ASR text or downstream TTS PCM/playback.
// Merely receiving an uplink silence packet must never keep a Session alive.
func (s *Session) refreshFollowupWindowForAudio(activityAt time.Time, source string) bool {
	if s.deviceOwnsIdleWindow() {
		return false
	}
	if s == nil || !s.currentInteractionContinuous() || s.currentGroupModeActive() {
		return false
	}
	if activityAt.IsZero() {
		activityAt = time.Now()
	}
	source = strings.TrimSpace(source)

	s.followupGateMu.Lock()
	window := s.followupWindow
	if s.followupConversationEnded {
		s.followupGateMu.Unlock()
		return false
	}
	if !window.Config.Enabled || window.ExpiresAt.IsZero() {
		s.followupGateMu.Unlock()
		// Legacy AIUI can delegate an idle duration without a staged follow-up
		// policy. Real speech/playback must refresh that timer as well; raw PCM
		// silence and voice-state heartbeats never enter this activity path.
		s.rearmFollowupIdleAfterWindowChange("audio_activity")
		return false
	}
	if !activityAt.After(window.StartedAt) {
		s.followupGateMu.Unlock()
		return false
	}
	// Uplink speech that starts after a fully expired, idle window is a new
	// wake attempt and must not resurrect the old conversation. Downlink audio
	// and in-flight turns are already admitted business work and may safely
	// carry an older window across its previous deadline.
	downlink := strings.HasPrefix(source, "downlink_")
	if activityAt.After(window.ExpiresAt) && !downlink && !window.InFlight {
		s.followupGateMu.Unlock()
		return false
	}
	if activityAt.Sub(window.StartedAt) < followupAudioActivityRefreshInterval {
		s.followupGateMu.Unlock()
		return false
	}
	openDuration := window.Config.TotalDuration * time.Duration(window.Config.OpenPercent) / 100
	s.followupWindow.StartedAt = activityAt
	s.followupWindow.OpenUntil = activityAt.Add(openDuration)
	s.followupWindow.ExpiresAt = activityAt.Add(window.Config.TotalDuration)
	refreshed := s.followupWindow
	s.followupGateMu.Unlock()

	s.rearmFollowupIdleAfterWindowChange("audio_activity")
	if s.server != nil {
		s.server.log(s.Context, "device_gateway.followup.window_refreshed", s.ID, map[string]any{
			"source": source, "window_id": refreshed.ID, "generation": refreshed.Generation,
			"started_at": refreshed.StartedAt.UnixMilli(), "open_until": refreshed.OpenUntil.UnixMilli(),
			"expires_at": refreshed.ExpiresAt.UnixMilli(),
		})
	}
	return true
}

func (s *Session) settleFollowupRunWithoutPlayback(runID, reason string) {
	if s == nil {
		return
	}
	s.followupGateMu.Lock()
	delete(s.followupPlaybackCompleted, strings.TrimSpace(runID))
	delete(s.followupPlaybackInvalid, strings.TrimSpace(runID))
	runID = strings.TrimSpace(runID)
	delete(s.followupRunCompleted, runID)
	delete(s.followupLocalDrainPending, runID)
	preservedInterruptedWindow := s.followupPlaybackInterruption.matchesRunAndWindow(runID, s.followupWindow)
	if preservedInterruptedWindow {
		s.followupPlaybackInterruption.RunSettled = true
	}
	// The interruption-anchored window must survive a SILENT/cancelled Run, but
	// the Run itself is terminal. Keeping InFlight here makes the next utterance
	// look like a concurrent barge-in and can leave the device in “listening”.
	if s.followupWindow.Config.Enabled {
		s.followupWindow.InFlight = false
		s.followupWindow.InFlightPhase = ""
	}
	s.followupGateMu.Unlock()
	s.signalVoiceStateChanged()
	if s.server != nil {
		s.server.log(s.Context, "device_gateway.followup.window_not_reset", s.ID, map[string]any{
			"reason": reason, "run_id_present": runID != "",
			"interrupted_window_preserved": preservedInterruptedWindow,
		})
	}
}

func (s *Session) invalidateFollowupPlaybackRun(runID string, occurredAt time.Time) {
	if s == nil || strings.TrimSpace(runID) == "" {
		return
	}
	if occurredAt.IsZero() {
		occurredAt = time.Now()
	}
	runID = strings.TrimSpace(runID)
	s.followupGateMu.Lock()
	if s.followupPlaybackInvalid == nil {
		s.followupPlaybackInvalid = make(map[string]time.Time)
	}
	delete(s.followupPlaybackCompleted, runID)
	s.followupPlaybackInvalid[runID] = occurredAt
	s.followupGateMu.Unlock()
}

func (s *Session) decideFollowupGate(text string, utteranceStartedAt, now time.Time) followupGateDecision {
	return s.decideFollowupGateWithEasyTurn(text, utteranceStartedAt, now, false)
}

func (s *Session) decideFollowupGateWithEasyTurn(
	text string,
	utteranceStartedAt time.Time,
	now time.Time,
	easyTurnConfirmed bool,
) followupGateDecision {
	decision := followupGateDecision{Action: followupGateBypass, ModelText: strings.TrimSpace(text), Reason: "bypass", Phase: "BYPASS"}
	if s.deviceOwnsIdleWindow() {
		// Admission and Fast Decide own response policy; no OPEN/GUARDED/EXPIRED
		// second clock is allowed to reject an input captured by an active device.
		s.followupGateMu.Lock()
		words := append([]string(nil), s.followupLatest.WakeWords...)
		words = append(words, s.followupLatest.ResponseDecisionTargetSpeaker)
		words = append(words, s.followupLatest.ResponseDecisionTargetAliases...)
		s.followupGateMu.Unlock()
		if explicitFollowupEnd(text, words) {
			s.agentStateMu.Lock()
			playing := s.followupStopPlaybackContextLocked(now)
			s.agentStateMu.Unlock()
			if playing && s.easyTurnV2PlaybackInterruptEnabled() && !easyTurnConfirmed {
				return followupGateDecision{Action: followupGateSilent, Reason: "control_command_awaiting_easy_turn", Phase: "ACTIVE"}
			}
			return followupGateDecision{Action: followupGateEnd, Reason: "explicit_end_command", Phase: "ACTIVE"}
		}
		s.agentStateMu.Lock()
		playing := s.followupStopPlaybackContextLocked(now)
		s.agentStateMu.Unlock()
		if explicitFollowupStop(text, words, playing) {
			if playing && s.easyTurnV2PlaybackInterruptEnabled() && !easyTurnConfirmed {
				return followupGateDecision{Action: followupGateSilent, Reason: "control_command_awaiting_easy_turn", Phase: "ACTIVE"}
			}
			return followupGateDecision{Action: followupGateEscalate, Reason: "device_owned_stop_response", Phase: "ACTIVE"}
		}
		decision.Reason = "device_owned_idle_window"
		return decision
	}
	if s == nil || !s.currentInteractionContinuous() || s.currentGroupModeActive() {
		return decision
	}
	if now.IsZero() {
		now = time.Now()
	}
	if utteranceStartedAt.IsZero() {
		utteranceStartedAt = now
	}
	s.agentStateMu.Lock()
	playbackActive := s.followupStopPlaybackContextLocked(now)
	conversationContextID := strings.TrimSpace(s.voiceConversationContextID)
	s.agentStateMu.Unlock()
	s.followupGateMu.Lock()
	window := s.followupWindow
	interruptionMatched := easyTurnConfirmed && s.followupPlaybackInterruption.matchesWindow(window)
	if !window.Config.Enabled || window.ExpiresAt.IsZero() {
		s.followupGateMu.Unlock()
		return decision
	}
	if explicitFollowupEnd(text, window.Config.WakeWords) {
		if playbackActive && s.easyTurnV2PlaybackInterruptEnabled() && !easyTurnConfirmed {
			phase := followupStopCommandPhase(window, now)
			s.followupGateMu.Unlock()
			return followupGateDecision{Action: followupGateSilent, Reason: "control_command_awaiting_easy_turn", Phase: phase}
		}
		s.followupGateMu.Unlock()
		return followupGateDecision{Action: followupGateEnd, Reason: "explicit_end_command", Phase: followupWindowPhase(window, now)}
	}
	if explicitFollowupStop(text, window.Config.WakeWords, playbackActive) {
		if playbackActive && s.easyTurnV2PlaybackInterruptEnabled() && !easyTurnConfirmed {
			phase := followupStopCommandPhase(window, now)
			s.followupGateMu.Unlock()
			return followupGateDecision{Action: followupGateSilent, Reason: "control_command_awaiting_easy_turn", Phase: phase}
		}
		phase := followupStopCommandPhase(window, now)
		if interruptionMatched && s.followupPlaybackInterruption.OriginPhase != "" {
			phase = s.followupPlaybackInterruption.OriginPhase
		}
		if phase == "OPEN" {
			s.followupWindow.ForcedGuarded = true
			s.followupWindow.InFlight = false
			s.followupWindow.InFlightPhase = ""
			s.followupGateMu.Unlock()
			return followupGateDecision{Action: followupGateEscalate, Reason: "stop_command_escalated", Phase: phase}
		}
		reason := "stop_command_in_guarded"
		if window.ForcedGuarded {
			reason = "repeated_stop_command"
		}
		s.followupGateMu.Unlock()
		return followupGateDecision{Action: followupGateEnd, Reason: reason, Phase: phase}
	}
	invocation := parseFollowupWakeInvocation(text, window.Config.WakeWords)
	if window.InFlight {
		policy := agentv1.ResponseDecisionPolicy_RESPONSE_DECISION_TURN_ADMISSION_V2
		reason := "in_flight_turn_decision"
		s.followupGateMu.Unlock()
		return followupGateDecision{
			Action: followupGateAdmit, ModelText: strings.TrimSpace(text), Reason: reason, Phase: "IN_FLIGHT",
			ResponseDecision: s.responseDecisionContext(window.Config, policy, reason, conversationContextID),
		}
	}
	phase := followupWindowPhase(window, utteranceStartedAt)
	switch phase {
	case "OPEN":
		s.followupWindow.InFlight = true
		s.followupWindow.InFlightPhase = phase
		reason := "open_phase"
		if interruptionMatched {
			reason = "playback_interrupted_open_phase"
		}
		decision = followupGateDecision{Action: followupGateAdmit, ModelText: strings.TrimSpace(text), Reason: reason, Phase: phase, AcquiredInFlight: true}
		decision = s.attachResponseDecision(decision, window.Config, text, conversationContextID, interruptionMatched)
	case "GUARDED":
		// The old staged window used GUARDED as a second wake-word-only phase.
		// Wake-word-only is now reserved for the bounded post-SILENT cooldown;
		// ordinary speech here returns to strict TURN_ADMISSION_V2 instead.
		if !invocation.Matched {
			s.followupWindow.InFlight = true
			s.followupWindow.InFlightPhase = phase
			decision = followupGateDecision{
				Action: followupGateAdmit, ModelText: strings.TrimSpace(text), Reason: "guarded_turn_admission",
				Phase: phase, AcquiredInFlight: true,
			}
			decision = s.attachResponseDecision(decision, window.Config, text, conversationContextID, interruptionMatched)
		} else if strings.TrimSpace(invocation.ModelText) == "" {
			decision = followupWakeOnlyDecision(invocation, phase)
		} else {
			s.followupWindow.InFlight = true
			s.followupWindow.InFlightPhase = phase
			decision = followupAdmittedWakeDecision(invocation, "wake_word_matched", phase, true)
			// Keep the address in the Fast Decide input. target_aliases are model
			// evidence, not a local FORCE_SPEAK shortcut during an active dialogue.
			decision.ModelText = strings.TrimSpace(text)
			decision = s.attachResponseDecision(decision, window.Config, text, conversationContextID, interruptionMatched)
			decision.Reason = "guarded_turn_decision"
		}
	default:
		decision = followupGateDecision{Action: followupGateEnd, Reason: "window_expired", Phase: "EXPIRED"}
	}
	s.followupGateMu.Unlock()
	return decision
}

func (s *Session) attachResponseDecision(
	decision followupGateDecision,
	config followupWindowConfig,
	text string,
	conversationContextID string,
	playbackInterrupted bool,
) followupGateDecision {
	if !config.ResponseDecisionEnabled {
		return decision
	}
	invocation := parseFollowupWakeInvocation(text, config.WakeWords)
	if invocation.Matched {
		decision.WakeWordMatched = true
		decision.WakeWordMatchForm = invocation.MatchForm
		decision.WakeWordLeadingFillers = invocation.LeadingFillers
		decision.WakeWordTrailingParticles = invocation.TrailingParticles
	}
	// Every active-conversation turn, including playback interruptions and
	// direct aliases, uses the same semantic output gate.
	decision.ModelText = strings.TrimSpace(text)
	decision.ResponseDecision = s.responseDecisionContext(
		config,
		agentv1.ResponseDecisionPolicy_RESPONSE_DECISION_TURN_ADMISSION_V2,
		"",
		conversationContextID,
	)
	return decision
}

func followupWakeOnlyDecision(invocation followupWakeInvocation, phase string) followupGateDecision {
	return followupGateDecision{
		Action: followupGateSilent, Reason: "empty_after_wake_word", Phase: phase,
		WakeWordMatched: true, WakeWordMatchForm: invocation.MatchForm,
		WakeWordLeadingFillers: invocation.LeadingFillers, WakeWordTrailingParticles: invocation.TrailingParticles,
	}
}

func followupAdmittedWakeDecision(invocation followupWakeInvocation, reason, phase string, acquired bool) followupGateDecision {
	return followupGateDecision{
		Action: followupGateAdmit, ModelText: invocation.ModelText, Reason: reason, Phase: phase,
		WakeWordMatched: true, WakeWordMatchForm: invocation.MatchForm,
		WakeWordLeadingFillers: invocation.LeadingFillers, WakeWordTrailingParticles: invocation.TrailingParticles,
		AcquiredInFlight: acquired,
	}
}

func (s *Session) responseDecisionContext(config followupWindowConfig, policy agentv1.ResponseDecisionPolicy, forceReason string, knownContextID ...string) *agentv1.ResponseDecisionContext {
	turnAdmission := policy == agentv1.ResponseDecisionPolicy_RESPONSE_DECISION_TURN_ADMISSION_V2
	localForceSpeak := policy == agentv1.ResponseDecisionPolicy_RESPONSE_DECISION_FORCE_SPEAK
	if !turnAdmission && !localForceSpeak && (!config.ResponseDecisionEnabled || config.ResponseDecisionPolicy != "FAST_DECIDE_V1" ||
		(config.ResponseDecisionMode != "SHADOW" && config.ResponseDecisionMode != "ENFORCE")) {
		return nil
	}
	if turnAdmission || localForceSpeak {
		// Normal conversation and the first-turn local allow-list must keep one
		// continuous bounded history even when an older Consumer configuration did
		// not yet carry Fast Decide sidecar fields.
		config.ResponseDecisionEnabled = true
		config.ResponseDecisionPolicy = "FAST_DECIDE_V1"
		if config.ResponseDecisionMode != "SHADOW" && config.ResponseDecisionMode != "ENFORCE" {
			config.ResponseDecisionMode = "ENFORCE"
		}
	}
	targetSpeaker := strings.TrimSpace(config.ResponseDecisionTargetSpeaker)
	if targetSpeaker == "" {
		targetSpeaker = defaultResponseDecisionTargetSpeaker
		if s != nil && s.server != nil {
			s.server.warn(s.Context, "device_gateway.response_decision.identity_generic_fallback", s.ID, map[string]any{
				"reason": "empty_session_identity", "revision": config.Revision,
			})
		}
	}
	mode := agentv1.ResponseDecisionMode_RESPONSE_DECISION_SHADOW
	if config.ResponseDecisionMode == "ENFORCE" {
		mode = agentv1.ResponseDecisionMode_RESPONSE_DECISION_ENFORCE
	}
	configRevision := uint64(0)
	if config.Revision > 0 {
		configRevision = uint64(config.Revision)
	}
	contextID := ""
	if len(knownContextID) > 0 {
		contextID = strings.TrimSpace(knownContextID[0])
	} else {
		contextID = s.currentVoiceConversationContextID()
	}
	if contextID == "" {
		// A legacy session can briefly receive a final ASR before its Consumer
		// projection has populated the explicit context id. Keep the strict
		// admission contract rather than falling through to Quick/Main.
		if s != nil && strings.TrimSpace(s.ID) != "" {
			contextID = "voice:" + strings.TrimSpace(s.ID) + ":admission"
		} else {
			return nil
		}
	}
	return &agentv1.ResponseDecisionContext{
		Policy: policy, ConversationPhase: 1,
		TargetSpeaker: targetSpeaker, TargetAliases: append([]string(nil), config.ResponseDecisionTargetAliases...),
		ForceSpeakReason: strings.TrimSpace(forceReason), ConfigRevision: configRevision,
		PersonaRevision: config.PersonaRevision, Mode: mode, ConversationContextId: contextID,
	}
}

func (s *Session) currentVoiceConversationContextID() string {
	if s == nil {
		return ""
	}
	s.agentStateMu.Lock()
	defer s.agentStateMu.Unlock()
	return strings.TrimSpace(s.voiceConversationContextID)
}

func (s *Session) initialResponseDecisionContext() *agentv1.ResponseDecisionContext {
	if s == nil || !s.currentInteractionContinuous() || s.currentGroupModeActive() {
		return nil
	}
	s.followupGateMu.Lock()
	config := s.followupWindow.Config
	if !config.ResponseDecisionEnabled {
		config = s.followupLatest
	}
	s.followupGateMu.Unlock()
	return s.responseDecisionContext(config, agentv1.ResponseDecisionPolicy_RESPONSE_DECISION_FORCE_SPEAK, "first_wake_turn_force_speak")
}

// responseDecisionForCommittedTurn freezes the one fresh-wake exemption from
// the conversation context itself instead of inferring it from playback or a
// staged follow-up window. This remains correct when the first answer produces
// no TTS and therefore never creates a playback-anchored window.
func (s *Session) responseDecisionForCommittedTurn() *agentv1.ResponseDecisionContext {
	if s == nil || !s.currentInteractionContinuous() || s.currentGroupModeActive() {
		return nil
	}
	s.agentStateMu.Lock()
	contextID := strings.TrimSpace(s.voiceConversationContextID)
	turnCount := s.voiceConversationTurnCount
	s.agentStateMu.Unlock()
	if contextID == "" {
		return nil
	}

	s.followupGateMu.Lock()
	config := cloneFollowupWindowConfig(s.followupWindow.Config)
	if !config.ResponseDecisionEnabled {
		config = cloneFollowupWindowConfig(s.followupLatest)
	}
	s.followupGateMu.Unlock()
	if turnCount == 0 {
		return s.responseDecisionContext(config,
			agentv1.ResponseDecisionPolicy_RESPONSE_DECISION_FORCE_SPEAK,
			"first_wake_turn_force_speak", contextID)
	}
	return s.responseDecisionContext(config,
		agentv1.ResponseDecisionPolicy_RESPONSE_DECISION_TURN_ADMISSION_V2,
		"", contextID)
}

func (s *Session) noteResponseDecisionTurnSubmitted(contextID string) {
	if s == nil || strings.TrimSpace(contextID) == "" {
		return
	}
	s.agentStateMu.Lock()
	if strings.TrimSpace(s.voiceConversationContextID) == strings.TrimSpace(contextID) {
		s.voiceConversationTurnCount++
	}
	s.agentStateMu.Unlock()
}

// followupStopCommandPhase preserves the phase that admitted the response
// currently being played. A slow OPEN response may cross OpenUntil before the
// user asks it to stop; that first stop must still escalate to GUARDED instead
// of being misclassified as a second-stage stop.
func followupStopCommandPhase(window followupWindow, now time.Time) string {
	if window.ForcedGuarded {
		return "GUARDED"
	}
	if window.InFlight && window.InFlightPhase == "OPEN" {
		return "OPEN"
	}
	return followupWindowPhase(window, now)
}

func (s *Session) followupStopPlaybackContextLocked(now time.Time) bool {
	if s.playbackActiveLocked(now) {
		return true
	}
	endedAt := s.playbackSuppressUntil
	return !endedAt.IsZero() && !now.Before(endedAt) && now.Sub(endedAt) <= followupAmbiguousStopPlaybackGrace
}

func (s *Session) abortFollowupAdmission(reason string) {
	if s == nil {
		return
	}
	s.followupGateMu.Lock()
	if s.followupWindow.Config.Enabled {
		s.followupWindow.InFlight = false
		s.followupWindow.InFlightPhase = ""
	}
	s.followupGateMu.Unlock()
	s.signalVoiceStateChanged()
	if s.server != nil {
		s.server.log(s.Context, "device_gateway.followup.admission_aborted", s.ID, map[string]any{"reason": reason})
	}
}

func (s *Session) abortNewFollowupAdmission(reason string, decision followupGateDecision) {
	if decision.Action != followupGateAdmit {
		return
	}
	if !decision.AcquiredInFlight {
		if s != nil && s.server != nil {
			s.server.log(s.Context, "device_gateway.followup.admission_preserved", s.ID, map[string]any{
				"reason": reason, "existing_in_flight": true,
			})
		}
		return
	}
	s.abortFollowupAdmission(reason)
}

func (s *Session) followupGateAllowsEarlyBargeIn(now time.Time) bool {
	return true
}

func (s *Session) followupGateDeadline() (time.Time, bool) {
	if s == nil || s.deviceOwnsIdleWindow() {
		return time.Time{}, false
	}
	s.followupGateMu.Lock()
	window := s.followupWindow
	s.followupGateMu.Unlock()
	return window.ExpiresAt, window.Config.Enabled && !window.ExpiresAt.IsZero()
}

func (s *Session) followupGateBoundary() (time.Time, uint64, uint64, bool) {
	if s == nil || s.deviceOwnsIdleWindow() {
		return time.Time{}, 0, 0, false
	}
	s.followupGateMu.Lock()
	window := s.followupWindow
	s.followupGateMu.Unlock()
	return window.ExpiresAt, window.ID, window.Generation,
		window.Config.Enabled && !window.ExpiresAt.IsZero()
}

func (s *Session) noteFollowupUtterancePartial(result *agentv1.ASRResult, text string) {
	if s == nil || result == nil || strings.TrimSpace(text) == "" {
		return
	}
	// ASR partials provide a short provisional fence for a sentence that began
	// near expiry. They do not renew the whole conversation window: only the
	// stable human-speech detector is allowed to do that continuously.
	deadline, windowID, windowGeneration, enabled := s.followupGateBoundary()
	if !enabled {
		return
	}
	observedAt := resultObservedTime(result)
	if observedAt.IsZero() {
		observedAt = time.Now()
	}
	startedAt := observedAt.Add(-resultSpeechDuration(result))
	if startedAt.IsZero() || startedAt.After(observedAt) {
		startedAt = observedAt
	}
	if !startedAt.Before(deadline) || observedAt.After(deadline.Add(followupIdleUtteranceMaxGrace)) {
		return
	}
	audioEpoch := s.currentAudioEpoch()
	utteranceID := strings.TrimSpace(result.GetUtteranceId())

	s.followupUtteranceMu.Lock()
	current := s.followupUtterance
	sameBoundary := current.AudioEpoch == audioEpoch && current.WindowID == windowID &&
		current.WindowGeneration == windowGeneration &&
		(current.UtteranceID == "" || utteranceID == "" || current.UtteranceID == utteranceID)
	if sameBoundary {
		if current.StartedAt.IsZero() || startedAt.Before(current.StartedAt) {
			current.StartedAt = startedAt
		}
		if current.UtteranceID == "" {
			current.UtteranceID = utteranceID
		}
		current.LastActivityAt = time.Now()
		s.followupUtterance = current
		s.followupUtteranceMu.Unlock()
		return
	}
	s.followupUtterance = followupUtteranceBoundary{
		AudioEpoch: audioEpoch, WindowID: windowID, WindowGeneration: windowGeneration,
		UtteranceID: utteranceID, StartedAt: startedAt, LastActivityAt: time.Now(),
	}
	s.followupUtteranceMu.Unlock()
}

func (s *Session) followupUtterancePendingAtExpiry(
	audioEpoch int64,
	windowID uint64,
	windowGeneration uint64,
	deadline time.Time,
	now time.Time,
) (bool, string, string, bool) {
	if s == nil || deadline.IsZero() {
		return false, "", "", false
	}
	s.followupUtteranceMu.Lock()
	defer s.followupUtteranceMu.Unlock()
	pending := &s.followupUtterance
	if pending.AudioEpoch != audioEpoch || pending.WindowID != windowID ||
		pending.WindowGeneration != windowGeneration || pending.StartedAt.IsZero() ||
		!pending.StartedAt.Before(deadline) || pending.LastActivityAt.IsZero() ||
		now.Sub(pending.LastActivityAt) > followupIdleUtteranceActivityFreshness {
		return false, "", "", false
	}
	firstDeferral := !pending.ExpiryDeferred
	pending.ExpiryDeferred = true
	return true, "asr_partial", pending.UtteranceID, firstDeferral
}

func (s *Session) followupVADSpeechPendingAtExpiry(audioEpoch int64, deadline, now time.Time) bool {
	if s == nil || deadline.IsZero() {
		return false
	}
	s.audioVADMu.Lock()
	currentEpoch := s.audioVADAudioEpoch
	observation := s.audioVADLatest
	s.audioVADMu.Unlock()
	if currentEpoch != audioEpoch || !validStableHumanSpeechObservation(observation) ||
		now.Sub(observation.ObservedAt) > followupIdleUtterancePollInterval*2 {
		return false
	}
	startedAt := observation.ObservedAt.Add(-time.Duration(observation.SpeechRunMS * float64(time.Millisecond)))
	return startedAt.Before(deadline)
}

func (s *Session) settleFollowupUtteranceBoundary(result *agentv1.ASRResult) {
	if s == nil || result == nil {
		return
	}
	audioEpoch := s.currentAudioEpoch()
	utteranceID := strings.TrimSpace(result.GetUtteranceId())
	s.followupUtteranceMu.Lock()
	pending := s.followupUtterance
	matched := pending.AudioEpoch == audioEpoch &&
		(pending.UtteranceID == "" || utteranceID == "" || pending.UtteranceID == utteranceID)
	if matched {
		s.followupUtterance = followupUtteranceBoundary{}
	}
	s.followupUtteranceMu.Unlock()
	if matched && pending.ExpiryDeferred {
		// Re-evaluate immediately. An admitted Turn will be protected by the
		// existing activeTurn fence; a silent/rejected final will now close the
		// expired capture without waiting for the full grace period.
		s.armFollowupIdle(audioEpoch, "utterance_settled")
	}
}

func (s *Session) clearFollowupGate() {
	if s == nil {
		return
	}
	s.followupGateMu.Lock()
	generation := s.followupWindow.Generation + 1
	s.followupWindow = followupWindow{Generation: generation}
	s.followupPlaybackInterruption = followupPlaybackInterruption{}
	clear(s.followupPlaybackCompleted)
	clear(s.followupPlaybackInvalid)
	clear(s.followupLocalDrainPending)
	clear(s.followupRunCompleted)
	s.followupGateMu.Unlock()
}

// clearExpiredFollowupWindowForFreshCapture removes only a stale staged
// follow-up window when the device explicitly starts a new capture after the
// prior capture has already gone idle. Without this reset, the first utterance
// after a new hardware wake is evaluated against the old EXPIRED window and
// immediately ends the new conversation.
//
// The caller distinguishes a fresh capture from an in-band continuous restart.
// This method still checks the absolute deadline atomically so OPEN, GUARDED
// and InFlight windows remain untouched.
func (s *Session) clearExpiredFollowupWindowForFreshCapture(now time.Time) bool {
	if s == nil {
		return false
	}
	if now.IsZero() {
		now = time.Now()
	}

	s.followupGateMu.Lock()
	previous := s.followupWindow
	if !previous.Config.Enabled || previous.ExpiresAt.IsZero() || now.Before(previous.ExpiresAt) {
		s.followupGateMu.Unlock()
		return false
	}
	generation := previous.Generation + 1
	s.followupWindow = followupWindow{Generation: generation}
	s.followupPlaybackInterruption = followupPlaybackInterruption{}
	clear(s.followupPlaybackCompleted)
	clear(s.followupPlaybackInvalid)
	clear(s.followupLocalDrainPending)
	clear(s.followupRunCompleted)
	s.followupGateMu.Unlock()

	if s.server != nil {
		s.server.log(s.Context, "device_gateway.followup.expired_window_cleared", s.ID, map[string]any{
			"trigger": "fresh_audio_capture", "previous_window_id": previous.ID,
			"previous_generation": previous.Generation, "previous_expires_at": previous.ExpiresAt.UnixMilli(),
			"next_generation": generation,
		})
	}
	return true
}

func (s *Session) markFollowupConversationEnded() {
	if s == nil {
		return
	}
	s.followupGateMu.Lock()
	s.followupConversationEnded = true
	clear(s.followupPlaybackCompleted)
	clear(s.followupPlaybackInvalid)
	clear(s.followupLocalDrainPending)
	clear(s.followupRunCompleted)
	s.followupGateMu.Unlock()
}

func (s *Session) clearFollowupConversationEndedFence() {
	if s == nil {
		return
	}
	s.followupGateMu.Lock()
	s.followupConversationEnded = false
	s.followupGateMu.Unlock()
}

func (s *Session) followupConversationEndFenced() bool {
	if s == nil {
		return false
	}
	s.followupGateMu.Lock()
	ended := s.followupConversationEnded
	s.followupGateMu.Unlock()
	return ended
}

func (s *Session) logFollowupGateDecision(decision followupGateDecision, utteranceID string) {
	if s == nil || s.server == nil || decision.Action == followupGateBypass {
		return
	}
	action := "ADMIT"
	switch decision.Action {
	case followupGateSilent:
		action = "SILENT"
	case followupGateEscalate:
		action = "ESCALATE"
	case followupGateEnd:
		action = "END"
	}
	s.server.log(s.Context, "device_gateway.followup.admission_decided", s.ID, map[string]any{
		"decision": action, "reason": decision.Reason, "phase": decision.Phase,
		"wake_word_matched": decision.WakeWordMatched, "wake_word_match_form": decision.WakeWordMatchForm,
		"wake_word_leading_fillers":    decision.WakeWordLeadingFillers,
		"wake_word_trailing_particles": decision.WakeWordTrailingParticles,
		"response_decision_policy":     responseDecisionPolicyName(decision.ResponseDecision),
		"response_decision_mode":       responseDecisionModeName(decision.ResponseDecision),
		"model_text_bytes":             len(strings.TrimSpace(decision.ModelText)),
		"utterance_id":                 strings.TrimSpace(utteranceID),
	})
}

func responseDecisionPolicyName(context *agentv1.ResponseDecisionContext) string {
	if context == nil {
		return "OFF"
	}
	return context.GetPolicy().String()
}

func responseDecisionModeName(context *agentv1.ResponseDecisionContext) string {
	if context == nil {
		return "OFF"
	}
	return context.GetMode().String()
}

// escalateFollowupToGuarded stops only the current response and keeps the
// existing capture/window alive. In particular, it never creates a new
// follow-up window: the original absolute expiry remains authoritative.
func (s *Session) escalateFollowupToGuarded(source, utteranceID string) {
	if s == nil {
		return
	}
	now := time.Now()
	s.agentStateMu.Lock()
	playbackActive := s.playbackActiveLocked(now)
	runID := strings.TrimSpace(s.agentRunID)
	generation := s.agentGeneration
	if runID != "" {
		// Fence output immediately, independently of whether Agent cancellation
		// wins the race with a late TTS plan.
		s.playbackInterruptedRunID = runID
	}
	s.agentStateMu.Unlock()
	s.invalidateFollowupPlaybackRun(runID, now)
	if playbackActive || (source == "voice_command" && s.phase6WakeRequired()) {
		s.interruptRobotPlayback("", "FOLLOWUP_ESCALATED_TO_GUARDED")
	}
	if runtime := s.voiceAgentSession(); runtime != nil && runID != "" && generation != 0 {
		s.cancelAgentRun(runtime, runID, generation, "FOLLOWUP_ESCALATED_TO_GUARDED")
	}
	if s.server != nil {
		s.followupGateMu.Lock()
		window := s.followupWindow
		s.followupGateMu.Unlock()
		s.server.log(s.Context, "device_gateway.followup.phase_changed", s.ID, map[string]any{
			"source": source, "utterance_id": strings.TrimSpace(utteranceID),
			"from": "OPEN", "to": "GUARDED", "reason": "stop_command",
			"window_id": window.ID, "expires_at": window.ExpiresAt.UnixMilli(),
			"playback_stopped": playbackActive, "run_cancelled": runID != "" && generation != 0,
		})
	}
}

func (s *Session) endContinuousConversation(source, utteranceID string) {
	if s == nil {
		return
	}
	s.clearFollowupGate()
	s.markFollowupConversationEnded()
	s.disarmFollowupIdle()
	s.disarmAgentAudioIdle()
	s.agentStateMu.Lock()
	s.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventExternalInputBoundary, Reason: "capture_conversation_ended"})
	s.captureActive = false
	s.voiceConversationContextID = ""
	if s.audioEpoch > s.retiredAudioEpoch {
		s.retiredAudioEpoch = s.audioEpoch
	}
	playbackActive := s.playbackActiveLocked(time.Now())
	s.agentStateMu.Unlock()
	if playbackActive {
		s.interruptRobotPlayback("", "CONVERSATION_ENDED")
	}
	// Keep the established StreamAudio stop reason for device compatibility;
	// the semantic Agent cancellation below carries CONVERSATION_ENDED.
	_ = s.stopAgentAudio("DEVICE_CANCELLED")
	s.agentStateMu.Lock()
	s.audioAwaiting = false
	s.audioStarted = false
	s.agentStateMu.Unlock()
	s.cancelAgentTurn("CONVERSATION_ENDED")
	if s.protocol != sessionProtocolXiaozhi {
		cid, rid := s.currentInteractionIDs()
		_ = s.writeJSON(robot.FinishFrame(cid, rid))
	}
	// Session end is authoritative even while the physical Control/Media links
	// stay connected. The reducer cancels any straggling work, publishes an
	// explicit terminal snapshot, and permits only a higher-generation wake to
	// reactivate the dialogue.
	if snapshot := s.coordinatorSnapshot(); snapshot.SessionState == voicecoord.SessionActive {
		s.dispatchCoordinator(voicecoord.Event{
			Kind: voicecoord.EventBeginSessionEnd, Reason: strings.TrimSpace(source),
		})
		s.dispatchCoordinator(voicecoord.Event{
			Kind: voicecoord.EventFinishSessionEnd, Reason: strings.TrimSpace(source),
		})
	}
	if s.server != nil {
		s.server.log(s.Context, "device_gateway.followup.conversation_ended", s.ID, map[string]any{
			"source": source, "utterance_id": strings.TrimSpace(utteranceID),
		})
	}
}

func followupWindowPhase(window followupWindow, at time.Time) string {
	if window.ForcedGuarded && at.Before(window.ExpiresAt) {
		return "GUARDED"
	}
	if at.Before(window.OpenUntil) {
		return "OPEN"
	}
	if at.Before(window.ExpiresAt) {
		return "GUARDED"
	}
	return "EXPIRED"
}

func cloneFollowupWindowConfig(config followupWindowConfig) followupWindowConfig {
	config.WakeWords = append([]string(nil), config.WakeWords...)
	config.ResponseDecisionTargetAliases = append([]string(nil), config.ResponseDecisionTargetAliases...)
	return config
}

func normalizeFollowupWakeWords(values []string) []string {
	result := make([]string, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		count := utf8.RuneCountInString(value)
		canonical := canonicalFollowupText(value)
		if count < 2 || count > 12 || canonical == "" {
			continue
		}
		if _, duplicate := seen[canonical]; duplicate {
			continue
		}
		seen[canonical] = struct{}{}
		result = append(result, value)
	}
	return result
}

func followupWakeWordHash(values []string) string {
	canonical := make([]string, 0, len(values))
	for _, value := range values {
		canonical = append(canonical, canonicalFollowupText(value))
	}
	sum := sha256.Sum256([]byte(strings.Join(canonical, "\x00")))
	return fmt.Sprintf("%x", sum[:8])
}

type followupWakeCandidate struct {
	original  string
	canonical []rune
}

type followupWakeInvocation struct {
	ModelText         string
	WakeWord          string
	MatchForm         string
	LeadingFillers    int
	TrailingParticles int
	Matched           bool
}

var followupWakeLeadingFillers = []string{
	"那个啥", "哎呀", "那个", "哎", "诶", "欸", "嘿", "喂",
}

var followupWakeTrailingParticles = map[rune]struct{}{
	'啊': {}, '呀': {}, '诶': {}, '欸': {}, '哦': {}, '呢': {}, '哎': {}, '啦': {}, '呐': {},
}

func stripFollowupWakeWord(text string, wakeWords []string) (string, string, bool) {
	invocation := parseFollowupWakeInvocation(text, wakeWords)
	return invocation.ModelText, invocation.WakeWord, invocation.Matched
}

// parseFollowupWakeInvocation recognizes a deliberately bounded vocative
// around a dynamic wake word. It accepts natural address forms such as
// “哎悟空” and “那个悟空啊”, but never treats a wake word appearing in the
// semantic middle of an utterance as device-directed speech.
func parseFollowupWakeInvocation(text string, wakeWords []string) followupWakeInvocation {
	originalRunes := []rune(strings.TrimSpace(text))
	canonical, indexes := canonicalFollowupRunes(originalRunes)
	if len(canonical) == 0 {
		return followupWakeInvocation{}
	}
	candidates := make([]followupWakeCandidate, 0, len(wakeWords))
	for _, wakeWord := range wakeWords {
		candidate := []rune(canonicalFollowupText(wakeWord))
		if len(candidate) > 0 {
			candidates = append(candidates, followupWakeCandidate{original: wakeWord, canonical: candidate})
		}
	}
	sort.SliceStable(candidates, func(i, j int) bool { return len(candidates[i].canonical) > len(candidates[j].canonical) })

	// Preserve the existing direct-prefix behavior before interpreting a prefix
	// as a conversational filler. This matters when a configured alias itself
	// begins with a word such as “哎”.
	for _, candidate := range candidates {
		if runeSliceAt(canonical, candidate.canonical, 0) {
			return buildFollowupPrefixInvocation(originalRunes, canonical, indexes, candidate, 0, 0, "direct_prefix")
		}
	}

	leadingEnd, leadingCount := consumeFollowupWakeLeadingFillers(canonical)
	if leadingCount > 0 {
		for _, candidate := range candidates {
			if runeSliceAt(canonical, candidate.canonical, leadingEnd) {
				return buildFollowupPrefixInvocation(
					originalRunes, canonical, indexes, candidate, leadingEnd, leadingCount, "vocative_prefix",
				)
			}
		}
	}

	// Keep the established suffix invocation and allow natural particles after
	// the wake word, for example “讲个笑话吧，悟空啊”.
	for _, candidate := range candidates {
		wakeEnd := len(canonical)
		for trailingCount := 0; trailingCount <= 2; trailingCount++ {
			wakeStart := wakeEnd - len(candidate.canonical)
			if wakeStart >= 0 && runeSliceAt(canonical, candidate.canonical, wakeStart) {
				return followupWakeInvocation{
					ModelText: trimFollowupEdges(string(originalRunes[:indexes[wakeStart]])),
					WakeWord:  candidate.original, MatchForm: "direct_suffix",
					TrailingParticles: trailingCount, Matched: true,
				}
			}
			if wakeEnd == 0 || !followupWakeTrailingParticle(canonical[wakeEnd-1]) {
				break
			}
			wakeEnd--
		}
	}
	return followupWakeInvocation{ModelText: strings.TrimSpace(text)}
}

func buildFollowupPrefixInvocation(
	originalRunes, canonical []rune,
	indexes []int,
	candidate followupWakeCandidate,
	wakeStart, leadingCount int,
	matchForm string,
) followupWakeInvocation {
	contentStart := wakeStart + len(candidate.canonical)
	trailingCount := 0
	for contentStart < len(canonical) && trailingCount < 2 && followupWakeTrailingParticle(canonical[contentStart]) {
		contentStart++
		trailingCount++
	}
	originalStart := indexes[contentStart-1] + 1
	return followupWakeInvocation{
		ModelText: trimFollowupEdges(string(originalRunes[originalStart:])),
		WakeWord:  candidate.original, MatchForm: matchForm,
		LeadingFillers: leadingCount, TrailingParticles: trailingCount, Matched: true,
	}
}

func consumeFollowupWakeLeadingFillers(canonical []rune) (int, int) {
	position, count := 0, 0
	for count < 2 {
		matched := false
		for _, value := range followupWakeLeadingFillers {
			filler := []rune(canonicalFollowupText(value))
			if !runeSliceAt(canonical, filler, position) {
				continue
			}
			position += len(filler)
			count++
			matched = true
			break
		}
		if !matched {
			break
		}
	}
	return position, count
}

func followupWakeTrailingParticle(value rune) bool {
	_, ok := followupWakeTrailingParticles[value]
	return ok
}

func explicitFollowupEnd(text string, wakeWords []string) bool {
	return explicitFollowupCommand(text, wakeWords, []string{
		"结束对话", "退出对话", "停止聆听", "关闭连续对话", "不用再听了",
		// Keep the full Yunbao command usable with an older hardware wake-word
		// resource. Whole-utterance matching still rejects questions/negations.
		"休息吧", "云宝休息吧",
	})
}

func explicitFollowupStop(text string, wakeWords []string, playbackActive bool) bool {
	if explicitFollowupCommand(text, wakeWords, []string{
		"别说了", "好了别说了", "好啦别说了", "你别说了", "你先别说了", "先别说了",
		"不要再说了", "别再说了", "闭嘴", "你闭嘴", "先闭嘴",
		"我不想听你说话了", "不想听你说话了", "我不想听了", "不想听了",
	}) {
		return true
	}
	return playbackActive && explicitFollowupCommand(text, wakeWords, []string{
		"停下来", "停一下", "先停一下", "暂停一下", "停一停", "等一下", "等一等", "等等",
	})
}

func (s *Session) explicitFollowupPlaybackControl(text string) bool {
	if s == nil {
		return false
	}
	s.followupGateMu.Lock()
	wakeWords := append([]string(nil), s.followupWindow.Config.WakeWords...)
	s.followupGateMu.Unlock()
	return explicitFollowupEnd(text, wakeWords) || explicitFollowupStop(text, wakeWords, true)
}

func explicitFollowupCommand(text string, wakeWords, commands []string) bool {
	withoutWake, _, matched := stripFollowupWakeWord(text, wakeWords)
	if matched {
		text = withoutWake
	}
	canonical := canonicalFollowupText(text)
	for _, command := range commands {
		command = canonicalFollowupText(command)
		if canonical == command {
			return true
		}
		for _, particle := range []string{"吧", "啦", "啊", "呀", "哦", "呢"} {
			if canonical == command+particle {
				return true
			}
		}
	}
	return false
}

func canonicalFollowupText(text string) string {
	runes, _ := canonicalFollowupRunes([]rune(text))
	return string(runes)
}

func canonicalFollowupRunes(original []rune) ([]rune, []int) {
	canonical := make([]rune, 0, len(original))
	indexes := make([]int, 0, len(original))
	for index, value := range original {
		if !unicode.IsLetter(value) && !unicode.IsDigit(value) {
			continue
		}
		canonical = append(canonical, unicode.ToLower(value))
		indexes = append(indexes, index)
	}
	return canonical, indexes
}

func runeSliceAt(text, candidate []rune, start int) bool {
	if len(candidate) == 0 || start < 0 || start+len(candidate) > len(text) {
		return false
	}
	for index := range candidate {
		if text[start+index] != candidate[index] {
			return false
		}
	}
	return true
}

func trimFollowupEdges(text string) string {
	return strings.TrimFunc(text, func(value rune) bool {
		return unicode.IsSpace(value) || unicode.IsPunct(value) || unicode.IsSymbol(value)
	})
}
