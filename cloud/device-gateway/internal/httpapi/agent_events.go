package httpapi

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
	"device-gateway/internal/agentbridge"
	"device-gateway/internal/config"
	"device-gateway/internal/phase6"
	"device-gateway/internal/robot"
	"device-gateway/internal/voiceadmission"
	"device-gateway/internal/voicecoord"
	"google.golang.org/protobuf/proto"
)

const asrRejectionReasonTranscriptQuality = "transcript_quality_rejected"
const deviceStatusTextRetryDelay = 300 * time.Millisecond
const deviceGroupModeStatusText = "当前处于伴听模式"
const groupModeDeviceFollowupIdleSeconds = 3600
const deviceStatusTextMaxAttempts = 4
const groupModeAnnouncementRunPrefix = "group_mode_announcement_"
const followupIdlePlaybackPollInterval = 250 * time.Millisecond
const followupIdleUtterancePollInterval = 250 * time.Millisecond
const followupIdleUtteranceActivityFreshness = 3 * time.Second
const followupIdleUtteranceMaxGrace = 8 * time.Second
const semanticEOUVoiceActivityMinInterval = 200 * time.Millisecond
const semanticEOUContinuationEvidenceKey = "semantic_eou_continuation"
const interruptedUtteranceCorrectionEvidenceKey = "interrupted_utterance_correction"
const easyTurnV2CorrectionRecoveryEvidenceKey = "easy_turn_v2_correction_recovery"
const playbackVADQualityOverrideEvidenceKey = "playback_vad_quality_override"
const easyTurnV2PlaybackStoppedEvidenceKey = "easy_turn_v2_playback_stopped"
const easyTurnV2QualityOverrideEvidenceKey = "easy_turn_v2_quality_override"
const easyTurnV2HumanSpeechSourceValue = "easy-turn-v2"
const easyTurnV2HumanSpeechPolicyValue = "easy_turn_v2.should_interrupt.v1"

var deviceStatusTextToolNames = []string{
	"ls.built_in.set_status_text",
	"ls.built_in.set_bottom_text",
	"ls.built_in.set_display_text",
	"ls.built_in.set_screen_text",
}

var standaloneStoryCommandPrefixes = []string{
	"给我讲一个故事",
	"给我讲个故事",
	"讲一个故事",
	"讲个故事",
	"讲故事",
	"说一个故事",
	"说个故事",
}

func (s *Session) resetAgentTurnState() {
	s.agentStateMu.Lock()
	s.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventExternalInputBoundary, Reason: "capture_started_or_reset"})
	pcmCancels := s.pendingPCMStreamCancelsLocked("AGENT_TURN_RESET")
	s.closeLiveTTSStreamLocked("")
	s.audioEpoch++
	s.voiceConversationContextID = ""
	s.voiceConversationTurnCount = 0
	s.agentTurnID = ""
	s.agentTurnUtteranceID = ""
	s.groupControlTurnID = ""
	s.agentRevision = 0
	s.agentTurnAudioEpoch = 0
	s.agentTurnRuntimeGeneration = 0
	s.agentTurnLastFinalAt = time.Time{}
	s.agentTurnAdmitted = false
	s.agentRunID = ""
	s.agentTerminalRunID = ""
	s.deferredAgentTerminal = nil
	s.agentGeneration = 0
	s.playbackGeneration = 0
	s.playbackGenerationSeen = 0
	s.signalPlaybackGenerationChangedLocked()
	s.playbackSuppressFrom = time.Time{}
	s.playbackSuppressUntil = time.Time{}
	s.playbackGuardText = ""
	s.clearPlaybackPCMCandidateLocked()
	s.advancePlaybackBargeInWindowLocked()
	s.advanceEasyTurnV2PlaybackWindowLocked()
	s.playbackEarlySilenced = false
	s.easyTurnV2BargeInUntil = time.Time{}
	s.easyTurnV2BargeInStartedAt = time.Time{}
	s.easyTurnV2BargeInAudioEpoch = 0
	s.easyTurnV2BargeInWindowID = 0
	s.playbackTrustedBargeInUntil = time.Time{}
	s.playbackTrustedBargeInReason = ""
	s.clearPCMNearBargeInLocked()
	s.playbackLocalInterruptPending = false
	s.playbackInterruptedRunID = ""
	s.outputFailedRuns = make(map[string]string)
	s.outputFailedDeliveries = make(map[string]string)
	s.deviceEmotionCurrent = ""
	s.deviceEmotionExpiresAt = time.Time{}
	s.deviceEmotionPriority = 0
	// Invalidate any asynchronous response-feedback dispatch. The dedupe map is
	// session-bounded and intentionally survives the Turn reset so a replayed
	// Decision Event cannot resurrect an old visual acknowledgement.
	s.deviceFeedbackSequence++
	s.deviceFeedbackCurrentID = ""
	s.deviceFeedbackExpiresAt = time.Time{}
	s.deliveredTTS = make(map[string]struct{})
	s.cancelAndClearPendingTTSLocked()
	s.audioAwaiting = false
	s.audioStarted = false
	s.captureActive = false
	s.mediaCaptureSuspended = false
	s.agentStateMu.Unlock()
	s.deliverPendingPCMStreamCancels(pcmCancels)
}

func (s *Session) hasActiveAgentTurn() bool {
	s.agentStateMu.Lock()
	defer s.agentStateMu.Unlock()
	return s.agentTurnID != ""
}

// rotateContinuousAgentCapture preserves the active Agent turn while opening a
// fresh audio epoch for an in-band continuous-capture restart. LS26 sends a new
// AIUI start after Quick Bridge playback even though the main model can still
// be producing output for the same run.
func (s *Session) rotateContinuousAgentCapture() bool {
	s.agentStateMu.Lock()
	defer s.agentStateMu.Unlock()
	if s.agentTurnID == "" {
		return false
	}
	runID := strings.TrimSpace(s.agentRunID)
	if runID != "" && s.isInterruptedPlaybackRunLocked(runID) {
		return false
	}
	s.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventExternalInputBoundary, Reason: "capture_rotated"})
	s.audioEpoch++
	s.audioAwaiting = true
	s.audioStarted = false
	s.captureActive = true
	return true
}

func (s *Session) deviceCancelAgentTurnDisposition(continuous bool) (active bool, cancel bool) {
	s.agentStateMu.Lock()
	defer s.agentStateMu.Unlock()
	active = s.agentTurnID != ""
	if !active {
		return false, false
	}
	// LS26 emits an in-band cancel when playback starts so the current capture
	// can be rotated. In continuous mode this must not cancel the Agent run:
	// Quick Bridge may already be audible while the main model is still
	// streaming its answer.
	if continuous {
		return true, false
	}
	cancel = len(s.deliveredTTS) > 0 || len(s.pendingTTS) > 0 || s.liveTTS != nil
	return active, cancel
}

func (s *Session) currentAudioEpoch() int64 {
	s.agentStateMu.Lock()
	defer s.agentStateMu.Unlock()
	return s.audioEpoch
}

// staleAgentAudioEpoch reports whether an Agent TTS event belongs to a capture
// epoch that the user explicitly ended. Audio epoch is part of the Agent
// Runtime execution fence, so that retired epoch must never cross into the
// next browser conversation, even while Agent cancellation is in flight.
func (s *Session) staleAgentAudioEpoch(audioEpoch int64) bool {
	s.agentStateMu.Lock()
	defer s.agentStateMu.Unlock()
	return s.staleAgentAudioEpochLocked(audioEpoch)
}

func (s *Session) staleAgentAudioEpochLocked(audioEpoch int64) bool {
	return audioEpoch > 0 && s.retiredAudioEpoch > 0 && audioEpoch <= s.retiredAudioEpoch
}

func (s *Session) retireCurrentAgentAudioEpoch() {
	s.agentStateMu.Lock()
	s.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventExternalInputBoundary, Reason: "capture_retired"})
	if s.audioEpoch > s.retiredAudioEpoch {
		s.retiredAudioEpoch = s.audioEpoch
	}
	s.agentStateMu.Unlock()
}

func (s *Session) currentInteractionIDs() (string, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.currentCID, s.currentRID
}

func (s *Session) currentInteractionContinuous() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.groupModeActive {
		return true
	}
	return s.interactionKnown && s.interactionContinuous
}

func (s *Session) currentPlaybackBargeInEnabled() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.groupModeActive {
		return true
	}
	if s.playbackBargeInEnabled {
		return true
	}
	if s.interactionRuntimeConfigured {
		return false
	}
	switch s.interactionMode {
	case "simplex", "half_duplex":
		return false
	case "full_duplex":
		return true
	default:
		// Legacy paths predate the explicit mode flag and allowed playback
		// interruption whenever the gateway had a live playback window.
		return true
	}
}

func (s *Session) currentGroupModeActive() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.groupModeActive
}

func (s *Session) currentAutoCompanionModeEnabled() bool {
	if s == nil || s.disableVoiceprint {
		return false
	}
	s.mu.Lock()
	enabled := s.autoCompanionModeEnabled
	s.mu.Unlock()
	return enabled
}

func (s *Session) groupObservationPhase() (string, bool) {
	if s == nil {
		return "", false
	}
	s.mu.Lock()
	active := s.groupModeActive
	s.mu.Unlock()
	if active {
		return "OPEN", true
	}
	if s.currentAutoCompanionModeEnabled() {
		return "PRE_OPEN", true
	}
	return "", false
}

func (s *Session) markGroupModePreOpen() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.groupModeActive {
		return false
	}
	changed := !s.groupModePreOpen
	s.groupModePreOpen = true
	return changed
}

func (s *Session) groupModeSnapshot() map[string]any {
	if s == nil {
		return map[string]any{"state": "OFF", "automatic_enabled": false}
	}
	s.mu.Lock()
	active, preOpen := s.groupModeActive, s.groupModePreOpen
	latestCue := cloneDevConsoleRuntimeData(s.latestGroupCue)
	activeRequest := cloneDevConsoleRuntimeData(s.activeGroupRequest)
	if activeRequest != nil && groupRequestExpired(activeRequest, time.Now().UnixMilli()) {
		s.activeGroupRequest = nil
		activeRequest = nil
	}
	s.mu.Unlock()
	state := "OFF"
	if active {
		state = "OPEN"
	} else if preOpen {
		state = "PRE_OPEN"
	}
	snapshot := map[string]any{
		"state":             state,
		"automatic_enabled": s.currentAutoCompanionModeEnabled(),
	}
	if latestCue != nil {
		snapshot["last_cue"] = latestCue
	}
	if activeRequest != nil {
		snapshot["active_request"] = activeRequest
	}
	return snapshot
}

func groupRequestExpired(request map[string]any, nowUnixMS int64) bool {
	if request == nil || nowUnixMS <= 0 {
		return false
	}
	value, found := request["request_expires_unix_ms"]
	if !found {
		return false
	}
	var expiry int64
	switch typed := value.(type) {
	case int64:
		expiry = typed
	case int:
		expiry = int64(typed)
	case float64:
		expiry = int64(typed)
	case float32:
		expiry = int64(typed)
	}
	return expiry > 0 && nowUnixMS >= expiry
}

func (s *Session) finishOrRearmAgentAudio(reason string) {
	if s.currentInteractionContinuous() {
		if !s.mediaTransportAvailable() {
			s.settleContinuousAgentTurnWithoutCapture()
			s.suspendAgentAudioForMediaRecovery(reason)
			s.server.log(s.Context, "device_gateway.agent_audio.media_recovery_pending", s.ID, map[string]any{
				"reason": reason,
			})
			return
		}
		if audioEpoch, resumed := s.resumeContinuousAgentAudioAfterMediaRecovery(reason); resumed {
			groupModeActive := s.currentGroupModeActive()
			if groupModeActive {
				s.disarmFollowupIdle()
			} else {
				s.armFollowupIdle(audioEpoch, reason)
			}
			return
		}
		if audioEpoch, rearmed := s.rearmContinuousAgentAudio(); rearmed {
			groupModeActive := s.currentGroupModeActive()
			if groupModeActive {
				s.disarmFollowupIdle()
			} else {
				s.armFollowupIdle(audioEpoch, reason)
			}
			s.server.log(s.Context, "device_gateway.agent_audio.continuous_rearmed", s.ID, map[string]any{
				"reason":            reason,
				"audio_epoch":       audioEpoch,
				"group_mode_active": groupModeActive,
			})
			return
		}
	}
	s.disarmFollowupIdle()
	if s.protocol == sessionProtocolXiaozhi {
		return
	}
	cid, rid := s.currentInteractionIDs()
	_ = s.writeJSON(robot.FinishFrame(cid, rid))
}

// settleTurnAdmissionWithoutRun retires a pre-Run admission that Agent has
// explicitly rejected. TURN_ADMISSION_V2 intentionally has no RunID: Quick,
// Main and TTS have not been started, so the Gateway must settle the pending
// client Turn rather than wait for a RunTerminal that will never arrive.
func (s *Session) settleTurnAdmissionWithoutRun(clientTurnID, reason string) bool {
	if s == nil {
		return false
	}
	clientTurnID = strings.TrimSpace(clientTurnID)
	if clientTurnID == "" {
		return false
	}

	s.agentStateMu.Lock()
	if s.agentTurnID != clientTurnID || strings.TrimSpace(s.agentRunID) != "" || s.agentTurnAdmitted {
		currentTurnID := s.agentTurnID
		currentRunID := s.agentRunID
		s.agentStateMu.Unlock()
		if s.server != nil {
			s.server.log(s.Context, "device_gateway.turn_admission.stale_silent_ignored", s.ID, map[string]any{
				"client_turn_id": clientTurnID, "current_client_turn_id": currentTurnID,
				"current_run_id": currentRunID, "reason": reason,
			})
		}
		return false
	}
	audioEpoch := s.agentTurnAudioEpoch
	s.clearSettledAgentTurnLocked()
	s.agentStateMu.Unlock()

	if audioEpoch > 0 {
		s.coordinateTurnTerminal(audioEpoch, clientTurnID, reason)
	}
	s.settleFollowupRunWithoutPlayback("", reason)
	s.finishOrRearmAgentAudio(reason)
	return true
}

func (s *Session) clearSettledAgentTurnLocked() {
	s.agentTurnID = ""
	s.agentTurnUtteranceID = ""
	s.groupControlTurnID = ""
	s.agentRevision = 0
	s.agentTurnAudioEpoch = 0
	s.agentTurnRuntimeGeneration = 0
	s.agentTurnLastFinalAt = time.Time{}
	s.agentTurnAdmitted = false
	s.agentRunID = ""
	s.agentTerminalRunID = ""
	s.deferredAgentTerminal = nil
	s.agentGeneration = 0
}

// settleContinuousAgentTurnWithoutCapture releases the compatibility Turn
// after its local terminal when Media is unavailable. The logical Session and
// Control link remain alive, but no listening state is projected until a new
// Media epoch has attached.
func (s *Session) settleContinuousAgentTurnWithoutCapture() {
	s.agentStateMu.Lock()
	s.clearSettledAgentTurnLocked()
	s.audioAwaiting = false
	s.audioStarted = false
	s.captureActive = false
	s.mediaCaptureSuspended = true
	s.agentStateMu.Unlock()
	s.signalVoiceStateChanged()
}

// suspendAgentAudioForMediaRecovery retires the current microphone epoch at
// the exact Media failure boundary. Late ASR/final callbacks are therefore
// fenced and cannot create a Turn from incomplete audio after reconnect.
func (s *Session) suspendAgentAudioForMediaRecovery(reason string) {
	if s == nil || s.mediaTransportAvailable() {
		return
	}
	continuous := s.currentInteractionContinuous()
	s.disarmFollowupIdle()

	var abandonedTurnID string
	var abandonedAudioEpoch int64
	var stopRuntime agentbridge.VoiceSession
	var stopStream bool
	runtime := s.voiceAgentSession()
	s.agentStateMu.Lock()
	s.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventExternalInputBoundary, Reason: "capture_media_recovery"})
	wasActive := s.captureActive || s.audioAwaiting || s.audioStarted
	if s.audioEpoch > s.retiredAudioEpoch {
		s.retiredAudioEpoch = s.audioEpoch
	}
	if s.audioAwaiting && s.audioStarted {
		stopRuntime = runtime
		stopStream = stopRuntime != nil
	}
	if s.agentTurnID != "" && s.agentRunID == "" {
		abandonedTurnID = s.agentTurnID
		abandonedAudioEpoch = s.agentTurnAudioEpoch
		s.clearSettledAgentTurnLocked()
	}
	s.captureActive = false
	s.audioAwaiting = false
	s.audioStarted = false
	s.mediaCaptureSuspended = s.mediaCaptureSuspended || continuous || wasActive
	audioEpoch := s.audioEpoch
	s.agentStateMu.Unlock()
	if stopStream {
		go func(runtime agentbridge.VoiceSession, audioEpoch int64) {
			timeout := s.server.config.AgentRuntime.DialTimeout
			if timeout <= 0 {
				timeout = time.Second
			}
			ctx, cancel := context.WithTimeout(context.WithoutCancel(s.Context), timeout)
			defer cancel()
			if err := runtime.StopAudio(ctx, "GATEWAY_MEDIA_UNAVAILABLE"); err != nil {
				s.agentSendFailed("audio_stop_media_recovery", err)
				return
			}
			s.server.trace(s.Context, "device_gateway.agent_audio.stream_stopped", s.ID, map[string]any{
				"reason": "GATEWAY_MEDIA_UNAVAILABLE", "audio_epoch": audioEpoch,
			})
		}(stopRuntime, audioEpoch)
	}
	if abandonedTurnID != "" && abandonedAudioEpoch > 0 {
		s.coordinateTurnTerminal(abandonedAudioEpoch, abandonedTurnID, "MEDIA_DISCONNECTED")
	}
	s.signalVoiceStateChanged()
	// Media is an independently recoverable data-plane link. In continuous
	// dialogue, sending finish here deactivates the device microphone session;
	// reconnecting Media can then restore the socket but never restore PCM.
	// Preserve that device session and let the fresh audio epoch resume on the
	// first post-reconnect frame. One-shot interactions retain their historical
	// terminal signal because they have no continuous-capture recovery path.
	deviceFinishSent := false
	if control := s.controlConnection(); !continuous && s.protocol != sessionProtocolXiaozhi && control != nil {
		cid, rid := s.currentInteractionIDs()
		deviceFinishSent = writeControlJSON(control, robot.FinishFrame(cid, rid)) == nil
	}
	if s.server != nil {
		s.server.warn(s.Context, "device_gateway.agent_audio.suspended_for_media_recovery", s.ID, map[string]any{
			"reason": reason, "audio_epoch": audioEpoch, "stream_stop_scheduled": stopStream,
			"abandoned_turn": abandonedTurnID != "", "session_preserved": true,
			"continuous_capture": continuous, "device_finish_sent": deviceFinishSent,
		})
	}
}

// resumeContinuousAgentAudioAfterMediaRecovery opens a fresh microphone epoch
// only for a capture that was suspended by Media loss. It never resumes an
// active Agent Run and never reuses the retired utterance identity.
func (s *Session) resumeContinuousAgentAudioAfterMediaRecovery(reason string) (int64, bool) {
	if s == nil || !s.currentInteractionContinuous() || !s.mediaTransportAvailable() {
		return 0, false
	}
	s.agentStateMu.Lock()
	if !s.mediaCaptureSuspended {
		audioEpoch := s.audioEpoch
		s.agentStateMu.Unlock()
		return audioEpoch, false
	}
	runSettled := s.agentRunID == "" ||
		(s.agentTerminalRunID != "" && s.agentTerminalRunID == s.agentRunID)
	canonical := s.server.config.Phase6Gateway.Cutover()
	if canonical {
		// Canonical turns do not receive legacy AgentRuntime terminal events.
		// Their own processing lifecycle owns this capture boundary. This only
		// restores microphone admission, never fabricates a business outcome.
		runSettled = !s.phase6TurnInFlight
	}
	if !runSettled && (s.agentTurnID != "" || canonical) {
		audioEpoch := s.audioEpoch
		s.agentStateMu.Unlock()
		return audioEpoch, false
	}
	if runSettled {
		s.clearSettledAgentTurnLocked()
	}
	s.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventExternalInputBoundary, Reason: "capture_recovered"})
	// Canonical response delivery may already have reserved a fresh epoch
	// while capture was suspended. Reuse it: synthesis completion precedes
	// paced speaker egress, so another increment would cancel queued audio.
	if s.audioEpoch <= s.retiredAudioEpoch {
		s.audioEpoch = s.retiredAudioEpoch + 1
	} else if !canonical {
		s.audioEpoch++
	}
	s.audioAwaiting = true
	s.audioStarted = false
	s.captureActive = true
	s.mediaCaptureSuspended = false
	audioEpoch := s.audioEpoch
	s.agentStateMu.Unlock()
	s.signalVoiceStateChanged()
	if s.server != nil {
		s.server.log(s.Context, "device_gateway.agent_audio.resumed_after_media_recovery", s.ID, map[string]any{
			"reason": reason, "audio_epoch": audioEpoch,
		})
	}
	return audioEpoch, true
}

