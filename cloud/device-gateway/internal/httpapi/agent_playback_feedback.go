package httpapi

import (
	"context"
	"strings"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
	"device-gateway/internal/robot"
	"google.golang.org/protobuf/proto"
)

const (
	agentPlaybackLedgerCapacity = 256
	agentPlaybackTerminalRetain = 2 * time.Minute
)

type agentPlaybackDelivery struct {
	tts                *agentv1.TtsText
	state              agentv1.PlaybackState
	seq                uint64
	terminal           bool
	terminalAt         time.Time
	originMediaEpoch   uint64
	playbackGeneration uint64
	outbox             []*agentv1.Playback
	outboxAcked        int
	sending            bool
	recoveryRejected   string
}

func (s *Session) playbackFeedbackEnabled() bool {
	return s != nil && s.param.PlaybackFeedback
}

func (s *Session) handleRobotPlayback(action robot.AIUIAction) {
	receivedAt := time.Now()
	if s.handleExternalSpeechFeedback(action) {
		return
	}
	if !s.playbackFeedbackEnabled() {
		s.server.warn(s.Context, "device_gateway.playback_feedback.rejected", s.ID, map[string]any{
			"reason": "capability_not_advertised",
		})
		return
	}
	deliveryID := strings.TrimSpace(action.DeliveryID)
	state := strings.ToLower(strings.TrimSpace(action.State))
	if deliveryID == "" || state == "" {
		s.server.warn(s.Context, "device_gateway.playback_feedback.rejected", s.ID, map[string]any{
			"reason": "missing_delivery_or_state",
		})
		return
	}
	// Enrollment prompt feedback bypasses the normal Agent playback ledger, so
	// apply the control-session fence before either delivery path is selected.
	// Otherwise a late callback from a replaced control socket could release a
	// new enrollment capture that merely happens to reuse the delivery ID.
	if action.ControlSessionID != "" && strings.TrimSpace(action.ControlSessionID) != s.ID {
		s.server.warn(s.Context, "device_gateway.playback_feedback.rejected", s.ID, map[string]any{
			"delivery_id": deliveryID, "reason": "control_session_mismatch",
		})
		return
	}
	if s.handleOwnerAudioEnrollmentPlayback(deliveryID, state, action.ReasonCode) {
		s.server.log(s.Context, "device_gateway.owner_audio.playback_feedback", s.ID, map[string]any{
			"delivery_id": deliveryID, "state": state, "reason_code": strings.TrimSpace(action.ReasonCode),
		})
		return
	}
	if s.handleApplicationAnnouncementPlayback(deliveryID, state, action.ReasonCode) {
		s.server.log(s.Context, "device_gateway.application_announcement.playback_feedback", s.ID, map[string]any{
			"delivery_id": deliveryID, "state": state, "reason_code": strings.TrimSpace(action.ReasonCode),
		})
		return
	}

	s.agentStateMu.Lock()
	tracked := s.agentPlayback[deliveryID]
	var tts *agentv1.TtsText
	var originMediaEpoch uint64
	if tracked != nil {
		tts = tracked.tts
		originMediaEpoch = tracked.originMediaEpoch
	}
	if tts == nil && s.activePCMStream != nil &&
		s.activePCMStream.deliveryID == deliveryID {
		tts = s.activePCMStream.tts
	}
	s.agentStateMu.Unlock()
	if tts == nil {
		s.server.warn(s.Context, "device_gateway.playback_feedback.rejected", s.ID, map[string]any{
			"delivery_id": deliveryID, "reason": "unknown_delivery",
		})
		return
	}
	if action.MediaEpoch > 0 && originMediaEpoch > 0 && action.MediaEpoch != originMediaEpoch {
		s.server.warn(s.Context, "device_gateway.playback_feedback.rejected", s.ID, map[string]any{
			"delivery_id": deliveryID, "reason": "stale_delivery_media_epoch",
			"media_epoch": action.MediaEpoch, "expected_media_epoch": originMediaEpoch,
		})
		return
	}
	if action.PlaybackGeneration > 0 && action.PlaybackGeneration != tts.GetPlaybackGeneration() {
		s.server.warn(s.Context, "device_gateway.playback_feedback.rejected", s.ID, map[string]any{
			"delivery_id": deliveryID, "reason": "stale_playback_generation",
			"playback_generation":          action.PlaybackGeneration,
			"expected_playback_generation": tts.GetPlaybackGeneration(),
		})
		return
	}
	occurredAt := receivedAt
	if action.OccurredUnixMS > 0 {
		occurredAt = time.UnixMilli(action.OccurredUnixMS)
	}
	if state == "failed" {
		s.logDevicePlaybackFailure(action, tts, originMediaEpoch, receivedAt)
	}
	effectiveReason := strings.TrimSpace(action.ReasonCode)
	switch state {
	case "started":
		s.alignPCMStreamPlaybackWindowAtDeviceStart(deliveryID)
		s.refreshFollowupWindowForAudio(occurredAt, "downlink_playback_started")
		s.advanceRobotPlayback(tts, agentv1.PlaybackState_PLAYBACK_SENTENCE_STARTED, "", occurredAt, false)
	case "completed":
		s.refreshFollowupWindowForAudio(occurredAt, "downlink_playback_completed")
		s.advanceRobotPlayback(tts, agentv1.PlaybackState_PLAYBACK_COMPLETED, "", occurredAt, false)
	case "cancelled":
		reason := firstNonEmpty(action.ReasonCode, "ROBOT_PLAYBACK_CANCELLED")
		effectiveReason = reason
		s.sendAgentPlaybackTelemetryAt(tts, agentv1.PlaybackState_PLAYBACK_CANCELLED, reason, occurredAt)
	case "failed":
		reason := firstNonEmpty(action.ReasonCode, "ROBOT_PLAYBACK_FAILED")
		effectiveReason = reason
		s.sendAgentPlaybackTelemetryAt(tts, agentv1.PlaybackState_PLAYBACK_FAILED, reason, occurredAt)
	default:
		s.server.warn(s.Context, "device_gateway.playback_feedback.rejected", s.ID, map[string]any{
			"delivery_id": deliveryID, "state": state, "reason": "unsupported_state",
		})
		return
	}
	s.recordPhase6PlaybackTerminal(action, tts, occurredAt)
	s.server.log(s.Context, "device_gateway.playback_feedback.accepted", s.ID, map[string]any{
		"delivery_id": deliveryID, "state": state, "transport": action.Transport,
		"reason_code": effectiveReason, "device_reason_code": strings.TrimSpace(action.ReasonCode),
		"device_reason_reported": strings.TrimSpace(action.ReasonCode) != "",
		"device_error_code":      strings.TrimSpace(action.ErrorCode), "device_error_message": strings.TrimSpace(action.ErrorMessage),
		"media_epoch": action.MediaEpoch, "playback_generation": action.PlaybackGeneration,
		"buffered_ms": action.BufferedMS, "consumed_seq": action.ConsumedSeq,
		"consumed_bytes_total": action.ConsumedBytesTotal, "occurred_unix_ms": action.OccurredUnixMS,
	})
}

