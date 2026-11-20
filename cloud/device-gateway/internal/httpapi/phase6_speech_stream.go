package httpapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
	speechidentityv1 "device-gateway/api/gen/speechidentity/v1"
	"device-gateway/internal/attention"
	"device-gateway/internal/phase6"
	"google.golang.org/grpc"
)

type phase6SpeechIdentityStream struct {
	identityMu      sync.Mutex
	identityResults map[string]*speechidentityv1.RecognizeEvent
	attention       *attention.Manager
	attentionStream *attention.Stream
	attentionKey    attention.Key
	conn            *grpc.ClientConn
	stream          speechidentityv1.RealtimeSpeechService_RecognizeClient
	cancel          context.CancelFunc
	audioEpoch      int64
	streamID        string
	seq             uint64
	sendMu          sync.Mutex
	sendClosed      bool
	closed          bool
}

func (s *Session) phase6SpeechIdentityOwnsAudioEpoch(audioEpoch int64) bool {
	if s == nil || audioEpoch <= 0 || s.debugVoiceBlocked() {
		return false
	}
	s.phase6SpeechMu.Lock()
	defer s.phase6SpeechMu.Unlock()
	return s.phase6Speech != nil && s.phase6Speech.audioEpoch == audioEpoch
}

func (s *Session) forwardPCMToPhase6SpeechIdentity(codec string, pcm []byte) bool {
	if s == nil || s.server == nil || !s.server.config.Phase6Gateway.Enabled() || len(pcm) == 0 {
		return false
	}
	address := strings.TrimSpace(s.server.config.Phase6Gateway.SpeechIdentityAddress)
	if address == "" {
		s.server.warn(s.Context, "device_gateway.phase6.speech_identity.unevaluable", s.ID, map[string]any{
			"reason": "speech_identity_grpc_endpoint_unconfigured",
			"status": string(phase6.TerminalStatusUnevaluable),
			"policy": phase6.GatewayPolicyVersion,
		})
		return false
	}
	s.agentStateMu.Lock()
	awaiting, audioEpoch := s.audioAwaiting, s.audioEpoch
	s.agentStateMu.Unlock()
	if !awaiting || audioEpoch <= 0 {
		return false
	}
	stream, err := s.phase6SpeechIdentityStream(audioEpoch, address)
	if errors.Is(err, errPhase6OwnerEnrollment) {
		return true
	}
	if err != nil {
		s.server.warn(s.Context, "device_gateway.phase6.speech_identity.stream_unavailable", s.ID, map[string]any{
			"error": err.Error(), "audio_epoch": audioEpoch, "policy": phase6.GatewayPolicyVersion,
		})
		return false
	}
	stream.sendMu.Lock()
	if stream.sendClosed || stream.closed {
		stream.sendMu.Unlock()
		return false
	}
	stream.seq++
	stream.attentionStream.Feed(pcm)
	err = stream.send(&speechidentityv1.RecognizeRequest{Payload: &speechidentityv1.RecognizeRequest_Audio{Audio: &speechidentityv1.AudioFrame{
		Sequence: stream.seq, CapturedAtMs: time.Now().UTC().UnixMilli(), Pcm: append([]byte(nil), pcm...),
	}}})
	stream.sendMu.Unlock()
	if err != nil {
		s.clearPhase6SpeechIdentity(stream)
		s.server.warn(s.Context, "device_gateway.phase6.speech_identity.audio_send_failed", s.ID, map[string]any{
			"error": err.Error(), "audio_epoch": audioEpoch, "audio_input_codec": codec,
			"pcm_bytes": len(pcm), "policy": phase6.GatewayPolicyVersion,
		})
		return false
	}
	return true
}

