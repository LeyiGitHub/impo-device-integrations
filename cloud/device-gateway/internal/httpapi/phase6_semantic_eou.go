package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode"

	speechidentityv1 "device-gateway/api/gen/speechidentity/v1"
	"device-gateway/internal/config"
	"device-gateway/internal/phase6"
	"google.golang.org/protobuf/proto"
)

const (
	phase6SemanticEOUMinFinalizeSilence = 300 * time.Millisecond
	phase6SemanticEOUMaxResponseBytes   = 16 << 10
	phase6SemanticEOUPolicyVersion      = "turn_detector_v1.provider_endpoint.v2"
)

type phase6SemanticEOUClassification struct {
	IsComplete    bool
	ModelComplete bool
	Probability   float64
	Threshold     float64
	Language      string
	GuardReason   string
	LatencyMS     float64
}

type phase6SemanticEOUClassifier interface {
	Classify(context.Context, string, int, bool) (phase6SemanticEOUClassification, error)
}

type phase6SemanticEOUHTTPClient struct {
	endpoint string
	token    string
	client   *http.Client
}

func newPhase6SemanticEOUHTTPClient(baseURL, token string) *phase6SemanticEOUHTTPClient {
	return &phase6SemanticEOUHTTPClient{
		endpoint: strings.TrimRight(strings.TrimSpace(baseURL), "/") + "/predict",
		token:    strings.TrimSpace(token),
		client:   &http.Client{},
	}
}

