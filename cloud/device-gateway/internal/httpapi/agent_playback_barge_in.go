package httpapi

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"

	agentv1 "device-gateway/api/gen/agent/v1"
	"device-gateway/internal/robot"
)

const playbackBargeInUnverifiedShortLatinMinDuration = 900 * time.Millisecond
const playbackTrustedBargeInCommitWindow = 8 * time.Second
const speechIdentityPolicyVersion = "speech-identity.inline.v1"

const playbackBargeInEvidenceKey = "playback_barge_in"
const playbackBargeInReasonEvidenceKey = "playback_barge_in_reason"

func (s *Session) executeFirstAvailableMCPTool(ctx context.Context, actionID string, toolNames []string, arguments map[string]any) (MCPToolResult, string, error) {
	if s == nil {
		return MCPToolResult{}, "", ErrMCPInvalidRequest
	}
	return s.executeFirstAvailableMCPToolAtEpoch(ctx, s.currentControlEpoch(), actionID, toolNames, arguments)
}

func (s *Session) executeFirstAvailableMCPToolAtEpoch(ctx context.Context, connectionEpoch uint64, actionID string, toolNames []string, arguments map[string]any) (MCPToolResult, string, error) {
	if s == nil || s.server == nil {
		return MCPToolResult{}, "", ErrMCPInvalidRequest
	}
	productID := firstNonEmpty(s.ProductID, s.server.config.Binding.ProductID)
	deviceID := firstNonEmpty(s.DeviceID, s.server.config.Binding.DeviceID)
	active, err := s.server.mcpSession(productID, deviceID, s.ID)
	if err != nil {
		return MCPToolResult{}, "", err
	}
	if active != s {
		return MCPToolResult{}, "", ErrMCPStaleConnection
	}
	capability, err := s.server.mcpCapabilitiesAtEpoch(ctx, s, connectionEpoch)
	if err != nil {
		return MCPToolResult{}, "", err
	}
	for _, name := range toolNames {
		name = strings.TrimSpace(name)
		if name == "" || !capability.hasTool(name) {
			continue
		}
		result, err := s.server.ExecuteMCPTool(ctx, MCPToolRequest{
			ProductID: productID, DeviceID: deviceID, SessionID: s.ID, CatalogVersion: capability.CatalogVersion, ConnectionEpoch: connectionEpoch,
			ActionID: actionID, ToolName: name, Arguments: arguments,
		})
		return result, name, err
	}
	return MCPToolResult{}, "", fmt.Errorf("%w: %s", ErrMCPToolNotFound, strings.Join(toolNames, ","))
}

func (s *Session) executeSessionMCPTool(ctx context.Context, actionID, toolName string, arguments map[string]any) (MCPToolResult, error) {
	if s == nil || s.server == nil {
		return MCPToolResult{}, ErrMCPInvalidRequest
	}
	productID := firstNonEmpty(s.ProductID, s.server.config.Binding.ProductID)
	deviceID := firstNonEmpty(s.DeviceID, s.server.config.Binding.DeviceID)
	capability, err := s.server.MCPCapabilities(ctx, MCPCapabilityRequest{
		ProductID: productID, DeviceID: deviceID, SessionID: s.ID,
	})
	if err != nil {
		return MCPToolResult{}, err
	}
	return s.server.ExecuteMCPTool(ctx, MCPToolRequest{
		ProductID: productID, DeviceID: deviceID, SessionID: s.ID, CatalogVersion: capability.CatalogVersion,
		ActionID: actionID, ToolName: toolName, Arguments: arguments,
	})
}

func (s *Session) playbackEarlyBargeInAllowed(result *agentv1.ASRResult, text string) (bool, string) {
	allowed, reason := s.playbackEarlyBargeInStaticAllowed(result, text)
	if !allowed {
		return false, reason
	}
	if confirmed, vadReason := s.playbackLocalVADAllowsBargeIn(time.Now()); !confirmed {
		return false, vadReason
	}
	return true, firstNonEmpty(reason, playbackPCMNearBargeInReason)
}