// Failure feedback can be delivered after another sentence has started. Keep
// its delivery identity and device timestamp at the normal deployed log level;
// the receive-time snapshots below must never be mistaken for failure-time
// occupancy or used to grant/cancel an Output.
func (s *Session) logDevicePlaybackFailure(action robot.AIUIAction, tts *agentv1.TtsText, originMediaEpoch uint64, receivedAt time.Time) {
	fields := ttsTextLatencyFields(tts, map[string]any{
		"reason_code":                      firstNonEmpty(action.ReasonCode, "ROBOT_PLAYBACK_FAILED"),
		"feedback_transport":               action.Transport,
		"device_reported_occurred_unix_ms": action.OccurredUnixMS,
		"gateway_received_unix_ms":         receivedAt.UnixMilli(),
		"device_reported_media_epoch":      action.MediaEpoch,
		"delivery_origin_media_epoch":      originMediaEpoch,
		"snapshot_semantics":               "gateway_receive_time_only",
	})
	s.agentStateMu.Lock()
	if active := s.activePCMStream; active != nil {
		fields["receive_snapshot_active_delivery_id"] = active.deliveryID
		fields["receive_snapshot_active_stream_id"] = active.streamID
		fields["receive_snapshot_active_cancelling"] = active.cancelling
		fields["receive_snapshot_pcm_queued_ahead_ms"] = durationMS(active.pacing.rebased(time.Now()).queuedAhead)
		fields["receive_snapshot_sent_frame_seq"] = active.nextChunkSeq
	}
	s.agentStateMu.Unlock()
	s.mediaMu.RLock()
	fields["receive_snapshot_media_epoch"] = s.mediaEpoch
	fields["receive_snapshot_window_update_seq"] = s.mediaWindowUpdateSeq
	fields["receive_snapshot_available_window_bytes"] = s.mediaWindowAvailable
	fields["receive_snapshot_consumed_bytes_total"] = s.mediaWindowConsumedBytes
	s.mediaMu.RUnlock()
	s.server.warn(s.Context, "device_gateway.playback_feedback.failed", s.ID, fields)
}

