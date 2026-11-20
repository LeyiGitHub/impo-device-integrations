package httpapi

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	agentv1 "device-gateway/api/gen/agent/v1"
	"device-gateway/internal/agentclient"
	"device-gateway/internal/audio"
	"device-gateway/internal/robot"
)

const (
	ownerAudioEnrollmentOverallTimeout = 50 * time.Second
	ownerAudioEnrollmentPromptTimeout  = 8 * time.Second
	ownerAudioEnrollmentPlaybackGuard  = 300 * time.Millisecond
	ownerAudioEnrollmentPlaybackSlack  = 2 * time.Second
	ownerAudioEnrollmentCaptureSlack   = 2 * time.Second
	ownerAudioEnrollmentSuccessText    = "注册成功，现在可以和我聊天了。"
)

type ownerAudioEnrollmentState struct {
	sessionID  string
	captureID  string
	deliveryID string
	promptText string
	phase      string
	audioEpoch int64
	durationMS int
	playback   chan ownerAudioEnrollmentPlayback
	capture    chan ownerAudioEnrollmentCapture
	capturePCM []byte
	targetPCM  int
	captured   bool
	captureAt  time.Time
	cancel     context.CancelFunc
}

type ownerAudioEnrollmentPlayback struct {
	state      string
	reasonCode string
}

type ownerAudioEnrollmentCapture struct {
	pcm        []byte
	durationMS int64
}

type ownerAudioEnrollmentCapturePayload struct {
	captureID   string
	audioBase64 string
	contentType string
}

func (s *Session) handleOwnerAudioEnrollmentDirective(directive *agentv1.OwnerAudioEnrollmentDirective) bool {
	if s == nil || s.server == nil || directive == nil {
		return false
	}
	if s.sessionKind != "robot-aiui" {
		s.server.warn(s.Context, "device_gateway.owner_audio.enrollment_directive_rejected", s.ID, map[string]any{
			"reason": "session_kind_not_supported", "session_kind": s.sessionKind,
		})
		return true
	}
	sessionID := strings.TrimSpace(directive.GetEnrollmentSessionId())
	promptText := strings.TrimSpace(directive.GetPromptText())
	durationMS := int(directive.GetCaptureDurationMs())
	if sessionID == "" || promptText == "" || directive.GetAudioEpoch() <= 0 ||
		durationMS < minVoiceprintCaptureDurationMS || durationMS > maxVoiceprintCaptureDurationMS {
		s.server.warn(s.Context, "device_gateway.owner_audio.enrollment_directive_rejected", s.ID, map[string]any{
			"enrollment_session_id": sessionID, "audio_epoch": directive.GetAudioEpoch(),
			"duration_ms": durationMS, "reason": "invalid_directive",
		})
		return true
	}
	if currentEpoch := s.currentAudioEpoch(); currentEpoch != directive.GetAudioEpoch() {
		s.server.log(s.Context, "device_gateway.owner_audio.enrollment_directive_stale", s.ID, map[string]any{
			"enrollment_session_id": sessionID, "audio_epoch": directive.GetAudioEpoch(), "current_audio_epoch": currentEpoch,
		})
		return true
	}

	base := s.Context
	if base == nil {
		base = context.Background()
	}
	ctx, cancel := context.WithTimeout(base, ownerAudioEnrollmentOverallTimeout)
	state := &ownerAudioEnrollmentState{
		sessionID: sessionID, captureID: "capture_" + sessionID,
		promptText: promptText, phase: "PROMPTING", audioEpoch: directive.GetAudioEpoch(), durationMS: durationMS,
		playback:  make(chan ownerAudioEnrollmentPlayback, 4),
		capture:   make(chan ownerAudioEnrollmentCapture, 1),
		targetPCM: ownerAudioEnrollmentTargetPCMBytes(durationMS),
		cancel:    cancel,
	}

	s.ownerEnrollmentMu.Lock()
	if active := s.ownerEnrollment; active != nil {
		if active.sessionID == sessionID {
			s.ownerEnrollmentMu.Unlock()
			cancel()
			return true
		}
		if active.cancel != nil {
			active.cancel()
		}
	}
	s.ownerEnrollment = state
	s.ownerEnrollmentMu.Unlock()
	s.ownerEnrollmentMode.Store(true)

	s.stopAgentAudio("OWNER_AUDIO_ENROLLMENT_REQUIRED")
	s.disarmAgentAudioIdle()
	s.disarmFollowupIdle()
	s.agentStateMu.Lock()
	s.audioAwaiting = false
	s.audioStarted = false
	s.agentStateMu.Unlock()
	s.signalVoiceStateChanged()
	s.server.log(s.Context, "device_gateway.owner_audio.enrollment_started", s.ID, map[string]any{
		"enrollment_session_id": sessionID, "audio_epoch": state.audioEpoch,
		"duration_ms": durationMS, "reason_code": directive.GetReasonCode(),
	})
	go s.runOwnerAudioEnrollment(ctx, state)
	return true
}

