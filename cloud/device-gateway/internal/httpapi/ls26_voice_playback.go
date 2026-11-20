package httpapi

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
	"device-gateway/internal/ls26control"
	"device-gateway/internal/phase6"
	"device-gateway/internal/robot"
	"device-gateway/internal/voicecoord"
)

func speechBool(v bool) *bool { return &v }
func speechTrue(v *bool) bool { return v != nil && *v }
func (e *ls26SpeechLease) snapshot() ls26control.Operation {
	e.mu.Lock()
	defer e.mu.Unlock()
	raw, _ := json.Marshal(e.op)
	var out ls26control.Operation
	_ = json.Unmarshal(raw, &out)
	return out
}
func (e *ls26SpeechLease) persistLocked() bool {
	e.op.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if e.session.server.ls26Operations.Finish(ctx, e.op) != nil {
		e.op.Status, e.op.Reason, e.op.CompletionScope = "unknown", "terminal_persistence_failed", ""
		e.op.ExecutionCompleted = nil
		e.cancel()
		return false
	}
	return true
}
func (e *ls26SpeechLease) deviceFinalLocked() bool {
	return speechTrue(e.op.Speech.DeviceCompleted) || speechTrue(e.op.Speech.DeviceCancelled) || speechTrue(e.op.Speech.DeviceFailed)
}
func (e *ls26SpeechLease) finishedLocked() bool {
	return e.op.Status == "completed" || e.op.Status == "cancelled" || e.op.Status == "failed"
}
func (e *ls26SpeechLease) statusLocked() {
	p := e.op.Speech
	switch {
	case speechTrue(p.DeviceFailed):
		e.op.Status = "failed"
		e.op.Reason = "device_playback_failed"
		e.op.CompletionScope = "device_playback_failed"
	case speechTrue(p.DeviceCancelled):
		e.op.Status = "cancelled"
		e.op.Reason = "device_playback_cancelled"
		e.op.CompletionScope = "device_playback_cancelled"
	case speechTrue(p.DeviceCompleted) && speechTrue(p.LocalStreamSent):
		e.op.Status = "completed"
		e.op.Reason = "device_playback_completed"
		e.op.ExecutionCompleted = speechBool(true)
		e.op.CompletionScope = "device_playback_completed"
	case speechTrue(p.DeviceStarted):
		e.op.Status = "device_started"
		e.op.Reason = "device_playback_started"
	}
}
func (s *Session) externalSpeechCurrent(run string) bool {
	value, ok := s.externalSpeech.Load(run)
	if !ok {
		return false
	}
	e := value.(*ls26SpeechLease)
	if e.ctx.Err() != nil || !s.isCurrentControl(e.control, e.op.ConnectionEpoch) || s.currentMediaEpoch() != e.op.MediaEpoch {
		return false
	}
	s.agentStateMu.Lock()
	captureCurrent := s.externalSpeechCaptureCurrentLocked(run, int64(e.op.AudioEpoch))
	s.agentStateMu.Unlock()
	if !captureCurrent {
		return false
	}
	return true
}

// Caller holds agentStateMu. Only a real, live external lease can use the
// observed capture fence after that capture has retired or before ASR has
// collected a Turn. Retiring/starting/waking still revokes that exact owner by
// ExternalInputFence; the ordinary Agent stale-epoch predicate stays intact.
func (s *Session) externalSpeechCaptureCurrentLocked(run string, audioEpoch int64) bool {
	value, ok := s.externalSpeech.Load(run)
	if !ok || audioEpoch < 0 || s.audioEpoch != audioEpoch || s.debugVoiceBlocked() {
		return false
	}
	e := value.(*ls26SpeechLease)
	return e.ctx.Err() == nil && e.op.Speech != nil && e.op.Speech.RunID == run && e.op.AudioEpoch == uint64(audioEpoch) && s.externalSpeechOwned(run)
}

func (s *Session) stalePlaybackAudioEpochLocked(run string, audioEpoch int64) bool {
	if isExternalSpeechRun(run) {
		return !s.externalSpeechCaptureCurrentLocked(run, audioEpoch)
	}
	return s.staleAgentAudioEpochLocked(audioEpoch)
}