// alignPCMStreamPlaybackWindowAtDeviceStart moves the local playback window
// from "all PCM has been uploaded" to the instant the device says its player
// has actually started. The device may buffer an entire direct-PCM stream
// before beginning playback; without this alignment an interruption spoken
// during that buffered audio is incorrectly treated as out of playback.
func (s *Session) alignPCMStreamPlaybackWindowAtDeviceStart(deliveryID string) {
	if s == nil {
		return
	}
	now := time.Now()
	var duration time.Duration
	s.agentStateMu.Lock()
	active := s.activePCMStream
	if active == nil || active.cancelling || active.deliveryID != strings.TrimSpace(deliveryID) {
		s.agentStateMu.Unlock()
		return
	}
	if active.playbackStartedAt.IsZero() {
		active.playbackStartedAt = now
	}
	duration = active.playbackDuration
	if duration <= 0 {
		// A malformed or very early feedback event must still leave a small,
		// safe interruption window instead of making the player impossible to
		// stop. Subsequent PCM chunks will replace it with their exact duration.
		duration = 2 * time.Second
	}
	newPlayback := s.playbackSuppressUntil.IsZero() || !now.Before(s.playbackSuppressUntil)
	if newPlayback {
		s.playbackEarlySilenced = false
	}
	// Device playback feedback is delivery-scoped, while Easy-Turn is scoped
	// to the whole Agent Run. Preserve its window across sentence gaps.
	s.ensureEasyTurnV2PlaybackWindowLocked()
	s.ensurePlaybackBargeInWindowLocked()
	s.playbackSuppressFrom = now
	s.playbackSuppressUntil = now.Add(duration + ttsPlaybackDispatchGuard)
	s.agentStateMu.Unlock()
	s.server.log(s.Context, "device_gateway.playback.window_aligned_to_device_start", s.ID, map[string]any{
		"delivery_id":    deliveryID,
		"duration_ms":    duration.Milliseconds(),
		"telemetry_only": true,
	})
}

func (s *Session) advanceRobotPlayback(
	tts *agentv1.TtsText,
	target agentv1.PlaybackState,
	reason string,
	occurredAt time.Time,
	affectsFollowup bool,
) bool {
	if tts == nil {
		return false
	}
	for {
		s.agentStateMu.Lock()
		tracked := s.agentPlayback[strings.TrimSpace(tts.GetDeliveryId())]
		current := agentv1.PlaybackState_PLAYBACK_STATE_UNSPECIFIED
		terminal := false
		if tracked != nil {
			current = tracked.state
			terminal = tracked.terminal
		}
		s.agentStateMu.Unlock()
		if terminal || current == target {
			return false
		}

		var next agentv1.PlaybackState
		switch current {
		case agentv1.PlaybackState_PLAYBACK_ACCEPTED:
			next = agentv1.PlaybackState_PLAYBACK_STARTED
		case agentv1.PlaybackState_PLAYBACK_STARTED:
			next = agentv1.PlaybackState_PLAYBACK_SENTENCE_STARTED
		case agentv1.PlaybackState_PLAYBACK_SENTENCE_STARTED:
			next = agentv1.PlaybackState_PLAYBACK_SENTENCE_COMPLETED
		case agentv1.PlaybackState_PLAYBACK_SENTENCE_COMPLETED:
			next = agentv1.PlaybackState_PLAYBACK_COMPLETED
		default:
			return false
		}
		if !s.sendAgentPlaybackAtWithFollowup(tts, next, reason, occurredAt, affectsFollowup) {
			return false
		}
		if next == target {
			return true
		}
	}
}

// Legacy firmware does not report playback completion. Estimate it from the
// exact PCM duration so Agent can release a protected opening without waiting
// for its coarse timeout. Real device feedback always remains authoritative.
func (s *Session) scheduleEstimatedPlaybackCompletion(tts *agentv1.TtsText, delay time.Duration) {
	s.schedulePlaybackCompletionEstimate(tts, delay, false)
}

// Some protocol adapters can determine when playback drains even though the
// generic interaction parameters advertise playback feedback. Use this only
// when the adapter itself cannot provide a delivery-scoped completion event.
func (s *Session) forceEstimatedPlaybackCompletion(tts *agentv1.TtsText, delay time.Duration) {
	s.schedulePlaybackCompletionEstimate(tts, delay, true)
}