func (s *Session) runOwnerAudioEnrollment(ctx context.Context, state *ownerAudioEnrollmentState) {
	result := "failed"
	reason := "unknown"
	defer func() { s.finishOwnerAudioEnrollment(state, result, reason) }()
	if !s.server.config.Phase6Gateway.Enabled() && s.server.agentControl == nil {
		reason = "agent_control_unavailable"
		return
	}

	if err := s.playOwnerAudioEnrollmentText(ctx, state, state.promptText, "prompt"); err != nil {
		reason = "prompt_failed"
		s.server.warn(s.Context, "device_gateway.owner_audio.prompt_failed", s.ID, map[string]any{
			"enrollment_session_id": state.sessionID, "error": err.Error(),
		})
		return
	}

	if !s.setOwnerAudioEnrollmentPhase(state, "CAPTURING", true) {
		reason = "enrollment_superseded"
		return
	}
	captureTimeout := time.Duration(state.durationMS)*time.Millisecond + ownerAudioEnrollmentCaptureSlack
	captureContext, cancelCapture := context.WithTimeout(ctx, captureTimeout)
	captured, err := s.waitOwnerAudioEnrollmentCapture(captureContext, state)
	cancelCapture()
	if err != nil {
		reason = "capture_failed"
		s.server.warn(s.Context, "device_gateway.owner_audio.capture_failed", s.ID, map[string]any{
			"enrollment_session_id": state.sessionID, "capture_id": state.captureID, "error": err.Error(),
		})
		return
	}
	capture, wavBytes, err := buildOwnerAudioEnrollmentCapturePayload(state.captureID, captured)
	if err != nil {
		reason = "capture_wav_failed"
		s.server.warn(s.Context, "device_gateway.owner_audio.capture_wav_failed", s.ID, map[string]any{
			"enrollment_session_id": state.sessionID, "capture_id": state.captureID, "error": err.Error(),
		})
		return
	}
	s.server.log(s.Context, "device_gateway.owner_audio.capture_prepared", s.ID, map[string]any{
		"enrollment_session_id": state.sessionID, "capture_id": state.captureID,
		"pcm_bytes": len(captured.pcm), "wav_bytes": wavBytes, "duration_ms": captured.durationMS,
		"source": "device-gateway-media",
	})

	if !s.setOwnerAudioEnrollmentPhase(state, "PERSISTING", false) {
		reason = "enrollment_superseded"
		return
	}
	if err := s.server.submitOwnerAudioEnrollmentCapture(ctx, s.DeviceID, state.sessionID, capture); err != nil {
		reason = "persist_failed"
		s.server.warn(s.Context, "device_gateway.owner_audio.persist_failed", s.ID, map[string]any{
			"enrollment_session_id": state.sessionID, "capture_id": state.captureID, "error": err.Error(),
		})
		return
	}

	// Persistence is the registration commit point. Confirmation playback is
	// best effort: once the owner sample is durable, a TTS failure must not put
	// the device back into enrollment or strand it outside normal dialogue.
	result, reason = "succeeded", "completed"
	if !s.setOwnerAudioEnrollmentPhase(state, "CONFIRMING", false) {
		reason = "completed_enrollment_superseded"
		return
	}
	if err := s.playOwnerAudioEnrollmentText(ctx, state, ownerAudioEnrollmentSuccessText, "success"); err != nil {
		reason = "completed_confirmation_failed"
		s.server.warn(s.Context, "device_gateway.owner_audio.confirmation_failed", s.ID, map[string]any{
			"enrollment_session_id": state.sessionID, "error": err.Error(),
		})
		return
	}
	if !s.setOwnerAudioEnrollmentPhase(state, "RESUMING", false) {
		reason = "completed_enrollment_superseded"
	}
}