func (s *Session) phase6SpeechIdentityStream(audioEpoch int64, address string) (*phase6SpeechIdentityStream, error) {
	s.phase6SpeechMu.Lock()
	if s.phase6Speech != nil && s.phase6Speech.audioEpoch == audioEpoch {
		stream := s.phase6Speech
		s.phase6SpeechMu.Unlock()
		return stream, nil
	}
	old := s.phase6Speech
	s.phase6Speech = nil
	s.phase6SpeechMu.Unlock()
	if old != nil {
		old.close("superseded_by_new_audio_epoch")
	}

	if err := s.preparePhase6OwnerIdentity(audioEpoch); err != nil {
		if errors.Is(err, errPhase6OwnerEnrollment) {
			return nil, err
		}
		// Like V1, a failed profile read is unavailable evidence, never MISSING.
		// Preserve transcription; the Speech owner will emit UNKNOWN if necessary.
		s.server.warn(s.Context, "device_gateway.phase6.owner_audio.preflight_unavailable", s.ID, map[string]any{"audio_epoch": audioEpoch, "error": err.Error()})
	}
	ctx, cancel := context.WithCancel(s.Context)
	conn, err := phase6DependencyClientConn(address, s.server.config.Phase6Gateway.SpeechIdentitySecurity)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("create Speech Identity gRPC client: %w", err)
	}
	stream, err := speechidentityv1.NewRealtimeSpeechServiceClient(conn).Recognize(ctx)
	if err != nil {
		cancel()
		_ = conn.Close()
		return nil, fmt.Errorf("open Speech Identity Recognize stream: %w", err)
	}
	streamID := phase6StableID("speech_stream", s.ID, audioEpoch, phase6SessionConnectionEpoch(s))
	current := &phase6SpeechIdentityStream{
		conn: conn, stream: stream, cancel: cancel, audioEpoch: audioEpoch, streamID: streamID,
	}
	if err := current.send(&speechidentityv1.RecognizeRequest{Payload: &speechidentityv1.RecognizeRequest_Start{Start: &speechidentityv1.Start{
		SessionId: s.ID, DeviceId: s.DeviceID, StreamId: streamID, TraceId: s.TraceID,
		Codec: "pcm_s16le", SampleRate: 16000, Channels: 1,
		EnableVoiceprint: s.voiceprintEnabledForSession(), MaxSentenceSilenceMs: 350,
		EnableSpeakerIdentity: s.server.config.Phase6Gateway.SpeakerIdentityEnabled,
	}}}); err != nil {
		current.close("start_failed")
		return nil, fmt.Errorf("send Speech Identity start: %w", err)
	}

	s.phase6SpeechMu.Lock()
	s.phase6Speech = current
	if cfg := s.server.config.Phase6Gateway; cfg.ResponseProvider == "saa" {
		current.attention = attention.New(attention.Config{Broker: cfg.SAABroker, Token: cfg.SAAAPIKey, Threshold: .7})
		current.attentionKey = attention.Key{DeviceID: s.DeviceID, SessionID: s.ID, StreamID: streamID}
		current.attentionStream = current.attention.Open(ctx, current.attentionKey)
	}
	s.phase6SpeechMu.Unlock()
	go s.receivePhase6SpeechIdentity(current)
	s.server.trace(s.Context, "device_gateway.phase6.speech_identity.stream_started", s.ID, map[string]any{
		"audio_epoch": audioEpoch, "stream_id": streamID, "speaker_identity_enabled": s.server.config.Phase6Gateway.SpeakerIdentityEnabled,
		"connection_epoch": phase6SessionConnectionEpoch(s), "policy": phase6.GatewayPolicyVersion,
	})
	return current, nil
}