func (s *Session) rearmContinuousAgentAudio() (int64, bool) {
	groupModeActive := s.currentGroupModeActive()
	s.agentStateMu.Lock()
	defer s.agentStateMu.Unlock()
	if !s.captureActive && !groupModeActive {
		return s.audioEpoch, false
	}
	// A live StreamAudio is scoped to the continuous capture session, not to
	// one recognized utterance. Keep its epoch stable so Agent and Speech
	// Identity can preserve the upstream ASR connection across turns.
	if !s.audioStarted {
		s.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventExternalInputBoundary, Reason: "capture_rearmed"})
		s.audioEpoch++
	}
	s.agentTurnID = ""
	s.agentTurnUtteranceID = ""
	s.groupControlTurnID = ""
	s.agentRevision = 0
	s.agentTurnAudioEpoch = 0
	s.agentTurnRuntimeGeneration = 0
	s.agentTurnLastFinalAt = time.Time{}
	s.agentTurnAdmitted = false
	s.agentRunID = ""
	s.agentTerminalRunID = ""
	s.deferredAgentTerminal = nil
	s.agentGeneration = 0
	s.audioAwaiting = true
	return s.audioEpoch, true
}

func (s *Session) rearmPlaybackBargeInAgentAudio(reason string) (int64, bool) {
	if !s.currentInteractionContinuous() || !s.currentPlaybackBargeInEnabled() {
		return 0, false
	}
	s.agentStateMu.Lock()
	defer s.agentStateMu.Unlock()
	if s.agentTurnID == "" {
		return 0, false
	}
	if !s.audioStarted {
		s.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventExternalInputBoundary, Reason: "capture_barge_in_rearmed"})
		s.audioEpoch++
	}
	s.audioAwaiting = true
	return s.audioEpoch, true
}

// rearmContinuousAgentAudioForPendingSemanticTurn restores only the ASR
// listener after a realtime provider has completed an acoustically split
// utterance. It keeps the existing epoch because the unadmitted semantic turn
// is keyed by that epoch. Semantic HOLD never creates, stops, or rotates an
// audio capture; this function is strictly an audio-lifecycle recovery.
func (s *Session) rearmContinuousAgentAudioForPendingSemanticTurn() (int64, bool) {
	if !s.currentInteractionContinuous() {
		return 0, false
	}
	s.agentStateMu.Lock()
	defer s.agentStateMu.Unlock()
	if !s.captureActive || s.agentTurnID == "" || s.agentTurnAdmitted || s.agentRunID != "" || s.groupControlTurnID != "" ||
		s.agentTurnAudioEpoch <= 0 || s.agentTurnAudioEpoch != s.audioEpoch {
		return 0, false
	}
	// handlePCM will open the next StreamAudio on the first PCM frame. Do not
	// increment audioEpoch here: the waiting semantic coordinator and all of
	// its accumulated revisions belong to this epoch.
	s.audioAwaiting = true
	s.audioStarted = false
	return s.audioEpoch, true
}

func (s *Session) followupIdleTimeout() time.Duration {
	if s.deviceOwnsIdleWindow() {
		return 0
	}
	s.mu.Lock()
	seconds := s.followupIdleSeconds
	s.mu.Unlock()
	if seconds <= 0 {
		return 0
	}
	return time.Duration(seconds) * time.Second
}

func (s *Session) armFollowupIdle(audioEpoch int64, reason string) {
	timeout := s.followupIdleTimeout()
	if timeout <= 0 {
		return
	}
	if deadline, absolute := s.followupGateDeadline(); absolute {
		delay := time.Until(deadline)
		if delay <= 0 {
			delay = time.Millisecond
		}
		s.scheduleFollowupIdle(audioEpoch, reason, delay, timeout, false)
		return
	}
	s.scheduleFollowupIdle(audioEpoch, reason, timeout, timeout, false)
}

// scheduleFollowupIdle owns one follow-up timer generation. waitingForPlayback
// means a previous expiry found TTS still audible; when that playback clears we
// begin the full configured idle period instead of ending a half-duplex turn
// in the middle of its response.
func (s *Session) scheduleFollowupIdle(audioEpoch int64, reason string, delay, timeout time.Duration, waitingForPlayback bool) {
	if delay <= 0 || timeout <= 0 {
		return
	}
	s.followupIdleMu.Lock()
	if s.followupIdleTimer != nil {
		s.followupIdleTimer.Stop()
	}
	s.followupIdleGeneration++
	generation := s.followupIdleGeneration
	s.followupIdleTimer = time.AfterFunc(delay, func() {
		s.followupIdleMu.Lock()
		if s.followupIdleGeneration != generation {
			s.followupIdleMu.Unlock()
			return
		}
		s.followupIdleTimer = nil
		s.followupIdleMu.Unlock()
		s.handleFollowupIdleTimeout(audioEpoch, reason, timeout, waitingForPlayback)
	})
	s.followupIdleMu.Unlock()
}

func (s *Session) handleFollowupIdleTimeout(audioEpoch int64, reason string, timeout time.Duration, waitingForPlayback bool) {
	canonical := s.server != nil && s.server.config.Phase6Gateway.Cutover()
	if canonical {
		s.phase6AdmissionMu.Lock()
		defer s.phase6AdmissionMu.Unlock()
	}
	if s.deviceOwnsIdleWindow() {
		return
	}
	deadline, windowID, windowGeneration, absoluteDeadline := s.followupGateBoundary()
	now := time.Now()
	s.agentStateMu.Lock()
	currentEpoch := s.audioEpoch
	awaiting := s.audioAwaiting
	started := s.audioStarted
	activeTurn := s.agentTurnID != ""
	if canonical {
		activeTurn = s.phase6TurnInFlight || (activeTurn && !s.phase6TurnCompleted && s.agentRunID == "")
	}
	playbackActive := s.playbackActiveLocked(now)
	s.agentStateMu.Unlock()

	if currentEpoch != audioEpoch || !awaiting || activeTurn {
		return
	}
	if playbackActive {
		pollDelay := followupIdlePlaybackPollInterval
		if timeout < pollDelay {
			pollDelay = timeout
		}
		s.server.log(s.Context, "device_gateway.agent_audio.followup_idle_deferred_for_playback", s.ID, map[string]any{
			"audio_epoch": audioEpoch,
			"reason":      reason,
			"timeout_ms":  timeout.Milliseconds(),
			"poll_ms":     pollDelay.Milliseconds(),
		})
		s.scheduleFollowupIdle(audioEpoch, reason, pollDelay, timeout, true)
		return
	}
	if waitingForPlayback && !absoluteDeadline {
		// The prior expiry was spent playing the response. Start a new full
		// follow-up window only after the speaker has actually become idle.
		s.server.log(s.Context, "device_gateway.agent_audio.followup_idle_restarted_after_playback", s.ID, map[string]any{
			"audio_epoch": audioEpoch,
			"reason":      reason,
			"timeout_ms":  timeout.Milliseconds(),
		})
		s.scheduleFollowupIdle(audioEpoch, reason, timeout, timeout, false)
		return
	}
	if absoluteDeadline && now.Before(deadline) {
		// A playback-terminal confirmation may move the authoritative anchor
		// after an older timer callback has already started. Re-arm against the
		// current window instead of closing a freshly extended capture.
		s.scheduleFollowupIdle(audioEpoch, reason, deadline.Sub(now), timeout, false)
		return
	}
	if absoluteDeadline && now.Before(deadline.Add(followupIdleUtteranceMaxGrace)) {
		pending, source, utteranceID, firstDeferral := s.followupUtterancePendingAtExpiry(
			audioEpoch, windowID, windowGeneration, deadline, now,
		)
		if !pending && s.followupVADSpeechPendingAtExpiry(audioEpoch, deadline, now) {
			pending, source = true, "local_vad"
		}
		if pending {
			if firstDeferral || source == "local_vad" {
				s.server.log(s.Context, "device_gateway.agent_audio.followup_idle_deferred_for_utterance", s.ID, map[string]any{
					"audio_epoch": audioEpoch, "reason": reason, "source": source,
					"utterance_id": utteranceID, "window_id": windowID,
					"window_generation": windowGeneration, "deadline_unix_ms": deadline.UnixMilli(),
					"max_grace_ms": followupIdleUtteranceMaxGrace.Milliseconds(),
				})
			}
			s.scheduleFollowupIdle(audioEpoch, reason, followupIdleUtterancePollInterval, timeout, false)
			return
		}
	}

	if canonical {
		// Retained Run/Turn IDs are correlation evidence, not outstanding work.
		// End the logical session as well as capture so heartbeat projections
		// cannot reassert FOLLOWUP_READY after the device receives finish.
		s.endContinuousConversation("followup_idle", "")
		s.server.log(s.Context, "device_gateway.agent_audio.followup_idle_finished", s.ID, map[string]any{
			"audio_epoch": audioEpoch, "reason": reason, "timeout_ms": timeout.Milliseconds(),
		})
		return
	}
	s.agentStateMu.Lock()
	if s.audioEpoch == audioEpoch && s.audioAwaiting && s.agentTurnID == "" {
		s.captureActive = false
	}
	s.agentStateMu.Unlock()
	if started {
		_ = s.stopAgentAudio("GATEWAY_CAPTURE_IDLE")
	}
	s.agentStateMu.Lock()
	if s.audioEpoch == audioEpoch && s.agentTurnID == "" {
		s.audioAwaiting = false
		s.audioStarted = false
	}
	s.agentStateMu.Unlock()
	if s.protocol != sessionProtocolXiaozhi {
		cid, rid := s.currentInteractionIDs()
		_ = s.writeJSON(robot.FinishFrame(cid, rid))
	}
	s.server.log(s.Context, "device_gateway.agent_audio.followup_idle_finished", s.ID, map[string]any{
		"audio_epoch": audioEpoch,
		"reason":      reason,
		"timeout_ms":  timeout.Milliseconds(),
	})
}

func (s *Session) disarmFollowupIdle() {
	s.followupIdleMu.Lock()
	s.followupIdleGeneration++
	if s.followupIdleTimer != nil {
		s.followupIdleTimer.Stop()
		s.followupIdleTimer = nil
	}
	s.followupIdleMu.Unlock()
}

func (s *Session) voiceAgentSession() agentbridge.VoiceSession {
	s.agentMu.RLock()
	defer s.agentMu.RUnlock()
	runtime, _ := s.agent.(agentbridge.VoiceSession)
	return runtime
}

func (s *Session) writeDevConsoleRuntimeEvent(kind string, data map[string]any) {
	if s == nil || s.server == nil {
		return
	}
	isDevConsole := s.server.config.DevConsoleEnabled && s.devConsoleSessionID != ""
	isIToyPreview := s.sessionKind == itoyPreviewSessionKind
	if !isDevConsole && !isIToyPreview {
		return
	}
	if isIToyPreview && kind != "asr" && kind != "turn_accepted" && kind != "run_state" &&
		kind != "agent_reply" && kind != "turn_settled" {
		return
	}
	payload := cloneDevConsoleRuntimeData(data)
	payload["kind"] = kind
	s.rememberDevConsoleRuntimeSnapshot(kind, payload)
	if kind == "group_cue" {
		s.mu.Lock()
		s.latestGroupCue = cloneDevConsoleRuntimeData(payload)
		if requestStatus, _ := payload["request_status"].(string); requestStatus == "PENDING" {
			s.activeGroupRequest = cloneDevConsoleRuntimeData(payload)
		} else if requestStatus != "" {
			s.activeGroupRequest = nil
		}
		s.mu.Unlock()
	}
	action := "debug"
	if isIToyPreview {
		action = "conversation_event"
	}
	if err := s.writeJSON(map[string]any{"action": action, "data": payload}); err != nil {
		s.server.warn(s.Context, "device_gateway.dev_console.runtime_event_delivery_failed", s.ID, map[string]any{
			"kind":  kind,
			"error": err.Error(),
		})
	}
}

// releasePendingVoiceTurnForGroupCue clears the Gateway-side admission fence
// when Agent decided that an owner utterance is group context only. Such a Cue
// deliberately has no RunTerminal event, so waiting for the ordinary Run
// lifecycle would leave the continuous voice stream permanently blocked after
// the first no-wake-word utterance.
func (s *Session) releasePendingVoiceTurnForGroupCue(cue *agentv1.GroupCueDecision) bool {
	if s == nil || cue == nil || cue.GetStartNormalRun() {
		return false
	}
	clientTurnID := strings.TrimSpace(cue.GetClientTurnId())
	if clientTurnID == "" {
		return false
	}
	s.agentStateMu.Lock()
	defer s.agentStateMu.Unlock()
	if s.agentTurnID != clientTurnID {
		return false
	}
	if !s.coordinateTurnTerminal(s.agentTurnAudioEpoch, clientTurnID, "group_cue_without_run") {
		return false
	}
	s.agentTurnID = ""
	s.agentTurnUtteranceID = ""
	s.groupControlTurnID = ""
	s.agentTurnAudioEpoch = 0
	s.agentTurnRuntimeGeneration = 0
	s.agentTurnLastFinalAt = time.Time{}
	s.agentTurnAdmitted = false
	s.agentRunID = ""
	s.agentGeneration = 0
	return true
}

// releasePendingVoiceTurnForGroupAnnouncement releases an explicit group
// control turn once Agent sends its fixed announcement. Group controls do not
// create a normal Run or RunTerminal, so otherwise they would permanently
// block the next owner utterance in a continuous audio session.
func (s *Session) releasePendingVoiceTurnForGroupAnnouncement(runID string) bool {
	if s == nil || !isGroupModeAnnouncementRun(runID) {
		return false
	}
	s.agentStateMu.Lock()
	defer s.agentStateMu.Unlock()
	if s.groupControlTurnID == "" || s.groupControlTurnID != s.agentTurnID || s.agentRunID != "" {
		return false
	}
	if !s.coordinateTurnTerminal(s.agentTurnAudioEpoch, s.agentTurnID, "group_announcement_without_run") {
		return false
	}
	s.agentTurnID = ""
	s.agentTurnUtteranceID = ""
	s.groupControlTurnID = ""
	s.agentTurnAudioEpoch = 0
	s.agentTurnRuntimeGeneration = 0
	s.agentTurnLastFinalAt = time.Time{}
	s.agentTurnAdmitted = false
	s.agentRunID = ""
	s.agentGeneration = 0
	return true
}

func cloneDevConsoleRuntimeData(data map[string]any) map[string]any {
	if data == nil {
		return nil
	}
	copy := make(map[string]any, len(data))
	for key, value := range data {
		copy[key] = value
	}
	return copy
}

func (s *Session) forwardAgentTranscript(event robot.EventRecord) {
	text := strings.TrimSpace(robot.StringFromAny(event.TypedPayload["text"]))
	isFinal, ok := robot.BoolFromAny(event.TypedPayload["is_last"])
	if text == "" || !ok {
		return
	}
	if s.protocol == sessionProtocolXiaozhi {
		if err := s.writeJSON(robot.XiaozhiSTTFrame(s.ID, text)); err != nil {
			s.server.warn(s.Context, "device_gateway.xiaozhi.stt_write_failed", s.ID, map[string]any{"error": err.Error()})
		}
	}
	if isFinal {
		originalText := text
		if isolated, changed := isolateLeadingStandaloneStoryCommand(text); changed {
			text = isolated
			s.server.log(s.Context, "device_gateway.agent_audio.explicit_command_isolated", s.ID, map[string]any{
				"reason": "leading_story_command", "source": "legacy_transcript",
				"original_text_bytes": len(originalText), "isolated_text_bytes": len(text),
			})
		}
	}
	if isIgnoredSingleTheTranscript(text) {
		s.server.log(s.Context, "device_gateway.agent_audio.transcript_filtered", s.ID, map[string]any{
			"reason": "single_the_artifact", "is_final": isFinal,
		})
		return
	}
	legacyUtteranceID := firstNonEmpty(
		robot.StringFromAny(event.TypedPayload["utterance_id"]),
		robot.StringFromAny(event.TypedPayload["result_id"]),
	)
	audioEpoch := s.currentAudioEpoch()
	if audioEpoch <= 0 {
		s.agentStateMu.Lock()
		if s.audioEpoch <= 0 {
			s.audioEpoch = 1
		}
		audioEpoch = s.audioEpoch
		s.agentStateMu.Unlock()
	}
	proof, reason, human := s.requireHumanSpeech(s.Context, audioEpoch, legacyUtteranceID, isFinal)
	if s.humanSpeechGateEnabled {
		s.server.log(s.Context, "device_gateway.agent_audio.legacy_human_speech_gate", s.ID, map[string]any{
			"accepted": human, "reason": reason, "audio_epoch": audioEpoch,
			"utterance_id": legacyUtteranceID, "is_final": isFinal, "text_bytes": len(text),
		})
	}
	if !human {
		return
	}

	s.agentStateMu.Lock()
	clientTurnID := s.agentTurnID
	phase6SpeechIdentityOwnsEpoch := s.phase6SpeechIdentityFinalEpoch == audioEpoch
	start := clientTurnID == ""
	audioEpoch = s.audioEpoch
	if start {
		clientTurnID = newID("agent_turn")
		if !s.coordinateTurnCollecting(audioEpoch, clientTurnID) {
			s.agentStateMu.Unlock()
			s.server.warn(s.Context, "device_gateway.voice_coordinator.turn_start_rejected", s.ID, map[string]any{
				"client_turn_id": clientTurnID, "audio_epoch": audioEpoch, "source": "legacy_transcript",
			})
			return
		}
		s.agentTurnID = clientTurnID
		s.agentTurnUtteranceID = ""
		s.agentTurnAdmitted = false
		s.agentTurnAudioEpoch = audioEpoch
		s.agentTurnRuntimeGeneration = s.agentRuntimeGeneration.Load()
		s.agentTurnLastFinalAt = time.Time{}
	}
	s.agentRevision++
	revision := s.agentRevision
	s.agentStateMu.Unlock()
	phase6SpeechIdentityOwnsEpoch = phase6SpeechIdentityOwnsEpoch || s.phase6SpeechIdentityOwnsAudioEpoch(audioEpoch)

	ctx, cancel := context.WithTimeout(s.Context, s.server.config.AgentRuntime.DialTimeout)
	defer cancel()
	// Canonical turns own their streaming budget; the legacy RPC dial
	// timeout must not become their parent deadline.
	if isFinal && s.phase6 != nil && s.server.config.Phase6Gateway.Enabled() {
		if phase6SpeechIdentityOwnsEpoch {
			s.server.log(s.Context, "device_gateway.phase6.legacy_final_isolated", s.ID, map[string]any{
				"reason": "speech_identity_final_owns_audio_epoch", "audio_epoch": audioEpoch,
				"status": string(phase6.TerminalStatusSkipped), "policy": phase6.GatewayPolicyVersion,
			})
			if s.server.config.Phase6Gateway.Cutover() {
				return
			}
		} else if s.server.config.Phase6Gateway.Cutover() &&
			strings.TrimSpace(s.server.config.Phase6Gateway.SpeechIdentityAddress) != "" {
			s.server.warn(s.Context, "device_gateway.phase6.legacy_final_isolated", s.ID, map[string]any{
				"reason": "cutover_requires_speech_identity_final", "audio_epoch": audioEpoch,
				"status": string(phase6.TerminalStatusUnevaluable), "policy": phase6.GatewayPolicyVersion,
			})
			return
		} else if s.processPhase6FinalASR(s.Context, phase6FinalASRInput{
			RequestID:    firstNonEmpty(robot.StringFromAny(event.TypedPayload["request_id"]), legacyUtteranceID),
			ClientTurnID: clientTurnID,
			UtteranceID:  legacyUtteranceID,
			Text:         text,
			AudioEpoch:   audioEpoch,
			Revision:     revision,
			EOUReason:    "legacy_final_asr_eou",
			HumanProof:   proof,
			ReceivedAt:   event.ReceivedAt,
		}) {
			s.markPhase6FinalSubmitted(clientTurnID)
			return
		}
	}

	runtime := s.ensureVoiceAgentSession()
	if runtime == nil {
		s.server.warn(s.Context, "device_gateway.agent_audio.legacy_voice_runtime_unavailable", s.ID, nil)
		return
	}
	if start {
		// Prepare the direct-PCM player while Agent/LLM work is in flight. This
		// restores the proven first-turn cold-start path removed by 6870e11.
		s.prewarmDirectPCMPlaybackAsync("legacy_voice_turn_start")
		startedAt := time.Now()
		s.prepareMCPCatalogForTurn(ctx)
		attributes := s.agentTurnAttributes(ctx)
		err := runtime.StartVoiceTurn(ctx, clientTurnID, attributes)
		if err != nil {
			if recovered := s.recoverVoiceAgentRuntimeAfterSendError(runtime, err); recovered != nil {
				runtime = recovered
				err = runtime.StartVoiceTurn(ctx, clientTurnID, attributes)
			}
			if err == nil {
				s.server.trace(s.Context, "device_gateway.agent_runtime.voice_turn_retried", s.ID, map[string]any{
					"client_turn_id": clientTurnID,
					"audio_epoch":    audioEpoch,
					"revision":       revision,
					"duration_ms":    time.Since(startedAt).Milliseconds(),
				})
			}
		}
		if err != nil {
			s.agentSendFailed("start_turn", err)
			return
		}
		s.server.trace(s.Context, "device_gateway.agent_runtime.voice_turn_started", s.ID, map[string]any{
			"client_turn_id": clientTurnID,
			"audio_epoch":    audioEpoch,
			"revision":       revision,
			"duration_ms":    time.Since(startedAt).Milliseconds(),
		})
		s.server.latency(s.Context, "agent_runtime", "voice_turn_started", s.ID, map[string]any{
			"client_turn_id": clientTurnID, "audio_epoch": audioEpoch, "revision": revision,
			"duration_ms": durationMS(time.Since(startedAt)),
		})
	}
	revisionStartedAt := time.Now()
	evidence := &agentv1.TranscriptEvidence{
		Source: "device-gateway-legacy", UtteranceId: legacyUtteranceID, EndOfUtterance: isFinal,
		Attributes: make(map[string]string),
	}
	annotateHumanSpeechEvidence(evidence, proof)
	if err := runtime.InputRevision(ctx, clientTurnID, audioEpoch, revision, text, isFinal, evidence); err != nil {
		s.agentSendFailed("input_revision", err)
		return
	}
	if isFinal {
		s.agentStateMu.Lock()
		if s.agentTurnID == clientTurnID {
			s.agentTurnLastFinalAt = time.Now()
			s.agentTurnRuntimeGeneration = s.agentRuntimeGeneration.Load()
		}
		s.agentStateMu.Unlock()
	}
	s.server.trace(s.Context, "device_gateway.agent_runtime.input_revision_sent", s.ID, map[string]any{
		"client_turn_id": clientTurnID,
		"audio_epoch":    audioEpoch,
		"revision":       revision,
		"is_final":       isFinal,
		"duration_ms":    time.Since(revisionStartedAt).Milliseconds(),
	})
	if isFinal {
		s.server.latency(s.Context, "agent_runtime", "final_input_revision_sent", s.ID, map[string]any{
			"client_turn_id": clientTurnID, "audio_epoch": audioEpoch, "revision": revision,
			"text_bytes": len(strings.TrimSpace(text)), "playback_barge_in": false,
			"duration_ms": durationMS(time.Since(revisionStartedAt)),
		})
	}
}

