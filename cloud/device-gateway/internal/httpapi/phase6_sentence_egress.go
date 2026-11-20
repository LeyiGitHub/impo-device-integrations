package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
	"device-gateway/internal/phase6"
	"device-gateway/internal/ws"
)

const sentenceEgressBudget = 100 * time.Millisecond

const sentenceMediaWriteBudget = 100 * time.Millisecond

var errSentenceScheduleNotWritten = errors.New("sentence schedule not written")

type sentencePlaybackDeclaration struct {
	externalSpeech bool
	binding        phase6.SentenceAudioBinding
	device         phase6.SentenceDeviceContext
	control, media *ws.Conn
	// Only the single media egress writer assigns command before registering
	// this declaration under agentStateMu. Readers use that same mutex.
	command       phase6.FrozenSentenceCommand
	started       bool
	completedCues map[string]bool // guarded by agentStateMu; multi-cue receipt aggregation
	handoff       *phase6.SentenceHandoff
}

func (s *Session) declareSentencePlayback(r phase6.PlaybackRequest, tts *agentv1.TtsText) error {
	if isExternalSpeechRun(r.Scope.RunID) {
		return s.declareExternalSpeechPlayback(r, tts)
	}
	if s.server == nil || !s.server.sentenceEgressEnabled {
		return nil
	}
	caps, ok := s.param.Presentation.Snapshot()
	if !ok || !caps.ExpressiveIntents() || !s.param.VoiceStateSnapshot || !s.mediaWebSocketRequired() {
		return nil
	}
	if _, ok := s.server.phase6Store.(phase6.SentenceCommandStore); !ok {
		return nil
	}
	if r.Scope.TenantID != s.TenantID || r.Scope.DeviceID != s.DeviceID || r.Scope.SessionID != s.ID {
		return phase6.ErrSentenceDeviceContext
	}
	var expression phase6.SentenceExpression
	if r.SentenceExpression != nil {
		expression = *r.SentenceExpression
	}
	b, err := phase6.NewSentenceAudioBinding(r, phase6.PlaybackAudioIdentity{
		DeliveryID: tts.GetDeliveryId(), RunID: tts.GetExecution().GetRunId(), TurnID: tts.GetExecution().GetTurnId(), OutputID: tts.GetOutputId(),
		TextSHA256: phase6TextHash(tts.GetText()), RuntimeGeneration: tts.GetExecution().GetGeneration(), DevicePlaybackGeneration: tts.GetPlaybackGeneration(), AudioEpoch: uint64(tts.GetAudioEpoch()),
	}, expression)
	if err != nil {
		return err
	}
	// Lock order is logical owner -> playback state -> Control -> Media. Never
	// perform database I/O while holding any of these Session locks.
	s.logicalSessionMu.Lock()
	defer s.logicalSessionMu.Unlock()
	s.agentStateMu.Lock()
	defer s.agentStateMu.Unlock()
	s.controlMu.RLock()
	defer s.controlMu.RUnlock()
	s.mediaMu.RLock()
	defer s.mediaMu.RUnlock()
	p := s.pendingTTS[b.DeliveryID]
	if p == nil || p.cancelled || s.conn == nil || s.mediaConn == nil || s.controlClosing || s.controlEpoch != b.ConnectionEpoch {
		return phase6.ErrSentenceDeviceContext
	}
	if p.sentence != nil {
		if p.sentence.binding != b {
			return phase6.ErrSentenceBindingConflict
		}
		return nil
	}
	if s.sentenceOrderGeneration != b.DevicePlaybackGeneration {
		s.sentenceOrderGeneration = b.DevicePlaybackGeneration
		s.sentenceOrder = 0
	}
	if s.sentenceOrder >= 256 {
		return phase6.ErrSentenceDeviceContext
	}
	s.sentenceOrder++
	d := phase6.SentenceDeviceContext{DeviceBootID: caps.DeviceBootID, CapabilityRevision: caps.CapabilityRevision, LogicalSessionID: s.ID,
		SessionGeneration: s.sessionGeneration.Load(), CoordinatorEpoch: s.coordinatorEpoch, ControlEpoch: s.controlEpoch, MediaEpoch: s.mediaEpoch,
		SentenceSeq: s.sentenceOrder, SegmentOrder: s.sentenceOrder}
	if _, err := d.Segment(b); err != nil {
		return err
	}
	p.sentence = &sentencePlaybackDeclaration{binding: b, device: d, control: s.conn, media: s.mediaConn}
	if r.SentenceExpression != nil {
		exec := phase6.ExecutionRef{Scope: r.Scope, SentenceBinding: &b, OutputID: b.OutputID, OutputSegmentID: b.OutputSegmentID,
			Generation: b.RuntimeGeneration, AudioEpoch: b.AudioEpoch, StartedUnixMS: r.StartedUnixMS}
		h, err := phase6.NewSentenceHandoff(r.SentenceCapability, phase6.PresentationIntent{SentenceExpression: r.SentenceExpression, ScreenExpression: r.ScreenExpression}, exec)
		if err == nil {
			p.sentence.handoff = &h
		}
	}
	return nil
}