func (s *Session) schedulePlaybackCompletionEstimate(tts *agentv1.TtsText, delay time.Duration, force bool) {
	if tts != nil && isExternalSpeechRun(tts.GetExecution().GetRunId()) {
		return
	}
	if s == nil || (!force && s.playbackFeedbackEnabled()) || tts == nil || delay <= 0 {
		return
	}
	deliveryID := strings.TrimSpace(tts.GetDeliveryId())
	if deliveryID == "" {
		return
	}
	s.expectFollowupLocalDrain(tts)
	var sessionDone <-chan struct{}
	if s.Context != nil {
		sessionDone = s.Context.Done()
	}
	go func() {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-timer.C:
			occurredAt := time.Now()
			advanced := s.advanceRobotPlayback(tts, agentv1.PlaybackState_PLAYBACK_COMPLETED, "", occurredAt, false)
			// Local EOS plus the bounded drain estimate is the follow-up
			// authority. A device callback may already have made the telemetry
			// ledger terminal, but it must not suppress this local convergence.
			s.completeFollowupLocalDrain(tts, occurredAt)
			if !advanced {
				return
			}
			s.server.log(s.Context, "device_gateway.playback_feedback.estimated_completed", s.ID, map[string]any{
				"delivery_id": deliveryID,
				"delay_ms":    delay.Milliseconds(),
			})
			s.server.latency(s.Context, "playback", "tts_estimated_playback_completed", s.ID, ttsTextLatencyFields(tts, map[string]any{
				"delay_ms": delay.Milliseconds(),
			}))
		case <-sessionDone:
		}
	}()
}

func (s *Session) sendAgentPlayback(tts *agentv1.TtsText, state agentv1.PlaybackState, reason string) {
	s.sendAgentPlaybackAt(tts, state, reason, time.Now())
}

func (s *Session) sendAgentPlaybackAt(tts *agentv1.TtsText, state agentv1.PlaybackState, reason string, occurredAt time.Time) bool {
	return s.sendAgentPlaybackAtWithFollowup(tts, state, reason, occurredAt, true)
}

// sendAgentPlaybackTelemetryAt records a lossy device observation without
// letting it open, close, or invalidate the continuous-conversation window.
func (s *Session) sendAgentPlaybackTelemetryAt(
	tts *agentv1.TtsText,
	state agentv1.PlaybackState,
	reason string,
	occurredAt time.Time,
) bool {
	return s.sendAgentPlaybackAtWithFollowup(tts, state, reason, occurredAt, false)
}