func (s *Session) receivePhase6SpeechIdentity(stream *phase6SpeechIdentityStream) {
	defer s.clearPhase6SpeechIdentity(stream)
	for {
		event, err := stream.stream.Recv()
		if errors.Is(err, io.EOF) {
			return
		}
		if err != nil {
			if s.Context.Err() == nil {
				s.server.warn(s.Context, "device_gateway.phase6.speech_identity.receive_failed", s.ID, map[string]any{
					"error": err.Error(), "audio_epoch": stream.audioEpoch,
					"connection_epoch": phase6SessionConnectionEpoch(s), "policy": phase6.GatewayPolicyVersion,
				})
			}
			return
		}
		if !s.phase6SpeechIdentityOwnsAudioEpoch(stream.audioEpoch) {
			continue
		}
		s.tracePhase6ASRFinal(stream, event)
		if event.GetType() != "speaker_identity_resolved" && event.GetType() != "completed" && !s.phase6WakeRequired() && !s.admitQuietTranscript(event.GetType(), event.GetText()) {
			if phase6SpeechIdentityCommitted(event) {
				s.tracePhase6FinalFence(stream, event, "quiet_wake_required")
			}
			continue
		}
		switch strings.ToLower(strings.TrimSpace(event.GetType())) {
		case "speaker_identity_resolved":
			s.recordPhase6SpeakerIdentity(stream, event)
		case "transcript_partial":
			s.updatePhase6SpeechPartial(stream, event)
		case "utterance_committed", "final":
			s.publishPhase6SpeechIdentityASR(event)
			s.admitPhase6SpeechEndpoint(stream, event)
			s.completePhase6BargeIn(stream, event)
		case "utterance_correction":
			s.publishPhase6SpeechIdentityASR(event)
			s.correctPhase6SpeechIdentityFinal(stream, event)
			s.completePhase6BargeIn(stream, event)
		case "completed":
			return
		}
	}
}

func (s *Session) tracePhase6ASRFinal(stream *phase6SpeechIdentityStream, event *speechidentityv1.RecognizeEvent) {
	if s == nil || s.server == nil || stream == nil || event == nil {
		return
	}
	switch strings.ToLower(strings.TrimSpace(event.GetType())) {
	case "final", "transcript_final", "utterance_committed", "utterance_correction":
	default:
		return
	}
	fields := phase6SpeechIdentityASRPayload(event)
	fields["keyword"] = "ASR_FINAL_TRACE"
	fields["phase"] = event.GetType()
	fields["stream_id"] = stream.streamID
	fields["audio_epoch"] = stream.audioEpoch
	fields["architecture"] = "v2"
	fields["device_id"] = s.DeviceID
	s.server.trace(s.Context, "ASR_FINAL_TRACE", s.ID, fields)
}

func (s *Session) publishPhase6SpeechIdentityASR(event *speechidentityv1.RecognizeEvent) {
	if s == nil || event == nil {
		return
	}
	s.writeDevConsoleRuntimeEvent("asr", phase6SpeechIdentityASRPayload(event))
}

func phase6SpeechIdentityASRPayload(event *speechidentityv1.RecognizeEvent) map[string]any {
	if event == nil {
		return nil
	}
	return map[string]any{
		"asr_type":                firstNonEmpty(strings.TrimSpace(event.GetType()), "utterance_committed"),
		"text":                    strings.TrimSpace(event.GetText()),
		"revision":                event.GetRevision(),
		"utterance_id":            strings.TrimSpace(event.GetUtteranceId()),
		"should_submit":           event.GetShouldSubmit(),
		"decision_reason":         strings.TrimSpace(event.GetDecisionReason()),
		"quality_status":          strings.TrimSpace(event.GetQualityStatus()),
		"quality_reason":          strings.TrimSpace(event.GetQualityReason()),
		"identity":                strings.TrimSpace(event.GetIdentity()),
		"speaker_summary":         event.GetSpeakerSummary(),
		"speaker_identity_reason": event.GetSpeakerIdentityReason(),
		"identity_mode":           strings.TrimSpace(event.GetIdentityEvidenceMode()),
		"voiceprint_score":        event.GetVoiceprintScore(),
		"owner_score":             event.GetOwnerScore(),
		"effective_threshold":     event.GetEffectiveThreshold(),
	}
}

func (s *Session) submitPhase6SpeechIdentityFinal(stream *phase6SpeechIdentityStream, event *speechidentityv1.RecognizeEvent) {
	if s == nil {
		return
	}
	s.phase6AdmissionMu.Lock()
	defer s.phase6AdmissionMu.Unlock()
	s.submitPhase6SpeechIdentityFinalLocked(stream, event)
}