// Ownership-only predicate is safe while the frozen writer holds connection
// locks. Socket identity is checked atomically by that writer, never relabelled.
func (s *Session) externalSpeechOwned(run string) bool {
	value, ok := s.externalSpeech.Load(run)
	if !ok {
		return false
	}
	e := value.(*ls26SpeechLease)
	if e.ctx.Err() != nil || s.debugVoiceBlocked() {
		return false
	}
	state := s.coordinatorSnapshot()
	return state.ExternalOwnerID == e.op.ActionID && state.ExternalRunID == run && state.ExternalGeneration == e.op.Speech.PlaybackGeneration &&
		state.ExternalOutputID == e.op.Speech.OutputID && state.ExternalInputFence == e.inputFence && state.ExternalAudioEpoch == int64(e.op.AudioEpoch) &&
		state.SessionGeneration == e.op.SessionGeneration && state.CoordinatorEpoch == e.op.CoordinatorEpoch && (state.SessionState == voicecoord.SessionActive || (state.SessionState == voicecoord.SessionEnded && state.ExternalStandalone)) &&
		state.Control.State == voicecoord.LinkUp && state.Control.Epoch == e.op.ConnectionEpoch && state.Media.Epoch == e.op.MediaEpoch && state.Media.State == voicecoord.LinkUp
}