func (s *Session) sendAgentPlaybackAtWithFollowup(
	tts *agentv1.TtsText,
	state agentv1.PlaybackState,
	reason string,
	occurredAt time.Time,
	affectsFollowup bool,
) bool {
	if s == nil || tts == nil || tts.GetExecution() == nil {
		return false
	}
	if isExternalSpeechRun(tts.GetExecution().GetRunId()) {
		// External outputs are never submitted to the canonical Agent Runtime.
		if state == agentv1.PlaybackState_PLAYBACK_FAILED || state == agentv1.PlaybackState_PLAYBACK_CANCELLED {
			go s.revokeExternalSpeech(tts.GetExecution().GetRunId(), "local_playback_failed")
		}
		return false
	}
	deliveryID := strings.TrimSpace(tts.GetDeliveryId())
	if deliveryID == "" {
		return false
	}

	s.agentStateMu.Lock()
	if s.agentPlayback == nil {
		s.agentPlayback = make(map[string]*agentPlaybackDelivery)
	}
	s.pruneAgentPlaybackLocked(time.Now())
	tracked := s.agentPlayback[deliveryID]
	if tracked == nil {
		if len(s.agentPlayback) >= agentPlaybackLedgerCapacity {
			s.agentStateMu.Unlock()
			s.server.warn(s.Context, "device_gateway.playback_feedback.rejected", s.ID, map[string]any{
				"delivery_id": deliveryID, "reason": "playback_ledger_capacity",
			})
			return false
		}
		tracked = &agentPlaybackDelivery{
			tts:                proto.Clone(tts).(*agentv1.TtsText),
			originMediaEpoch:   s.currentMediaEpoch(),
			playbackGeneration: tts.GetPlaybackGeneration(),
		}
		s.agentPlayback[deliveryID] = tracked
	} else if !samePlaybackCorrelation(tracked.tts, tts) {
		s.agentStateMu.Unlock()
		s.server.warn(s.Context, "device_gateway.playback_feedback.rejected", s.ID, map[string]any{
			"delivery_id": deliveryID, "reason": "delivery_correlation_conflict",
		})
		return false
	}
	if tracked.state == state {
		s.agentStateMu.Unlock()
		s.flushAgentPlaybackDelivery(deliveryID, s.voiceAgentSession())
		return false
	}
	if tracked.terminal || !playbackTransitionAllowed(tracked.state, state) {
		s.agentStateMu.Unlock()
		return false
	}

	if occurredAt.IsZero() {
		occurredAt = time.Now()
	}
	feedback := &agentv1.Playback{
		UtteranceId: tts.GetUtteranceId(), OutputId: tts.GetOutputId(), SentenceSeq: tts.GetSentenceSeq(),
		AudioEpoch: tts.GetAudioEpoch(), State: state, ReasonCode: reason, OccurredUnixMs: occurredAt.UnixMilli(),
		Execution: proto.Clone(tts.GetExecution()).(*agentv1.ExecutionRef), DeliveryId: deliveryID, DeliverySeq: tracked.seq + 1,
	}
	if state == agentv1.PlaybackState_PLAYBACK_FAILED {
		feedback.Error = &agentv1.ErrorStatus{
			Code:    agentv1.ErrorCode_ERROR_DEPENDENCY_UNAVAILABLE,
			Message: "playback failed", ReasonCode: reason,
		}
	}
	tracked.seq++
	tracked.state = state
	tracked.outbox = append(tracked.outbox, feedback)
	if playbackTerminalState(state) {
		tracked.terminal = true
		tracked.terminalAt = occurredAt
	}
	s.agentStateMu.Unlock()
	if affectsFollowup && playbackTerminalState(state) {
		s.noteFollowupPlaybackTerminal(tts, state, occurredAt)
	}

	s.flushAgentPlaybackDelivery(deliveryID, s.voiceAgentSession())
	return true
}

func (s *Session) flushAgentPlaybackOutbox(runtime interface {
	Playback(context.Context, *agentv1.Playback) error
}) {
	if s == nil || runtime == nil {
		return
	}
	s.agentStateMu.Lock()
	deliveryIDs := make([]string, 0, len(s.agentPlayback))
	for deliveryID, tracked := range s.agentPlayback {
		if tracked != nil && tracked.recoveryRejected == "" && tracked.outboxAcked < len(tracked.outbox) {
			deliveryIDs = append(deliveryIDs, deliveryID)
		}
	}
	s.agentStateMu.Unlock()
	for _, deliveryID := range deliveryIDs {
		s.flushAgentPlaybackDelivery(deliveryID, runtime)
	}
}

func (s *Session) flushAgentPlaybackDelivery(deliveryID string, runtime interface {
	Playback(context.Context, *agentv1.Playback) error
}) {
	if s == nil || runtime == nil {
		return
	}
	for {
		s.agentStateMu.Lock()
		tracked := s.agentPlayback[strings.TrimSpace(deliveryID)]
		if tracked == nil || tracked.recoveryRejected != "" || tracked.sending || tracked.outboxAcked >= len(tracked.outbox) {
			s.agentStateMu.Unlock()
			return
		}
		tracked.sending = true
		feedback := proto.Clone(tracked.outbox[tracked.outboxAcked]).(*agentv1.Playback)
		s.agentStateMu.Unlock()

		ctx, cancel := context.WithTimeout(s.Context, s.server.config.AgentRuntime.DialTimeout)
		err := runtime.Playback(ctx, feedback)
		cancel()

		s.agentStateMu.Lock()
		tracked = s.agentPlayback[strings.TrimSpace(deliveryID)]
		if tracked != nil {
			tracked.sending = false
			if err == nil && tracked.outboxAcked < len(tracked.outbox) &&
				proto.Equal(tracked.outbox[tracked.outboxAcked], feedback) {
				tracked.outboxAcked++
			}
		}
		s.agentStateMu.Unlock()
		if err != nil {
			s.server.warn(s.Context, "device_gateway.agent_playback.delivery_pending", s.ID, map[string]any{
				"delivery_id": deliveryID, "delivery_seq": feedback.GetDeliverySeq(), "error": err.Error(),
			})
			return
		}
	}
}