func (s *Session) submitPhase6SpeechIdentityFinalLocked(stream *phase6SpeechIdentityStream, event *speechidentityv1.RecognizeEvent) {
	if s.debugVoiceBlocked() {
		return
	}
	if s == nil || s.server == nil || s.phase6 == nil || event == nil {
		return
	}
	s.phase6SpeechMu.Lock()
	current := s.phase6Speech == stream
	s.phase6SpeechMu.Unlock()
	if !current {
		s.server.warn(s.Context, "device_gateway.phase6.speech_identity.late_final_isolated", s.ID, map[string]any{
			"audio_epoch": stream.audioEpoch, "revision": event.GetRevision(),
			"status": string(phase6.TerminalStatusSkipped), "policy": phase6.GatewayPolicyVersion,
		})
		return
	}
	text := strings.TrimSpace(event.GetText())
	if text == "" {
		return
	}
	s.agentStateMu.Lock()
	if s.audioEpoch != stream.audioEpoch {
		currentEpoch := s.audioEpoch
		s.agentStateMu.Unlock()
		s.server.warn(s.Context, "device_gateway.phase6.speech_identity.stale_epoch_final_isolated", s.ID, map[string]any{
			"audio_epoch": stream.audioEpoch, "current_audio_epoch": currentEpoch,
			"revision": event.GetRevision(), "status": string(phase6.TerminalStatusSkipped),
			"policy": phase6.GatewayPolicyVersion,
		})
		return
	}
	s.agentStateMu.Unlock()
	if s.consumePhase6VoiceControl(event) {
		s.tracePhase6FinalFence(stream, event, "voice_control_consumed")
		return
	}
	if !s.admitPhase6WakeQuestionLocked(stream, event) {
		s.tracePhase6FinalFence(stream, event, "explicit_wake_required")
		return
	}
	if s.consumePhase6LimitedInput(stream.audioEpoch, event) {
		s.tracePhase6FinalFence(stream, event, "input_budget_fenced")
		return
	}
	s.agentStateMu.Lock()
	replayingRecall := s.phase6Recall != nil && s.phase6Recall.claimed && !s.phase6TurnInFlight
	s.agentStateMu.Unlock()
	if !replayingRecall && s.recallPhase6SpeechFinal(stream, event) {
		return
	}
	s.agentStateMu.Lock()
	sameAudioEpoch := s.agentTurnAudioEpoch == 0 || s.agentTurnAudioEpoch == stream.audioEpoch
	// Idle closeout clears agentTurnAudioEpoch while retaining old recall
	// output. Utterance IDs restart in a fresh capture, so recall must also
	// belong to this audio epoch before it can fence a duplicate endpoint.
	duplicateDispatched := sameAudioEpoch && s.phase6Recall != nil && s.phase6Recall.audioEpoch == stream.audioEpoch && s.phase6Recall.outputCommitted && s.phase6Recall.transcript.activeUtteranceID == event.GetUtteranceId()
	duplicateCompleted := sameAudioEpoch && s.phase6TurnCompleted && event.GetUtteranceId() != "" &&
		event.GetUtteranceId() == s.agentTurnUtteranceID && event.GetType() != "utterance_correction"
	s.agentStateMu.Unlock()
	if duplicateDispatched || duplicateCompleted {
		reason := "duplicate_completed"
		if duplicateDispatched {
			reason = "duplicate_dispatched"
		}
		s.tracePhase6FinalFence(stream, event, reason)
		return
	}
	// Accepted new input supersedes execution; it never waits in a final queue.
	s.supersedePhase6ForNewInput()
	s.agentStateMu.Lock()
	newAudioEpoch := s.agentTurnAudioEpoch != 0 && s.agentTurnAudioEpoch != stream.audioEpoch
	if s.phase6TurnCompleted || newAudioEpoch {
		// Utterance IDs are stream-local: ID 1 in a new capture is not a
		// duplicate of ID 1 from the previous stream.
		if !newAudioEpoch {
			if utteranceID := strings.TrimSpace(event.GetUtteranceId()); utteranceID != "" && utteranceID == s.agentTurnUtteranceID && event.GetType() != "utterance_correction" {
				s.agentStateMu.Unlock()
				return
			}
		}
		// Match V1 continuous rearm. This runs only after an in-flight Run
		// has settled; its playback fence and delivery identities stay intact.
		s.clearSettledAgentTurnLocked()
	}
	clientTurnID := s.agentTurnID
	if clientTurnID == "" {
		clientTurnID = newID("agent_turn")
		s.agentTurnID = clientTurnID
		s.agentTurnUtteranceID = ""
		s.agentTurnAdmitted = false
		s.agentTurnAudioEpoch = stream.audioEpoch
		s.agentTurnRuntimeGeneration = s.agentRuntimeGeneration.Load()
		s.agentTurnLastFinalAt = time.Time{}
		s.phase6ClientTurnID = clientTurnID
		s.phase6TurnCompleted = false
	}
	s.agentTurnUtteranceID = strings.TrimSpace(event.GetUtteranceId())
	revision := event.GetRevision()
	if revision == 0 || revision <= s.agentRevision {
		s.agentRevision++
		revision = s.agentRevision
	} else {
		s.agentRevision = revision
	}
	s.phase6SpeechIdentityFinalEpoch = stream.audioEpoch
	s.agentStateMu.Unlock()

	receivedAt := time.Now()
	if observed := event.GetObservedUnixMs(); observed > 0 {
		receivedAt = time.UnixMilli(observed)
	}
	startMS, endMS := int64(-1), int64(0)
	for _, word := range event.GetWords() {
		if word.GetEndTimeMs() > word.GetStartTimeMs() {
			if startMS < 0 || word.GetStartTimeMs() < startMS {
				startMS = word.GetStartTimeMs()
			}
			endMS = max(endMS, word.GetEndTimeMs())
		}
	}
	if s.phase6WakeRequired() {
		s.phase6WakeQuestion.pendingStart = false
	}
	s.queuePhase6SemanticEOU(phase6FinalASRInput{
		Attention: stream.attention, AttentionKey: stream.attentionKey, AudioStartMS: startMS, AudioEndMS: endMS,
		RequestID:            firstNonEmpty(event.GetUtteranceId(), phase6StableID("request", s.ID, stream.audioEpoch, revision)),
		ClientTurnID:         clientTurnID,
		UtteranceID:          firstNonEmpty(event.GetUtteranceId(), phase6StableID("utterance", s.ID, stream.audioEpoch, revision)),
		Text:                 text,
		AudioEpoch:           stream.audioEpoch,
		Revision:             revision,
		SpeechIdentityFinal:  event,
		ExplicitWakeAdmitted: s.phase6WakeRequired(),
		EOUReason: firstNonEmpty(
			strings.TrimSpace(event.GetDecisionReason()),
			strings.TrimSpace(event.GetQualityReason()),
			"speech_identity_final",
		),
		ReceivedAt: receivedAt,
	})
}