func ownerAudioEnrollmentTargetPCMBytes(durationMS int) int {
	if durationMS <= 0 {
		return 0
	}
	bytesPerSecond := chatAudioSampleRateHz * chatAudioChannelCount * 2
	target := durationMS * bytesPerSecond / 1000
	return evenPCMOffset(target)
}

func buildOwnerAudioEnrollmentCapturePayload(
	captureID string,
	captured ownerAudioEnrollmentCapture,
) (ownerAudioEnrollmentCapturePayload, int, error) {
	captureID = strings.TrimSpace(captureID)
	if captureID == "" || len(captured.pcm) == 0 || len(captured.pcm)%2 != 0 {
		return ownerAudioEnrollmentCapturePayload{}, 0, errors.New("owner audio enrollment PCM is invalid")
	}
	wav, err := audio.PCM16WAV(captured.pcm, chatAudioSampleRateHz, chatAudioChannelCount)
	if err != nil {
		return ownerAudioEnrollmentCapturePayload{}, 0, err
	}
	return ownerAudioEnrollmentCapturePayload{
		captureID: captureID, audioBase64: base64.StdEncoding.EncodeToString(wav), contentType: "audio/wav",
	}, len(wav), nil
}

// routeOwnerAudioEnrollmentPCM is the only enrollment hook on the microphone
// data path. It suppresses prompt/confirmation echo and, only while CAPTURING,
// copies the already-arriving Gateway PCM into a bounded device-local sample.
// No MCP recording task or device asset upload is involved.
func (s *Session) routeOwnerAudioEnrollmentPCM(pcm []byte) bool {
	if s == nil || !s.ownerEnrollmentMode.Load() {
		return false
	}
	s.ownerEnrollmentMu.Lock()
	state := s.ownerEnrollment
	if state == nil {
		s.ownerEnrollmentMu.Unlock()
		return false
	}
	if state.phase != "CAPTURING" || state.captured || len(pcm) == 0 || state.targetPCM <= 0 {
		s.ownerEnrollmentMu.Unlock()
		return true
	}
	remaining := state.targetPCM - len(state.capturePCM)
	if remaining <= 0 {
		s.ownerEnrollmentMu.Unlock()
		return true
	}
	if len(pcm) > remaining {
		pcm = pcm[:remaining]
	}
	if len(pcm)%2 != 0 {
		pcm = pcm[:len(pcm)-1]
	}
	firstFrame := len(state.capturePCM) == 0
	state.capturePCM = append(state.capturePCM, pcm...)
	if firstFrame && len(state.capturePCM) > 0 && s.server != nil {
		s.server.log(s.Context, "device_gateway.owner_audio.capture_pcm_started", s.ID, map[string]any{
			"enrollment_session_id": state.sessionID, "capture_id": state.captureID,
			"first_frame_bytes": len(pcm), "target_pcm_bytes": state.targetPCM,
			"source": "gateway_media_uplink",
		})
	}
	if len(state.capturePCM) < state.targetPCM {
		s.ownerEnrollmentMu.Unlock()
		return true
	}
	state.captured = true
	capturedAt := time.Now()
	durationMS := int64(len(state.capturePCM)) * 1000 /
		int64(chatAudioSampleRateHz*chatAudioChannelCount*2)
	result := ownerAudioEnrollmentCapture{
		pcm: append([]byte(nil), state.capturePCM...), durationMS: durationMS,
	}
	capture := state.capture
	sessionID, captureID := state.sessionID, state.captureID
	startedAt := state.captureAt
	s.ownerEnrollmentMu.Unlock()

	select {
	case capture <- result:
	default:
	}
	if s.server != nil {
		s.server.log(s.Context, "device_gateway.owner_audio.capture_completed", s.ID, map[string]any{
			"enrollment_session_id": sessionID, "capture_id": captureID,
			"pcm_bytes": len(result.pcm), "duration_ms": durationMS,
			"wall_duration_ms": capturedAt.Sub(startedAt).Milliseconds(), "source": "gateway_uplink_pcm",
		})
	}
	return true
}