func (s *Session) stopAgentAudio(reason string) bool {
	s.resetPhase6QuietGate()
	s.flushAcceptedAudioLog(reason)
	s.disarmAgentAudioIdle()
	switch strings.TrimSpace(reason) {
	case "GATEWAY_CAPTURE_STOPPED", "GATEWAY_CAPTURE_IDLE":
		s.finishPhase6SpeechIdentity(reason)
	default:
		s.closePhase6SpeechIdentity(reason)
	}
	runtime := s.voiceAgentSession()
	s.agentStateMu.Lock()
	awaiting, started := s.audioAwaiting, s.audioStarted
	if awaiting && !started {
		s.audioAwaiting = false
	}
	s.agentStateMu.Unlock()
	if runtime == nil || !awaiting {
		return false
	}
	if !started {
		return false
	}
	if err := runtime.StopAudio(s.Context, reason); err != nil {
		s.agentSendFailed("audio_stop", err)
		return true
	}
	s.agentStateMu.Lock()
	s.audioStarted = false
	s.agentStateMu.Unlock()
	s.server.trace(s.Context, "device_gateway.agent_audio.stream_stopped", s.ID, map[string]any{
		"reason": reason,
	})
	return true
}

func (s *Session) armAgentAudioIdle(audioEpoch int64) {
	// Continuous capture intentionally keeps one upstream ASR session alive
	// across inter-utterance silence. The configured follow-up idle timer owns
	// the eventual session shutdown instead.
	if s.currentInteractionContinuous() {
		return
	}
	timeout := s.audioIdleTimeout
	if timeout <= 0 {
		timeout = defaultAgentAudioIdleTimeout
	}
	s.audioIdleMu.Lock()
	if s.audioIdleTimer != nil {
		s.audioIdleTimer.Stop()
	}
	s.audioIdleGeneration++
	generation := s.audioIdleGeneration
	s.audioIdleTimer = time.AfterFunc(timeout, func() {
		s.audioIdleMu.Lock()
		if s.audioIdleGeneration != generation {
			s.audioIdleMu.Unlock()
			return
		}
		s.audioIdleTimer = nil
		s.audioIdleMu.Unlock()
		s.agentStateMu.Lock()
		currentEpoch, awaiting := s.audioEpoch, s.audioAwaiting
		s.agentStateMu.Unlock()
		if currentEpoch != audioEpoch || !awaiting {
			return
		}
		if s.stopAgentAudio("GATEWAY_CAPTURE_IDLE") {
			s.server.log(s.Context, "device_gateway.agent_audio.idle_stopped", s.ID, map[string]any{"audio_epoch": audioEpoch})
		}
	})
	s.audioIdleMu.Unlock()
}

func (s *Session) disarmAgentAudioIdle() {
	s.audioIdleMu.Lock()
	s.audioIdleGeneration++
	if s.audioIdleTimer != nil {
		s.audioIdleTimer.Stop()
		s.audioIdleTimer = nil
	}
	s.audioIdleMu.Unlock()
}

func (s *Session) deferFinalASRWhileReconciling(event *agentv1.AudioStreamEvent, result *agentv1.ASRResult) bool {
	if s == nil || event == nil || result == nil || !result.GetShouldSubmit() {
		return false
	}
	switch strings.TrimSpace(result.GetType()) {
	case "utterance_committed", "utterance_correction":
	default:
		return false
	}

	s.agentStateMu.Lock()
	if !s.agentReconciling {
		s.agentStateMu.Unlock()
		return false
	}
	current := s.pendingReconcileASR.GetAsr()
	if current == nil || current.GetUtteranceId() != result.GetUtteranceId() || current.GetRevision() < result.GetRevision() {
		s.pendingReconcileASR = proto.Clone(event).(*agentv1.AudioStreamEvent)
	}
	s.agentStateMu.Unlock()
	s.server.log(s.Context, "device_gateway.agent_runtime.asr_deferred_during_reconcile", s.ID, map[string]any{
		"utterance_id": result.GetUtteranceId(), "revision": result.GetRevision(),
	})
	return true
}

func (s *Session) recordAgentRunCheckpoint(event *agentv1.AgentRuntimeEvent) {
	// Only durable Run-journal events are valid Resume checkpoints. Transport
	// diagnostics and resume acknowledgements intentionally use sequence zero
	// and must never replace the last processed journal event ID.
	if s == nil || event == nil || event.GetRunEventSeq() == 0 || strings.TrimSpace(event.GetEventId()) == "" {
		return
	}
	runID := agentRuntimeEventRunID(event)
	if runID == "" {
		return
	}
	s.agentStateMu.Lock()
	if s.agentRunCheckpoints == nil {
		s.agentRunCheckpoints = make(map[string]string)
	}
	s.agentRunCheckpoints[runID] = strings.TrimSpace(event.GetEventId())
	s.agentStateMu.Unlock()
}

func agentRuntimeEventRunID(event *agentv1.AgentRuntimeEvent) string {
	if event == nil {
		return ""
	}
	if runID := strings.TrimSpace(event.GetContext().GetRunId()); runID != "" {
		return runID
	}
	switch {
	case event.GetTurnAccepted() != nil:
		return strings.TrimSpace(event.GetTurnAccepted().GetRunId())
	case event.GetTtsText() != nil:
		return strings.TrimSpace(event.GetTtsText().GetExecution().GetRunId())
	case event.GetQuickDecision() != nil:
		return strings.TrimSpace(event.GetQuickDecision().GetExecution().GetRunId())
	case event.GetResponseDecision() != nil:
		return strings.TrimSpace(event.GetResponseDecision().GetRunId())
	case event.GetTerminal() != nil:
		return strings.TrimSpace(event.GetTerminal().GetRunId())
	case event.GetToolRequest() != nil:
		return strings.TrimSpace(event.GetToolRequest().GetExecution().GetRunId())
	default:
		return ""
	}
}