// Explain accepted ASR that intentionally does not create a new Runtime turn.
// Keep transcript contents out of this diagnostic event; the existing ASR trace
// is the separately scoped source of text. This does not grant admission.
func (s *Session) tracePhase6FinalFence(stream *phase6SpeechIdentityStream, event *speechidentityv1.RecognizeEvent, reason string) {
	if s == nil || s.server == nil || stream == nil || event == nil {
		return
	}
	s.server.trace(s.Context, "device_gateway.phase6.speech_identity.final_fenced", s.ID, map[string]any{
		"audio_epoch": stream.audioEpoch, "utterance_id": event.GetUtteranceId(),
		"revision": event.GetRevision(), "reason_code": reason,
		"should_submit": event.GetShouldSubmit(), "status": "SKIPPED",
	})
}

func (s *Session) closePhase6SpeechIdentity(reason string) {
	if s == nil {
		return
	}
	s.phase6SpeechMu.Lock()
	stream := s.phase6Speech
	s.phase6Speech = nil
	s.phase6SpeechMu.Unlock()
	if stream != nil {
		stream.close(reason)
	}
}

func (s *Session) finishPhase6SpeechIdentity(reason string) {
	if s == nil {
		return
	}
	s.phase6SpeechMu.Lock()
	stream := s.phase6Speech
	s.phase6SpeechMu.Unlock()
	if stream == nil {
		return
	}
	if err := stream.finish(reason); err != nil {
		s.server.warn(s.Context, "device_gateway.phase6.speech_identity.finish_failed", s.ID, map[string]any{
			"error": err.Error(), "audio_epoch": stream.audioEpoch, "policy": phase6.GatewayPolicyVersion,
		})
		stream.close("finish_failed")
		return
	}
	// A normal capture end is a half-close: Speech Identity still owns the
	// receive side until it emits final/completed. Bound cleanup in case a
	// provider accepts stop but never terminates the stream.
	grace := s.server.config.Phase6Gateway.RequestTimeout
	if grace < 5*time.Second {
		grace = 5 * time.Second
	}
	time.AfterFunc(grace, func() {
		s.phase6SpeechMu.Lock()
		current := s.phase6Speech == stream
		if current {
			s.phase6Speech = nil
		}
		s.phase6SpeechMu.Unlock()
		if current {
			stream.close("finish_timeout")
			s.server.warn(s.Context, "device_gateway.phase6.speech_identity.finish_timeout", s.ID, map[string]any{
				"audio_epoch": stream.audioEpoch, "timeout_ms": grace.Milliseconds(), "policy": phase6.GatewayPolicyVersion,
			})
		}
	})
}