// This is called from the existing sole PCM writer immediately before start.
// The declaration exists before the first enqueue, so it cannot race a later
// presentation queue. Normal legacy playback keeps its original implementation.
func (s *Session) writeSentencePCMStart(write *pendingPCMStreamWrite, frame map[string]any) (uint64, error) {
	s.agentStateMu.Lock()
	var d *sentencePlaybackDeclaration
	if write != nil && write.pending != nil {
		d = write.pending.sentence
	}
	s.agentStateMu.Unlock()
	if d == nil {
		return s.writePCMStreamJSON(frame, 0)
	}
	if d.externalSpeech {
		return 0, s.sendSentenceStart(s.Context, d, write, frame, nil)
	}
	ctx, cancel := context.WithTimeout(s.Context, sentenceEgressBudget)
	defer cancel()
	store, ok := s.server.phase6Store.(phase6.SentenceCommandStore)
	if !ok {
		return 0, phase6.ErrMissingPort
	}
	_, _, err := s.server.phase6Store.FreezeSentenceBinding(ctx, d.binding)
	if err == nil && d.binding.Expression != (phase6.SentenceExpression{}) {
		// Responsibility MUST survive a crash between socket send and Runtime
		// delivery ACK. Never dispatch an unregistered, unrecoverable command.
		handoffs, ok := s.server.phase6Store.(phase6.SentenceHandoffStore)
		if !ok || d.handoff == nil {
			err = phase6.ErrMissingPort
		} else {
			err = handoffs.RegisterSentenceHandoff(ctx, *d.handoff)
		}
	}
	// Direct emoji intentionally carries no legacy intent or screen cue, but
	// still needs a frozen, fenced schedule from this original media writer.
	if err == nil && (d.binding.Expression == (phase6.SentenceExpression{}) || (d.binding.Expression.Intent == "INTENT_NONE" && d.binding.Expression.Emoji == "" && d.binding.ScreenExpression == "")) {
		return 0, s.sendSentenceStart(s.Context, d, write, frame, nil)
	}
	if err == nil {
		var f phase6.FrozenSentenceCommand
		f, err = phase6.FreezeSentenceCommand(d.binding, d.device, s.param.Presentation, time.Now())
		if err == nil {
			egress := &sentenceStartEgress{session: s, declaration: d, write: write, frame: frame}
			var sent bool
			sent, err = phase6.DispatchSentenceCommand(ctx, store, egress, f, time.Now)
			if err == nil && !sent {
				return 0, phase6.ErrSentenceBindingConflict
			} // No audio or command replay.
			if egress.attempted {
				if errors.Is(err, errSentenceScheduleNotWritten) || errors.Is(err, phase6.ErrSentenceDeviceExpired) {
					reason := sentenceEgressReason(err)
					if errors.Is(err, errSentenceScheduleNotWritten) {
						reason = "sentence_schedule_not_written"
					}
					s.recordSentenceScheduleNotSent(d, reason)
					s.server.log(s.Context, "device_gateway.phase6.sentence_schedule_not_sent", s.ID, map[string]any{
						"tenant_id": s.TenantID, "device_id": s.DeviceID, "trace_id": s.TraceID, "delivery_id": d.binding.DeliveryID, "reason_code": "sentence_schedule_not_written"})
					return 0, s.sendSentenceStart(s.Context, d, write, frame, nil)
				}
				if err != nil {
					s.recordDebugPresentation(debugPresentationEvent{Stage: "schedule_unconfirmed", RunID: d.binding.RunID,
						OutputSegmentID: d.binding.OutputSegmentID, DeliveryID: d.binding.DeliveryID,
						Intent: strings.TrimPrefix(d.binding.Expression.Intent, "INTENT_"), ReasonCode: sentenceEgressReason(err)})
				}
				return 0, err
			} // Never send start twice after an ambiguous write.
		}
	}
	if errors.Is(err, phase6.ErrSentenceBindingConflict) || errors.Is(err, phase6.ErrStaleConnectionEpoch) {
		return 0, err
	}
	// Storage failure/expired or unsupported action degrades only the effect.
	// Still use the ORIGINAL sockets/identity, not the latest Media connection.
	s.server.log(s.Context, "device_gateway.phase6.sentence_schedule_not_sent", s.ID, map[string]any{
		"tenant_id": s.TenantID, "device_id": s.DeviceID, "trace_id": s.TraceID, "run_id": d.binding.RunID, "delivery_id": d.binding.DeliveryID,
		"reason_code": sentenceEgressReason(err)})
	s.recordSentenceScheduleNotSent(d, sentenceEgressReason(err))
	return 0, s.sendSentenceStart(s.Context, d, write, frame, nil)
}