func (s *Session) playbackEarlyBargeInStaticAllowed(result *agentv1.ASRResult, text string) (bool, string) {
	if result == nil {
		return false, "missing_result"
	}
	active, playbackText := s.playbackGuardActiveForResult(result)
	if !active {
		return false, "not_in_playback_window"
	}
	if !s.currentPlaybackBargeInEnabled() {
		return false, "barge_in_disabled"
	}
	if !playbackEarlySpeechEvidenceAvailable(result, text) {
		return false, "missing_early_speech_evidence"
	}
	if statusRejectedForPlayback(result.GetQualityStatus()) {
		return false, "quality_rejected"
	}
	if strings.TrimSpace(text) != "" && transcriptEchoesPlayback(text, playbackText) {
		return false, "matches_playback_tts"
	}
	if singleLatinPlaybackArtifact(text) {
		return false, "single_latin_playback_artifact"
	}
	// A durable device preference can enable voiceprint while the active ASR
	// stream has no usable enrolled profile. Agent marks that runtime fact as
	// voiceprint_bypass on partial results; those turns must not wait for final
	// owner evidence before they are allowed to interrupt playback.
	if s.voiceprintEnabledForSession() && !isUnverifiedPlaybackASR(result) {
		if explicitPlaybackInterruptText(text) && hasStrongPlaybackBargeInIdentity(result) {
			return true, "explicit_owner_interrupt_early"
		}
		if hasStrongPlaybackBargeInIdentity(result) && hasEarlySpeechEvidence(result, text) {
			return true, "trusted_voice_identity_early"
		}
		return false, "untrusted_early_barge_in"
	}
	return true, playbackPCMNearBargeInReason
}

func (s *Session) playbackBargeInAllowed(result *agentv1.ASRResult, text string) (bool, string) {
	// Easy-Turn has already made the only playback-control decision. Preserve
	// the existing ASR/EOU path as ordinary dialogue input and never let its
	// final transcript issue a second local stop.
	if s.easyTurnV2PlaybackInterruptEnabled() {
		return true, "not_in_playback_window"
	}
	active, playbackText := s.playbackGuardActiveForResult(result)
	if !active {
		return true, "not_in_playback_window"
	}
	now := time.Now()
	s.agentStateMu.Lock()
	currentlyActive := s.playbackActiveLocked(now)
	s.agentStateMu.Unlock()
	if !currentlyActive {
		// The transcript may have been observed while playback was active, but
		// terminal device feedback is authoritative. Accept it as normal user
		// input without issuing a stale STOP after the speaker already finished.
		return true, "not_in_playback_window"
	}
	if !s.currentPlaybackBargeInEnabled() {
		return false, "barge_in_disabled"
	}
	if statusRejectedForPlayback(result.GetQualityStatus()) {
		return false, "quality_rejected"
	}
	if transcriptEchoesPlayback(text, playbackText) {
		return false, "matches_playback_tts"
	}
	if singleLatinPlaybackArtifact(text) {
		return false, "single_latin_playback_artifact"
	}
	if confirmed, vadReason := s.playbackLocalVADAllowsBargeIn(now); !confirmed {
		return false, vadReason
	}
	if explicitPlaybackInterruptText(text) {
		return true, "explicit_interrupt_vad"
	}
	if s.voiceprintEnabledForSession() && hasStrongPlaybackBargeInIdentity(result) {
		return true, "trusted_voice_identity_vad"
	}
	if isUnverifiedPlaybackASR(result) {
		if isVoiceprintNotConfigured(result) {
			return true, "voiceprint_not_configured_vad"
		}
		return true, "unverified_vad_speech"
	}
	if result.GetShouldSubmit() {
		return true, "accepted_vad_speech"
	}
	return false, "untrusted_playback_barge_in"
}

// playbackLocalVADAllowsBargeIn is the sole acoustic playback-interruption
// gate. Near/mid/far distance classifications are deliberately irrelevant.
func (s *Session) playbackLocalVADAllowsBargeIn(now time.Time) (bool, string) {
	if s == nil || s.currentAudioVAD() == nil {
		return false, "vad_not_configured"
	}
	_, reason, confirmed := s.playbackAudioVADEvidence(now)
	return confirmed, reason
}