// Reuse the sole PCM writer's frozen socket declaration, without creating an
// expressive schedule or a second delivery ledger. The durable speech intent
// has already been committed before this declaration and the first START.
func (s *Session) declareExternalSpeechPlayback(r phase6.PlaybackRequest, tts *agentv1.TtsText) error {
	value, ok := s.externalSpeech.Load(r.Scope.RunID)
	if !ok {
		return phase6.ErrSentenceDeviceContext
	}
	e := value.(*ls26SpeechLease)
	b, err := phase6.NewExternalSentenceAudioBinding(r, phase6.PlaybackAudioIdentity{DeliveryID: tts.GetDeliveryId(), RunID: tts.GetExecution().GetRunId(), TurnID: tts.GetExecution().GetTurnId(), OutputID: tts.GetOutputId(), TextSHA256: e.op.TextSHA256, RuntimeGeneration: tts.GetExecution().GetGeneration(), DevicePlaybackGeneration: tts.GetPlaybackGeneration(), AudioEpoch: uint64(tts.GetAudioEpoch())})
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
	p := s.pendingTTS[b.DeliveryID]
	if p == nil || p.cancelled || !s.externalSpeechCaptureCurrentLocked(b.RunID, int64(b.AudioEpoch)) || s.controlClosing || s.conn != e.control || s.mediaConn != e.media || s.controlEpoch != e.op.ConnectionEpoch || s.mediaEpoch != e.op.MediaEpoch {
		return phase6.ErrSentenceDeviceContext
	}
	if p.sentence != nil {
		if p.sentence.binding != b {
			return phase6.ErrSentenceBindingConflict
		}
		return nil
	}
	p.sentence = &sentencePlaybackDeclaration{externalSpeech: true, binding: b, device: phase6.SentenceDeviceContext{SessionGeneration: e.op.SessionGeneration, CoordinatorEpoch: e.op.CoordinatorEpoch, ControlEpoch: e.op.ConnectionEpoch, MediaEpoch: e.op.MediaEpoch}, control: e.control, media: e.media}
	e.declaration = p.sentence
	return nil
}
func (s *Session) coordinateExternalSpeechOutput(tts *agentv1.TtsText) bool {
	run := tts.GetExecution().GetRunId()
	if !s.externalSpeechCurrent(run) {
		return false
	}
	value, _ := s.externalSpeech.Load(run)
	e := value.(*ls26SpeechLease)
	if tts.GetDeliveryId() != e.op.Speech.DeliveryID || tts.GetOutputId() != e.op.Speech.OutputID || tts.GetPlaybackGeneration() != e.op.Speech.PlaybackGeneration || tts.GetAudioEpoch() != int64(e.op.AudioEpoch) {
		return false
	}
	return s.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventExternalOutputStart, OwnerID: e.op.ActionID, ResponseID: run, OutputID: tts.GetOutputId(), OutputGeneration: tts.GetPlaybackGeneration(), AudioEpoch: tts.GetAudioEpoch(), ExternalInputFence: e.inputFence}).Accepted
}
func (e *ls26SpeechLease) authorized() bool {
	s := e.session.server
	g, err := ls26control.Authenticate(s.config.LS26ControlGrantFile, e.authorization, time.Now())
	if err != nil || !s.config.LS26SpeechEnabled || !g.AllowSpeechSay || g.Scope != e.grant.Scope || g.GrantID != e.grant.GrantID || g.SourceNodeID != e.grant.SourceNodeID || !e.session.externalSpeechCurrent(e.op.Speech.RunID) {
		return false
	}
	current, session, errContext := s.ls26Current(e.ctx, g, false)
	return errContext == nil && current.Online && session == e.session && current.SessionID == e.op.SessionID && current.ConnectionEpoch == e.op.ConnectionEpoch && e.session.externalSpeechCurrent(e.op.Speech.RunID)
}
func (e *ls26SpeechLease) run() {
	defer e.cancel()
	defer func() {
		e.session.externalSpeech.CompareAndDelete(e.op.Speech.DeliveryID, e)
		if e.session.externalSpeech.CompareAndDelete(e.op.Speech.RunID, e) {
			e.session.externalSpeechCount.Add(^uint32(0))
		}
	}()
	if !e.authorized() {
		e.session.revokeExternalSpeech(e.op.Speech.RunID, "speech_admission_changed")
		return
	}
	req := phase6.PlaybackRequest{Scope: phase6.Scope{RequestID: e.op.RequestID, TraceID: e.op.RequestID, TenantID: e.op.TenantID, SubjectID: e.op.UserID, DeviceID: e.op.DeviceID, SessionID: e.op.SessionID,
		RunID: e.op.Speech.RunID, TurnID: e.op.InvokeID, ClientTurnID: e.op.InvokeID, SurfaceID: "impo", GatewayInstanceID: e.session.server.config.Phase6Gateway.GatewayInstanceID, ContractVersion: phase6.GatewayPolicyVersion, IdempotencyKey: e.op.ActionID, ConnectionEpoch: e.op.ConnectionEpoch},
		Text: e.op.Arguments["text"].(string), OutputID: e.op.Speech.OutputID, OutputSegmentID: e.op.Speech.OutputID, DeliveryID: e.op.Speech.DeliveryID, Generation: 1, AudioEpoch: e.op.AudioEpoch, StartedUnixMS: time.Now().UnixMilli()}
	intent := phase6.SpeechIntent{Scope: req.Scope, Text: req.Text, OutputID: req.OutputID, OutputSegmentID: req.OutputSegmentID, DeliveryID: req.DeliveryID, SynthesisID: req.DeliveryID, PlaybackGeneration: 1, AudioEpoch: req.AudioEpoch, ValidUntilUnixMS: time.Now().Add(time.Until(mustSpeechDeadline(e.op.DeadlineAt))).UnixMilli()}
	var stream phase6.PlaybackStream
	terminal, err := (phase6GRPCSynthesisPort{session: e.session}).Synthesize(e.ctx, intent, func(frame phase6.PCMFrame) error {
		if !e.session.externalSpeechCurrent(e.op.Speech.RunID) {
			return context.Canceled
		}
		if stream == nil {
			if !e.authorized() {
				return context.Canceled
			}
			e.mu.Lock()
			e.op.DispatchedAt = time.Now().UTC().Format(time.RFC3339Nano)
			e.op.Reason = "speech_first_pcm_intent"
			saved := e.persistLocked()
			e.mu.Unlock()
			if !saved {
				return context.Canceled
			}
			var beginErr error
			stream, beginErr = (phase6SessionPlaybackPort{session: e.session}).BeginStream(e.ctx, req, frame)
			if beginErr != nil {
				return beginErr
			}
		}
		return stream.Write(e.ctx, frame)
	})
	if err != nil || terminal.Status != phase6.TerminalStatusCompleted || stream == nil {
		e.session.revokeExternalSpeech(e.op.Speech.RunID, "speech_synthesis_or_transport_unknown")
		return
	}
	e.mu.Lock()
	e.op.Speech.SynthesisCompleted = speechBool(true)
	saved := e.persistLocked()
	e.mu.Unlock()
	if !saved {
		e.session.revokeExternalSpeech(e.op.Speech.RunID, "operation_store_unavailable")
		return
	}
	if _, err := stream.Finish(e.ctx, phase6.TerminalStatusCompleted, "speech_synthesis_completed"); err != nil {
		e.session.revokeExternalSpeech(e.op.Speech.RunID, "speech_eos_unknown")
		return
	}
	<-e.ctx.Done()
	e.mu.Lock()
	complete := e.finishedLocked()
	e.mu.Unlock()
	if !complete {
		e.session.revokeExternalSpeech(e.op.Speech.RunID, "speech_deadline_or_disconnect_unknown")
	}
}
func mustSpeechDeadline(value string) time.Time {
	deadline, _ := time.Parse(time.RFC3339Nano, value)
	return deadline
}
func (s *Session) externalSpeechLocalTerminal(tts *agentv1.TtsText, failed bool, reason string) {
	value, ok := s.externalSpeech.Load(tts.GetExecution().GetRunId())
	if !ok {
		return
	}
	e := value.(*ls26SpeechLease)
	if tts.GetDeliveryId() != e.op.Speech.DeliveryID || tts.GetOutputId() != e.op.Speech.OutputID || tts.GetPlaybackGeneration() != e.op.Speech.PlaybackGeneration || tts.GetAudioEpoch() != int64(e.op.AudioEpoch) {
		return
	}
	if failed {
		go s.revokeExternalSpeech(e.op.Speech.RunID, "speech_local_stream_unknown")
		return
	}
	if reason != "output_eos_written" {
		return
	}
	go func() {
		e.mu.Lock()
		if e.ctx.Err() != nil || !s.externalSpeechCurrent(e.op.Speech.RunID) {
			e.mu.Unlock()
			return
		}
		e.op.Speech.LocalStreamSent = speechBool(true)
		e.statusLocked()
		saved := e.persistLocked()
		final := e.finishedLocked()
		e.mu.Unlock()
		if !saved {
			s.revokeExternalSpeech(e.op.Speech.RunID, "operation_store_unavailable")
			return
		}
		if final {
			e.cancel()
			s.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventExternalOutputRelease, OwnerID: e.op.ActionID})
		}
	}()
}
func (s *Session) revokeExternalSpeech(run, reason string) {
	value, ok := s.externalSpeech.Load(run)
	if !ok {
		return
	}
	e := value.(*ls26SpeechLease)
	// Fence the producer and original physical generation before potentially
	// slow terminal persistence. Input/transport cancellation never waits on DB.
	e.cancel()
	e.stopOnce.Do(func() {
		cid, rid := s.currentInteractionIDs()
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		if s.isCurrentControl(e.control, e.op.ConnectionEpoch) {
			_ = s.writeJSONAtControlEpoch(ctx, robot.UrgentPlaybackStopFrame(cid, rid, newID("speech_interrupt"), reason, e.op.Speech.PlaybackGeneration+1), e.op.ConnectionEpoch)
		}
	})
	e.mu.Lock()
	final := e.finishedLocked()
	if !final {
		e.op.Status = "unknown"
		e.op.Reason = reason
		_ = e.persistLocked()
	}
	e.cancel()
	e.mu.Unlock()
	s.agentStateMu.Lock()
	if pending := s.pendingTTS[e.op.Speech.DeliveryID]; pending != nil {
		pending.cancelled = true
	}
	if active := s.activePCMStream; active != nil && active.deliveryID == e.op.Speech.DeliveryID && active.tts.GetExecution().GetRunId() == run {
		s.markPCMStreamCancellingLocked(active)
		s.clearActivePCMStreamLocked(active.deliveryID, active.streamID)
	}
	s.agentStateMu.Unlock()
	s.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventExternalOutputRelease, OwnerID: e.op.ActionID})
}
func (s *Session) handleExternalSpeechFeedback(action robot.AIUIAction) bool {
	if !isExternalSpeechDelivery(action.DeliveryID) {
		return false
	}
	value, ok := s.externalSpeech.Load(action.DeliveryID)
	if !ok {
		return true
	}
	e := value.(*ls26SpeechLease)
	// External receipts have no legacy missing-field compatibility and cannot
	// enter either the Agent telemetry outbox or canonical Runtime terminal RPC.
	if action.ControlSessionID != e.op.SessionID || action.MediaEpoch != e.op.MediaEpoch || action.PlaybackGeneration != e.op.Speech.PlaybackGeneration ||
		(action.Transport != "media" && !(action.Transport == "control" && s.param.PlaybackFeedbackControl)) ||
		!s.isCurrentControl(e.control, e.op.ConnectionEpoch) || s.currentMediaEpoch() != e.op.MediaEpoch {
		return true
	}
	s.agentStateMu.Lock()
	started := e.declaration != nil && e.declaration.externalSpeech && e.declaration.started
	s.agentStateMu.Unlock()
	if !started {
		return true
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.deviceFinalLocked() || e.ctx.Err() != nil || !s.externalSpeechCurrent(e.op.Speech.RunID) {
		return true
	}
	switch strings.ToLower(action.State) {
	case "started":
		e.op.Speech.DeviceStarted = speechBool(true)
		e.op.ExecutionStarted = speechBool(true)
	case "completed":
		e.op.Speech.DeviceCompleted = speechBool(true)
	case "cancelled":
		e.op.Speech.DeviceCancelled = speechBool(true)
	case "failed":
		e.op.Speech.DeviceFailed = speechBool(true)
	default:
		return true
	}
	e.op.DeviceReceived = speechBool(true)
	e.op.AcknowledgedAt = time.Now().UTC().Format(time.RFC3339Nano)
	e.statusLocked()
	saved := e.persistLocked()
	if saved && e.finishedLocked() {
		e.cancel()
		s.dispatchCoordinator(voicecoord.Event{Kind: voicecoord.EventExternalOutputRelease, OwnerID: e.op.ActionID})
	}
	return true
}