func (s *Session) clearPhase6SpeechIdentity(stream *phase6SpeechIdentityStream) {
	if s == nil || stream == nil {
		return
	}
	s.phase6SpeechMu.Lock()
	if s.phase6Speech == stream {
		s.phase6Speech = nil
	}
	s.phase6SpeechMu.Unlock()
	stream.close("receive_completed")
}

// Forced cleanup cancels transport before waiting for a sender's lock. It
// never sends a stop into an already failed/blocked stream; finish owns graceful
// half-close when final ASR is still expected.
func (s *phase6SpeechIdentityStream) close(reason string) {
	if s == nil {
		return
	}
	_ = reason
	if s.cancel != nil {
		s.cancel()
	}
	s.sendMu.Lock()
	if s.closed {
		s.sendMu.Unlock()
		return
	}
	s.closed = true
	s.sendClosed = true
	s.sendMu.Unlock()
	if s.conn != nil {
		_ = s.conn.Close()
	}
}

const phase6SpeechWriteTimeout = 200 * time.Millisecond

// gRPC Send can wait indefinitely on flow control. A timed-out stream is
// cancelled and retired before another frame can select a replacement stream.
func (s *phase6SpeechIdentityStream) send(request *speechidentityv1.RecognizeRequest) error {
	if s == nil || s.stream == nil {
		return errors.New("Speech Identity stream is unavailable")
	}
	done := make(chan error, 1)
	go func() { done <- s.stream.Send(request) }()
	timer := time.NewTimer(phase6SpeechWriteTimeout)
	defer timer.Stop()
	select {
	case err := <-done:
		return err
	case <-s.stream.Context().Done():
		return s.stream.Context().Err()
	case <-timer.C:
		if s.cancel != nil {
			s.cancel()
		}
		return fmt.Errorf("Speech Identity write timed out after %s", phase6SpeechWriteTimeout)
	}
}

func (s *phase6SpeechIdentityStream) finish(reason string) error {
	if s == nil {
		return nil
	}
	_ = reason
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	if s.closed || s.sendClosed || s.stream == nil {
		return nil
	}
	if err := s.send(&speechidentityv1.RecognizeRequest{Payload: &speechidentityv1.RecognizeRequest_Control{Control: &speechidentityv1.Control{Type: "stop"}}}); err != nil {
		return err
	}
	if err := s.stream.CloseSend(); err != nil {
		return err
	}
	s.sendClosed = true
	return nil
}