func (s *Session) waitOwnerAudioEnrollmentCapture(
	ctx context.Context,
	state *ownerAudioEnrollmentState,
) (ownerAudioEnrollmentCapture, error) {
	if state == nil || state.capture == nil || state.targetPCM <= 0 {
		return ownerAudioEnrollmentCapture{}, errors.New("owner audio enrollment capture is unavailable")
	}
	select {
	case captured := <-state.capture:
		if len(captured.pcm) != state.targetPCM || len(captured.pcm)%2 != 0 {
			return ownerAudioEnrollmentCapture{}, fmt.Errorf(
				"owner audio enrollment PCM is incomplete: got %d want %d", len(captured.pcm), state.targetPCM)
		}
		return captured, nil
	case <-ctx.Done():
		return ownerAudioEnrollmentCapture{}, ctx.Err()
	}
}

func (s *Session) playOwnerAudioEnrollmentText(
	ctx context.Context,
	state *ownerAudioEnrollmentState,
	text string,
	purpose string,
) error {
	text = strings.TrimSpace(text)
	if state == nil || text == "" {
		return errors.New("owner audio enrollment text is empty")
	}
	promptContext, cancelPrompt := context.WithTimeout(ctx, ownerAudioEnrollmentPromptTimeout)
	var response *agentv1.SynthesizePromptResponse
	var err error
	if s.server.config.Phase6Gateway.Enabled() {
		response, err = s.synthesizePhase6OwnerPrompt(promptContext, text, "owner-enrollment-"+purpose+":"+state.sessionID)
	} else {
		response, err = s.server.agentControl.SynthesizePrompt(promptContext, agentclient.Scope{
			DeviceID: s.DeviceID, SessionID: s.ID, TraceID: s.TraceID, Locale: "zh-CN",
		}, text, s.currentSelectedTTSVoiceID(), "owner-enrollment-"+purpose+":"+state.sessionID)
	}
	cancelPrompt()
	if err != nil {
		return fmt.Errorf("synthesize %s: %w", purpose, err)
	}
	if !strings.EqualFold(strings.TrimSpace(response.GetEncoding()), "PCM_S16LE") || response.GetSampleRateHz() == 0 ||
		response.GetChannelCount() == 0 || len(response.GetPcm()) == 0 {
		return fmt.Errorf("invalid %s PCM", purpose)
	}
	bytesPerSecond := int64(response.GetSampleRateHz()) * int64(response.GetChannelCount()) * 2
	playbackDuration := time.Duration(int64(len(response.GetPcm())) * int64(time.Second) / bytesPerSecond)
	deliveryID := "owner_enroll_" + purpose + "_" + state.sessionID

	s.ownerEnrollmentMu.Lock()
	if s.ownerEnrollment != state {
		s.ownerEnrollmentMu.Unlock()
		return errors.New("owner audio enrollment was superseded")
	}
	state.deliveryID = deliveryID
	drainOwnerAudioEnrollmentPlayback(state.playback)
	s.ownerEnrollmentMu.Unlock()

	directPCM := s.useWebSocketPCMStream() && s.mediaTransportAvailable()
	if directPCM {
		if err := s.deliverOwnerAudioEnrollmentPCM(ctx, deliveryID, response.GetPcm(), response.GetSampleRateHz(), response.GetChannelCount()); err != nil {
			return fmt.Errorf("deliver %s direct PCM: %w", purpose, err)
		}
	} else {
		wav, wavErr := audio.PCM16WAV(response.GetPcm(), int(response.GetSampleRateHz()), int(response.GetChannelCount()))
		if wavErr != nil {
			return fmt.Errorf("encode %s WAV: %w", purpose, wavErr)
		}
		if _, deliveryErr := s.server.SendTTSResultForDelivery(s.ID, "", deliveryID, wav, "audio/wav"); deliveryErr != nil {
			return fmt.Errorf("deliver %s WAV: %w", purpose, deliveryErr)
		}
	}
	s.markPlaybackAudioWindow(playbackDuration, text)
	s.server.log(s.Context, "device_gateway.owner_audio.playback_sent", s.ID, map[string]any{
		"enrollment_session_id": state.sessionID, "delivery_id": deliveryID, "purpose": purpose,
		"transport":   map[bool]string{true: "direct_pcm", false: "wav_url"}[directPCM],
		"audio_bytes": len(response.GetPcm()), "duration_ms": playbackDuration.Milliseconds(),
	})
	// URL playback on older devices cannot preserve delivery_id end-to-end, so
	// only direct PCM may require correlated device feedback.
	if err := s.waitOwnerAudioEnrollmentPlayback(ctx, state, playbackDuration, directPCM && s.playbackFeedbackEnabled()); err != nil {
		return fmt.Errorf("play %s: %w", purpose, err)
	}
	return nil
}