func (s *Session) handleAgentAudioEvent(event *agentv1.AudioStreamEvent) {
	if s.debugVoiceBlocked() {
		return
	}
	if event == nil {
		return
	}
	if directive := event.GetOwnerAudioEnrollment(); directive != nil {
		s.handleOwnerAudioEnrollmentDirective(directive)
		return
	}
	if failure := event.GetError(); failure != nil {
		fields := map[string]any{
			"reason_code": failure.GetReasonCode(),
			"retryable":   failure.GetRetryable(),
			"upstream":    failure.GetUpstream(),
		}
		s.server.warn(s.Context, "device_gateway.agent_audio.error", s.ID, fields)
		if failure.GetRetryable() {
			if audioEpoch, armed := s.prepareRetryableContinuousAudioRecovery(); armed {
				s.server.log(s.Context, "device_gateway.agent_audio.recovery_armed", s.ID, map[string]any{
					"reason_code": failure.GetReasonCode(),
					"audio_epoch": audioEpoch,
				})
			}
		}
		return
	}
	result := event.GetAsr()
	if result == nil {
		return
	}
	if strings.TrimSpace(result.GetText()) != "" &&
		(result.GetType() == "transcript_partial" || result.GetType() == "utterance_committed" || result.GetType() == "utterance_correction") {
		s.preemptDeviceResponseFeedback("new_asr")
	}
	if s.followupConversationEndFenced() &&
		(result.GetType() == "utterance_committed" || result.GetType() == "utterance_correction") {
		s.server.log(s.Context, "device_gateway.followup.late_asr_dropped", s.ID, map[string]any{
			"asr_type": result.GetType(), "revision": result.GetRevision(),
			"utterance_id": strings.TrimSpace(result.GetUtteranceId()),
		})
		return
	}
	if s.deferFinalASRWhileReconciling(event, result) {
		return
	}
	s.server.log(s.Context, "device_gateway.agent_audio.asr", s.ID, map[string]any{
		"type": result.GetType(), "revision": result.GetRevision(), "should_submit": result.GetShouldSubmit(),
		"decision_reason": result.GetDecisionReason(), "quality_status": result.GetQualityStatus(),
		"identity": result.GetIdentity(), "identity_mode": result.GetIdentityEvidenceMode(),
		"voiceprint_score": result.GetVoiceprintScore(), "owner_score": result.GetOwnerScore(),
		"effective_threshold": result.GetEffectiveThreshold(), "voiceprint_id_present": result.GetVoiceprintId() != "",
		"text_bytes": len(strings.TrimSpace(result.GetText())),
	})
	if result.GetType() == "transcript_final" {
		s.emitASREndpointFinal(result)
	}
	if result.GetType() == "completed" {
		s.disarmAgentAudioIdle()
		s.agentStateMu.Lock()
		awaiting, active := s.audioAwaiting, s.agentTurnID != ""
		pendingSemantic := active && !s.agentTurnAdmitted && s.agentRunID == "" && s.groupControlTurnID == ""
		s.audioAwaiting = false
		s.audioStarted = false
		s.agentStateMu.Unlock()
		if pendingSemantic {
			if audioEpoch, rearmed := s.rearmContinuousAgentAudioForPendingSemanticTurn(); rearmed {
				s.server.log(s.Context, "device_gateway.agent_audio.semantic_pending_listener_rearmed", s.ID, map[string]any{
					"reason": "asr_completed_during_semantic_hold", "audio_epoch": audioEpoch,
				})
			}
		} else if awaiting && !active {
			s.finishOrRearmAgentAudio("asr_completed_without_turn")
		} else if awaiting && active {
			if nextAudioEpoch, ok := s.rearmPlaybackBargeInAgentAudio("asr_completed_during_active_turn"); ok {
				s.server.log(s.Context, "device_gateway.agent_audio.playback_barge_in_rearmed", s.ID, map[string]any{
					"reason":      "asr_completed_during_active_turn",
					"audio_epoch": nextAudioEpoch,
				})
			}
		}
		return
	}
	if s.deferEasyTurnV2PlaybackASR(event, result) {
		return
	}
	text := strings.TrimSpace(result.GetText())
	if result.GetType() == "utterance_committed" || result.GetType() == "utterance_correction" {
		defer s.settleFollowupUtteranceBoundary(result)
	}
	if result.GetType() == "utterance_committed" || result.GetType() == "utterance_correction" {
		s.writeDevConsoleRuntimeEvent("asr", map[string]any{
			"asr_type": result.GetType(), "text": text, "revision": result.GetRevision(),
			"should_submit": result.GetShouldSubmit(), "decision_reason": result.GetDecisionReason(),
			"quality_status": result.GetQualityStatus(), "identity": result.GetIdentity(),
			"identity_mode": result.GetIdentityEvidenceMode(), "voiceprint_score": result.GetVoiceprintScore(),
			"owner_score": result.GetOwnerScore(), "effective_threshold": result.GetEffectiveThreshold(),
		})
	}
	if (result.GetType() == "utterance_committed" || result.GetType() == "utterance_correction") && text == "" {
		// An empty endpoint is not a user turn and is not evidence that the user
		// needs a repair prompt. Leave capture and the VAD correlation latch alive
		// so a later nonempty correction (or the next utterance) can proceed.
		s.server.log(s.Context, "device_gateway.agent_audio.empty_transcript_ignored", s.ID, map[string]any{
			"asr_type": result.GetType(), "revision": result.GetRevision(),
			"utterance_id": result.GetUtteranceId(), "continue_listening": true,
		})
		if s.easyTurnV2PlaybackInterruptEnabled() {
			s.completeEasyTurnV2BargeIn(result, "empty_asr_endpoint")
		}
		return
	}
	if result.GetType() == "transcript_partial" {
		if text != "" {
			s.noteFollowupUtterancePartial(result, text)
		}
		human := true
		reason := "human_speech_gate_disabled"
		if text != "" {
			_, reason, human = s.bindPlaybackVADBargeInHumanSpeech(result)
			if !human {
				_, reason, human = s.requireHumanSpeechForASR(s.Context, s.currentAudioEpoch(), result, false)
			}
			s.logHumanSpeechGateDecision(result, "semantic_partial", reason, human)
			if human {
				s.continuePendingSemanticVoiceTurnWithPartial(result, text)
			}
		}
		s.maybeInterruptPlaybackOnEarlyBargeIn(result, text)
		if text != "" {
			if human {
				s.cancelPCMNearHumanSpeechRepairPrompt(result)
			} else {
				s.schedulePCMNearHumanSpeechRepairPrompt(result, reason)
			}
		}
		return
	}
	// Easy-Turn V2 has already made the playback-interruption decision from the
	// live PCM stream.  Its matching ASR endpoint still goes through the normal
	// identity, EOU and Agent submission path below, but must not be dropped
	// before it gets there solely because the independent local human-speech VAD
	// did not produce a stable observation for the same short interval.
	//
	// Keep this correlation as narrow as possible: it is only evaluated for a
	// nonempty terminal ASR revision that is newer than the V2 true event.  It
	// does not relax human-speech admission for ordinary dialogue.
	easyTurnV2BargeInFinal := (result.GetType() == "utterance_committed" || result.GetType() == "utterance_correction") &&
		text != "" && result.GetRevision() != 0 &&
		s.easyTurnV2PlaybackInterruptEnabled() && s.hasEasyTurnV2BargeInFinal(result)
	easyTurnV2HumanSpeechGateBypassed := false
	playbackInfrastructureFailClosed := false
	playbackScopedHumanSpeech := s.playbackHumanSpeechGateRequired(result, text, easyTurnV2BargeInFinal, time.Now())
	if (result.GetType() == "utterance_committed" || result.GetType() == "utterance_correction") &&
		text != "" && result.GetRevision() != 0 {
		_, reason, human := s.bindPlaybackVADBargeInHumanSpeech(result)
		if !human {
			_, reason, human = s.requireHumanSpeechForASR(s.Context, s.currentAudioEpoch(), result, true)
		}
		playbackASR, _ := s.playbackGuardActiveForResult(result)
		playbackInfrastructureFailClosed = !human && playbackScopedHumanSpeech && playbackASR &&
			s.easyTurnV2PlaybackInterruptEnabled() && !easyTurnV2BargeInFinal &&
			humanSpeechDetectorInfrastructureFailure(reason)
		if !human && !playbackInfrastructureFailClosed && s.cacheHumanSpeechInfrastructureFallback(s.currentAudioEpoch(), result, reason) {
			reason = "human_speech_asr_fallback_after_" + reason
			human = true
		}
		if !human && easyTurnV2BargeInFinal {
			// Easy-Turn's should_interrupt=true is the authoritative decision for
			// this playback window.  It stopped TTS already; rejecting the
			// matching accepted ASR final here would produce a silent interruption.
			// Preserve the original detector result in the log while allowing the
			// existing final/EOU path to deliver the user's insertion to Agent.
			s.server.log(s.Context, "device_gateway.agent_audio.easy_turn_v2_human_speech_gate_bypassed", s.ID, map[string]any{
				"human_speech_reason": reason,
				"revision":            result.GetRevision(),
				"utterance_id":        result.GetUtteranceId(),
				"text_bytes":          len(text),
			})
			reason = "easy_turn_v2_confirmed_interruption"
			human = true
			easyTurnV2HumanSpeechGateBypassed = true
		}
		s.logHumanSpeechGateDecision(result, "asr_final", reason, human)
		if !human {
			if playbackInfrastructureFailClosed {
				// During playback, an unavailable or backpressured local detector is
				// not permission to submit ASR text as a new user turn. Easy-Turn is
				// authoritative here; silently discard this unconfirmed endpoint so
				// speaker echo cannot interrupt TTS or reach Agent.
				s.server.log(s.Context, "device_gateway.agent_audio.playback_infrastructure_fail_closed", s.ID, map[string]any{
					"human_speech_reason": reason,
					"revision":            result.GetRevision(),
					"utterance_id":        result.GetUtteranceId(),
					"text_bytes":          len(text),
				})
				return
			}
			if s.easyTurnV2PlaybackInterruptEnabled() {
				s.completeEasyTurnV2BargeIn(result, "asr_final_not_human")
			}
			if !s.schedulePCMNearHumanSpeechRepairPrompt(result, reason) {
				s.maybeSpeakHumanSpeechGateRepairPrompt(result, reason)
			}
			return
		}
		// A terminal accepted by the same human-speech gate is a final renewal
		// opportunity (notably when the streaming VAD recovered late). Ordinary
		// stable observations already renew continuously while the user speaks.
		s.refreshFollowupWindowForAudio(resultObservedTime(result), "uplink_human_speech_final")
		s.cancelPCMNearHumanSpeechRepairPrompt(result)
	}
	recoverInterruptedCorrection := false
	easyTurnV2CorrectionRecovery := false
	if result.GetType() == "utterance_correction" {
		// A correction is a newer provider snapshot of an utterance that was
		// finalized early. It normally only revises the same semantic-HOLD turn.
		// The narrow exception is a Run that local playback handling already interrupted:
		// when the correction belongs to that exact utterance, the early transcript
		// did not represent the user's completed request and must be superseded.
		continued := false
		if text != "" && !easyTurnV2BargeInFinal {
			if runtime := s.voiceAgentSession(); runtime != nil {
				continued = s.continuePendingSemanticVoiceTurn(runtime, result, text, "not_in_playback_window")
			}
		}
		if continued {
			s.server.log(s.Context, "device_gateway.agent_audio.semantic_pending_correction_continued", s.ID, map[string]any{
				"revision": result.GetRevision(), "utterance_id": result.GetUtteranceId(), "text_bytes": len(text),
			})
			if s.easyTurnV2PlaybackInterruptEnabled() {
				s.completeEasyTurnV2BargeIn(result, "semantic_correction_continued")
			}
			return
		}
		if easyTurnV2BargeInFinal {
			// Easy-Turn already correlated this provider endpoint to the exact
			// playback window and audio epoch that it stopped. The old Agent Run is
			// expected to be terminal by now, so requiring that Run to remain in the
			// compatibility fields would discard the user's completed insertion as
			// no_admitted_interrupted_turn. Route the correction through the normal
			// committed-final path; follow-up admission will attach FAST_DECIDE_V1.
			easyTurnV2CorrectionRecovery = true
			s.server.log(s.Context, "device_gateway.agent_audio.easy_turn_v2_correction_recovery_routed", s.ID, map[string]any{
				"revision": result.GetRevision(), "utterance_id": result.GetUtteranceId(),
				"text_bytes": len(text),
			})
			result = proto.Clone(result).(*agentv1.ASRResult)
			result.Type = "utterance_committed"
		} else {
			interruptedRunID, recoveryReason, allowed := s.interruptedUtteranceCorrectionRecovery(result, text)
			if !allowed {
				if !s.humanSpeechAcceptedPCMNearCorrectionAllowed(result, text) {
					s.server.log(s.Context, "device_gateway.agent_audio.semantic_pending_correction_ignored", s.ID, map[string]any{
						"reason": recoveryReason, "revision": result.GetRevision(),
						"utterance_id": result.GetUtteranceId(), "text_bytes": len(text),
					})
					if s.easyTurnV2PlaybackInterruptEnabled() {
						s.completeEasyTurnV2BargeIn(result, "semantic_correction_ignored")
					}
					return
				}
				s.server.log(s.Context, "device_gateway.agent_audio.human_speech_correction_recovery_routed", s.ID, map[string]any{
					"prior_recovery_reason": recoveryReason, "revision": result.GetRevision(),
					"utterance_id": result.GetUtteranceId(), "text_bytes": len(text),
				})
				// The provider's early committed snapshot was rejected before it could
				// create an Agent turn. This later correction has fresh human-speech
				// proof and is bound to the exact PCM-near interruption latch, so route
				// it through the ordinary committed-final path. That path consumes the
				// latch before Agent delivery and prevents a later empty endpoint from
				// speaking a misleading repair prompt.
				result = proto.Clone(result).(*agentv1.ASRResult)
				result.Type = "utterance_committed"
			} else {
				recoverInterruptedCorrection = true
				s.consumePCMNearBargeInFinal()
				s.server.log(s.Context, "device_gateway.agent_audio.interrupted_correction_recovery_routed", s.ID, map[string]any{
					"interrupted_run_id": interruptedRunID, "revision": result.GetRevision(),
					"utterance_id": result.GetUtteranceId(), "text_bytes": len(text),
				})
				// Reuse the committed-final validation and delivery path below without
				// mutating the protobuf instance owned by the audio stream.
				result = proto.Clone(result).(*agentv1.ASRResult)
				result.Type = "utterance_committed"
			}
		}
	}
	if result.GetType() != "utterance_committed" {
		// V2 true can precede the provider's real endpoint by several hundred
		// milliseconds. In that interval Speech Identity legitimately emits
		// upstream_event, transcript_partial and identity_final snapshots. None
		// of those is an utterance boundary, so none may consume the V2 latch or
		// send reset; doing so would make the eventual committed final lose its
		// V2-authorized dialogue handoff.
		s.maybeInterruptPlaybackOnEarlyBargeIn(result, text)
		return
	}
	if s.voiceprintEnabledForSession() && result.GetDecisionReason() == "trusted_owner_word_windows" {
		if ownerText := strings.TrimSpace(result.GetOwnerText()); ownerText != "" {
			text = ownerText
		}
	}
	originalText := text
	if isolated, changed := isolateLeadingStandaloneStoryCommand(text); changed {
		text = isolated
		s.server.log(s.Context, "device_gateway.agent_audio.explicit_command_isolated", s.ID, map[string]any{
			"reason": "leading_story_command", "source": "utterance_committed",
			"revision": result.GetRevision(), "original_text_bytes": len(originalText),
			"isolated_text_bytes": len(text),
		})
	}
	if isIgnoredSingleTheTranscript(text) {
		s.server.log(s.Context, "device_gateway.agent_audio.transcript_filtered", s.ID, map[string]any{
			"reason": "single_the_artifact", "revision": result.GetRevision(),
		})
		if s.easyTurnV2PlaybackInterruptEnabled() {
			s.completeEasyTurnV2BargeIn(result, "transcript_filtered")
		}
		return
	}
	// V2 has independently established a real interruption and playback is
	// already stopped. Preserve the ordinary identity gate, but do not discard
	// this final solely because the local short-text quality heuristic rejected
	// it. The final still goes through the unchanged EOU/LLM submission path.
	easyTurnV2QualityOverride := easyTurnV2BargeInFinal && isRejectedQualitySemanticActivity(result)
	groupCloseBypass := s.shouldBypassVoiceprintForGroupModeClose(result, text)
	if text != "" && result.GetRevision() != 0 && s.submitGroupParticipantObservationIfNeeded(result, text) {
		if easyTurnV2BargeInFinal {
			s.completeEasyTurnV2BargeIn(result, "group_observation_submitted")
		}
		return
	}
	trustedEarlyFinal, trustedEarlyReason := false, ""
	vadBargeInMatched, vadBargeInFinal, vadBargeInReason := false, false, ""
	if !s.easyTurnV2PlaybackInterruptEnabled() {
		trustedEarlyFinal, trustedEarlyReason = s.trustedEarlyBargeInFinalAllowed(result, text)
		vadBargeInMatched, vadBargeInFinal, vadBargeInReason = s.playbackVADBargeInFinalDecision(result, text)
	}
	if vadBargeInMatched && !vadBargeInFinal && !trustedEarlyFinal {
		s.consumePlaybackVADBargeInFinal()
		s.server.log(s.Context, "device_gateway.agent_audio.playback_barge_in_final_filtered", s.ID, map[string]any{
			"reason": vadBargeInReason, "revision": result.GetRevision(),
			"decision_reason": result.GetDecisionReason(), "quality_status": result.GetQualityStatus(),
			"identity": result.GetIdentity(), "identity_mode": result.GetIdentityEvidenceMode(),
			"text_bytes": len(text),
		})
		return
	}
	admission := voiceadmission.Decide(voiceadmission.Candidate{
		Text: text, Revision: result.GetRevision(), ProviderShouldSubmit: result.GetShouldSubmit(),
		QualitySemanticSignal: isRejectedQualitySemanticActivity(result),
		AdmissionOverride:     trustedEarlyFinal || vadBargeInFinal || groupCloseBypass || easyTurnV2QualityOverride,
		InterruptEvidence:     trustedEarlyFinal || vadBargeInFinal || easyTurnV2BargeInFinal,
		RequestedHold:         s.semanticEOUContinuationGap(),
	})
	if admission.Action != voiceadmission.Admit && admission.Action != voiceadmission.Interrupt {
		// A quality-rejected endpoint from the same speaker can still be the
		// continuation of an already-held utterance. It must enrich that
		// semantic turn (and be classified as a final), rather than merely
		// resetting a local clock and then being lost. Identity rejection and
		// echo rejection intentionally remain on the existing reject path.
		if admission.Action == voiceadmission.Hold {
			if runtime := s.voiceAgentSession(); runtime != nil &&
				s.continuePendingSemanticVoiceTurn(runtime, result, text, "not_in_playback_window") {
				return
			}
			s.retainPendingSemanticTurnForRejectedQualityFinal(result)
		}
		if s.shouldNotifyASRRejection(result) {
			cid, rid := s.currentInteractionIDs()
			_ = s.writeJSON(robot.ASRRejectedFrame(cid, rid, result.GetDecisionReason()))
			s.server.log(s.Context, "device_gateway.agent_audio.rejection_notified", s.ID, map[string]any{
				"audio_epoch":    s.currentAudioEpoch(),
				"reason":         result.GetDecisionReason(),
				"quality_status": result.GetQualityStatus(),
				"revision":       result.GetRevision(),
			})
		}
		s.maybeSpeakPCMNearRepairPrompt(firstNonEmpty(result.GetDecisionReason(), "asr_rejected"))
		if easyTurnV2BargeInFinal {
			s.completeEasyTurnV2BargeIn(result, "asr_final_rejected")
		}
		return
	}
	if !result.GetShouldSubmit() && groupCloseBypass {
		s.server.log(s.Context, "device_gateway.group_mode.close_command_bypassed_voiceprint", s.ID, map[string]any{
			"revision":            result.GetRevision(),
			"decision_reason":     result.GetDecisionReason(),
			"quality_status":      result.GetQualityStatus(),
			"identity":            result.GetIdentity(),
			"identity_mode":       result.GetIdentityEvidenceMode(),
			"voiceprint_score":    result.GetVoiceprintScore(),
			"owner_score":         result.GetOwnerScore(),
			"effective_threshold": result.GetEffectiveThreshold(),
			"text_bytes":          len(text),
		})
	}
	if !result.GetShouldSubmit() && trustedEarlyFinal {
		s.server.log(s.Context, "device_gateway.agent_audio.playback_barge_in_trusted_final_override", s.ID, map[string]any{
			"reason":              trustedEarlyReason,
			"revision":            result.GetRevision(),
			"decision_reason":     result.GetDecisionReason(),
			"quality_status":      result.GetQualityStatus(),
			"identity":            result.GetIdentity(),
			"identity_mode":       result.GetIdentityEvidenceMode(),
			"voiceprint_score":    result.GetVoiceprintScore(),
			"owner_score":         result.GetOwnerScore(),
			"effective_threshold": result.GetEffectiveThreshold(),
			"text_bytes":          len(text),
		})
	}
	if !result.GetShouldSubmit() && vadBargeInFinal {
		s.server.log(s.Context, "device_gateway.agent_audio.playback_barge_in_vad_final_override", s.ID, map[string]any{
			"reason": vadBargeInReason, "revision": result.GetRevision(),
			"decision_reason": result.GetDecisionReason(), "quality_status": result.GetQualityStatus(),
			"identity": result.GetIdentity(), "identity_mode": result.GetIdentityEvidenceMode(),
			"text_bytes": len(text),
		})
	}
	if easyTurnV2QualityOverride {
		s.server.log(s.Context, "device_gateway.agent_audio.easy_turn_v2_quality_final_override", s.ID, map[string]any{
			"revision": result.GetRevision(), "decision_reason": result.GetDecisionReason(),
			"quality_status": result.GetQualityStatus(), "identity": result.GetIdentity(),
			"text_bytes": len(text),
		})
	}
	if text == "" || result.GetRevision() == 0 {
		if easyTurnV2BargeInFinal {
			s.completeEasyTurnV2BargeIn(result, "asr_final_not_submittable")
		}
		return
	}
	utteranceObservedAt := resultObservedTime(result)
	if utteranceObservedAt.IsZero() {
		utteranceObservedAt = time.Now()
	}
	utteranceStartedAt := utteranceObservedAt.Add(-resultSpeechDuration(result))
	followupDecision := s.decideFollowupGateWithEasyTurn(text, utteranceStartedAt, time.Now(), easyTurnV2BargeInFinal)
	s.logFollowupGateDecision(followupDecision, result.GetUtteranceId())
	switch followupDecision.Action {
	case followupGateEscalate:
		if easyTurnV2BargeInFinal {
			s.completeEasyTurnV2BargeIn(result, "followup_escalated_to_guarded")
		}
		s.escalateFollowupToGuarded("voice_command", result.GetUtteranceId())
		return
	case followupGateEnd:
		if easyTurnV2BargeInFinal {
			s.completeEasyTurnV2BargeIn(result, "followup_conversation_ended")
		}
		s.endContinuousConversation("voice_command", result.GetUtteranceId())
		return
	case followupGateSilent:
		if easyTurnV2BargeInFinal {
			s.completeEasyTurnV2BargeIn(result, "followup_silent")
		}
		return
	case followupGateAdmit:
		text = followupDecision.ModelText
	}
	speechDuration := resultSpeechDuration(result)
	normalizedChars := normalizedSpeechRuneCount(text)
	pcmNearFinal := false
	if !s.easyTurnV2PlaybackInterruptEnabled() {
		pcmNearFinal = s.recentPCMNearBargeInFinalAllowed(result, text)
	}
	allowed, playbackBargeInReason := s.playbackBargeInAllowed(result, text)
	if followupDecision.WakeWordMatched {
		s.agentStateMu.Lock()
		playbackActive := s.playbackActiveLocked(time.Now())
		s.agentStateMu.Unlock()
		if playbackActive {
			allowed = true
			playbackBargeInReason = "followup_wake_word"
		}
	}
	// Easy-Turn may already have stopped playback before this final reaches
	// Speech Identity. Keep the final on the ordinary submission path, but do
	// not label it as ASR-driven barge-in or request another Agent stop.
	easyTurnV2StoppedPlayback := easyTurnV2BargeInFinal
	if trustedEarlyFinal && (!allowed || playbackBargeInReason == "not_in_playback_window") &&
		trustedEarlyBargeInCanOverridePlaybackReason(playbackBargeInReason) {
		allowed = true
		playbackBargeInReason = trustedEarlyReason
	}
	if vadBargeInFinal && (!allowed || playbackBargeInReason == "not_in_playback_window") {
		allowed = true
		playbackBargeInReason = vadBargeInReason
	}
	if pcmNearFinal && (!allowed || playbackBargeInReason == "not_in_playback_window") &&
		pcmNearBargeInCanOverridePlaybackReason(playbackBargeInReason) {
		allowed = true
		playbackBargeInReason = playbackPCMNearBargeInReason
	}
	if groupCloseBypass && (!allowed || playbackBargeInReason == "not_in_playback_window") &&
		groupCloseCanOverridePlaybackBargeInReason(playbackBargeInReason) {
		allowed = true
		playbackBargeInReason = "group_mode_close_command"
	}
	if !allowed {
		fields := map[string]any{
			"reason":              playbackBargeInReason,
			"text_bytes":          len(text),
			"normalized_chars":    normalizedChars,
			"speech_duration_ms":  speechDuration.Milliseconds(),
			"revision":            result.GetRevision(),
			"decision_reason":     result.GetDecisionReason(),
			"quality_status":      result.GetQualityStatus(),
			"identity":            result.GetIdentity(),
			"identity_mode":       result.GetIdentityEvidenceMode(),
			"voiceprint_score":    result.GetVoiceprintScore(),
			"owner_score":         result.GetOwnerScore(),
			"effective_threshold": result.GetEffectiveThreshold(),
		}
		s.addPlaybackDistanceLogFields(fields)
		s.addPlaybackAudioVADLogFields(fields, time.Now())
		s.server.log(s.Context, "device_gateway.agent_audio.playback_barge_in_filtered", s.ID, fields)
		if easyTurnV2BargeInFinal {
			s.completeEasyTurnV2BargeIn(result, "dialogue_final_filtered")
		}
		s.abortNewFollowupAdmission("playback_barge_in_filtered", followupDecision)
		return
	} else if playbackBargeInReason != "not_in_playback_window" {
		if trustedEarlyFinal {
			s.consumeTrustedEarlyBargeInFinal()
		}
		if pcmNearFinal {
			s.consumePCMNearBargeInFinal()
		}
		if vadBargeInMatched {
			s.consumePlaybackVADBargeInFinal()
		}
		if s.shouldInterruptRobotPlaybackOnFinalBargeIn() {
			s.interruptRobotPlayback(text, "local_final_barge_in_"+playbackBargeInReason)
		} else {
			s.server.log(s.Context, "device_gateway.agent_audio.playback_barge_in_local_interrupt_skipped", s.ID, map[string]any{
				"reason": playbackBargeInReason,
			})
		}
		fields := map[string]any{
			"reason":             playbackBargeInReason,
			"text_bytes":         len(text),
			"normalized_chars":   normalizedChars,
			"speech_duration_ms": speechDuration.Milliseconds(),
			"revision":           result.GetRevision(),
			"decision_reason":    result.GetDecisionReason(),
			"quality_status":     result.GetQualityStatus(),
			"identity":           result.GetIdentity(),
			"identity_mode":      result.GetIdentityEvidenceMode(),
		}
		s.addPlaybackDistanceLogFields(fields)
		s.addPlaybackAudioVADLogFields(fields, time.Now())
		s.server.log(s.Context, "device_gateway.agent_audio.playback_barge_in_accepted", s.ID, fields)
	}
	if s.protocol == sessionProtocolXiaozhi {
		if err := s.writeJSON(robot.XiaozhiSTTFrame(s.ID, text)); err != nil {
			s.server.warn(s.Context, "device_gateway.xiaozhi.stt_write_failed", s.ID, map[string]any{"error": err.Error()})
		}
	}
	runtime := s.ensureVoiceAgentSession()
	if runtime == nil {
		s.abortNewFollowupAdmission("agent_runtime_unavailable", followupDecision)
		if easyTurnV2BargeInFinal {
			s.completeEasyTurnV2BargeIn(result, "agent_runtime_unavailable")
		}
		return
	}
	if s.currentInteractionContinuous() {
		s.disarmAgentAudioIdle()
		s.server.log(s.Context, "device_gateway.agent_audio.committed_stream_reused", s.ID, nil)
	} else if s.stopAgentAudio("GATEWAY_UTTERANCE_COMMITTED") {
		s.server.log(s.Context, "device_gateway.agent_audio.committed_stopped", s.ID, nil)
	}
	if s.continuePendingSemanticVoiceTurn(runtime, result, text, playbackBargeInReason) {
		if easyTurnV2BargeInFinal {
			s.completeEasyTurnV2BargeIn(result, "semantic_turn_continued")
		}
		return
	}
	var supersededTurnID, supersededRunID string
	s.agentStateMu.Lock()
	if s.agentTurnID != "" {
		currentRunSettled := s.agentRunID != "" && s.agentTerminalRunID == s.agentRunID
		if playbackBargeInReason == "not_in_playback_window" && !currentRunSettled && !recoverInterruptedCorrection && !easyTurnV2BargeInFinal {
			s.agentStateMu.Unlock()
			s.abortNewFollowupAdmission("active_turn_not_superseded", followupDecision)
			return
		}
		supersededTurnID = s.agentTurnID
		supersededRunID = strings.TrimSpace(s.agentRunID)
	}
	clientTurnID := newID("agent_turn")
	audioEpoch := s.audioEpoch
	if audioEpoch <= 0 {
		audioEpoch = 1
		s.audioEpoch = audioEpoch
	}
	// Coordinator owns the Turn transition. Do not mutate the compatibility
	// fields or start Agent Runtime if the Actor rejects this input. This is the
	// takeover boundary that prevents a legacy/new-state split brain.
	if !s.coordinateTurnCollecting(audioEpoch, clientTurnID) {
		s.agentStateMu.Unlock()
		s.abortNewFollowupAdmission("coordinator_turn_rejected", followupDecision)
		if easyTurnV2BargeInFinal {
			s.completeEasyTurnV2BargeIn(result, "coordinator_turn_rejected")
		}
		s.server.warn(s.Context, "device_gateway.voice_coordinator.turn_start_rejected", s.ID, map[string]any{
			"client_turn_id": clientTurnID, "audio_epoch": audioEpoch,
			"previous_client_turn_id": supersededTurnID, "previous_run_id": supersededRunID,
			"source": "asr_final",
		})
		return
	}
	if s.agentTurnID != "" {
		if supersededRunID != "" && s.playbackInterruptedRunID == "" {
			s.playbackInterruptedRunID = supersededRunID
		}
		s.agentTurnID = ""
		s.agentTurnUtteranceID = ""
		s.groupControlTurnID = ""
		s.agentTurnAudioEpoch = 0
		s.agentTurnRuntimeGeneration = 0
		s.agentTurnLastFinalAt = time.Time{}
		s.agentTurnAdmitted = false
		s.agentRunID = ""
		s.agentTerminalRunID = ""
		s.deferredAgentTerminal = nil
		s.agentGeneration = 0
	}
	s.agentTurnID = clientTurnID
	s.agentTurnUtteranceID = strings.TrimSpace(result.GetUtteranceId())
	s.agentTurnAdmitted = false
	if groupModeControlCommand(text) {
		s.groupControlTurnID = clientTurnID
	} else {
		s.groupControlTurnID = ""
	}
	s.agentTurnAudioEpoch = audioEpoch
	s.agentTurnRuntimeGeneration = s.agentRuntimeGeneration.Load()
	s.agentTurnLastFinalAt = time.Time{}
	s.agentRevision = result.GetRevision()
	s.agentStateMu.Unlock()
	if supersededTurnID != "" || supersededRunID != "" {
		supersedeReason := playbackBargeInReason
		if recoverInterruptedCorrection {
			supersedeReason = "interrupted_utterance_correction"
		}
		s.server.log(s.Context, "device_gateway.agent_audio.playback_barge_in_superseding_turn", s.ID, map[string]any{
			"previous_client_turn_id": supersededTurnID,
			"previous_run_id":         supersededRunID,
			"reason":                  supersedeReason,
		})
	}

	ctx, cancel := context.WithTimeout(s.Context, s.server.config.AgentRuntime.DialTimeout)
	defer cancel()
	// First playback after a device/session restart may otherwise buffer the
	// whole quick-bridge PCM stream before opening the player. Prewarm in
	// parallel; failure is logged and the ordinary cold-start path still runs.
	s.prewarmDirectPCMPlaybackAsync("voice_turn_start")
	startedAt := time.Now()
	s.prepareMCPCatalogForTurn(ctx)
	attributes := s.agentTurnAttributes(ctx)
	err := runtime.StartVoiceTurn(ctx, clientTurnID, attributes)
	if err != nil {
		if recovered := s.recoverVoiceAgentRuntimeAfterSendError(runtime, err); recovered != nil {
			runtime = recovered
			err = runtime.StartVoiceTurn(ctx, clientTurnID, attributes)
		}
		if err == nil {
			s.server.trace(s.Context, "device_gateway.agent_runtime.voice_turn_retried", s.ID, map[string]any{
				"client_turn_id": clientTurnID,
				"audio_epoch":    audioEpoch,
				"revision":       result.GetRevision(),
				"duration_ms":    time.Since(startedAt).Milliseconds(),
			})
		}
	}
	if err != nil {
		if followupDecision.Action == followupGateAdmit {
			s.abortFollowupAdmission("agent_start_turn_failed")
		}
		s.agentSendFailed("start_turn", err)
		if easyTurnV2BargeInFinal {
			s.completeEasyTurnV2BargeIn(result, "agent_start_turn_failed")
		}
		return
	}
	s.server.trace(s.Context, "device_gateway.agent_runtime.voice_turn_started", s.ID, map[string]any{
		"client_turn_id": clientTurnID,
		"audio_epoch":    audioEpoch,
		"revision":       result.GetRevision(),
		"duration_ms":    time.Since(startedAt).Milliseconds(),
	})
	s.server.latency(s.Context, "agent_runtime", "voice_turn_started", s.ID, map[string]any{
		"client_turn_id": clientTurnID, "audio_epoch": audioEpoch, "revision": result.GetRevision(),
		"duration_ms": durationMS(time.Since(startedAt)),
	})
	revisionStartedAt := time.Now()
	evidence := transcriptEvidence(result, clientTurnID, playbackBargeInReason)
	s.annotateSemanticEOUVADSilence(evidence)
	s.annotateCachedHumanSpeechEvidence(evidence, audioEpoch, result.GetUtteranceId())
	if vadBargeInFinal && !result.GetShouldSubmit() && isRejectedQualitySemanticActivity(result) {
		evidence.Attributes[playbackVADQualityOverrideEvidenceKey] = "true"
	}
	if easyTurnV2QualityOverride {
		evidence.Attributes[easyTurnV2QualityOverrideEvidenceKey] = "true"
	}
	if recoverInterruptedCorrection {
		evidence.Attributes[interruptedUtteranceCorrectionEvidenceKey] = "true"
		// Agent must supersede any still-active execution, but Gateway has already
		// stopped device playback for this utterance. Preserve that distinction so
		// Agent does not emit a second device playback interrupt.
		evidence.Attributes[playbackBargeInEvidenceKey] = "true"
		evidence.Attributes[playbackBargeInReasonEvidenceKey] = "interrupted_utterance_correction"
	}
	if easyTurnV2StoppedPlayback {
		// Agent must supersede the run whose audio Easy-Turn already stopped.
		// Do not set playback_barge_in here: Agent would interpret that legacy
		// ASR marker as a request to emit another physical PlaybackInterrupt.
		evidence.Attributes[easyTurnV2PlaybackStoppedEvidenceKey] = "true"
	}
	if easyTurnV2CorrectionRecovery {
		evidence.Attributes[easyTurnV2CorrectionRecoveryEvidenceKey] = "true"
	}
	if easyTurnV2BargeInFinal {
		// Easy-Turn V2 is the authoritative human-speech classifier for this
		// playback-only interruption.  Bind that decision to this precise ASR
		// final so Agent can distinguish it from ordinary short/noise finals.
		// This does not alter non-playback dialogue admission.
		annotateEasyTurnV2HumanSpeechEvidence(evidence, audioEpoch, result.GetUtteranceId())
	}
	if easyTurnV2HumanSpeechGateBypassed {
		evidence.Attributes["easy_turn_v2_human_speech_gate_bypassed"] = "true"
	}
	if groupCloseBypass {
		markGroupModeCloseBypassEvidence(evidence)
	}
	// Fast Decide is an output publication gate, not a follow-up admission or
	// interruption-only gate. The first valid semantic turn after a fresh wake
	// is the sole local SPEAK exemption; all later turns run LLM/TTS preparation
	// and Fast Decide concurrently regardless of wake aliases or interruption.
	responseDecision := s.responseDecisionForCommittedTurn()
	var inputRevisionErr error
	if responseDecision != nil {
		decisionRuntime, ok := runtime.(agentbridge.ResponseDecisionVoiceSession)
		if !ok {
			inputRevisionErr = errors.New("agent runtime does not support response decision context")
		} else {
			inputRevisionErr = decisionRuntime.InputRevisionWithResponseDecision(ctx, clientTurnID, audioEpoch, result.GetRevision(), text, true, evidence, responseDecision)
		}
	} else {
		inputRevisionErr = runtime.InputRevision(ctx, clientTurnID, audioEpoch, result.GetRevision(), text, true, evidence)
	}
	if inputRevisionErr != nil {
		if followupDecision.Action == followupGateAdmit {
			s.abortFollowupAdmission("agent_input_revision_failed")
		}
		s.agentSendFailed("input_revision", inputRevisionErr)
		if easyTurnV2BargeInFinal {
			s.completeEasyTurnV2BargeIn(result, "agent_input_revision_failed")
		}
		return
	}
	if responseDecision != nil {
		s.noteResponseDecisionTurnSubmitted(responseDecision.GetConversationContextId())
	}
	s.agentStateMu.Lock()
	if s.agentTurnID == clientTurnID {
		s.agentTurnLastFinalAt = time.Now()
		s.agentTurnRuntimeGeneration = s.agentRuntimeGeneration.Load()
	}
	s.agentStateMu.Unlock()
	s.server.trace(s.Context, "device_gateway.agent_runtime.input_revision_sent", s.ID, map[string]any{
		"client_turn_id": clientTurnID,
		"audio_epoch":    audioEpoch,
		"revision":       result.GetRevision(),
		"is_final":       true,
		"duration_ms":    time.Since(revisionStartedAt).Milliseconds(),
	})
	s.server.latency(s.Context, "agent_runtime", "final_input_revision_sent", s.ID, map[string]any{
		"client_turn_id": clientTurnID, "audio_epoch": audioEpoch, "revision": result.GetRevision(),
		"text_bytes":               len(strings.TrimSpace(text)),
		"speaker_summary":          result.GetSpeakerSummary().String(),
		"speaker_identity_reason":  result.GetSpeakerIdentityReason(),
		"speaker_segment_count":    len(result.GetSpeakerIdentitySegments()),
		"playback_barge_in":        playbackBargeInReason != "" && playbackBargeInReason != "not_in_playback_window",
		"playback_barge_in_reason": playbackBargeInReason,
		"duration_ms":              durationMS(time.Since(revisionStartedAt)),
	})
	if easyTurnV2BargeInFinal {
		// The ASR final has now entered the original Agent/EOU path. The remote
		// reset runs asynchronously and gates only future V2 PCM, never this
		// request's TTFT.
		s.completeEasyTurnV2BargeIn(result, "agent_input_revision_sent")
	}
	s.archiveChatAudioSample(text, clientTurnID, result.GetWords(), result.GetSpeakerWindows())
}