func (c *phase6SemanticEOUHTTPClient) Classify(
	ctx context.Context,
	text string,
	vadSilenceMS int,
	providerEndpoint bool,
) (phase6SemanticEOUClassification, error) {
	if c == nil || strings.TrimSpace(c.endpoint) == "" {
		return phase6SemanticEOUClassification{}, errors.New("semantic EOU endpoint is not configured")
	}
	payloadFields := map[string]any{
		"text":               strings.TrimSpace(text),
		"language":           "zh",
		"apply_zh_guard":     true,
		"return_model_input": false,
	}
	if !providerEndpoint {
		payloadFields["vad_silence_ms"] = max(vadSilenceMS, 0)
	}
	payload, err := json.Marshal(payloadFields)
	if err != nil {
		return phase6SemanticEOUClassification{}, fmt.Errorf("encode semantic EOU request: %w", err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(payload))
	if err != nil {
		return phase6SemanticEOUClassification{}, fmt.Errorf("create semantic EOU request: %w", err)
	}
	request.Header.Set("Content-Type", "application/json")
	if c.token != "" {
		request.Header.Set("Authorization", "Bearer "+c.token)
	}
	response, err := c.client.Do(request)
	if err != nil {
		return phase6SemanticEOUClassification{}, fmt.Errorf("call semantic EOU detector: %w", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, phase6SemanticEOUMaxResponseBytes+1))
	if err != nil {
		return phase6SemanticEOUClassification{}, fmt.Errorf("read semantic EOU response: %w", err)
	}
	if len(body) > phase6SemanticEOUMaxResponseBytes {
		return phase6SemanticEOUClassification{}, errors.New("semantic EOU response exceeds 16 KiB")
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return phase6SemanticEOUClassification{}, fmt.Errorf("semantic EOU detector returned HTTP %d", response.StatusCode)
	}
	var result struct {
		IsComplete    bool    `json:"is_complete"`
		ModelComplete bool    `json:"model_is_complete"`
		Probability   float64 `json:"eou_probability"`
		Threshold     float64 `json:"threshold"`
		Language      string  `json:"language"`
		GuardReason   *string `json:"guard_reason"`
		LatencyMS     float64 `json:"latency_ms"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return phase6SemanticEOUClassification{}, fmt.Errorf("decode semantic EOU response: %w", err)
	}
	guardReason := ""
	if result.GuardReason != nil {
		guardReason = strings.TrimSpace(*result.GuardReason)
	}
	return phase6SemanticEOUClassification{
		IsComplete: result.IsComplete, ModelComplete: result.ModelComplete,
		Probability: result.Probability, Threshold: result.Threshold,
		Language: strings.TrimSpace(result.Language), GuardReason: guardReason,
		LatencyMS: result.LatencyMS,
	}, nil
}

type phase6SemanticEOUState struct {
	mu                sync.Mutex
	clientTurnID      string
	generation        uint64
	accumulator       phase6SemanticEOUTranscriptAccumulator
	latest            phase6FinalASRInput
	hardDeadline      time.Time
	lastActivityAt    time.Time
	vocativeAt        time.Time
	vocativeCancelled bool
	holdDeadline      time.Time
	holdWindow        time.Duration
	timer             *time.Timer
	admitted          bool
	closed            bool
}

type phase6SemanticEOUTranscriptAccumulator struct {
	committedText     string
	activeUtteranceID string
	activeHypothesis  string
}

func (a *phase6SemanticEOUTranscriptAccumulator) Merge(utteranceID, transcript string) string {
	incoming := strings.TrimSpace(transcript)
	if incoming == "" {
		return a.Text()
	}
	utteranceID = strings.TrimSpace(utteranceID)
	if utteranceID == "" {
		a.committedText = mergePhase6SemanticEOUTranscript(a.Text(), incoming)
		a.activeUtteranceID = ""
		a.activeHypothesis = ""
		return a.committedText
	}
	if a.activeUtteranceID != utteranceID {
		a.committedText = a.Text()
		a.activeUtteranceID = utteranceID
	}
	a.activeHypothesis = incoming
	return a.Text()
}

func (a phase6SemanticEOUTranscriptAccumulator) Text() string {
	return mergePhase6SemanticEOUTranscript(a.committedText, a.activeHypothesis)
}

func (s *Session) queuePhase6SemanticEOU(input phase6FinalASRInput) {
	if s.debugVoiceBlocked() {
		return
	}
	if s == nil || s.server == nil || strings.TrimSpace(input.ClientTurnID) == "" || strings.TrimSpace(input.Text) == "" {
		return
	}
	input.KWSAudioEnd = s.phase6KWSWatermark()
	now := time.Now()
	vadSilenceMS, measured := s.phase6SemanticEOUVADSilenceMS(input.AudioEpoch, now)
	s.agentStateMu.Lock()
	var recallSeed *phase6SemanticEOUTranscriptAccumulator
	if r := s.phase6Recall; r != nil && r.claimed && r.audioEpoch == input.AudioEpoch && r.transcript.Text() == input.Text {
		copy := r.transcript
		recallSeed = &copy
	}
	s.agentStateMu.Unlock()
	state := &s.phase6SemanticEOU
	state.mu.Lock()
	if state.closed {
		state.mu.Unlock()
		return
	}
	if state.clientTurnID != input.ClientTurnID || state.admitted {
		seed := state.accumulator
		seedValid := state.clientTurnID == "" && state.latest.AudioEpoch == input.AudioEpoch
		state.resetLocked(input.ClientTurnID)
		if seedValid {
			state.accumulator = seed
		}
		if recallSeed != nil {
			state.accumulator = *recallSeed
			input.Text = recallSeed.activeHypothesis
		}
	}
	previous := state.accumulator.Text()
	if previous != "" {
		mergePhase6AttentionRange(state.latest, &input)
	}
	input.Text = state.accumulator.Merge(input.UtteranceID, input.Text)
	vocative := s.phase6StandaloneVocative(input.Text)
	if !vocative {
		state.vocativeAt = time.Time{}
		state.vocativeCancelled = false
	} else if state.vocativeAt.IsZero() {
		state.vocativeAt = now
	}
	vocativeAt, vocativeCancelled := state.vocativeAt, state.vocativeCancelled
	if input.Text != previous || state.hardDeadline.IsZero() {
		state.hardDeadline = now.Add(s.phase6SemanticEOUHoldMax())
	}
	state.generation++
	generation := state.generation
	state.holdWindow = 0
	state.latest = clonePhase6FinalASRInput(input)
	state.lastActivityAt = now
	state.admitted = false
	if state.timer != nil {
		state.timer.Stop()
		state.timer = nil
	}
	hardDeadline := state.hardDeadline
	state.mu.Unlock()
	if s.checkPhase6InputLimit(input) {
		return
	}

	s.server.trace(s.Context, "device_gateway.phase6.semantic_eou.request", s.ID, map[string]any{
		"client_turn_id": input.ClientTurnID, "audio_epoch": input.AudioEpoch,
		"revision": input.Revision, "utterance_id": input.UtteranceID,
		"text_bytes": len(input.Text), "vad_silence_ms": vadSilenceMS,
		"text":                 input.Text,
		"vad_silence_measured": measured, "hard_deadline_unix_ms": hardDeadline.UnixMilli(),
		"policy": phase6SemanticEOUPolicyVersion,
	})
	if vocative {
		if vocativeCancelled {
			return
		}
		s.holdPhase6SemanticEOU(input.ClientTurnID, generation, max(time.Until(vocativeAt.Add(time.Second)), 0), "standalone_vocative")
		return
	}
	go s.classifyPhase6SemanticEOU(input.ClientTurnID, generation, input.Text, vadSilenceMS, measured, phase6TrustedProviderEndpoint(input.SpeechIdentityFinal))
}

func (s *Session) classifyPhase6SemanticEOU(
	clientTurnID string,
	generation uint64,
	text string,
	vadSilenceMS int,
	measured bool,
	providerEndpoint bool,
) {
	classifier := s.server.phase6SemanticEOU
	if classifier == nil {
		s.failOpenPhase6SemanticEOU(clientTurnID, generation, "semantic_eou_unconfigured", errors.New("semantic EOU classifier unavailable"))
		return
	}
	timeout := s.server.config.Phase6Gateway.SemanticEOUTimeout
	if timeout <= 0 {
		timeout = config.DefaultPhase6SemanticEOUTimeout
	}
	ctx, cancel := context.WithTimeout(s.Context, timeout)
	started := time.Now()
	result, err := classifier.Classify(ctx, text, vadSilenceMS, providerEndpoint)
	cancel()
	if err != nil {
		reason := "semantic_eou_detector_failed"
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			reason = "semantic_eou_detector_timeout"
		}
		s.failOpenPhase6SemanticEOU(clientTurnID, generation, reason, err)
		return
	}
	fields := map[string]any{
		"client_turn_id": clientTurnID, "is_complete": result.IsComplete,
		"provider_endpoint": providerEndpoint, "acoustic_guard_applied": !providerEndpoint,
		"model_is_complete": result.ModelComplete, "eou_probability": result.Probability,
		"threshold": result.Threshold, "language": result.Language,
		"guard_reason": result.GuardReason, "vad_silence_ms": vadSilenceMS,
		"vad_silence_measured": measured, "detector_latency_ms": result.LatencyMS,
		"round_trip_ms": time.Since(started).Milliseconds(), "policy": phase6SemanticEOUPolicyVersion,
	}
	s.server.trace(s.Context, "device_gateway.phase6.semantic_eou.decision", s.ID, fields)
	s.writeDevConsoleRuntimeEvent("semantic_eou", fields)
	if result.IsComplete && (providerEndpoint || measured && time.Duration(vadSilenceMS)*time.Millisecond >= phase6SemanticEOUMinFinalizeSilence) {
		s.admitPhase6SemanticEOU(clientTurnID, generation, "semantic_eou_complete")
		return
	}
	reason := firstNonEmpty(result.GuardReason, "semantic_eou_hold")
	window := s.phase6SemanticEOUWeakHold()
	if !providerEndpoint && (!measured || time.Duration(vadSilenceMS)*time.Millisecond < phase6SemanticEOUMinFinalizeSilence) ||
		result.GuardReason == "vad_silence_too_short" || result.Threshold > 0 && result.Probability < result.Threshold/10 {
		window = s.phase6SemanticEOUStrongHold()
		reason = firstNonEmpty(result.GuardReason, "semantic_eou_strong_hold")
	}
	s.holdPhase6SemanticEOU(clientTurnID, generation, window, reason)
	if providerEndpoint && result.GuardReason == "" {
		s.refinePhase6SemanticEOU(clientTurnID, generation, text)
	}
}

func (s *Session) failOpenPhase6SemanticEOU(clientTurnID string, generation uint64, reason string, err error) {
	if s == nil || s.server == nil {
		return
	}
	fields := map[string]any{
		"client_turn_id": clientTurnID, "reason": reason,
		"status": string(phase6.TerminalStatusUnevaluable), "policy": phase6SemanticEOUPolicyVersion,
	}
	if err != nil {
		fields["error"] = err.Error()
	}
	s.server.warn(s.Context, "device_gateway.phase6.semantic_eou.fail_open", s.ID, fields)
	s.writeDevConsoleRuntimeEvent("semantic_eou", fields)
	s.admitPhase6SemanticEOU(clientTurnID, generation, reason)
}

func (s *Session) holdPhase6SemanticEOU(clientTurnID string, generation uint64, window time.Duration, reason string) {
	if s == nil || s.server == nil {
		return
	}
	state := &s.phase6SemanticEOU
	now := time.Now()
	state.mu.Lock()
	if state.closed || state.admitted || state.clientTurnID != clientTurnID || state.generation != generation {
		state.mu.Unlock()
		return
	}
	state.holdWindow = window
	deadline := now.Add(window)
	if !state.hardDeadline.IsZero() && deadline.After(state.hardDeadline) {
		deadline = state.hardDeadline
	}
	state.holdDeadline = deadline
	delay := max(time.Until(deadline), 0)
	if state.timer != nil {
		state.timer.Stop()
	}
	state.timer = time.AfterFunc(delay, func() {
		s.admitPhase6SemanticEOU(clientTurnID, generation, "semantic_eou_hold_expired")
	})
	state.mu.Unlock()
	s.server.trace(s.Context, "device_gateway.phase6.semantic_eou.hold", s.ID, map[string]any{
		"client_turn_id": clientTurnID, "reason": reason,
		"hold_ms": delay.Milliseconds(), "deadline_unix_ms": deadline.UnixMilli(),
		"policy": phase6SemanticEOUPolicyVersion,
	})
}

func (s *Session) admitPhase6SemanticEOU(clientTurnID string, generation uint64, reason string) {
	if s == nil || s.server == nil {
		return
	}
	state := &s.phase6SemanticEOU
	state.mu.Lock()
	if state.closed || state.admitted || state.clientTurnID != clientTurnID || state.generation != generation {
		state.mu.Unlock()
		return
	}
	input := clonePhase6FinalASRInput(state.latest)
	input.Text = state.accumulator.Text()
	input.EOUReason = reason
	input.SemanticEOUAdmitted = true
	state.admitted = true
	state.generation++
	if state.timer != nil {
		state.timer.Stop()
		state.timer = nil
	}
	state.mu.Unlock()

	s.agentStateMu.Lock()
	current := s.agentTurnID == clientTurnID && !s.agentTurnAdmitted && strings.TrimSpace(s.agentRunID) == ""
	s.agentStateMu.Unlock()
	if !current {
		s.server.trace(s.Context, "device_gateway.phase6.semantic_eou.stale_admission", s.ID, map[string]any{
			"client_turn_id": clientTurnID, "reason": reason, "policy": phase6SemanticEOUPolicyVersion,
		})
		return
	}
	// Admission starts an entire streaming turn, not one dependency RPC.
	// processPhase6FinalASR owns TurnTimeout and the local recall/cancel scope;
	// a RequestTimeout parent here would silently truncate that longer budget.
	s.server.log(s.Context, "device_gateway.phase6.semantic_eou.admit", s.ID, map[string]any{
		"client_turn_id": clientTurnID, "audio_epoch": input.AudioEpoch,
		"revision": input.Revision, "text_bytes": len(input.Text), "reason": reason,
		"text":   input.Text,
		"policy": phase6SemanticEOUPolicyVersion,
	})
	if s.processPhase6FinalASR(s.Context, input) {
		s.markPhase6FinalSubmitted(clientTurnID)
	}
}

func (s *Session) refreshPhase6SemanticEOUVoiceActivity(activityAt time.Time, audioEpoch int64) {
	if s == nil || s.server == nil || activityAt.IsZero() || audioEpoch <= 0 {
		return
	}
	// Match V1: acoustic energy alone must not invalidate a pending classifier.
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
	if s.observePhase6InputVoice(activityAt, audioEpoch) {
		return
	}
	state := &s.phase6SemanticEOU
	state.mu.Lock()
	if state.closed || state.admitted || state.clientTurnID == "" || state.latest.AudioEpoch != audioEpoch ||
		state.lastActivityAt.IsZero() || activityAt.Sub(state.lastActivityAt) < semanticEOUVoiceActivityMinInterval {
		state.mu.Unlock()
		return
	}
	if !state.vocativeAt.IsZero() {
		state.vocativeCancelled = true
		state.generation++
		if state.timer != nil {
			state.timer.Stop()
			state.timer = nil
		}
		state.lastActivityAt = activityAt
		state.mu.Unlock()
		return
	}
	state.lastActivityAt = activityAt
	state.generation++
	generation := state.generation
	clientTurnID := state.clientTurnID
	window := state.holdWindow
	if window <= 0 {
		window = s.phase6SemanticEOUStrongHold()
	}
	state.holdWindow = window
	deadline := activityAt.Add(window)
	if !state.hardDeadline.IsZero() && deadline.After(state.hardDeadline) {
		deadline = state.hardDeadline
	}
	state.holdDeadline = deadline
	delay := max(time.Until(deadline), 0)
	if state.timer != nil {
		state.timer.Stop()
	}
	state.timer = time.AfterFunc(delay, func() {
		s.admitPhase6SemanticEOU(clientTurnID, generation, "semantic_eou_voice_activity_expired")
	})
	state.mu.Unlock()
	s.server.trace(s.Context, "device_gateway.phase6.semantic_eou.voice_activity", s.ID, map[string]any{
		"client_turn_id": clientTurnID, "audio_epoch": audioEpoch,
		"hold_ms": delay.Milliseconds(), "policy": phase6SemanticEOUPolicyVersion,
	})
}

func (s *Session) closePhase6SemanticEOU(reason string) {
	if s == nil {
		return
	}
	state := &s.phase6SemanticEOU
	state.mu.Lock()
	state.closed = true
	state.generation++
	if state.timer != nil {
		state.timer.Stop()
		state.timer = nil
	}
	state.mu.Unlock()
	if s.server != nil {
		s.server.trace(s.Context, "device_gateway.phase6.semantic_eou.closed", s.ID, map[string]any{"reason": reason})
	}
}

func (s *Session) phase6SemanticEOUVADSilenceMS(audioEpoch int64, now time.Time) (int, bool) {
	if s == nil || audioEpoch <= 0 {
		return 0, false
	}
	s.audioLogMu.Lock()
	snapshot := s.asrEndpointTrace.snapshot(now, audioEpoch)
	s.audioLogMu.Unlock()
	if !snapshot.hasLastEffectiveSpeech {
		return 0, false
	}
	return int(snapshot.lastEffectiveSpeechToFinal.Milliseconds()), true
}

func (s *Session) phase6SemanticEOUWeakHold() time.Duration {
	if s != nil && s.server != nil && s.server.config.Phase6Gateway.SemanticEOUWeakHold > 0 {
		return s.server.config.Phase6Gateway.SemanticEOUWeakHold
	}
	return config.DefaultPhase6SemanticEOUWeakHoldWindow
}

func (s *Session) phase6SemanticEOUStrongHold() time.Duration {
	if s != nil && s.server != nil && s.server.config.Phase6Gateway.SemanticEOUStrongHold > 0 {
		return s.server.config.Phase6Gateway.SemanticEOUStrongHold
	}
	return config.DefaultPhase6SemanticEOUStrongHoldWindow
}

func (s *Session) phase6SemanticEOUHoldMax() time.Duration {
	if s != nil && s.server != nil && s.server.config.Phase6Gateway.SemanticEOUHoldMax > 0 {
		return s.server.config.Phase6Gateway.SemanticEOUHoldMax
	}
	return config.DefaultPhase6SemanticEOUHoldMaxDuration
}

func (s *phase6SemanticEOUState) resetLocked(clientTurnID string) {
	s.vocativeAt = time.Time{}
	s.vocativeCancelled = false
	if s.timer != nil {
		s.timer.Stop()
	}
	s.clientTurnID = strings.TrimSpace(clientTurnID)
	s.generation++
	s.accumulator = phase6SemanticEOUTranscriptAccumulator{}
	s.latest = phase6FinalASRInput{}
	s.lastActivityAt = time.Time{}
	s.hardDeadline = time.Time{}
	s.holdWindow = 0
	s.holdDeadline = time.Time{}
	s.timer = nil
	s.admitted = false
}

func clonePhase6FinalASRInput(input phase6FinalASRInput) phase6FinalASRInput {
	if input.SpeechIdentityFinal != nil {
		input.SpeechIdentityFinal = proto.Clone(input.SpeechIdentityFinal).(*speechidentityv1.RecognizeEvent)
	}
	return input
}

func mergePhase6SemanticEOUTranscript(pendingText, incomingText string) string {
	pending := strings.TrimSpace(pendingText)
	incoming := strings.TrimSpace(incomingText)
	if pending == "" {
		return incoming
	}
	if incoming == "" {
		return pending
	}
	if normalizePhase6SemanticEOUText(pending) == normalizePhase6SemanticEOUText(incoming) {
		if len([]rune(incoming)) >= len([]rune(pending)) {
			return incoming
		}
		return pending
	}
	if strings.HasPrefix(incoming, pending) {
		return incoming
	}
	if strings.HasSuffix(pending, incoming) {
		return pending
	}
	pendingRunes := []rune(pending)
	incomingRunes := []rune(incoming)
	if overlap := phase6SemanticEOUSuffixPrefixOverlap(pendingRunes, incomingRunes); overlap >= 1 && len(incomingRunes) <= 16 {
		return stripPhase6SemanticEOUTerminalPunctuation(pending) + string(incomingRunes[overlap:])
	}
	return stripPhase6SemanticEOUTerminalPunctuation(pending) + incoming
}

func phase6SemanticEOUSuffixPrefixOverlap(left, right []rune) int {
	limit := min(len(left), len(right))
	for size := limit; size > 0; size-- {
		if string(left[len(left)-size:]) == string(right[:size]) {
			return size
		}
	}
	return 0
}

func normalizePhase6SemanticEOUText(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || strings.ContainsRune("。！？!?，,；;：:、.", r) {
			return -1
		}
		return r
	}, text)
}

func stripPhase6SemanticEOUTerminalPunctuation(text string) string {
	return strings.TrimRightFunc(text, func(r rune) bool {
		return unicode.IsSpace(r) || strings.ContainsRune("。！？!?，,；;：:、.", r)
	})
}

// The existing accumulator cancels this generation when a body/correction or
// confirmed human speech arrives, and carries the name into the complete turn.
func (s *Session) phase6StandaloneVocative(text string) bool {
	s.followupGateMu.Lock()
	identity := s.followupLatest
	names := append([]string(nil), identity.WakeWords...)
	names = append(names, identity.ResponseDecisionTargetAliases...)
	if identity.ResponseDecisionTargetSource != "generic_fallback" {
		names = append(names, identity.ResponseDecisionTargetSpeaker)
	}
	s.followupGateMu.Unlock()
	names = append(names, s.phase6DeviceWakeWord())
	invocation := parseFollowupWakeInvocation(text, names)
	return invocation.Matched && strings.TrimSpace(invocation.ModelText) == ""
}

func phase6FinalizationSource(event *speechidentityv1.RecognizeEvent) string {
	switch event.GetType() {
	case "transcript_final", "utterance_committed", "utterance_correction", "identity_final", "speaker_identity_resolved",
		"partial_finalize_committed", "partial_finalize_late_sentence_end_revised", "partial_finalize_late_sentence_end_confirmed":
	default:
		return ""
	}
	switch strings.TrimSpace(event.GetMessage()) {
	case "provider_sentence_end", "provider_sentence_end_revision",
		"provider_sentence_end_after_partial_finalize_revised", "provider_sentence_end_confirmed_partial_finalize":
		return "provider_sentence_end"
	case "stable_partial_timeout":
		return "local_stable_partial_timeout"
	}
	var raw struct {
		Type   string `json:"type"`
		Reason string `json:"reason"`
	}
	if json.Unmarshal([]byte(event.GetRaw()), &raw) != nil {
		return ""
	}
	switch raw.Type {
	case "sentence_end":
		return "provider_sentence_end"
	case "partial_finalize":
		switch raw.Reason {
		case "late_sentence_end_revised", "late_sentence_end_confirmed":
			return "provider_sentence_end"
		case "stable_partial_timeout":
			return "local_stable_partial_timeout"
		}
	}
	return ""
}

func phase6TrustedProviderEndpoint(event *speechidentityv1.RecognizeEvent) bool {
	return strings.EqualFold(strings.TrimSpace(event.GetProvider()), "aliyun") && phase6FinalizationSource(event) == "provider_sentence_end"
}