func drainOwnerAudioEnrollmentPlayback(playback chan ownerAudioEnrollmentPlayback) {
	for playback != nil {
		select {
		case <-playback:
		default:
			return
		}
	}
}

func (s *Session) deliverOwnerAudioEnrollmentPCM(
	ctx context.Context,
	deliveryID string,
	pcm []byte,
	sampleRate uint32,
	channels uint32,
) error {
	if s == nil || strings.TrimSpace(deliveryID) == "" || len(pcm) == 0 || sampleRate == 0 || channels == 0 {
		return errors.New("invalid owner audio enrollment PCM")
	}
	if !s.useWebSocketPCMStream() || !s.mediaTransportAvailable() {
		return errMediaWebSocketUnavailable
	}
	generation := s.ownerAudioEnrollmentPlaybackGeneration()
	streamID := newID("owner-enrollment-pcm")
	cid, rid := s.currentInteractionIDs()
	if err := s.writeMediaJSON(robot.PCMStreamStartFrame(
		cid, rid, streamID, deliveryID, sampleRate, channels, generation, true,
		s.param.PCMStreamOutputLane, uint32(agentv1.OutputLane_OUTPUT_STATUS),
	)); err != nil {
		return err
	}

	frameBytes := pcmStreamFrameBytes(sampleRate, channels)
	blockAlign := int(channels) * 2
	if frameBytes <= 0 || blockAlign <= 0 || frameBytes%blockAlign != 0 {
		_ = s.writeMediaJSON(robot.PCMStreamCancelFrame(streamID, deliveryID, "INVALID_PCM_FORMAT"))
		return errors.New("invalid owner audio enrollment PCM format")
	}
	pacing := pcmStreamPacingLedger{}
	chunkSeq := uint64(0)
	for offset := 0; offset < len(pcm); offset += frameBytes {
		end := offset + frameBytes
		if end > len(pcm) {
			end = len(pcm)
		}
		framePCM := pcm[offset:end]
		frameDuration := pcm16PlaybackDuration(framePCM, sampleRate, channels)
		if delay := pacing.delay(time.Now(), frameDuration, pcmStreamMaxAhead); delay > 0 {
			timer := time.NewTimer(delay)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				_ = s.writeMediaJSON(robot.PCMStreamCancelFrame(streamID, deliveryID, "ENROLLMENT_CANCELLED"))
				return ctx.Err()
			}
		}
		chunkSeq++
		if err := s.writeMediaPCMFrame(framePCM, generation, chunkSeq, 0); err != nil {
			_ = s.writeMediaJSON(robot.PCMStreamCancelFrame(streamID, deliveryID, "PCM_WRITE_FAILED"))
			return err
		}
		pacing = pacing.recorded(time.Now(), frameDuration)
	}
	if err := s.writeMediaJSON(robot.PCMStreamEndFrame(streamID, deliveryID, true)); err != nil {
		return err
	}
	return nil
}