func (s *Session) trustedEarlyBargeInFinalAllowed(result *agentv1.ASRResult, text string) (bool, string) {
	if result == nil || strings.TrimSpace(text) == "" || result.GetRevision() == 0 {
		return false, ""
	}
	if !s.voiceprintEnabledForSession() {
		return false, ""
	}
	if !s.currentPlaybackBargeInEnabled() {
		return false, ""
	}
	observed := resultObservedTime(result)
	s.agentStateMu.Lock()
	until := s.playbackTrustedBargeInUntil
	earlyReason := s.playbackTrustedBargeInReason
	playbackText := s.playbackGuardText
	s.agentStateMu.Unlock()
	if until.IsZero() || observed.After(until) {
		return false, ""
	}
	if strings.TrimSpace(earlyReason) == "" {
		earlyReason = "trusted_voice_identity_early"
	}
	if transcriptEchoesPlayback(text, playbackText) {
		return false, ""
	}
	if result.GetShouldSubmit() || trustedEarlyBargeInWeakFinalReason(result) {
		return true, "trusted_early_owner_final_after_" + earlyReason
	}
	return false, ""
}

func (s *Session) latchTrustedIdentityForVADBargeIn(result *agentv1.ASRResult, text string) bool {
	if s == nil || !s.voiceprintEnabledForSession() || result == nil || strings.TrimSpace(text) == "" || !hasStrongPlaybackBargeInIdentity(result) {
		return false
	}
	now := time.Now()
	s.agentStateMu.Lock()
	valid := !s.playbackVADBargeInUntil.IsZero() && !now.After(s.playbackVADBargeInUntil) &&
		s.playbackVADBargeInAudioEpoch == s.audioEpoch &&
		!transcriptEchoesPlayback(text, s.playbackGuardText)
	if valid {
		s.playbackTrustedBargeInUntil = s.playbackVADBargeInUntil
		s.playbackTrustedBargeInReason = "trusted_voice_identity_after_vad"
	}
	s.agentStateMu.Unlock()
	return valid
}

func (s *Session) consumeTrustedEarlyBargeInFinal() {
	if s == nil {
		return
	}
	s.agentStateMu.Lock()
	s.playbackTrustedBargeInUntil = time.Time{}
	s.playbackTrustedBargeInReason = ""
	s.agentStateMu.Unlock()
}

func (s *Session) recentPCMNearBargeInFinalAllowed(result *agentv1.ASRResult, text string) bool {
	if s == nil || result == nil || !result.GetShouldSubmit() ||
		strings.TrimSpace(text) == "" || result.GetRevision() == 0 ||
		!s.currentPlaybackBargeInEnabled() {
		return false
	}
	now := time.Now()
	audioEpoch := s.currentAudioEpoch()
	utteranceID := strings.TrimSpace(result.GetUtteranceId())
	s.agentStateMu.Lock()
	until := s.playbackPCMNearBargeInUntil
	boundAudioEpoch := s.playbackPCMNearAudioEpoch
	boundUtteranceID := s.playbackPCMNearUtteranceID
	s.agentStateMu.Unlock()
	return !until.IsZero() && !now.After(until) &&
		(boundAudioEpoch == 0 || boundAudioEpoch == audioEpoch) &&
		(boundUtteranceID == "" || boundUtteranceID == utteranceID)
}

// playbackVADBargeInFinalDecision identifies the final transcript belonging to
// the stable-VAD interruption candidate. A quality-only rejection is carried
// with an explicit evidence marker so Agent can apply its own text-quality
// backstop without tearing down the Runtime stream; playback echo and identity
// rejection retain their existing safety policy.
func (s *Session) playbackVADBargeInFinalDecision(result *agentv1.ASRResult, text string) (bool, bool, string) {
	if s == nil || result == nil || strings.TrimSpace(text) == "" || result.GetRevision() == 0 ||
		!s.currentPlaybackBargeInEnabled() {
		return false, false, ""
	}
	now := time.Now()
	audioEpoch := s.currentAudioEpoch()
	utteranceID := strings.TrimSpace(result.GetUtteranceId())
	qualifiedByVAD := s.playbackBargeInAcousticsQualified(now)
	s.agentStateMu.Lock()
	matched := !s.playbackVADBargeInUntil.IsZero() && !now.After(s.playbackVADBargeInUntil) &&
		s.playbackVADBargeInAudioEpoch == audioEpoch &&
		(s.playbackVADBargeInUtteranceID == "" || s.playbackVADBargeInUtteranceID == utteranceID)
	if !matched && qualifiedByVAD {
		s.playbackVADBargeInUntil = now.Add(playbackPCMNearBargeInCommitWindow)
		s.playbackVADBargeInAudioEpoch = audioEpoch
		s.playbackVADBargeInUtteranceID = utteranceID
		matched = true
	}
	if matched && s.playbackVADBargeInUtteranceID == "" {
		s.playbackVADBargeInUtteranceID = utteranceID
	}
	playbackText := s.playbackGuardText
	s.agentStateMu.Unlock()
	if !matched {
		return false, false, ""
	}
	if transcriptEchoesPlayback(text, playbackText) {
		return true, false, "matches_playback_tts"
	}
	if singleLatinPlaybackArtifact(text) {
		return true, false, "single_latin_playback_artifact"
	}
	if result.GetShouldSubmit() {
		return true, true, playbackPCMNearBargeInReason
	}
	if isRejectedQualitySemanticActivity(result) {
		return true, true, "stable_vad_quality_override"
	}
	return true, false, "untrusted_playback_barge_in"
}