func samePlaybackCorrelation(left, right *agentv1.TtsText) bool {
	if left == nil || right == nil || left.GetExecution() == nil || right.GetExecution() == nil {
		return false
	}
	return left.GetDeliveryId() == right.GetDeliveryId() && left.GetUtteranceId() == right.GetUtteranceId() &&
		left.GetOutputId() == right.GetOutputId() && left.GetSentenceSeq() == right.GetSentenceSeq() &&
		left.GetAudioEpoch() == right.GetAudioEpoch() && left.GetPlaybackGeneration() == right.GetPlaybackGeneration() &&
		left.GetExecution().GetRunId() == right.GetExecution().GetRunId() &&
		left.GetExecution().GetExecutionId() == right.GetExecution().GetExecutionId() &&
		left.GetExecution().GetGeneration() == right.GetExecution().GetGeneration()
}

func (s *Session) currentMediaEpoch() uint64 {
	if s == nil {
		return 0
	}
	s.mediaMu.RLock()
	defer s.mediaMu.RUnlock()
	return s.mediaEpoch
}

func (s *Session) rejectAgentPlaybackRunRecovery(runID string, generation uint64, reason string) {
	if s == nil || strings.TrimSpace(runID) == "" || generation == 0 {
		return
	}
	s.agentStateMu.Lock()
	for _, tracked := range s.agentPlayback {
		if tracked == nil || tracked.tts.GetExecution().GetRunId() != runID ||
			tracked.tts.GetExecution().GetGeneration() != generation {
			continue
		}
		tracked.recoveryRejected = strings.TrimSpace(reason)
		tracked.sending = false
	}
	s.agentStateMu.Unlock()
}

func (s *Session) pruneAgentPlaybackLocked(now time.Time) {
	if s == nil || len(s.agentPlayback) == 0 {
		return
	}
	for deliveryID, tracked := range s.agentPlayback {
		if tracked != nil && tracked.terminal &&
			(tracked.outboxAcked >= len(tracked.outbox) || tracked.recoveryRejected != "") &&
			!tracked.terminalAt.IsZero() && now.Sub(tracked.terminalAt) >= agentPlaybackTerminalRetain {
			delete(s.agentPlayback, deliveryID)
		}
	}
	for len(s.agentPlayback) >= agentPlaybackLedgerCapacity {
		oldestID := ""
		var oldest time.Time
		for deliveryID, tracked := range s.agentPlayback {
			if tracked == nil || !tracked.terminal ||
				(tracked.outboxAcked < len(tracked.outbox) && tracked.recoveryRejected == "") {
				continue
			}
			if oldestID == "" || tracked.terminalAt.Before(oldest) {
				oldestID, oldest = deliveryID, tracked.terminalAt
			}
		}
		if oldestID == "" {
			return
		}
		delete(s.agentPlayback, oldestID)
	}
}

func playbackTransitionAllowed(from, to agentv1.PlaybackState) bool {
	switch from {
	case agentv1.PlaybackState_PLAYBACK_STATE_UNSPECIFIED:
		return to == agentv1.PlaybackState_PLAYBACK_ACCEPTED ||
			to == agentv1.PlaybackState_PLAYBACK_CANCELLED ||
			to == agentv1.PlaybackState_PLAYBACK_FAILED
	case agentv1.PlaybackState_PLAYBACK_ACCEPTED:
		return to == agentv1.PlaybackState_PLAYBACK_STARTED || playbackTerminalFailureState(to)
	case agentv1.PlaybackState_PLAYBACK_STARTED:
		return to == agentv1.PlaybackState_PLAYBACK_SENTENCE_STARTED || playbackTerminalFailureState(to)
	case agentv1.PlaybackState_PLAYBACK_SENTENCE_STARTED:
		return to == agentv1.PlaybackState_PLAYBACK_SENTENCE_COMPLETED || playbackTerminalFailureState(to)
	case agentv1.PlaybackState_PLAYBACK_SENTENCE_COMPLETED:
		return to == agentv1.PlaybackState_PLAYBACK_COMPLETED || playbackTerminalFailureState(to)
	default:
		return false
	}
}

func playbackTerminalFailureState(state agentv1.PlaybackState) bool {
	return state == agentv1.PlaybackState_PLAYBACK_CANCELLED || state == agentv1.PlaybackState_PLAYBACK_FAILED
}

func playbackTerminalState(state agentv1.PlaybackState) bool {
	return state == agentv1.PlaybackState_PLAYBACK_COMPLETED || playbackTerminalFailureState(state)
}

func (s *Session) resetAgentPlaybackLocked() {
	s.clearPCMNearBargeInLocked()
	s.agentPlayback = make(map[string]*agentPlaybackDelivery)
}