// Match V1: release the interruption detector after handling the ASR endpoint,
// including rejected/empty endpoints, without waiting for Runtime or playback.
func (s *Session) completePhase6BargeIn(stream *phase6SpeechIdentityStream, event *speechidentityv1.RecognizeEvent) bool {
	if stream == nil || event == nil {
		return false
	}
	s.phase6SpeechMu.Lock()
	current := s.phase6Speech == stream
	s.phase6SpeechMu.Unlock()
	s.agentStateMu.Lock()
	current = current && stream.audioEpoch == s.audioEpoch
	s.agentStateMu.Unlock()
	if !current {
		return false
	}
	return s.completeEasyTurnV2BargeIn(&agentv1.ASRResult{
		UtteranceId: event.GetUtteranceId(), Revision: event.GetRevision(), ObservedUnixMs: event.GetObservedUnixMs(),
	}, "phase6_asr_endpoint_handled")
}

// Like V1 continuePendingSemanticVoiceTurn, provider corrections revise the
// pending semantic turn even when ShouldSubmit is false (the original endpoint
// already established submission eligibility). Never create a turn from an
// unsolicited correction or revive a completed/playing turn.
func (s *Session) correctPhase6SpeechIdentityFinal(stream *phase6SpeechIdentityStream, event *speechidentityv1.RecognizeEvent) {
	if s == nil || stream == nil || event == nil || strings.TrimSpace(event.GetText()) == "" {
		return
	}
	s.phase6AdmissionMu.Lock()
	defer s.phase6AdmissionMu.Unlock()
	if s.debugVoiceBlocked() {
		return
	}
	s.phase6SpeechMu.Lock()
	current := s.phase6Speech == stream
	s.phase6SpeechMu.Unlock()
	if !current {
		return
	}
	if !s.admitPhase6WakeQuestionLocked(stream, event) {
		s.tracePhase6FinalFence(stream, event, "explicit_wake_required")
		return
	}
	if s.consumePhase6LimitedInput(stream.audioEpoch, event) {
		return
	}
	if s.recallPhase6SpeechFinal(stream, event) {
		return
	}
	// V1 admits a correction from the exact interruption window even after
	// the interrupted Run is terminal. It is not a generic late correction.
	result := phase6LegacyASRResult(event)
	if s.hasEasyTurnV2BargeInFinal(result) && (event.GetShouldSubmit() ||
		(event.GetQualityStatus() == "ACCEPTED" && (event.GetIdentity() == "OWNER_CONFIRMED" || event.GetIdentity() == "IDENTITY_UNAVAILABLE"))) {
		s.submitPhase6SpeechIdentityFinalLocked(stream, event)
		return
	}
	s.agentStateMu.Lock()
	current = s.audioEpoch == stream.audioEpoch && !s.phase6TurnInFlight && !s.phase6TurnCompleted && s.agentRunID == ""
	clientTurnID := s.agentTurnID
	s.agentStateMu.Unlock()
	if !current {
		return
	}
	state := &s.phase6SemanticEOU
	state.mu.Lock()
	eligible := !state.closed && state.clientTurnID == clientTurnID &&
		state.latest.AudioEpoch == stream.audioEpoch && event.GetUtteranceId() != "" &&
		state.accumulator.activeUtteranceID == event.GetUtteranceId() &&
		(event.GetRevision() == 0 || state.latest.SpeechIdentityFinal == nil || event.GetRevision() > state.latest.SpeechIdentityFinal.GetRevision())
	if eligible {
		// Fence a classifier/timer that is already waiting to admit the older
		// snapshot before releasing state.mu and queuing the new snapshot.
		state.generation++
		state.admitted = false
		if state.timer != nil {
			state.timer.Stop()
			state.timer = nil
		}
	}
	state.mu.Unlock()
	if !eligible {
		return
	}
	s.submitPhase6SpeechIdentityFinalLocked(stream, event)
	s.server.trace(s.Context, "device_gateway.phase6.semantic_eou.correction_continued", s.ID, map[string]any{
		"audio_epoch": stream.audioEpoch, "utterance_id": event.GetUtteranceId(),
		"revision": event.GetRevision(), "text": event.GetText(), "client_turn_id": clientTurnID,
	})
}