func (s *Session) recordSentenceScheduleNotSent(d *sentencePlaybackDeclaration, reason string) {
	s.recordDebugPresentation(debugPresentationEvent{Stage: "schedule_not_sent", RunID: d.binding.RunID,
		OutputSegmentID: d.binding.OutputSegmentID, DeliveryID: d.binding.DeliveryID,
		Intent: strings.TrimPrefix(d.binding.Expression.Intent, "INTENT_"), ReasonCode: reason})
}

func sentenceEgressReason(err error) string {
	switch {
	case errors.Is(err, phase6.ErrSentenceDeviceExpired):
		return "sentence_expression_expired"
	case errors.Is(err, phase6.ErrSentenceDeviceUnsupported):
		return "sentence_expression_unsupported"
	case errors.Is(err, phase6.ErrSentenceDeviceContext), errors.Is(err, phase6.ErrStaleConnectionEpoch):
		return "sentence_egress_context_changed"
	case errors.Is(err, phase6.ErrSentenceBindingConflict):
		return "sentence_egress_binding_conflict"
	default:
		return "sentence_egress_store_unavailable"
	}
}

type sentenceStartEgress struct {
	session     *Session
	declaration *sentencePlaybackDeclaration
	write       *pendingPCMStreamWrite
	frame       map[string]any
	attempted   bool
}

func (e *sentenceStartEgress) SendSentenceSchedule(ctx context.Context, f phase6.FrozenSentenceCommand) error {
	e.attempted = true
	return e.session.sendSentenceStart(ctx, e.declaration, e.write, e.frame, &f)
}