func (s *Session) consumePlaybackVADBargeInFinal() {
	if s == nil {
		return
	}
	s.agentStateMu.Lock()
	scope := playbackBargeInEvidenceScope{
		WindowID: s.playbackBargeInWindowID, PlaybackGeneration: s.playbackGeneration,
		AgentGeneration: s.agentGeneration, AudioEpoch: s.audioEpoch,
		RunID: strings.TrimSpace(s.agentRunID),
	}
	s.playbackVADBargeInUntil = time.Time{}
	s.playbackVADBargeInAudioEpoch = 0
	s.playbackVADBargeInUtteranceID = ""
	s.playbackVADBargeInObservation = audioVADObservation{}
	s.clearPCMNearBargeInLocked()
	s.agentStateMu.Unlock()
	s.playbackBargeInEvidence.discard(scope)
}

func (s *Session) consumePCMNearBargeInFinal() {
	if s == nil {
		return
	}
	s.agentStateMu.Lock()
	s.clearPCMNearBargeInLocked()
	s.agentStateMu.Unlock()
}

func (s *Session) clearPCMNearBargeInLocked() {
	if s.playbackPCMNearRepairTimer != nil {
		s.playbackPCMNearRepairTimer.Stop()
	}
	s.playbackPCMNearRepairSequence++
	s.playbackPCMNearBargeInUntil = time.Time{}
	s.playbackPCMNearAudioEpoch = 0
	s.playbackPCMNearUtteranceID = ""
	s.playbackPCMNearRepairPending = false
	s.playbackPCMNearRepairTimer = nil
}

func pcmNearBargeInCanOverridePlaybackReason(reason string) bool {
	switch strings.ToLower(strings.TrimSpace(reason)) {
	case "not_in_playback_window", "distance_not_near":
		return true
	default:
		return false
	}
}

func trustedEarlyBargeInWeakFinalReason(result *agentv1.ASRResult) bool {
	if result == nil {
		return false
	}
	reason := strings.ToLower(strings.TrimSpace(result.GetDecisionReason()))
	switch reason {
	case "missing_voiceprint_score", "sentence_score_below_owner_threshold":
		return true
	}
	return false
}

func trustedEarlyBargeInCanOverridePlaybackReason(reason string) bool {
	switch strings.ToLower(strings.TrimSpace(reason)) {
	case "", "not_in_playback_window", "quality_rejected", "unverified_playback_barge_in", "weak_playback_barge_in", "unverified_long_utterance", "trusted_voice_identity":
		return true
	default:
		return false
	}
}

func groupCloseCanOverridePlaybackBargeInReason(reason string) bool {
	switch strings.ToLower(strings.TrimSpace(reason)) {
	case "not_in_playback_window", "untrusted_playback_barge_in":
		return true
	default:
		return false
	}
}

func isUnverifiedPlaybackASR(result *agentv1.ASRResult) bool {
	if result == nil {
		return true
	}
	reason := strings.ToLower(strings.TrimSpace(result.GetDecisionReason()))
	switch reason {
	case "voiceprint_not_configured", "voiceprint_disabled", "voiceprint_bypass":
		return true
	}
	mode := strings.ToLower(strings.TrimSpace(result.GetIdentityEvidenceMode()))
	switch mode {
	case "voiceprint_bypass", "voiceprint_disabled", "voiceprint_not_configured", "disabled", "not_configured", "none":
		return true
	}
	return false
}