// semanticEOUContinuationGap returns the configured maximum pause between two
// committed ASR finals that can still belong to one detector-held utterance.
func (s *Session) semanticEOUContinuationGap() time.Duration {
	gap := config.DefaultAgentSemanticEOUContinuationGap
	if s != nil && s.server != nil && s.server.config.AgentRuntime.SemanticEOUContinuationGap > 0 {
		gap = s.server.config.AgentRuntime.SemanticEOUContinuationGap
	}
	// Misconfiguration must not turn semantic HOLD into an unbounded root
	// state. Voice admission owns the hard ceiling used by every continuation
	// path, including rejected-quality activity refreshes.
	if gap > voiceadmission.MaxHold {
		return voiceadmission.MaxHold
	}
	return gap
}

// retainPendingSemanticTurnForRejectedQualityFinal records a real endpoint
// from the active speaker without sending rejected text to Agent. During a
// detector-confirmed HOLD, Speech Identity can correctly reject a short or
// quiet fragment after it has split an otherwise continuous utterance. That
// event still proves the user is speaking, so it refreshes only the bounded
// continuation clock. Voice-identity rejection, empty text, and all accepted
// text keep their existing paths and never use this helper.
func (s *Session) retainPendingSemanticTurnForRejectedQualityFinal(result *agentv1.ASRResult) {
	if s == nil || s.server == nil || !isRejectedQualitySemanticActivity(result) {
		return
	}
	now := time.Now()
	continuationGap := s.semanticEOUContinuationGap()
	s.agentStateMu.Lock()
	if s.agentTurnID == "" || s.agentTurnAdmitted || s.agentRunID != "" || s.groupControlTurnID != "" ||
		s.agentTurnLastFinalAt.IsZero() || now.Sub(s.agentTurnLastFinalAt) > continuationGap {
		s.agentStateMu.Unlock()
		return
	}
	clientTurnID := s.agentTurnID
	s.agentTurnLastFinalAt = now
	s.agentStateMu.Unlock()
	s.server.trace(s.Context, "device_gateway.agent_audio.semantic_pending_quality_activity", s.ID, map[string]any{
		"client_turn_id": clientTurnID,
		"revision":       result.GetRevision(),
		"gap_ms":         continuationGap.Milliseconds(),
	})
}

// refreshPendingSemanticEOUVoiceActivity forwards debounced, local VAD-backed
// speech activity to Agent while the same voice turn is being held. Unlike a
// transcript revision it carries no text, so an empty interim ASR result
// cannot corrupt the accumulated user request.
func (s *Session) refreshPendingSemanticEOUVoiceActivity(activityAt time.Time, audioEpoch int64) {
	if s == nil || s.server == nil || activityAt.IsZero() || audioEpoch <= 0 {
		return
	}
	if s.humanSpeechGateEnabled {
		now := time.Now()
		s.audioVADMu.Lock()
		observation := s.audioVADConfirmed
		age := now.Sub(observation.ObservedAt)
		fresh := observation.Connection > s.audioVADConsumedConnection ||
			(observation.Connection == s.audioVADConsumedConnection && observation.Sequence > s.audioVADConsumedSequence)
		confirmed := s.audioVADAudioEpoch == audioEpoch && observation.WindowID == s.audioVADWindowID &&
			observation.Connection > 0 && observation.IsSpeech && fresh &&
			!observation.ObservedAt.IsZero() && age >= 0 && age <= humanSpeechEvidenceMaxAge
		s.audioVADMu.Unlock()
		if !confirmed {
			return
		}
	}
	runtime, ok := s.voiceAgentSession().(agentbridge.SemanticEOUActivitySession)
	if !ok {
		return
	}
	currentRuntimeGeneration := s.agentRuntimeGeneration.Load()
	s.agentStateMu.Lock()
	if s.agentTurnID == "" || s.agentTurnAdmitted || s.agentRunID != "" || s.groupControlTurnID != "" ||
		s.agentTurnAudioEpoch != audioEpoch || s.agentTurnRuntimeGeneration != currentRuntimeGeneration ||
		s.agentTurnLastFinalAt.IsZero() || activityAt.Sub(s.agentTurnLastFinalAt) < semanticEOUVoiceActivityMinInterval {
		s.agentStateMu.Unlock()
		return
	}
	clientTurnID := s.agentTurnID
	s.agentRevision++
	revision := s.agentRevision
	// The continuation window is also an activity window: a user who is still
	// speaking must not have their held turn abandoned locally.
	s.agentTurnLastFinalAt = activityAt
	s.agentStateMu.Unlock()

	go func() {
		ctx, cancel := context.WithTimeout(s.Context, s.server.config.AgentRuntime.DialTimeout)
		defer cancel()
		if err := runtime.SemanticEOUVoiceActivity(ctx, clientTurnID, audioEpoch, revision); err != nil {
			s.server.warn(s.Context, "device_gateway.agent_runtime.semantic_eou_activity_failed", s.ID, map[string]any{
				"client_turn_id": clientTurnID, "audio_epoch": audioEpoch, "revision": revision, "error": err.Error(),
			})
			return
		}
		s.server.trace(s.Context, "device_gateway.agent_runtime.semantic_eou_activity_sent", s.ID, map[string]any{
			"client_turn_id": clientTurnID, "audio_epoch": audioEpoch, "revision": revision,
		})
	}()
}

func isRejectedQualitySemanticActivity(result *agentv1.ASRResult) bool {
	if result == nil || result.GetType() != "utterance_committed" || result.GetShouldSubmit() ||
		strings.TrimSpace(result.GetText()) == "" || result.GetQualityStatus() != "REJECTED" ||
		result.GetDecisionReason() != "transcript_quality_rejected" {
		return false
	}
	// A non-owner or otherwise rejected identity must never hold someone else's
	// pending turn open. The local ASR-only mode used by the firmware reports
	// IDENTITY_UNAVAILABLE; an already-confirmed owner is safe for the same rule.
	switch result.GetIdentity() {
	case "IDENTITY_UNAVAILABLE", "OWNER_CONFIRMED":
		return true
	default:
		return false
	}
}

// abandonPendingSemanticVoiceTurnLocked clears only an unadmitted semantic
// turn. The caller must hold agentStateMu. Returning the client turn ID gives
// the caller a safe observability fence without retaining stale state.
func (s *Session) abandonPendingSemanticVoiceTurnLocked() (string, bool) {
	if s.agentTurnID == "" || s.agentTurnAdmitted || s.agentRunID != "" || s.groupControlTurnID != "" {
		return "", false
	}
	clientTurnID := s.agentTurnID
	if !s.coordinateTurnTerminal(s.agentTurnAudioEpoch, clientTurnID, "semantic_turn_abandoned") {
		return "", false
	}
	s.agentTurnID = ""
	s.agentTurnUtteranceID = ""
	s.agentRevision = 0
	s.agentTurnAudioEpoch = 0
	s.agentTurnRuntimeGeneration = 0
	s.agentTurnLastFinalAt = time.Time{}
	s.agentTurnAdmitted = false
	s.agentTerminalRunID = ""
	return clientTurnID, true
}

// interruptedUtteranceCorrectionRecovery admits only the provider correction
// for the exact utterance whose already-admitted Run was interrupted locally.
// Matching both utterance and Run keeps an ordinary late correction from
// replaying a request that Agent has already consumed.
func (s *Session) interruptedUtteranceCorrectionRecovery(
	result *agentv1.ASRResult,
	text string,
) (string, string, bool) {
	if s == nil || result == nil || !result.GetShouldSubmit() || strings.TrimSpace(text) == "" || result.GetRevision() == 0 {
		return "", "correction_not_submittable", false
	}
	utteranceID := strings.TrimSpace(result.GetUtteranceId())
	if utteranceID == "" {
		return "", "missing_utterance_id", false
	}

	s.agentStateMu.Lock()
	defer s.agentStateMu.Unlock()
	if s.agentTurnID == "" || !s.agentTurnAdmitted || s.groupControlTurnID != "" {
		return "", "no_admitted_interrupted_turn", false
	}
	if strings.TrimSpace(s.agentTurnUtteranceID) != utteranceID {
		return "", "utterance_mismatch", false
	}
	if result.GetRevision() <= s.agentRevision {
		return "", "stale_revision", false
	}
	runID := strings.TrimSpace(s.agentRunID)
	if runID == "" || !s.isInterruptedPlaybackRunLocked(runID) {
		return "", "run_not_interrupted", false
	}
	return runID, "", true
}

// humanSpeechAcceptedPCMNearCorrectionAllowed closes the gap where a provider
// commits an early, incomplete final before Silero has accumulated stable
// speech, then emits the complete utterance as a correction. Because the early
// final never created an Agent turn, the admitted-run recovery above cannot
// apply. Recovery is allowed only while the exact PCM-near interruption latch
// is alive and the same audio epoch + utterance has a cached stable Silero
// proof; an ordinary late correction cannot satisfy those fences.
func (s *Session) humanSpeechAcceptedPCMNearCorrectionAllowed(result *agentv1.ASRResult, text string) bool {
	if s == nil || result == nil || result.GetType() != "utterance_correction" ||
		!result.GetShouldSubmit() || result.GetRevision() == 0 || strings.TrimSpace(text) == "" ||
		!strings.EqualFold(strings.TrimSpace(result.GetQualityStatus()), "ACCEPTED") ||
		!s.currentPlaybackBargeInEnabled() {
		return false
	}
	audioEpoch := s.currentAudioEpoch()
	utteranceID := strings.TrimSpace(result.GetUtteranceId())
	if audioEpoch <= 0 || utteranceID == "" {
		return false
	}
	proof, ok := s.cachedHumanSpeechProof(audioEpoch, utteranceID)
	if !ok || proof.AudioEpoch != audioEpoch || proof.UtteranceID != utteranceID ||
		!validStableHumanSpeechObservation(proof.Observation) {
		return false
	}
	now := time.Now()
	s.agentStateMu.Lock()
	defer s.agentStateMu.Unlock()
	return s.playbackPCMNearRepairPending &&
		!s.playbackPCMNearBargeInUntil.IsZero() && !now.After(s.playbackPCMNearBargeInUntil) &&
		s.playbackPCMNearAudioEpoch == audioEpoch &&
		s.playbackPCMNearUtteranceID == utteranceID
}