func (s *Session) sendSentenceStart(ctx context.Context, d *sentencePlaybackDeclaration, write *pendingPCMStreamWrite, frame map[string]any, f *phase6.FrozenSentenceCommand) error {
	ownedFrame := make(map[string]any, len(frame)+1)
	for k, v := range frame {
		ownedFrame[k] = v
	}
	if !d.externalSpeech {
		segment, err := d.device.Segment(d.binding)
		if err != nil {
			return err
		}
		ownedFrame["presentation_segment"] = segment
	}
	encoded, err := json.Marshal(ownedFrame)
	if err != nil {
		return err
	}
	s.logicalSessionMu.Lock()
	defer s.logicalSessionMu.Unlock()
	s.agentStateMu.Lock()
	defer s.agentStateMu.Unlock()
	s.controlMu.RLock()
	defer s.controlMu.RUnlock()
	s.mediaMu.RLock()
	defer s.mediaMu.RUnlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.Context.Err() != nil || s.controlClosing || s.conn != d.control || s.mediaConn != d.media || s.controlEpoch != d.device.ControlEpoch || s.mediaEpoch != d.device.MediaEpoch ||
		s.sessionGeneration.Load() != d.device.SessionGeneration || s.coordinatorEpoch != d.device.CoordinatorEpoch || d.started ||
		s.invalidPCMStreamWriteReasonLocked(write) != "" || s.activePCMStream == nil || s.activePCMStream.cancelling ||
		s.activePCMStream.streamID != write.streamID || s.activePCMStream.deliveryID != d.binding.DeliveryID {
		return phase6.ErrSentenceDeviceContext
	}
	if f != nil {
		if f.Binding != d.binding || f.Device != d.device {
			return phase6.ErrSentenceDeviceContext
		}
		if time.Now().UnixMilli() >= f.Binding.Expression.ValidUntilUnixMS {
			return phase6.ErrSentenceDeviceExpired
		}
		for id, old := range s.sentenceIssued {
			if time.Now().UnixMilli() > old.command.FrozenUnixMS+20000 {
				delete(s.sentenceIssued, id)
			}
		}
		if len(s.sentenceIssued) >= 8 {
			return errSentenceScheduleNotWritten
		}
		if s.sentenceIssued == nil {
			s.sentenceIssued = make(map[string]*sentencePlaybackDeclaration)
		}
		d.command = *f
		s.sentenceIssued[f.CommandID] = d // Also covers an ambiguous/partial schedule write.
		if err := d.control.TryWriteTextWithin([]byte(f.Payload), 25*time.Millisecond); err != nil {
			if errors.Is(err, ws.ErrWriteBusy) {
				delete(s.sentenceIssued, f.CommandID)
				return errSentenceScheduleNotWritten
			}
			return err
		}
		s.recordDebugPresentation(debugPresentationEvent{Stage: "schedule_sent", RunID: d.binding.RunID,
			OutputSegmentID: d.binding.OutputSegmentID, DeliveryID: d.binding.DeliveryID,
			CommandID: f.CommandID, Intent: strings.TrimPrefix(d.binding.Expression.Intent, "INTENT_")})
	}
	// Both writes occur while original connection and interruption fences are
	// pinned. Actual receipt ordering across sockets is still device-owned: the
	// existing scheduler's bounded wait-for-audio is required, not an ACK wait.
	d.started = true
	err = d.media.TryWriteTextWithin(encoded, 25*time.Millisecond)
	if err != nil {
		s.recordDebugPresentation(debugPresentationEvent{Stage: "media_start_failed", RunID: d.binding.RunID,
			OutputSegmentID: d.binding.OutputSegmentID, DeliveryID: d.binding.DeliveryID,
			CommandID: d.command.CommandID, ReasonCode: "media_start_write_failed"})
	}
	return err
}

var _ phase6.SentenceScheduleEgress = (*sentenceStartEgress)(nil)

// PCM/Opus and END retain the start's original Media epoch. Neither a reconnect
// nor the newest audio epoch may relabel bytes belonging to an older delivery.
func (s *Session) writeSentenceMedia(d *sentencePlaybackDeclaration, payload []byte, binary bool) error {
	started := time.Now()
	deadline := started.Add(sentenceMediaWriteBudget)
	retries := 0
	for {
		err := s.tryWriteSentenceMedia(d, payload, binary, deadline)
		if !errors.Is(err, ws.ErrWriteBusy) || !time.Now().Before(deadline) {
			if retries > 0 && s.server != nil {
				outcome := "recovered"
				if err != nil {
					outcome = "failed_or_fenced"
				}
				s.server.log(s.Context, "device_gateway.phase6.media_write_contention", s.ID, map[string]any{
					"run_id": d.binding.RunID, "delivery_id": d.binding.DeliveryID,
					"retry_count": retries, "duration_ms": time.Since(started).Milliseconds(), "outcome": outcome,
				})
			}
			return err
		}
		// ErrWriteBusy guarantees zero bytes written. Release every ownership
		// lock before waiting, then revalidate the ORIGINAL declaration on each
		// attempt. Never retry an ambiguous/partial socket write or rebind audio.
		retries++
		timer := time.NewTimer(min(2*time.Millisecond, time.Until(deadline)))
		select {
		case <-s.Context.Done():
			timer.Stop()
			return phase6.ErrSentenceDeviceContext
		case <-timer.C:
		}
	}
}