func isVoiceprintNotConfigured(result *agentv1.ASRResult) bool {
	if result == nil {
		return false
	}
	reason := strings.ToLower(strings.TrimSpace(result.GetDecisionReason()))
	if reason == "voiceprint_not_configured" {
		return true
	}
	mode := strings.ToLower(strings.TrimSpace(result.GetIdentityEvidenceMode()))
	return mode == "voiceprint_not_configured" || mode == "not_configured"
}

func (s *Session) playbackGuardActiveForResult(result *agentv1.ASRResult) (bool, string) {
	observed := resultObservedTime(result)
	s.agentStateMu.Lock()
	defer s.agentStateMu.Unlock()
	if s.playbackSuppressUntil.IsZero() || s.playbackSuppressFrom.IsZero() {
		return false, ""
	}
	if observed.Before(s.playbackSuppressFrom.Add(-ttsPlaybackDispatchGuard)) {
		return false, ""
	}
	if observed.After(s.playbackSuppressUntil) {
		return false, ""
	}
	return true, s.playbackGuardText
}

// playbackHumanSpeechGateRequired identifies inputs that need playback-scoped
// handling in addition to the general local VAD gate used by every dialogue
// utterance. Ordinary dialogue still requires correlated VAD evidence before
// the staged follow-up gate decides whether OPEN speech is admitted directly
// or a GUARDED utterance must address the configured wake word.
func (s *Session) playbackHumanSpeechGateRequired(result *agentv1.ASRResult, text string, easyTurnConfirmed bool, now time.Time) bool {
	if s == nil || result == nil {
		return false
	}
	if easyTurnConfirmed {
		// Easy-Turn may already have stopped playback before the matching final
		// arrives, so its correlated endpoint remains playback-scoped.
		return true
	}
	if s.recentPCMNearBargeInFinalAllowed(result, text) {
		// Legacy playback handling can bind a final to an exact PCM-near
		// interruption before device completion. Preserve that binding even if
		// the terminal ASR revision arrives after playback becomes idle.
		return true
	}
	guarded, _ := s.playbackGuardActiveForResult(result)
	if !guarded {
		return false
	}
	if now.IsZero() {
		now = time.Now()
	}
	s.agentStateMu.Lock()
	active := s.playbackActiveLocked(now)
	s.agentStateMu.Unlock()
	return active
}

func resultObservedTime(result *agentv1.ASRResult) time.Time {
	if result != nil && result.GetObservedUnixMs() > 0 {
		return time.UnixMilli(result.GetObservedUnixMs())
	}
	return time.Now()
}

func appendPlaybackGuardText(existing, text string) string {
	const maxRunes = 1200
	combined := existing + text
	runes := []rune(combined)
	if len(runes) <= maxRunes {
		return combined
	}
	return string(runes[len(runes)-maxRunes:])
}

func explicitPlaybackInterruptText(text string) bool {
	normalized := normalizeSpeechText(text)
	if normalized == "" {
		return false
	}
	phrases := []string{
		"停", "停止", "别说", "不要说", "别讲", "别念", "打断", "闭嘴",
		"暂停", "等一下", "等下", "先别说", "安静", "可以了",
		"stop", "pause", "wait", "quiet", "enough", "shutup",
	}
	for _, phrase := range phrases {
		if strings.Contains(normalized, normalizeSpeechText(phrase)) {
			return true
		}
	}
	return false
}

func transcriptEchoesPlayback(text, playbackText string) bool {
	candidate := normalizeSpeechText(text)
	playback := normalizeSpeechText(playbackText)
	if candidate == "" || playback == "" {
		return false
	}
	// A short English token is a common playback artifact ("the", "okay").
	// Unlike a one-character Chinese token, it has enough lexical specificity
	// to safely match against the text currently being spoken.
	if isSingleLatinSpeechToken(text) && len([]rune(candidate)) >= 3 && strings.Contains(playback, candidate) {
		return true
	}
	if normalizedSpeechRuneCount(candidate) >= 4 && strings.Contains(playback, candidate) {
		return true
	}
	return false
}

func statusRejectedForPlayback(value string) bool {
	value = strings.ToUpper(strings.TrimSpace(value))
	return value != "" && value != "ACCEPTED"
}