// continuePendingSemanticVoiceTurnWithPartial keeps a nonempty realtime ASR
// hypothesis inside an already-held semantic turn. It contributes text and
// refreshes inactivity, but is never itself an endpoint final.
func (s *Session) continuePendingSemanticVoiceTurnWithPartial(result *agentv1.ASRResult, text string) bool {
	if s == nil || s.server == nil || result == nil || strings.TrimSpace(text) == "" {
		return false
	}
	runtime := s.voiceAgentSession()
	if runtime == nil {
		return false
	}
	now := time.Now()
	currentRuntimeGeneration := s.agentRuntimeGeneration.Load()
	continuationGap := s.semanticEOUContinuationGap()
	s.agentStateMu.Lock()
	if s.agentTurnID == "" || s.agentTurnAdmitted || s.agentRunID != "" || s.groupControlTurnID != "" ||
		s.agentTurnRuntimeGeneration != currentRuntimeGeneration || s.agentTurnLastFinalAt.IsZero() ||
		now.Sub(s.agentTurnLastFinalAt) > continuationGap {
		s.agentStateMu.Unlock()
		return false
	}
	clientTurnID := s.agentTurnID
	audioEpoch := s.agentTurnAudioEpoch
	if audioEpoch <= 0 {
		s.agentStateMu.Unlock()
		return false
	}
	s.agentRevision++
	revision := s.agentRevision
	s.agentTurnLastFinalAt = now
	s.agentStateMu.Unlock()

	ctx, cancel := context.WithTimeout(s.Context, s.server.config.AgentRuntime.DialTimeout)
	defer cancel()
	evidence := transcriptEvidence(result, clientTurnID, "not_in_playback_window")
	evidence.EndOfUtterance = false
	s.annotateCachedHumanSpeechEvidence(evidence, audioEpoch, result.GetUtteranceId())
	if err := runtime.InputRevision(ctx, clientTurnID, audioEpoch, revision, text, false, evidence); err != nil {
		s.server.warn(s.Context, "device_gateway.agent_runtime.partial_continuation_failed", s.ID, map[string]any{
			"client_turn_id": clientTurnID, "error": err.Error(),
		})
		return false
	}
	s.server.trace(s.Context, "device_gateway.agent_runtime.input_revision_partial_continued", s.ID, map[string]any{
		"client_turn_id": clientTurnID, "audio_epoch": audioEpoch, "revision": revision,
		"inactivity_window_refreshed": true, "semantic_hold_ms": continuationGap.Milliseconds(),
		"activity_at_unix_ms": now.UnixMilli(),
	})
	return true
}

// continuePendingSemanticVoiceTurn keeps acoustically split ASR finals inside
// one semantic user turn. Agent withholds a Run while Turn Detector reports an
// incomplete utterance, so a later committed fragment must become a newer
// revision of that pending turn instead of being discarded. A runtime
// reconnect or a pause outside the configured continuation window establishes
// a new voice turn instead; retaining the old revision would otherwise make
// Agent reject it or merge unrelated speech.
func (s *Session) continuePendingSemanticVoiceTurn(
	runtime agentbridge.VoiceSession,
	result *agentv1.ASRResult,
	text string,
	playbackBargeInReason string,
) bool {
	if s == nil || s.server == nil || runtime == nil || result == nil ||
		strings.TrimSpace(text) == "" || playbackBargeInReason != "not_in_playback_window" ||
		groupModeControlCommand(text) {
		return false
	}

	now := time.Now()
	currentRuntimeGeneration := s.agentRuntimeGeneration.Load()
	continuationGap := s.semanticEOUContinuationGap()
	s.agentStateMu.Lock()
	if s.agentTurnID == "" || s.agentTurnAdmitted || s.agentRunID != "" || s.groupControlTurnID != "" {
		s.agentStateMu.Unlock()
		return false
	}
	if s.agentTurnRuntimeGeneration != currentRuntimeGeneration {
		turnRuntimeGeneration := s.agentTurnRuntimeGeneration
		staleTurnID, _ := s.abandonPendingSemanticVoiceTurnLocked()
		s.agentStateMu.Unlock()
		s.server.log(s.Context, "device_gateway.agent_audio.semantic_pending_abandoned", s.ID, map[string]any{
			"reason": "runtime_generation_changed", "client_turn_id": staleTurnID,
			"turn_runtime_generation": turnRuntimeGeneration, "runtime_generation": currentRuntimeGeneration,
		})
		return false
	}
	if !s.agentTurnLastFinalAt.IsZero() && now.Sub(s.agentTurnLastFinalAt) > continuationGap {
		// A provider correction for the exact utterance already sent to Agent is
		// not a new user turn. Agent may acknowledge the playback interrupt before
		// TurnAccepted, and that admission can legitimately take longer than the
		// local continuation gap. In that interval, clearing agentTurnID would make
		// the eventual TurnAccepted look stale and discard every reply from a Run
		// that Agent successfully started. Preserve the pending turn and ignore only
		// the late revision; a different utterance still retires stale state below.
		pendingUtteranceID := strings.TrimSpace(s.agentTurnUtteranceID)
		resultUtteranceID := strings.TrimSpace(result.GetUtteranceId())
		if pendingUtteranceID != "" && resultUtteranceID == pendingUtteranceID {
			clientTurnID := s.agentTurnID
			s.agentStateMu.Unlock()
			s.server.log(s.Context, "device_gateway.agent_audio.semantic_pending_late_revision_ignored", s.ID, map[string]any{
				"reason": "continuation_gap_exceeded_same_utterance", "client_turn_id": clientTurnID,
				"utterance_id": resultUtteranceID, "revision": result.GetRevision(),
				"gap_ms": continuationGap.Milliseconds(),
			})
			return false
		}
		staleTurnID, _ := s.abandonPendingSemanticVoiceTurnLocked()
		s.agentStateMu.Unlock()
		s.server.log(s.Context, "device_gateway.agent_audio.semantic_pending_abandoned", s.ID, map[string]any{
			"reason": "continuation_gap_exceeded", "client_turn_id": staleTurnID,
			"gap_ms": continuationGap.Milliseconds(),
		})
		return false
	}
	clientTurnID := s.agentTurnID
	audioEpoch := s.agentTurnAudioEpoch
	if audioEpoch <= 0 {
		audioEpoch = s.audioEpoch
		s.agentTurnAudioEpoch = audioEpoch
	}
	revision := result.GetRevision()
	if revision <= s.agentRevision {
		revision = s.agentRevision + 1
	}
	if audioEpoch <= 0 || revision == 0 {
		s.agentStateMu.Unlock()
		return false
	}
	s.agentRevision = revision
	s.agentStateMu.Unlock()

	ctx, cancel := context.WithTimeout(s.Context, s.server.config.AgentRuntime.DialTimeout)
	defer cancel()
	evidence := semanticEOUContinuationEvidence(result, clientTurnID, playbackBargeInReason)
	s.annotateSemanticEOUVADSilence(evidence)
	s.annotateCachedHumanSpeechEvidence(evidence, audioEpoch, result.GetUtteranceId())
	startedAt := time.Now()
	if err := runtime.InputRevision(ctx, clientTurnID, audioEpoch, revision, text, true, evidence); err != nil {
		s.server.warn(s.Context, "device_gateway.agent_runtime.continuation_failed", s.ID, map[string]any{
			"client_turn_id": clientTurnID, "error": err.Error(),
		})
		_ = s.recoverVoiceAgentRuntimeAfterSendError(runtime, err)
		s.agentStateMu.Lock()
		staleTurnID, _ := s.abandonPendingSemanticVoiceTurnLocked()
		s.agentStateMu.Unlock()
		s.server.log(s.Context, "device_gateway.agent_audio.semantic_pending_abandoned", s.ID, map[string]any{
			"reason": "continuation_send_failed", "client_turn_id": staleTurnID,
		})
		return false
	}
	s.agentStateMu.Lock()
	if s.agentTurnID == clientTurnID && !s.agentTurnAdmitted && s.agentRunID == "" {
		s.agentTurnLastFinalAt = now
		s.agentTurnRuntimeGeneration = s.agentRuntimeGeneration.Load()
	}
	s.agentStateMu.Unlock()
	s.server.trace(s.Context, "device_gateway.agent_runtime.input_revision_continued", s.ID, map[string]any{
		"client_turn_id": clientTurnID,
		"audio_epoch":    audioEpoch,
		"revision":       revision,
		"is_final":       true,
		"duration_ms":    time.Since(startedAt).Milliseconds(),
	})
	s.archiveChatAudioSample(text, clientTurnID, result.GetWords(), result.GetSpeakerWindows())
	return true
}

func isIgnoredSingleTheTranscript(text string) bool {
	text = strings.TrimSpace(text)
	return strings.EqualFold(text, "the") || strings.EqualFold(text, "the.")
}

// isolateLeadingStandaloneStoryCommand protects an explicit story request when
// continuous ASR appends a later room conversation to the same final result.
// A strong sentence boundary is required, so incomplete requests such as
// “讲个故事然后解释寓意” remain untouched.
func isolateLeadingStandaloneStoryCommand(text string) (string, bool) {
	text = strings.TrimSpace(text)
	for _, command := range standaloneStoryCommandPrefixes {
		if !strings.HasPrefix(text, command) {
			continue
		}
		rest := strings.TrimPrefix(text, command)
		if rest == "" {
			return text, false
		}
		runes := []rune(rest)
		if len(runes) < 2 || !isStrongSentenceBoundary(runes[0]) ||
			strings.TrimSpace(string(runes[1:])) == "" {
			return text, false
		}
		return command + "。", true
	}
	return text, false
}

func isStrongSentenceBoundary(value rune) bool {
	switch value {
	case '。', '！', '？', '!', '?', '；', ';', '\n', '\r':
		return true
	default:
		return false
	}
}

func (s *Session) observeGroupModeAnnouncementText(text, reason string) {
	switch groupModeAnnouncementKind(text) {
	case "opened":
		s.enterGroupModeDeviceState(reason)
	case "closed":
		s.exitGroupModeDeviceState(reason)
	}
}

func groupModeAnnouncementKind(text string) string {
	normalized := normalizeSpeechText(text)
	if normalized == "" {
		return ""
	}
	openPhrases := []string{
		"伴听模式已开启",
		"群聊模式已开启",
		"已开启群聊模式",
	}
	for _, phrase := range openPhrases {
		if strings.Contains(normalized, normalizeSpeechText(phrase)) {
			return "opened"
		}
	}
	closePhrases := []string{
		"伴听模式已结束",
		"群聊模式已结束",
		"群聊模式已关闭",
		"已关闭群聊模式",
	}
	for _, phrase := range closePhrases {
		if strings.Contains(normalized, normalizeSpeechText(phrase)) {
			return "closed"
		}
	}
	return ""
}

func (s *Session) shouldBypassVoiceprintForGroupModeClose(result *agentv1.ASRResult, text string) bool {
	if s == nil || result == nil || result.GetType() != "utterance_committed" ||
		result.GetShouldSubmit() || result.GetRevision() == 0 || strings.TrimSpace(text) == "" {
		return false
	}
	if !s.currentGroupModeActive() {
		return groupModeExplicitCloseControlCommand(text)
	}
	return groupModeCloseControlCommand(text)
}

func groupModeCloseControlCommand(text string) bool {
	normalized := normalizeSpeechText(text)
	if normalized == "" {
		return false
	}
	return containsNormalizedSpeechAny(normalized, "关闭", "结束", "停止", "退出", "取消", "不用记录", "别记录", "不再记录", "不用再记录") &&
		containsNormalizedSpeechAny(normalized,
			"群聊", "群聊模式", "伴听", "伴听模式", "群聊记录", "多人聊天", "多人对话",
			"聊天记录", "这段群聊", "这次群聊", "本次群聊", "当前群聊",
			"这段聊天", "这次聊天", "本次聊天", "这段对话", "本次对话", "记录")
}

func groupModeControlCommand(text string) bool {
	return groupModeCloseControlCommand(text) || groupModeOpenControlCommand(text)
}

func groupModeOpenControlCommand(text string) bool {
	normalized := normalizeSpeechText(text)
	if normalized == "" {
		return false
	}
	if containsNormalizedSpeechAny(normalized, "开启", "打开", "开始", "进入", "切换") &&
		containsNormalizedSpeechAny(normalized, "群聊", "群聊模式", "伴听", "伴听模式", "群聊记录", "多人聊天", "多人对话") {
		return true
	}
	return containsNormalizedSpeechAny(normalized,
		"记录一下我们的交谈", "记录一下我们聊天", "帮我记录这段群聊", "帮我伴听一下", "这段聊天帮我记一下")
}

func groupModeExplicitCloseControlCommand(text string) bool {
	normalized := normalizeSpeechText(text)
	if normalized == "" {
		return false
	}
	return containsNormalizedSpeechAny(normalized, "关闭", "结束", "停止", "退出", "取消") &&
		containsNormalizedSpeechAny(normalized,
			"群聊", "群聊模式", "伴听", "伴听模式", "群聊记录", "多人聊天", "多人对话")
}

func containsNormalizedSpeechAny(normalized string, values ...string) bool {
	for _, value := range values {
		if strings.Contains(normalized, normalizeSpeechText(value)) {
			return true
		}
	}
	return false
}

func markGroupModeCloseBypassEvidence(evidence *agentv1.TranscriptEvidence) {
	if evidence == nil {
		return
	}
	if evidence.Attributes == nil {
		evidence.Attributes = make(map[string]string)
	}
	evidence.Attributes["speaker_role"] = "OWNER"
	evidence.Attributes["group_close_voiceprint_bypass"] = "true"
	evidence.Attributes["voice_control_reason"] = "group_mode_close_command"
	if evidence.VoiceIdentity == nil {
		evidence.VoiceIdentity = &agentv1.VoiceIdentityEvidence{}
	}
	evidence.VoiceIdentity.Accepted = true
	if strings.TrimSpace(evidence.VoiceIdentity.ReasonCode) == "" {
		evidence.VoiceIdentity.ReasonCode = "group_mode_close_command"
	}
}

func (s *Session) enterGroupModeDeviceState(reason string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	changed := !s.groupModeActive
	s.groupModeActive = true
	s.groupModePreOpen = false
	s.mu.Unlock()
	s.disarmFollowupIdle()
	s.applyDeviceInteractionConfigAsync(normalizedConsumerInteractionConfig{
		Mode:                "full_duplex",
		FollowupIdleSeconds: groupModeDeviceFollowupIdleSeconds,
	})
	s.setDeviceStatusTextAsync(deviceGroupModeStatusText, reason)
	if s.server != nil {
		s.server.log(s.Context, "device_gateway.group_mode.device_state_opened", s.ID, map[string]any{
			"reason":  reason,
			"changed": changed,
		})
	}
	s.writeDevConsoleRuntimeEvent("group_state", map[string]any{
		"state": "OPEN", "reason": reason, "automatic_enabled": s.currentAutoCompanionModeEnabled(),
	})
}

func (s *Session) exitGroupModeDeviceState(reason string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	changed := s.groupModeActive
	s.groupModeActive = false
	s.groupModePreOpen = false
	s.activeGroupRequest = nil
	restoreConfig, hasRestoreConfig := s.currentInteractionConfigLocked()
	s.mu.Unlock()
	s.setDeviceStatusTextAsync("", reason)
	if hasRestoreConfig {
		s.applyDeviceInteractionConfigAsync(restoreConfig)
	}
	if s.server != nil {
		s.server.log(s.Context, "device_gateway.group_mode.device_state_closed", s.ID, map[string]any{
			"reason":  reason,
			"changed": changed,
		})
	}
	s.writeDevConsoleRuntimeEvent("group_state", map[string]any{
		"state": "OFF", "reason": reason, "automatic_enabled": s.currentAutoCompanionModeEnabled(),
	})
}

func (s *Session) currentInteractionConfigLocked() (normalizedConsumerInteractionConfig, bool) {
	if s == nil || !s.interactionKnown {
		return normalizedConsumerInteractionConfig{}, false
	}
	mode := normalizeConsumerInteractionMode(s.interactionMode)
	if mode == "" {
		mode = "full_duplex"
	}
	return normalizedConsumerInteractionConfig{Mode: mode, FollowupIdleSeconds: s.followupIdleSeconds}, true
}