func (s *Session) tryWriteSentenceMedia(d *sentencePlaybackDeclaration, payload []byte, binary bool, deadline time.Time) error {
	s.logicalSessionMu.Lock()
	defer s.logicalSessionMu.Unlock()
	s.agentStateMu.Lock()
	defer s.agentStateMu.Unlock()
	s.controlMu.RLock()
	defer s.controlMu.RUnlock()
	s.mediaMu.RLock()
	defer s.mediaMu.RUnlock()
	if s.Context.Err() != nil || !d.started || s.controlClosing || s.conn != d.control || s.mediaConn != d.media ||
		s.controlEpoch != d.device.ControlEpoch || s.mediaEpoch != d.device.MediaEpoch || s.sessionGeneration.Load() != d.device.SessionGeneration ||
		s.coordinatorEpoch != d.device.CoordinatorEpoch || s.isStalePlaybackGenerationLocked(d.binding.DevicePlaybackGeneration) ||
		s.isInterruptedPlaybackRunLocked(d.binding.RunID) || s.phase6RecalledRuns[d.binding.RunID] || s.isOutputFailedRunLocked(d.binding.RunID) ||
		(s.audioEpoch > 0 && uint64(s.audioEpoch) != d.binding.AudioEpoch) {
		return phase6.ErrSentenceDeviceContext
	}
	if d.externalSpeech && s.stalePlaybackAudioEpochLocked(d.binding.RunID, int64(d.binding.AudioEpoch)) {
		return phase6.ErrSentenceDeviceContext
	}
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return ws.ErrWriteBusy
	}
	timeout := min(25*time.Millisecond, remaining)
	if binary {
		return d.media.TryWriteBinaryWithin(payload, timeout)
	}
	return d.media.TryWriteTextWithin(payload, timeout)
}

// Called AFTER the local playback fence advances, with no database wait. Stop
// only plans from older playback generations; never cancel a concurrent new
// answer or retarget a cancellation to a replacement Control connection.
func (s *Session) cancelSentenceSchedules(preserveGeneration uint64) {
	s.cancelSentenceWhere(func(d *sentencePlaybackDeclaration) bool {
		return d.binding.DevicePlaybackGeneration < preserveGeneration
	})
}

func (s *Session) cancelSentenceRun(runID string) {
	if runID != "" {
		s.cancelSentenceWhere(func(d *sentencePlaybackDeclaration) bool { return d.binding.RunID == runID })
	}
}

func (s *Session) cancelSentenceWhere(matches func(*sentencePlaybackDeclaration) bool) {
	s.agentStateMu.Lock()
	var cancelled []*sentencePlaybackDeclaration
	for id, d := range s.sentenceIssued {
		if matches(d) {
			cancelled = append(cancelled, d)
			delete(s.sentenceIssued, id)
		}
	}
	s.agentStateMu.Unlock()
	for _, d := range cancelled {
		s.writeSentenceCancel(d, true)
	}
}

func (s *Session) writeSentenceCancel(d *sentencePlaybackDeclaration, allowRetry bool) {
	payload, err := phase6.EncodeSentencePlanCancel(d.command)
	if err != nil {
		return
	}
	s.controlMu.RLock()
	if s.conn == d.control && !s.controlClosing && s.controlEpoch == d.device.ControlEpoch {
		err = d.control.TryWriteTextWithin(payload, 25*time.Millisecond)
	} else {
		err = phase6.ErrSentenceDeviceContext
	}
	s.controlMu.RUnlock()
	status := "written"
	if err != nil {
		status = "not_written"
	}
	s.server.log(s.Context, "device_gateway.phase6.sentence_cancel", s.ID, map[string]any{
		"tenant_id": s.TenantID, "device_id": s.DeviceID, "trace_id": s.TraceID, "command_id": d.command.CommandID,
		"status": status})
	if errors.Is(err, ws.ErrWriteBusy) && allowRetry {
		// At most one bounded retry worker per retired plan (max 8 plans).
		// PLAN cancel is idempotent; it never targets a new Control socket.
		go func() {
			for range 4 {
				timer := time.NewTimer(25 * time.Millisecond)
				select {
				case <-s.Context.Done():
					timer.Stop()
					return
				case <-timer.C:
				}
				s.controlMu.RLock()
				if s.conn != d.control || s.controlEpoch != d.device.ControlEpoch || s.controlClosing {
					s.controlMu.RUnlock()
					return
				}
				err := d.control.TryWriteTextWithin(payload, 25*time.Millisecond)
				s.controlMu.RUnlock()
				if !errors.Is(err, ws.ErrWriteBusy) {
					return
				}
			}
			// Congested Control cannot safely carry a stop. Retire only the
			// original transport, forcing context invalidation on the device.
			s.controlMu.RLock()
			if s.conn == d.control && s.controlEpoch == d.device.ControlEpoch {
				_ = d.control.Close()
			}
			s.controlMu.RUnlock()
		}()
	}
}