func (s *Session) ownerAudioEnrollmentPlaybackGeneration() uint64 {
	s.agentStateMu.Lock()
	defer s.agentStateMu.Unlock()
	if s.server != nil && s.server.config.Phase6Gateway.Enabled() {
		return s.nextPhase6DeviceFenceLocked()
	}
	generation := s.playbackGeneration
	if generation == 0 {
		// Agent TTS Ready normally establishes generation 1 before enrollment.
		// Keep the same baseline for an older runtime that omitted Ready; do not
		// advance the generation or future generation-1 dialogue would be stale.
		generation = 1
		s.playbackGeneration = generation
		if s.playbackGenerationSeen < generation {
			s.playbackGenerationSeen = generation
		}
	}
	return generation
}

func (s *Session) waitOwnerAudioEnrollmentPlayback(
	ctx context.Context,
	state *ownerAudioEnrollmentState,
	duration time.Duration,
	requireFeedback bool,
) error {
	if !requireFeedback {
		timer := time.NewTimer(duration + ownerAudioEnrollmentPlaybackGuard)
		defer timer.Stop()
		select {
		case <-timer.C:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	timer := time.NewTimer(duration + ownerAudioEnrollmentPlaybackSlack)
	defer timer.Stop()
	for {
		select {
		case observation := <-state.playback:
			switch observation.state {
			case "completed":
				return nil
			case "cancelled", "failed":
				return fmt.Errorf("device playback %s: %s", observation.state, observation.reasonCode)
			}
		case <-timer.C:
			return errors.New("device playback completion timed out")
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (s *Session) handleOwnerAudioEnrollmentPlayback(deliveryID, state, reasonCode string) bool {
	if s == nil {
		return false
	}
	deliveryID = strings.TrimSpace(deliveryID)
	s.ownerEnrollmentMu.Lock()
	active := s.ownerEnrollment
	if active == nil || active.deliveryID == "" || active.deliveryID != deliveryID ||
		(active.phase != "PROMPTING" && active.phase != "CONFIRMING") {
		s.ownerEnrollmentMu.Unlock()
		return false
	}
	playback := active.playback
	s.ownerEnrollmentMu.Unlock()
	observation := ownerAudioEnrollmentPlayback{state: strings.ToLower(strings.TrimSpace(state)), reasonCode: strings.TrimSpace(reasonCode)}
	select {
	case playback <- observation:
	default:
	}
	return true
}

func (s *Session) setOwnerAudioEnrollmentPhase(state *ownerAudioEnrollmentState, phase string, captureActive bool) bool {
	s.ownerEnrollmentMu.Lock()
	if s.ownerEnrollment != state {
		s.ownerEnrollmentMu.Unlock()
		return false
	}
	state.phase = phase
	if phase == "CAPTURING" {
		state.capturePCM = state.capturePCM[:0]
		state.captured = false
		state.captureAt = time.Now()
		drainOwnerAudioEnrollmentCapture(state.capture)
	}
	s.ownerEnrollmentMu.Unlock()
	s.signalVoiceStateChanged()
	if s.server != nil {
		s.server.log(s.Context, "device_gateway.owner_audio.phase_changed", s.ID, map[string]any{
			"enrollment_session_id": state.sessionID, "phase": phase, "capture_active": captureActive,
		})
	}
	return true
}

func drainOwnerAudioEnrollmentCapture(capture chan ownerAudioEnrollmentCapture) {
	for capture != nil {
		select {
		case <-capture:
		default:
			return
		}
	}
}

func (s *Session) ownerAudioEnrollmentActive() bool {
	return s != nil && s.ownerEnrollmentMode.Load()
}

func (s *Session) finishOwnerAudioEnrollment(state *ownerAudioEnrollmentState, result, reason string) {
	if s == nil || state == nil {
		return
	}
	s.disarmAgentAudioIdle()
	s.disarmFollowupIdle()
	resumed := false
	s.ownerEnrollmentMu.Lock()
	if s.ownerEnrollment != state {
		s.ownerEnrollmentMu.Unlock()
		return
	}
	// Keep enrollment PCM routing active while the shared continuous-dialogue
	// rearm installs the normal listener. This leaves no frame-sized gap in
	// which microphone audio can enter a half-restored Agent turn. The identity
	// check and rearm share this critical section, so a superseded enrollment
	// can never rearm the replacement session.
	if result == "succeeded" {
		_, resumed = s.resumeNormalAgentAudioAfterOwnerEnrollment()
	}
	s.ownerEnrollment = nil
	s.ownerEnrollmentMode.Store(false)
	s.ownerEnrollmentMu.Unlock()
	if state.cancel != nil {
		state.cancel()
	}
	if !resumed {
		s.agentStateMu.Lock()
		s.captureActive = false
		s.audioAwaiting = false
		s.audioStarted = false
		s.agentStateMu.Unlock()
		s.signalVoiceStateChanged()
		cid, rid := s.currentInteractionIDs()
		_ = s.writeJSON(robot.FinishFrame(cid, rid))
	}
	s.server.log(s.Context, "device_gateway.owner_audio.enrollment_finished", s.ID, map[string]any{
		"enrollment_session_id": state.sessionID, "capture_id": state.captureID,
		"result": result, "reason": reason, "dialogue_resumed": resumed,
	})
}

func (s *Session) resumeNormalAgentAudioAfterOwnerEnrollment() (int64, bool) {
	if s == nil || s.Context == nil || s.Context.Err() != nil ||
		!s.currentInteractionContinuous() || !s.mediaTransportAvailable() {
		return 0, false
	}
	audioEpoch, rearmed := s.rearmContinuousAgentAudio()
	if !rearmed {
		return audioEpoch, false
	}
	s.signalVoiceStateChanged()
	s.armFollowupIdle(audioEpoch, "owner_audio_enrollment_completed")
	s.server.log(s.Context, "device_gateway.owner_audio.dialogue_resumed", s.ID, map[string]any{
		"audio_epoch": audioEpoch,
	})
	return audioEpoch, true
}

func (s *Server) submitOwnerAudioEnrollmentCapture(
	ctx context.Context,
	deviceID string,
	sessionID string,
	capture ownerAudioEnrollmentCapturePayload,
) error {
	body, err := json.Marshal(map[string]string{
		"capture_id":   capture.captureID,
		"audio_base64": capture.audioBase64, "content_type": capture.contentType,
	})
	if err != nil {
		return err
	}
	request, err := s.ownerAudioManagementRequest(ctx, http.MethodPut, deviceID,
		"/owner-audio-enrollment-sessions/"+url.PathEscape(sessionID)+"/capture", bytes.NewReader(body))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, 64<<10))
	if err != nil {
		return err
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("owner audio enrollment completion status %d: %s", response.StatusCode, strings.TrimSpace(string(raw)))
	}
	return nil
}

func (s *Server) ownerAudioManagementRequest(ctx context.Context, method, deviceID, suffix string, body io.Reader) (*http.Request, error) {
	base := strings.TrimRight(strings.TrimSpace(s.config.Phase6Gateway.SpeechIdentityHTTPURL), "/")
	if base == "" {
		return nil, fmt.Errorf("speech identity management URL is not configured")
	}
	target := base + "/internal/consumer/v1/devices/" + url.PathEscape(deviceID) + suffix
	request, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, err
	}
	if token := strings.TrimSpace(s.config.InternalToken); token != "" {
		request.Header.Set(internalTokenHeader, token)
	}
	return request, nil
}