func (s *Session) setDeviceStatusTextAsync(text, reason string) {
	text = strings.TrimSpace(text)
	if s == nil || s.server == nil || !s.mcpEnabled() {
		return
	}
	s.mu.Lock()
	if s.deviceStatusTextCurrent == text {
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()
	go func() {
		arguments := map[string]any{
			"text":     text,
			"position": "bottom",
		}
		var tool string
		var err error
		for attempt := 1; attempt <= deviceStatusTextMaxAttempts; attempt++ {
			if attempt > 1 {
				select {
				case <-time.After(deviceStatusTextRetryDelay):
				case <-s.Context.Done():
					return
				}
			}
			timeout := s.server.config.AgentRuntime.DialTimeout
			if timeout <= 0 || timeout > 2*time.Second {
				timeout = 2 * time.Second
			}
			ctx, cancel := context.WithTimeout(s.Context, timeout)
			_, tool, err = s.executeFirstAvailableMCPTool(ctx, newID("device_status_text"), deviceStatusTextToolNames, arguments)
			cancel()
			if err == nil || !errors.Is(err, ErrMCPActionInProgress) {
				break
			}
		}
		if err == nil {
			s.mu.Lock()
			s.deviceStatusTextCurrent = text
			s.mu.Unlock()
			s.server.log(s.Context, "device_gateway.device_status_text.dispatched", s.ID, map[string]any{
				"text": text, "reason": reason, "tool": tool,
			})
			return
		}
		if !isOptionalMCPConfigError(err) {
			s.server.warn(s.Context, "device_gateway.device_status_text.dispatch_failed", s.ID, map[string]any{
				"text": text, "reason": reason, "error": err.Error(),
			})
		}
	}()
}

func (s *Session) shouldNotifyASRRejection(result *agentv1.ASRResult) bool {
	return s != nil && s.param.ASRRejectionFeedback && result != nil &&
		result.GetType() == "utterance_committed" && !result.GetShouldSubmit() &&
		strings.EqualFold(result.GetQualityStatus(), "REJECTED") &&
		result.GetDecisionReason() == asrRejectionReasonTranscriptQuality
}

func transcriptEvidence(result *agentv1.ASRResult, fallbackUtteranceID string, playbackBargeInReason string) *agentv1.TranscriptEvidence {
	if result == nil {
		return nil
	}
	identityScore := result.GetVoiceprintScore()
	if identityScore <= 0 {
		identityScore = result.GetOwnerScore()
	}
	attributes := map[string]string{
		"asr_stream_id":                  strings.TrimSpace(result.GetStreamId()),
		"voiceprint_effective_threshold": fmt.Sprintf("%g", result.GetEffectiveThreshold()),
		"voiceprint_owner_score":         fmt.Sprintf("%g", result.GetOwnerScore()),
		"voiceprint_admission_mode":      result.GetIdentityEvidenceMode(),
		"transcript_quality_status":      result.GetQualityStatus(),
		"transcript_quality_reason":      result.GetQualityReason(),
	}
	if playbackBargeInReason != "" && playbackBargeInReason != "not_in_playback_window" {
		attributes[playbackBargeInEvidenceKey] = "true"
		attributes[playbackBargeInReasonEvidenceKey] = playbackBargeInReason
	}
	voiceprintBypassed := strings.EqualFold(strings.TrimSpace(result.GetIdentityEvidenceMode()), "voiceprint_bypass")
	return &agentv1.TranscriptEvidence{
		Source: "speech-identity", UtteranceId: firstNonEmpty(result.GetUtteranceId(), fallbackUtteranceID), Confidence: identityScore,
		EndOfUtterance: true, SpeakerProfileId: result.GetVoiceprintId(), Words: result.GetWords(), SpeakerWindows: result.GetSpeakerWindows(),
		SpeakerIdentitySegments: cloneSpeakerIdentitySegments(result.GetSpeakerIdentitySegments()),
		SpeakerSummary:          result.GetSpeakerSummary(), SpeakerIdentityReason: result.GetSpeakerIdentityReason(),
		// ASR-only is admitted by the Agent's narrow session-policy bypass, but
		// it must never be projected as an authenticated owner to group policy.
		VoiceIdentity: &agentv1.VoiceIdentityEvidence{VoiceIdentityId: result.GetVoiceprintId(), Similarity: identityScore, Accepted: !voiceprintBypassed, PolicyVersion: speechIdentityPolicyVersion, ReasonCode: result.GetDecisionReason()},
		Attributes:    attributes,
	}
}

func cloneSpeakerIdentitySegments(values []*agentv1.SpeakerIdentitySegment) []*agentv1.SpeakerIdentitySegment {
	result := make([]*agentv1.SpeakerIdentitySegment, 0, len(values))
	for _, value := range values {
		if value != nil {
			result = append(result, proto.Clone(value).(*agentv1.SpeakerIdentitySegment))
		}
	}
	return result
}

func annotateEasyTurnV2HumanSpeechEvidence(evidence *agentv1.TranscriptEvidence, audioEpoch int64, utteranceID string) {
	if evidence == nil || audioEpoch <= 0 {
		return
	}
	utteranceID = strings.TrimSpace(firstNonEmpty(utteranceID, evidence.GetUtteranceId()))
	if utteranceID == "" {
		return
	}
	if evidence.Attributes == nil {
		evidence.Attributes = make(map[string]string)
	}
	evidence.Attributes[humanSpeechStatusEvidenceKey] = humanSpeechAcceptedEvidenceValue
	evidence.Attributes[humanSpeechSourceEvidenceKey] = easyTurnV2HumanSpeechSourceValue
	evidence.Attributes[humanSpeechPolicyEvidenceKey] = easyTurnV2HumanSpeechPolicyValue
	evidence.Attributes[humanSpeechAudioEpochEvidenceKey] = strconv.FormatInt(audioEpoch, 10)
	evidence.Attributes[humanSpeechObservedAtEvidenceKey] = strconv.FormatInt(time.Now().UnixMilli(), 10)
	evidence.Attributes[humanSpeechUtteranceIDEvidenceKey] = utteranceID
}

// semanticEOUContinuationEvidence marks only a final that Gateway has already
// identified as a continuation of an existing unadmitted semantic turn. Agent
// uses it to preserve a short, quality-rejected fragment for merging, while
// keeping identity, echo, and new-turn validation unchanged.
func semanticEOUContinuationEvidence(result *agentv1.ASRResult, fallbackUtteranceID string, playbackBargeInReason string) *agentv1.TranscriptEvidence {
	evidence := transcriptEvidence(result, fallbackUtteranceID, playbackBargeInReason)
	if evidence == nil {
		return nil
	}
	if evidence.Attributes == nil {
		evidence.Attributes = make(map[string]string)
	}
	evidence.Attributes[semanticEOUContinuationEvidenceKey] = "true"
	return evidence
}

func (s *Session) submitGroupParticipantObservationIfNeeded(result *agentv1.ASRResult, text string) bool {
	phase, permitted := s.groupObservationPhase()
	if result == nil || !permitted || result.GetShouldSubmit() || !groupParticipantObservationEligible(result, text) {
		return false
	}
	if s.server == nil {
		return true
	}
	if reason := s.playbackParticipantObservationSuppressionReason(result, text); reason != "" {
		s.server.log(s.Context, "device_gateway.group_mode.participant_observation_suppressed", s.ID, map[string]any{
			"reason":              reason,
			"text_bytes":          len(text),
			"speech_duration_ms":  resultSpeechDuration(result).Milliseconds(),
			"voiceprint_score":    result.GetVoiceprintScore(),
			"owner_score":         result.GetOwnerScore(),
			"effective_threshold": result.GetEffectiveThreshold(),
		})
		s.writeDevConsoleRuntimeEvent("playback_asr_suppressed", map[string]any{
			"reason": reason, "text": strings.TrimSpace(text), "identity": result.GetIdentity(),
			"decision_reason": result.GetDecisionReason(), "speech_duration_ms": resultSpeechDuration(result).Milliseconds(),
		})
		return true
	}
	runtime := s.ensureVoiceAgentSession()
	if runtime == nil {
		s.server.warn(s.Context, "device_gateway.group_mode.participant_observation_skipped", s.ID, map[string]any{
			"reason": "agent_runtime_unavailable",
		})
		return true
	}
	audioEpoch := s.currentAudioEpoch()
	if audioEpoch <= 0 {
		audioEpoch = 1
	}
	observation := groupParticipantObservation(result, text, audioEpoch, phase)
	s.annotateCachedHumanSpeechEvidence(observation.Evidence, audioEpoch, result.GetUtteranceId())
	ctx, cancel := context.WithTimeout(s.Context, s.server.config.AgentRuntime.DialTimeout)
	defer cancel()
	if err := runtime.GroupObservation(ctx, observation); err != nil {
		s.agentSendFailed("group_observation", err)
		return true
	}
	preOpenChanged := false
	if phase == "PRE_OPEN" {
		preOpenChanged = s.markGroupModePreOpen()
	}
	s.server.log(s.Context, "device_gateway.group_mode.participant_observation_sent", s.ID, map[string]any{
		"observation_id":      observation.GetObservationId(),
		"phase":               phase,
		"audio_epoch":         observation.GetAudioEpoch(),
		"revision":            observation.GetRevision(),
		"text_bytes":          len(observation.GetText()),
		"voiceprint_score":    result.GetVoiceprintScore(),
		"owner_score":         result.GetOwnerScore(),
		"effective_threshold": result.GetEffectiveThreshold(),
		"decision_reason":     result.GetDecisionReason(),
	})
	s.writeDevConsoleRuntimeEvent("group_candidate", map[string]any{
		"state":               phase,
		"observation_id":      observation.GetObservationId(),
		"text":                observation.GetText(),
		"speaker":             "PARTICIPANT",
		"revision":            observation.GetRevision(),
		"voiceprint_score":    result.GetVoiceprintScore(),
		"owner_score":         result.GetOwnerScore(),
		"effective_threshold": result.GetEffectiveThreshold(),
		"decision_reason":     result.GetDecisionReason(),
		"quality_status":      result.GetQualityStatus(),
		"quality_reason":      result.GetQualityReason(),
		"automatic_enabled":   s.currentAutoCompanionModeEnabled(),
		"pre_open_changed":    preOpenChanged,
	})
	return true
}

// playbackParticipantObservationSuppressionReason rejects the common small
// non-owner ASR artifacts captured from the device speaker in full-duplex
// mode. It does not suppress an owner barge-in: this path is reached only
// after Speech Identity rejected the utterance and group observation is being
// considered. Longer participant speech remains available to the group flow.
func (s *Session) playbackParticipantObservationSuppressionReason(result *agentv1.ASRResult, text string) string {
	active, playbackText := s.playbackGuardActiveForResult(result)
	if !active {
		return ""
	}
	if transcriptEchoesPlayback(text, playbackText) {
		return "matches_playback_tts"
	}
	duration := resultSpeechDuration(result)
	chars := normalizedSpeechRuneCount(text)
	if isSingleLatinSpeechToken(text) && duration < playbackBargeInUnverifiedShortLatinMinDuration {
		return "short_latin_playback_artifact"
	}
	if chars < 3 && duration < 700*time.Millisecond {
		return "short_fragment_playback_artifact"
	}
	return ""
}

func groupParticipantObservationEligible(result *agentv1.ASRResult, text string) bool {
	if result == nil || strings.TrimSpace(text) == "" || result.GetRevision() == 0 ||
		strings.TrimSpace(result.GetVoiceprintId()) == "" {
		return false
	}
	if !strings.EqualFold(strings.TrimSpace(result.GetQualityStatus()), "ACCEPTED") {
		return false
	}
	if strings.TrimSpace(result.GetDecisionReason()) != "sentence_score_below_owner_threshold" {
		return false
	}
	threshold := result.GetEffectiveThreshold()
	score := groupParticipantOwnerScore(result)
	return threshold > 0 && !math.IsNaN(threshold) && !math.IsInf(threshold, 0) &&
		score >= 0 && !math.IsNaN(score) && !math.IsInf(score, 0) && score < threshold
}

func groupParticipantObservation(result *agentv1.ASRResult, text string, audioEpoch int64, phase string) *agentv1.GroupObservation {
	score := groupParticipantOwnerScore(result)
	threshold := result.GetEffectiveThreshold()
	qualityReason := strings.TrimSpace(result.GetQualityReason())
	if qualityReason == "" {
		qualityReason = "ACCEPTED"
	}
	attributes := map[string]string{
		"speaker_role":                   "PARTICIPANT",
		"voiceprint_effective_threshold": fmt.Sprintf("%g", threshold),
		"voiceprint_owner_score":         fmt.Sprintf("%g", result.GetOwnerScore()),
		"voiceprint_participant_score":   fmt.Sprintf("%g", result.GetParticipantScore()),
		"voiceprint_score":               fmt.Sprintf("%g", result.GetVoiceprintScore()),
		"voiceprint_admission_mode":      result.GetIdentityEvidenceMode(),
		"transcript_quality_status":      "ACCEPTED",
		"transcript_quality_reason":      qualityReason,
		"voice_decision_reason":          result.GetDecisionReason(),
		"group_observation_source":       "device_gateway",
		"group_mode_phase":               phase,
	}
	occurredUnixMS := result.GetObservedUnixMs()
	if occurredUnixMS <= 0 {
		occurredUnixMS = time.Now().UnixMilli()
	}
	observationID := groupObservationID(result)
	return &agentv1.GroupObservation{
		ObservationId:  observationID,
		AudioEpoch:     audioEpoch,
		Revision:       result.GetRevision(),
		Text:           strings.TrimSpace(text),
		SpeakerRole:    agentv1.GroupSpeakerRole_GROUP_SPEAKER_ROLE_PARTICIPANT,
		OccurredUnixMs: occurredUnixMS,
		Evidence: &agentv1.TranscriptEvidence{
			Source: "speech-identity", UtteranceId: firstNonEmpty(result.GetUtteranceId(), observationID),
			Confidence: score, EndOfUtterance: true, SpeakerProfileId: result.GetVoiceprintId(),
			Words: result.GetWords(), SpeakerWindows: result.GetSpeakerWindows(),
			VoiceIdentity: &agentv1.VoiceIdentityEvidence{
				VoiceIdentityId: result.GetVoiceprintId(), Similarity: score, Accepted: false,
				PolicyVersion: speechIdentityPolicyVersion, ReasonCode: "sentence_score_below_owner_threshold",
			},
			Attributes: attributes,
		},
	}
}

func groupParticipantOwnerScore(result *agentv1.ASRResult) float64 {
	if result == nil {
		return 0
	}
	if score := result.GetVoiceprintScore(); score > 0 {
		return score
	}
	return result.GetOwnerScore()
}

func groupObservationID(result *agentv1.ASRResult) string {
	if result == nil {
		return newID("group_observation")
	}
	base := strings.TrimSpace(firstNonEmpty(result.GetUtteranceId(), result.GetStreamId()))
	if base == "" {
		return newID("group_observation")
	}
	id := fmt.Sprintf("%s:%d", base, result.GetRevision())
	if len(id) > 240 {
		return newID("group_observation")
	}
	return id
}

func (s *Session) cancelAgentTurn(reason string) {
	s.agentStateMu.Lock()
	runID, generation := s.agentRunID, s.agentGeneration
	turnID, audioEpoch := s.agentTurnID, s.agentTurnAudioEpoch
	s.agentStateMu.Unlock()
	// Cancellation is a local logical terminal first and an asynchronous Agent
	// cleanup second. Fence pending/late TTS immediately; never wait for the
	// Runtime cancelled acknowledgement before allowing the next Turn.
	if s.coordinator != nil {
		snapshot := s.coordinatorSnapshot()
		if snapshot.TurnID == turnID && snapshot.AudioEpoch == audioEpoch &&
			snapshot.TurnState != voicecoord.WorkNone && snapshot.TurnState != voicecoord.WorkTerminal {
			s.interruptPlaybackFromDevice(reason)
		} else {
			s.coordinateTurnTerminal(audioEpoch, turnID, reason)
		}
	}
	runtime := s.voiceAgentSession()
	if runtime == nil {
		return
	}
	if runID == "" || generation == 0 {
		return
	}
	s.cancelAgentRun(runtime, runID, generation, reason)
}

func (s *Session) cancelAgentRun(runtime agentbridge.VoiceSession, runID string, generation uint64, reason string) {
	if s == nil || s.server == nil || runtime == nil || strings.TrimSpace(runID) == "" || generation == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(s.Context, s.server.config.AgentRuntime.DialTimeout)
	defer cancel()
	if err := runtime.Cancel(ctx, runID, generation, reason); err != nil {
		s.agentSendFailed("cancel", err)
		return
	}
	s.server.log(s.Context, "device_gateway.agent_runtime.cancel_sent", s.ID, map[string]any{
		"run_id": runID, "generation": generation, "reason": reason,
	})
}

func (s *Session) agentSendFailed(command string, err error) {
	s.server.warn(s.Context, "device_gateway.agent_runtime.send_failed", s.ID, map[string]any{
		"command": command, "error": err.Error(),
	})
	if command == "start_turn" || command == "input_revision" {
		s.releasePendingAgentTurnAfterRuntimeFailure("send_"+command+"_failed", err)
	}
	_ = s.writeJSON(robot.ErrorFrame("502", "agent request failed"))
}

func (s *Session) handleAgentEvent(event *agentv1.AgentRuntimeEvent) {
	if event == nil {
		return
	}
	body := event.GetBody()
	unknownBytes := len(event.ProtoReflect().GetUnknown())
	if body == nil {
		if unknownBytes > 0 {
			s.server.warn(s.Context, "device_gateway.agent_runtime.unknown_event", s.ID, map[string]any{
				"agent_seq": event.GetAgentSeq(), "event_id": event.GetEventId(),
				"run_event_seq": event.GetRunEventSeq(), "unknown_bytes": unknownBytes,
			})
		}
		return
	}
	if event.GetToolRequest() == nil {
		defer s.recordAgentRuntimeCheckpoint(event)
	}
	s.server.log(s.Context, "device_gateway.agent_runtime.event_received", s.ID, map[string]any{
		"agent_seq": event.GetAgentSeq(), "event_id": event.GetEventId(),
		"run_event_seq": event.GetRunEventSeq(), "body_type": fmt.Sprintf("%T", body),
	})
	s.recordAgentRunCheckpoint(event)
	if accepted := event.GetTurnAccepted(); accepted != nil {
		s.agentStateMu.Lock()
		if accepted.GetClientTurnId() == "" || accepted.GetClientTurnId() != s.agentTurnID {
			current := s.agentTurnID
			s.agentStateMu.Unlock()
			s.server.warn(s.Context, "device_gateway.agent_runtime.stale_turn_accepted", s.ID, map[string]any{
				"run_id": accepted.GetRunId(), "client_turn_id": accepted.GetClientTurnId(), "current_client_turn_id": current,
			})
			return
		}
		clientTurnID := s.agentTurnID
		audioEpoch := s.agentTurnAudioEpoch
		runID := strings.TrimSpace(accepted.GetRunId())
		runGeneration := uint64(0)
		if execution := accepted.GetExecution(); execution != nil {
			runGeneration = execution.GetGeneration()
		}
		if runID == "" || !s.coordinateTurnAdmitted(audioEpoch, clientTurnID) {
			s.agentStateMu.Unlock()
			s.server.warn(s.Context, "device_gateway.voice_coordinator.turn_admission_rejected", s.ID, map[string]any{
				"client_turn_id": clientTurnID, "run_id": runID, "audio_epoch": audioEpoch,
			})
			if runtime := s.voiceAgentSession(); runtime != nil && runID != "" && runGeneration > 0 {
				go s.cancelAgentRun(runtime, runID, runGeneration, "COORDINATOR_ADMISSION_REJECTED")
			}
			return
		}
		s.agentRunID = accepted.GetRunId()
		s.agentTurnAdmitted = true
		s.groupControlTurnID = ""
		if execution := accepted.GetExecution(); execution != nil {
			s.agentGeneration = execution.GetGeneration()
		}
		s.agentStateMu.Unlock()
		s.markGroupHistoryRun(accepted.GetClientTurnId(), accepted.GetRunId())
		s.server.log(s.Context, "device_gateway.agent_runtime.turn_accepted", s.ID, map[string]any{
			"run_id": accepted.GetRunId(), "turn_id": accepted.GetTurnId(), "duplicate": accepted.GetDuplicate(),
		})
		s.writeDevConsoleRuntimeEvent("turn_accepted", map[string]any{
			"client_turn_id": accepted.GetClientTurnId(), "run_id": accepted.GetRunId(),
			"turn_id": accepted.GetTurnId(), "duplicate": accepted.GetDuplicate(),
		})
		return
	}
	if state := event.GetRunState(); state != nil {
		incomingRunID := strings.TrimSpace(state.GetRunId())
		incomingGeneration := state.GetExecution().GetGeneration()
		s.agentStateMu.Lock()
		currentRunID := strings.TrimSpace(s.agentRunID)
		currentGeneration := s.agentGeneration
		stale := incomingRunID == "" || currentRunID == "" || incomingRunID != currentRunID ||
			(incomingGeneration != 0 && currentGeneration != 0 && incomingGeneration != currentGeneration)
		if !stale && incomingGeneration != 0 {
			s.agentGeneration = incomingGeneration
		}
		s.agentStateMu.Unlock()
		if stale {
			s.server.log(s.Context, "device_gateway.agent_runtime.stale_run_state_ignored", s.ID, map[string]any{
				"run_id": incomingRunID, "generation": incomingGeneration,
				"current_run_id": currentRunID, "current_generation": currentGeneration,
				"status": state.GetStatus().String(), "state_version": state.GetStateVersion(),
			})
			return
		}
		s.writeDevConsoleRuntimeEvent("run_state", map[string]any{
			"run_id": state.GetRunId(), "status": state.GetStatus().String(),
			"state_version": state.GetStateVersion(), "reason_code": state.GetReasonCode(),
		})
		return
	}
	if output := event.GetOutputDelta(); output != nil {
		s.server.log(s.Context, "device_gateway.agent_runtime.output", s.ID, map[string]any{
			"run_id": output.GetExecution().GetRunId(), "output_id": output.GetOutputId(),
			"lane": output.GetLane().String(), "delta_seq": output.GetDeltaSeq(), "text_bytes": len(output.GetText()),
		})
		s.writeDevConsoleRuntimeEvent("output_delta", map[string]any{
			"run_id": output.GetExecution().GetRunId(), "turn_id": output.GetExecution().GetTurnId(),
			"output_id": output.GetOutputId(), "lane": output.GetLane().String(),
			"delta_seq": output.GetDeltaSeq(), "text": output.GetText(), "is_final": output.GetIsFinal(),
		})
		return
	}
	if decision := event.GetQuickDecision(); decision != nil {
		s.server.log(s.Context, "device_gateway.agent_runtime.quick_decision", s.ID, map[string]any{
			"run_id": decision.GetExecution().GetRunId(), "decision": decision.GetDecision().String(),
			"wait_mode": decision.GetWaitMode().String(), "reason_code": decision.GetReasonCode(),
			"protocol_text_bytes": len(decision.GetProtocolText()),
		})
		s.writeDevConsoleRuntimeEvent("quick_decision", map[string]any{
			"run_id": decision.GetExecution().GetRunId(), "turn_id": decision.GetExecution().GetTurnId(),
			"decision": decision.GetDecision().String(), "wait_mode": decision.GetWaitMode().String(),
			"reason_code": decision.GetReasonCode(), "protocol_text": decision.GetProtocolText(),
		})
		return
	}
	if decision := event.GetResponseDecision(); decision != nil {
		s.server.log(s.Context, "device_gateway.agent_runtime.response_decision", s.ID, map[string]any{
			"client_turn_id": decision.GetClientTurnId(), "run_id": decision.GetRunId(),
			"predicted": decision.GetPredictedDisposition().String(), "applied": decision.GetAppliedDisposition().String(),
			"policy": decision.GetPolicy().String(), "mode": decision.GetMode().String(), "source": decision.GetSource(),
			"reason": decision.GetReasonCode(), "latency_ms": decision.GetDecisionLatencyMs(),
			"api_version": decision.GetDecisionApiVersion(),
		})
		s.writeDevConsoleRuntimeEvent("response_decision", map[string]any{
			"client_turn_id": decision.GetClientTurnId(), "run_id": decision.GetRunId(),
			"predicted": decision.GetPredictedDisposition().String(), "applied": decision.GetAppliedDisposition().String(),
			"policy": decision.GetPolicy().String(), "mode": decision.GetMode().String(), "source": decision.GetSource(),
			"reason": decision.GetReasonCode(), "latency_ms": decision.GetDecisionLatencyMs(),
		})
		if decision.GetPolicy() == agentv1.ResponseDecisionPolicy_RESPONSE_DECISION_TURN_ADMISSION_V2 &&
			strings.TrimSpace(decision.GetRunId()) == "" && decision.GetExecution() == nil {
			// Backward compatibility for an older Agent that completed V2 before
			// creating a Run. Current Agents emit run-bound V2 decisions so Quick,
			// Main and TTS preparation can execute in parallel with Fast Decide.
			switch decision.GetAppliedDisposition() {
			case agentv1.ResponseDisposition_RESPONSE_DISPOSITION_SILENT:
				s.settleTurnAdmissionWithoutRun(decision.GetClientTurnId(), "turn_admission_silent")
			case agentv1.ResponseDisposition_RESPONSE_DISPOSITION_SPEAK:
				// TurnAccepted follows this event. Retain the pending client Turn so
				// that only that accepted Run can claim the coordinator slot.
			default:
				s.server.warn(s.Context, "device_gateway.turn_admission.invalid_disposition", s.ID, map[string]any{
					"client_turn_id": decision.GetClientTurnId(), "applied": decision.GetAppliedDisposition().String(),
					"reason": decision.GetReasonCode(),
				})
			}
			return
		}
		if (decision.GetAppliedDisposition() == agentv1.ResponseDisposition_RESPONSE_DISPOSITION_SILENT ||
			decision.GetAppliedDisposition() == agentv1.ResponseDisposition_RESPONSE_DISPOSITION_SPEAK) &&
			!s.isCurrentAgentRun(decision.GetRunId()) {
			s.server.log(s.Context, "device_gateway.agent_runtime.response_decision_stale_ignored", s.ID, map[string]any{
				"client_turn_id": decision.GetClientTurnId(), "run_id": decision.GetRunId(),
				"applied": decision.GetAppliedDisposition().String(), "reason": decision.GetReasonCode(),
			})
			return
		}
		if decision.GetAppliedDisposition() == agentv1.ResponseDisposition_RESPONSE_DISPOSITION_SILENT {
			s.handleResponseDecisionFeedback(decision)
			s.settleFollowupRunWithoutPlayback(decision.GetRunId(), "response_silent")
		}
		return
	}
	if tts := event.GetTtsText(); tts != nil {
		s.preemptDeviceResponseFeedback("new_tts")
		runID := tts.GetExecution().GetRunId()
		current := s.isCurrentAgentRun(runID)
		controlRun := isGroupModeAnnouncementRun(runID)
		releasedPendingTurn := s.releasePendingVoiceTurnForGroupAnnouncement(runID)
		accepted := current || controlRun
		s.server.log(s.Context, "device_gateway.agent_tts.plan", s.ID, map[string]any{
			"run_id": runID, "output_id": tts.GetOutputId(),
			"delivery_id": tts.GetDeliveryId(), "sentence_seq": tts.GetSentenceSeq(),
			"lane": tts.GetLane().String(), "text_bytes": len(tts.GetText()), "current_run": current,
			"control_run": controlRun, "accepted": accepted, "pending_turn_released": releasedPendingTurn,
			"playback_generation": tts.GetPlaybackGeneration(),
		})
		if accepted {
			s.observeGroupModeAnnouncementText(tts.GetText(), "agent_tts_plan")
			s.recordAgentTTSPlan(tts)
			s.writeDevConsoleRuntimeEvent("agent_reply", map[string]any{
				"run_id": tts.GetExecution().GetRunId(), "output_id": tts.GetOutputId(),
				"delivery_id": tts.GetDeliveryId(), "sentence_seq": tts.GetSentenceSeq(),
				"lane": tts.GetLane().String(), "text": tts.GetText(),
			})
		}
		return
	}
	if interrupt := event.GetPlaybackInterrupt(); interrupt != nil {
		s.handlePlaybackInterrupt(interrupt)
		return
	}
	if cue := event.GetPlaybackCue(); cue != nil {
		s.handlePlaybackCue(cue)
		return
	}
	if cue := event.GetGroupCueDecision(); cue != nil {
		if groupCueHidesChatHistory(cue) {
			s.markGroupHistoryClientTurn(cue.GetClientTurnId())
		}
		releasedPendingTurn := s.releasePendingVoiceTurnForGroupCue(cue)
		s.server.log(s.Context, "device_gateway.agent_runtime.group_cue", s.ID, map[string]any{
			"client_turn_id": cue.GetClientTurnId(), "utterance_id": cue.GetUtteranceId(),
			"group_state": cue.GetGroupState(), "speaker": cue.GetSpeaker(), "action": cue.GetAction(),
			"reason_code": cue.GetReasonCode(), "matched_wake_word": cue.GetMatchedWakeWord(),
			"start_normal_run": cue.GetStartNormalRun(), "pending_turn_released": releasedPendingTurn,
			"request_id": cue.GetRequestId(), "request_status": cue.GetRequestStatus(),
			"request_expires_unix_ms": cue.GetRequestExpiresUnixMs(),
		})
		s.writeDevConsoleRuntimeEvent("group_cue", map[string]any{
			"event_id": event.GetEventId(), "emitted_unix_ms": event.GetEmittedUnixMs(),
			"client_turn_id": cue.GetClientTurnId(), "utterance_id": cue.GetUtteranceId(),
			"group_state": cue.GetGroupState(), "speaker": cue.GetSpeaker(), "action": cue.GetAction(),
			"reason_code": cue.GetReasonCode(), "matched_wake_word": cue.GetMatchedWakeWord(),
			"start_normal_run": cue.GetStartNormalRun(), "wake_words": cue.GetWakeWords(), "text": cue.GetText(),
			"request_id": cue.GetRequestId(), "request_reason": cue.GetRequestReason(),
			"request_expires_unix_ms": cue.GetRequestExpiresUnixMs(), "request_status": cue.GetRequestStatus(),
		})
		return
	}
	if request := event.GetToolRequest(); request != nil {
		arguments := map[string]any{}
		if request.GetArguments() != nil {
			arguments = request.GetArguments().AsMap()
		}
		execution := request.GetExecution()
		s.server.log(s.Context, "device_gateway.agent_runtime.tool_request", s.ID, map[string]any{
			"run_id": execution.GetRunId(), "turn_id": execution.GetTurnId(),
			"execution_id": execution.GetExecutionId(), "generation": execution.GetGeneration(),
			"action_id": request.GetActionId(), "call_id": request.GetCallId(),
			"tool_name": request.GetToolName(), "device_action": strings.TrimSpace(robot.StringFromAny(arguments["action"])),
			"execution_domain":  request.GetExecutionDomain().String(),
			"approval_required": request.GetApprovalRequired(),
		})
		s.writeDevConsoleRuntimeEvent("tool_request", map[string]any{
			"run_id": execution.GetRunId(), "turn_id": execution.GetTurnId(),
			"action_id": request.GetActionId(), "call_id": request.GetCallId(),
			"tool_name": request.GetToolName(), "arguments": arguments,
			"execution_domain":  request.GetExecutionDomain().String(),
			"approval_required": request.GetApprovalRequired(),
		})
		return
	}
	if action := event.GetActionState(); action != nil {
		s.server.log(s.Context, "device_gateway.agent_runtime.action_state", s.ID, map[string]any{
			"run_id": action.GetExecution().GetRunId(), "action_id": action.GetActionId(),
			"status": action.GetStatus().String(), "sequence": action.GetSequence(),
		})
		s.writeDevConsoleRuntimeEvent("action_state", map[string]any{
			"run_id": action.GetExecution().GetRunId(), "turn_id": action.GetExecution().GetTurnId(),
			"action_id": action.GetActionId(), "status": action.GetStatus().String(),
			"sequence": action.GetSequence(),
		})
		return
	}
	if child := event.GetChildRun(); child != nil {
		s.server.log(s.Context, "device_gateway.agent_runtime.child_run", s.ID, map[string]any{
			"parent_run_id": child.GetParentRunId(), "child_run_id": child.GetChildRunId(),
			"status": child.GetStatus().String(), "child_index": child.GetChildIndex(),
		})
		return
	}
	if intent := event.GetBodyIntent(); intent != nil {
		s.handleAgentBodyIntent(intent)
		return
	}
	if terminal := event.GetTerminal(); terminal != nil {
		terminalRunID := strings.TrimSpace(terminal.GetRunId())
		s.agentStateMu.Lock()
		current := terminalRunID != "" && strings.TrimSpace(s.agentRunID) == terminalRunID
		clientTurnID := s.agentTurnID
		audioEpoch := s.agentTurnAudioEpoch
		if current {
			s.agentTerminalRunID = terminalRunID
		}
		s.agentStateMu.Unlock()
		if current {
			// Agent work is terminal now. Do not defer the Turn transition behind
			// TTS synthesis/egress; only the Response drain remains pending.
			if !s.coordinateTurnTerminal(audioEpoch, clientTurnID, terminal.GetStatus().String()) {
				s.server.warn(s.Context, "device_gateway.voice_coordinator.turn_terminal_rejected", s.ID, map[string]any{
					"client_turn_id": clientTurnID, "run_id": terminalRunID,
					"audio_epoch": audioEpoch, "status": terminal.GetStatus().String(),
				})
			}
			s.writeDevConsoleRuntimeEvent("terminal", map[string]any{
				"run_id": terminal.GetRunId(), "turn_id": terminal.GetTurnId(), "status": terminal.GetStatus().String(),
			})
			s.closeLiveTTSStream(terminal.GetRunId())
			s.enqueueOrDeferAgentTerminal(terminal)
		}
		return
	}
	if runtimeError := event.GetError(); runtimeError != nil {
		idempotencyKey := strings.TrimSpace(event.GetContext().GetIdempotencyKey())
		s.server.warn(s.Context, "device_gateway.agent_runtime.error", s.ID, map[string]any{
			"error_code": runtimeError.GetCode().String(), "reason_code": runtimeError.GetReasonCode(),
			"idempotency_key": idempotencyKey,
		})
		s.writeDevConsoleRuntimeEvent("agent_error", map[string]any{
			"error_code": runtimeError.GetCode().String(), "reason_code": runtimeError.GetReasonCode(),
			"idempotency_key": idempotencyKey,
		})
		if strings.HasPrefix(idempotencyKey, "playback:") {
			// Playback validation belongs to one delivery command. The shared Run
			// stream remains healthy and the device must not receive a generic 502.
			return
		}
		if strings.HasPrefix(idempotencyKey, "resume:") {
			if runtimeError.GetCode() == agentv1.ErrorCode_ERROR_NOT_FOUND ||
				runtimeError.GetCode() == agentv1.ErrorCode_ERROR_STALE_REVISION ||
				runtimeError.GetCode() == agentv1.ErrorCode_ERROR_CONFLICT {
				runID := strings.TrimSpace(event.GetContext().GetRunId())
				s.agentStateMu.Lock()
				generation := s.agentGeneration
				s.agentStateMu.Unlock()
				s.retireAgentRunProjection(runID, generation, "resume_error_"+strings.ToLower(runtimeError.GetReasonCode()))
			}
			return
		}
		_ = s.writeJSON(robot.ErrorFrame("502", "agent runtime error"))
		return
	}
	if resumed := event.GetResumeAcknowledged(); resumed != nil {
		s.server.log(s.Context, "device_gateway.agent_runtime.resume_acknowledged", s.ID, map[string]any{
			"run_id": resumed.GetRunId(), "generation": resumed.GetGeneration(), "checkpoint_id": resumed.GetCheckpointId(),
		})
		s.writeDevConsoleRuntimeEvent("run_resumed", map[string]any{
			"run_id": resumed.GetRunId(), "generation": resumed.GetGeneration(), "checkpoint_id": resumed.GetCheckpointId(),
		})
	}
}

func (s *Session) recordAgentRuntimeCheckpoint(event *agentv1.AgentRuntimeEvent) {
	if s == nil || event == nil || event.GetRunEventSeq() == 0 || event.GetToolRequest() != nil {
		return
	}
	runID := strings.TrimSpace(event.GetContext().GetRunId())
	eventID := strings.TrimSpace(event.GetEventId())
	if runID == "" || eventID == "" {
		return
	}
	s.agentStateMu.Lock()
	if strings.TrimSpace(s.agentRunID) == runID {
		s.agentCheckpointRunID = runID
		s.agentCheckpointEventID = eventID
	}
	s.agentStateMu.Unlock()
}

func groupCueHidesChatHistory(cue *agentv1.GroupCueDecision) bool {
	return cue != nil && !cue.GetStartNormalRun()
}

func (s *Session) handlePlaybackCue(cue *agentv1.PlaybackCue) {
	if cue == nil {
		return
	}
	switch cue.GetKind() {
	case agentv1.PlaybackCueKind_PLAYBACK_CUE_GROUP_MODE_OPENED:
		s.enterGroupModeDeviceState("agent_playback_cue_opened")
	case agentv1.PlaybackCueKind_PLAYBACK_CUE_GROUP_MODE_CLOSED:
		s.exitGroupModeDeviceState("agent_playback_cue_closed")
	default:
		if s != nil && s.server != nil {
			s.server.trace(s.Context, "device_gateway.playback_cue.ignored", s.ID, map[string]any{
				"kind":        cue.GetKind().String(),
				"reason_code": cue.GetReasonCode(),
			})
		}
	}
}

func (s *Session) isCurrentAgentRun(runID string) bool {
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return false
	}
	return runID == s.currentAgentRunID()
}