func hasStrongPlaybackBargeInIdentity(result *agentv1.ASRResult) bool {
	if result == nil {
		return false
	}
	identity := strings.ToUpper(strings.TrimSpace(result.GetIdentity()))
	if identity == "OWNER" || identity == "OWNER_CONFIRMED" ||
		result.GetDecisionReason() == "trusted_owner_word_windows" {
		return true
	}
	threshold := result.GetEffectiveThreshold()
	if threshold <= 0 {
		return false
	}
	return result.GetVoiceprintScore() >= threshold || result.GetOwnerScore() >= threshold
}

func isSingleLatinSpeechToken(text string) bool {
	fields := strings.FieldsFunc(strings.TrimSpace(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	if len(fields) != 1 || fields[0] == "" {
		return false
	}
	for _, r := range fields[0] {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') {
			return false
		}
	}
	return true
}

func singleLatinPlaybackArtifact(text string) bool {
	return isSingleLatinSpeechToken(text) && !explicitPlaybackInterruptText(text)
}

func playbackEarlySpeechEvidenceAvailable(result *agentv1.ASRResult, text string) bool {
	if result == nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(result.GetType())) {
	case "transcript_partial", "transcript_final":
		return strings.TrimSpace(text) != ""
	case "identity_evidence", "identity_final":
		return strings.TrimSpace(text) != "" || len(result.GetWords()) > 0 || len(result.GetSpeakerWindows()) > 0
	default:
		return false
	}
}

func playbackEarlyEventWorthLogging(result *agentv1.ASRResult, text string) bool {
	if result == nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(result.GetType())) {
	case "transcript_partial", "transcript_final", "identity_evidence", "identity_final":
		return true
	default:
		return strings.TrimSpace(text) != ""
	}
}

func hasEarlySpeechEvidence(result *agentv1.ASRResult, text string) bool {
	if normalizedSpeechRuneCount(text) > 0 {
		return true
	}
	return len(result.GetWords()) > 0 || len(result.GetSpeakerWindows()) > 0
}

func volumeFromMCPResult(result MCPToolResult) (int, bool) {
	payload := unwrapMCPResult(result.Result)
	for _, key := range []string{"volume", "current_volume", "currentVolume", "value"} {
		if volume, ok := volumeFromAny(payload[key]); ok {
			return volume, true
		}
	}
	for _, key := range []string{"content", "text", "message"} {
		if volume, ok := volumeFromAny(payload[key]); ok {
			return volume, true
		}
	}
	return 0, false
}

func volumeFromAny(value any) (int, bool) {
	switch typed := value.(type) {
	case nil:
		return 0, false
	case int:
		return clampVolume(typed), true
	case int64:
		return clampVolume(int(typed)), true
	case uint64:
		return clampVolume(int(typed)), true
	case float64:
		return clampVolume(int(typed)), true
	case float32:
		return clampVolume(int(typed)), true
	case string:
		return volumeFromText(typed)
	default:
		return volumeFromText(robot.StringFromAny(typed))
	}
}

func volumeFromText(text string) (int, bool) {
	start := -1
	for index, r := range text {
		if r >= '0' && r <= '9' {
			if start < 0 {
				start = index
			}
			continue
		}
		if start >= 0 {
			value, err := strconv.Atoi(text[start:index])
			if err == nil {
				return clampVolume(value), true
			}
			start = -1
		}
	}
	if start >= 0 {
		value, err := strconv.Atoi(text[start:])
		if err == nil {
			return clampVolume(value), true
		}
	}
	return 0, false
}

func clampVolume(volume int) int {
	if volume < 0 {
		return 0
	}
	if volume > 100 {
		return 100
	}
	return volume
}

func resultSpeechDuration(result *agentv1.ASRResult) time.Duration {
	if result == nil {
		return 0
	}
	startMS, endMS, ok := chatAudioTimingBounds(result.GetWords(), result.GetSpeakerWindows())
	if !ok || endMS <= startMS {
		return 0
	}
	return time.Duration(endMS-startMS) * time.Millisecond
}

func normalizeSpeechText(text string) string {
	var builder strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(text)) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			builder.WriteRune(r)
		}
	}
	return builder.String()
}

func normalizedSpeechRuneCount(text string) int {
	return len([]rune(normalizeSpeechText(text)))
}