func (s *Session) currentAgentRunID() string {
	s.agentStateMu.Lock()
	defer s.agentStateMu.Unlock()
	return strings.TrimSpace(s.agentRunID)
}

func isGroupModeAnnouncementRun(runID string) bool {
	return strings.HasPrefix(strings.TrimSpace(runID), groupModeAnnouncementRunPrefix)
}

func (s *Session) enqueueAgentDelivery(delivery agentDelivery) {
	select {
	case s.agentQueue <- delivery:
	case <-s.Context.Done():
	}
}

func (s *Session) enqueueOrDeferAgentTerminal(terminal *agentv1.RunTerminal) {
	if terminal == nil {
		return
	}
	runID := strings.TrimSpace(terminal.GetRunId())
	s.agentStateMu.Lock()
	if s.hasPendingTTSForRunLocked(runID) {
		s.deferredAgentTerminal = terminal
		s.agentStateMu.Unlock()
		s.server.log(s.Context, "device_gateway.agent_runtime.terminal_deferred_for_tts", s.ID, map[string]any{
			"run_id": runID, "turn_id": terminal.GetTurnId(), "status": terminal.GetStatus().String(),
		})
		return
	}
	s.agentStateMu.Unlock()
	s.enqueueAgentDelivery(agentDelivery{terminal: terminal})
}

func (s *Session) recordAgentTTSPlan(tts *agentv1.TtsText) {
	if tts == nil || strings.TrimSpace(tts.GetDeliveryId()) == "" {
		return
	}
	finalMarker := strings.TrimSpace(tts.GetText()) == "" && tts.GetFinalSentence()
	if strings.TrimSpace(tts.GetText()) == "" && !finalMarker {
		return
	}
	deliveryID := tts.GetDeliveryId()
	runID := strings.TrimSpace(tts.GetExecution().GetRunId())
	s.agentStateMu.Lock()
	owner := s.coordinatorSnapshot()
	if owner.ExternalOwnerID != "" && owner.ExternalRunID != runID {
		s.agentStateMu.Unlock()
		return
	}
	if reason := s.outputFailureReasonLocked(runID, deliveryID); reason != "" {
		s.rememberOutputFailedDeliveryLocked(deliveryID, reason)
		if pending := s.pendingTTS[deliveryID]; pending != nil {
			pending.cancelled = true
			delete(s.pendingTTS, deliveryID)
		}
		s.agentStateMu.Unlock()
		s.server.log(s.Context, "device_gateway.agent_tts.output_failed_run_plan_dropped", s.ID, map[string]any{
			"run_id": runID, "delivery_id": deliveryID, "reason": reason,
			"playback_generation": tts.GetPlaybackGeneration(),
		})
		s.sendAgentPlayback(tts, agentv1.PlaybackState_PLAYBACK_CANCELLED, "OUTPUT_FAILED_TO_SEND")
		return
	}
	if s.stalePlaybackAudioEpochLocked(tts.GetExecution().GetRunId(), tts.GetAudioEpoch()) {
		s.agentStateMu.Unlock()
		s.server.log(s.Context, "device_gateway.agent_tts.stale_audio_epoch_plan_dropped", s.ID, map[string]any{
			"run_id": runID, "delivery_id": deliveryID,
			"tts_audio_epoch": tts.GetAudioEpoch(), "current_audio_epoch": s.currentAudioEpoch(),
		})
		s.sendAgentPlayback(tts, agentv1.PlaybackState_PLAYBACK_CANCELLED, "STALE_AUDIO_EPOCH")
		return
	}
	if s.isInterruptedPlaybackRunLocked(runID) {
		s.agentStateMu.Unlock()
		s.server.log(s.Context, "device_gateway.agent_tts.interrupted_run_plan_dropped", s.ID, map[string]any{
			"run_id": runID, "delivery_id": deliveryID,
			"playback_generation": tts.GetPlaybackGeneration(),
		})
		return
	}
	if s.isStalePlaybackGenerationLocked(tts.GetPlaybackGeneration()) {
		s.agentStateMu.Unlock()
		s.server.log(s.Context, "device_gateway.agent_tts.stale_plan_dropped", s.ID, map[string]any{
			"run_id": runID, "delivery_id": deliveryID,
			"playback_generation": tts.GetPlaybackGeneration(),
		})
		return
	}
	if generation := tts.GetPlaybackGeneration(); generation > s.playbackGenerationSeen {
		s.playbackGenerationSeen = generation
	}
	var delivery *agentDelivery
	var streamStart *pendingTTSStreamStart
	var pcmWrite *pendingPCMStreamWrite
	var pcmEnd *pendingPCMStreamEnd
	if finalMarker {
		if pending := s.pendingTTS[deliveryID]; pending != nil {
			pending.finalMarker = true
			if pending.plan != nil {
				merged := proto.Clone(pending.plan).(*agentv1.TtsText)
				merged.FinalSentence = true
				pending.plan = merged
			}
			s.agentStateMu.Unlock()
			s.server.log(s.Context, "device_gateway.agent_tts.final_marker_merged", s.ID, map[string]any{
				"run_id": runID, "delivery_id": deliveryID,
				"playback_generation": tts.GetPlaybackGeneration(),
			})
			return
		}
		s.agentStateMu.Unlock()
		s.server.log(s.Context, "device_gateway.agent_tts.final_marker_queued", s.ID, map[string]any{
			"run_id": runID, "delivery_id": deliveryID,
			"playback_generation": tts.GetPlaybackGeneration(),
		})
		s.enqueueAgentDelivery(agentDelivery{tts: tts, finalMarker: true})
		return
	}
	if _, delivered := s.deliveredTTS[deliveryID]; !delivered {
		pending := s.pendingTTS[deliveryID]
		if pending == nil {
			pending = &pendingTTSAudio{}
			s.pendingTTS[deliveryID] = pending
		}
		if pending.finalMarker {
			merged := proto.Clone(tts).(*agentv1.TtsText)
			merged.FinalSentence = true
			pending.plan = merged
		} else {
			pending.plan = tts
		}
		if s.useWebSocketPCMStream() {
			pcmWrite = s.preparePendingPCMStreamWriteLocked(pending)
			if pending.terminal != nil {
				pcmEnd, delivery = s.completePendingPCMStreamLocked(deliveryID, pending)
			}
		} else if s.useSingleURLTTSStream() {
			streamStart = s.startPendingTTSStreamLocked(pending)
		} else {
			delivery = s.completedTTSAudioLocked(deliveryID, pending)
		}
		delivery = s.attachDeferredAgentTerminalIfReadyLocked(pendingTTSRunID(pending), delivery)
	}
	s.agentStateMu.Unlock()
	if streamStart != nil {
		s.deliverPendingTTSStream(streamStart)
	}
	s.enqueuePCMStreamEgressJob(pcmStreamEgressJob{
		write: pcmWrite, end: pcmEnd, delivery: delivery,
	})
}
