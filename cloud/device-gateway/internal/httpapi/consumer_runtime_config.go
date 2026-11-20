package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"device-gateway/internal/config"
	"device-gateway/internal/robot"
)

const consumerRuntimeConfigTimeout = 1200 * time.Millisecond

type consumerRuntimeConfigResponse struct {
	DeviceID         string                           `json:"device_id"`
	Revision         int64                            `json:"revision"`
	ResolvedWakeWord consumerRuntimeResolvedWakeWord  `json:"resolved_wake_word"`
	StandbyGuidance  consumerRuntimeStandbyGuidance   `json:"standby_guidance"`
	TTS              consumerRuntimeTTSConfig         `json:"tts"`
	PromptTone       *consumerRuntimePromptTone       `json:"prompt_tone,omitempty"`
	WakeWordArtifact *consumerRuntimeWakeWordArtifact `json:"wake_word_artifact,omitempty"`
	Interaction      consumerRuntimeInteractionConfig `json:"interaction"`
	Character        *consumerRuntimeCharacter        `json:"character,omitempty"`
	UpdatedAt        string                           `json:"updated_at,omitempty"`
}

type consumerRuntimeStandbyGuidance struct {
	IntervalMS int      `json:"interval_ms"`
	Prompts    []string `json:"prompts"`
}

type consumerRuntimePromptTone struct {
	URL                  string `json:"url"`
	Size                 int64  `json:"size"`
	MD5                  string `json:"md5"`
	BundleID             string `json:"bundle_id"`
	PromptCatalogVersion string `json:"prompt_catalog_version"`
}

type consumerRuntimeWakeWordArtifact struct {
	ArtifactID           string `json:"artifact_id"`
	Text                 string `json:"text"`
	Sensitivity          string `json:"sensitivity"`
	URL                  string `json:"url"`
	Size                 int64  `json:"size"`
	MD5                  string `json:"md5"`
	CompatibilityVersion string `json:"compatibility_version"`
}

type consumerRuntimeResolvedWakeWord struct {
	Enabled         bool     `json:"enabled"`
	Primary         string   `json:"primary"`
	Aliases         []string `json:"aliases,omitempty"`
	Source          string   `json:"source"`
	ConfigRevision  int64    `json:"config_revision"`
	PersonaRevision uint64   `json:"persona_revision,omitempty"`
}

// consumerRuntimeCharacter is the device-safe character projection published
// by Consumer Service. It intentionally excludes the full prompt; Agent owns
// that private persona after publication.
type consumerRuntimeCharacter struct {
	DeviceID    string                          `json:"device_id"`
	DesignID    string                          `json:"design_id"`
	Revision    int64                           `json:"revision"`
	Status      string                          `json:"status"`
	Name        string                          `json:"name"`
	Persona     consumerRuntimeCharacterPersona `json:"persona"`
	Appearance  consumerRuntimeAppearance       `json:"appearance"`
	Voice       consumerRuntimeCharacterVoice   `json:"voice"`
	PublishedAt string                          `json:"published_at"`
}

type consumerRuntimeCharacterPersona struct {
	Identity           string   `json:"identity"`
	Traits             []string `json:"traits"`
	RelationshipToUser string   `json:"relationship_to_user"`
	SpeakingStyle      []string `json:"speaking_style"`
}

type consumerRuntimeAppearance struct {
	Model        string `json:"model,omitempty"`
	OutfitID     string `json:"outfit_id"`
	OutfitName   string `json:"outfit_name"`
	BodyColorID  string `json:"body_color_id"`
	BodyColor    string `json:"body_color"`
	BodyColorHex string `json:"body_color_hex,omitempty"`
}

type consumerRuntimeCharacterVoice struct {
	Provider    string  `json:"provider,omitempty"`
	VoiceID     string  `json:"voice_id"`
	DisplayName string  `json:"display_name"`
	Rate        float64 `json:"rate"`
}

type consumerRuntimeTTSConfig struct {
	Engine       string   `json:"engine"`
	VoiceID      string   `json:"voice_id"`
	ContextTexts []string `json:"context_texts,omitempty"`
	Speed        float64  `json:"speed"`
}

type consumerRuntimeInteractionConfig struct {
	Mode                           string                                `json:"mode"`
	FollowupIdleSeconds            int                                   `json:"followup_idle_seconds"`
	FollowupPolicyMode             string                                `json:"followup_policy_mode"`
	FollowupOpenPercent            int                                   `json:"followup_open_percent"`
	InterruptSilentCooldownSeconds int                                   `json:"interrupt_silent_cooldown_seconds"`
	ResponseDecision               consumerRuntimeResponseDecisionConfig `json:"response_decision"`
	AutoCompanionModeEnabled       *bool                                 `json:"auto_companion_mode_enabled"`
	VoiceprintEnabled              *bool                                 `json:"voiceprint_enabled"`
}

type consumerRuntimeResponseDecisionConfig struct {
	Mode   string `json:"mode"`
	Policy string `json:"policy"`
}

func (s *Session) applyConsumerRuntimeConfig(ctx context.Context, attributes map[string]string) (bool, error) {
	return s.applyConsumerRuntimeConfigWithVoiceprintPolicy(ctx, attributes, false)
}

// applyConsumerRuntimeConfigWithVoiceprintPolicy reads the current durable
// device configuration. Voiceprint policy is captured once at connection time;
// later config refreshes may update TTS/interaction settings but cannot change
// an already-open Agent audio stream's identity policy.
func (s *Session) applyConsumerRuntimeConfigWithVoiceprintPolicy(ctx context.Context, attributes map[string]string, captureVoiceprintPolicy bool) (bool, error) {
	_, found, err := s.loadAndApplyConsumerRuntimeConfig(ctx, attributes, captureVoiceprintPolicy)
	return found, err
}

func (s *Session) refreshConsumerRuntimeConfig(ctx context.Context) (consumerRuntimeConfigResponse, bool, error) {
	return s.loadAndApplyConsumerRuntimeConfig(ctx, nil, false)
}

func (s *Session) loadAndApplyConsumerRuntimeConfig(ctx context.Context, attributes map[string]string, captureVoiceprintPolicy bool) (consumerRuntimeConfigResponse, bool, error) {
	if s == nil || s.server == nil {
		return consumerRuntimeConfigResponse{}, false, errors.New("session is not attached to a gateway")
	}
	// Conversational identity is owned by Profile and must also load when
	// Consumer configuration is absent or unavailable. Apply it after any
	// Consumer defaults so the authoritative names retain precedence.
	defer s.refreshPhase6PersonaIdentity(ctx)

	runtimeConfig, found, err := s.server.fetchConsumerRuntimeConfig(ctx, s.DeviceID)
	if err != nil {
		s.server.warn(s.Context, "device_gateway.consumer_config.fetch_failed", s.ID, map[string]any{"error": err.Error()})
		return consumerRuntimeConfigResponse{}, false, err
	}
	if !found {
		s.applyDevConsoleAutomaticCompanionFallback(attributes, "consumer_config_not_found")
		return consumerRuntimeConfigResponse{}, false, nil
	}
	if err := s.applyConsumerStandbyGuidance(runtimeConfig.StandbyGuidance); err != nil {
		s.server.warn(s.Context, "device_gateway.consumer_config.standby_guidance_delivery_failed", s.ID, map[string]any{
			"revision": runtimeConfig.Revision,
			"error":    err.Error(),
		})
		return runtimeConfig, true, err
	}
	if captureVoiceprintPolicy {
		voiceprintEnabled := true
		if runtimeConfig.Interaction.VoiceprintEnabled != nil {
			voiceprintEnabled = *runtimeConfig.Interaction.VoiceprintEnabled
		}
		s.setConsumerVoiceprintEnabled(voiceprintEnabled)
	}
	if runtimeConfig.Interaction.AutoCompanionModeEnabled == nil && s.devConsoleAutomaticCompanionFallbackEnabled() {
		// The browser showcase needs to demonstrate group conversation before a
		// Consumer automatic-companion policy is configured. Keep this local copy only:
		// a durable explicit false from Consumer Service still wins.
		enabled := true
		runtimeConfig.Interaction.AutoCompanionModeEnabled = &enabled
		s.applyDevConsoleAutomaticCompanionFallback(attributes, "consumer_auto_companion_not_configured")
	}
	if voiceID := ttsVoiceIDForRuntime(runtimeConfig.TTS); voiceID != "" {
		contextTexts := normalizeConsumerTTSContextTexts(runtimeConfig.TTS.ContextTexts)
		speed := normalizeConsumerTTSSpeed(runtimeConfig.TTS.Speed)
		s.setConsumerTTSConfig(voiceID, contextTexts, speed)
		if attributes != nil {
			attributes["tts_voice_id"] = voiceID
			setTTSContextTextsAttribute(attributes, contextTexts)
			attributes["tts_rate"] = formatConsumerTTSSpeed(speed)
		}
		s.server.trace(s.Context, "device_gateway.consumer_config.tts_voice_applied", s.ID, map[string]any{
			"revision": runtimeConfig.Revision,
			"engine":   runtimeConfig.TTS.Engine,
			"voice_id": voiceID,
			"speed":    speed,
		})
	}
	if interaction, ok := normalizeConsumerInteractionConfig(runtimeConfig.Interaction); ok {
		if !captureVoiceprintPolicy {
			interaction.VoiceprintEnabled = s.consumerVoiceprintPolicyEnabled()
		}
		s.applyRuntimeInteractionConfig(interaction)
		s.applyLatestFollowupRuntimeConfig(runtimeConfig.Revision, interaction, runtimeConfig.ResolvedWakeWord)
		s.applyDeviceInteractionConfigAsync(interaction)
		if attributes != nil {
			attributes["interaction_mode"] = interaction.Mode
			attributes["interaction_continuous"] = boolAttribute(interaction.Continuous())
			attributes["playback_barge_in_enabled"] = boolAttribute(interaction.PlaybackBargeInEnabled())
			attributes["response_decision_mode"] = interaction.ResponseDecisionMode
			attributes["response_decision_policy"] = interaction.ResponseDecisionPolicy
			attributes["auto_companion_mode_enabled"] = boolAttribute(interaction.AutoCompanionModeEnabled)
			if interaction.FollowupIdleSeconds > 0 {
				attributes["followup_idle_seconds"] = fmt.Sprintf("%d", interaction.FollowupIdleSeconds)
			}
		}
		s.server.trace(s.Context, "device_gateway.consumer_config.interaction_applied", s.ID, map[string]any{
			"revision":                    runtimeConfig.Revision,
			"mode":                        interaction.Mode,
			"followup_idle_seconds":       interaction.FollowupIdleSeconds,
			"followup_policy_mode":        interaction.FollowupPolicyMode,
			"followup_open_percent":       interaction.FollowupOpenPercent,
			"response_decision_mode":      interaction.ResponseDecisionMode,
			"response_decision_policy":    interaction.ResponseDecisionPolicy,
			"auto_companion_mode_enabled": interaction.AutoCompanionModeEnabled,
			"voiceprint_enabled":          s.voiceprintEnabledForSession(),
		})
	}
	return runtimeConfig, true, nil
}

func (s *Session) applyConsumerStandbyGuidance(config consumerRuntimeStandbyGuidance) error {
	if s == nil || s.protocol != sessionProtocolAIUI || s.controlConnection() == nil {
		return nil
	}
	if err := s.writeJSONWithin(robot.StandbyGuidanceFrame(config.Prompts, config.IntervalMS), 500*time.Millisecond); err != nil {
		return err
	}
	s.server.trace(s.Context, "device_gateway.consumer_config.standby_guidance_applied", s.ID, map[string]any{
		"prompt_count": len(config.Prompts),
		"interval_ms":  config.IntervalMS,
	})
	return nil
}

// devConsoleAutomaticCompanionFallbackEnabled is deliberately narrower than a
// feature flag: it exists only for the browser-based dev showcase, which is
// not registered outside the dev environment. Physical devices must always
// receive an explicit durable Consumer Service policy before participant
// observations can be captured automatically.
func (s *Session) devConsoleAutomaticCompanionFallbackEnabled() bool {
	return s != nil && s.server != nil &&
		s.voiceprintEnabledForSession() &&
		s.server.config.Environment == config.EnvironmentDev &&
		strings.TrimSpace(s.devConsoleSessionID) != ""
}

func (s *Session) applyDevConsoleAutomaticCompanionFallback(attributes map[string]string, reason string) {
	if !s.devConsoleAutomaticCompanionFallbackEnabled() {
		return
	}
	s.mu.Lock()
	s.autoCompanionModeEnabled = true
	s.mu.Unlock()
	if attributes != nil {
		attributes["auto_companion_mode_enabled"] = "true"
	}
	s.server.trace(s.Context, "device_gateway.consumer_config.dev_console_auto_companion_fallback", s.ID, map[string]any{
		"reason": reason,
	})
}

func (s *Session) applyInitialConsumerRuntimeConfig() {
	if s == nil || s.server == nil {
		return
	}
	timeout := s.server.config.AgentRuntime.DialTimeout
	if timeout <= 0 || timeout > 3*time.Second {
		timeout = 3 * time.Second
	}
	ctx, cancel := context.WithTimeout(s.Context, timeout)
	defer cancel()
	s.applyConsumerRuntimeConfigWithVoiceprintPolicy(ctx, nil, true)
}

// applyCachedConsumerRuntimeAttributes copies configuration captured while the
// session connected. It deliberately performs no Consumer Service request:
// normal voice turns must not wait on a configuration lookup.
func (s *Session) applyCachedConsumerRuntimeAttributes(attributes map[string]string) {
	if s == nil || attributes == nil {
		return
	}
	s.mu.Lock()
	voiceID := s.consumerTTSVoiceID
	contextTexts := append([]string(nil), s.consumerTTSContextTexts...)
	speed := s.consumerTTSSpeed
	interactionConfigured := s.interactionRuntimeConfigured
	interactionMode := s.interactionMode
	interactionContinuous := s.interactionContinuous
	playbackBargeInEnabled := s.playbackBargeInEnabled
	followupIdleSeconds := s.followupIdleSeconds
	autoCompanionModeEnabled := s.autoCompanionModeEnabled
	s.mu.Unlock()

	if voiceID != "" {
		attributes["tts_voice_id"] = voiceID
		setTTSContextTextsAttribute(attributes, contextTexts)
		attributes["tts_rate"] = formatConsumerTTSSpeed(speed)
	}
	// This default is security-sensitive: participant audio cannot be captured
	// unless the connection's durable policy explicitly enabled it.
	attributes["auto_companion_mode_enabled"] = boolAttribute(autoCompanionModeEnabled)
	if !interactionConfigured {
		return
	}
	attributes["interaction_mode"] = interactionMode
	attributes["interaction_continuous"] = boolAttribute(interactionContinuous)
	attributes["playback_barge_in_enabled"] = boolAttribute(playbackBargeInEnabled)
	if followupIdleSeconds > 0 {
		attributes["followup_idle_seconds"] = fmt.Sprintf("%d", followupIdleSeconds)
	}
}

func (s *Server) fetchConsumerRuntimeConfig(ctx context.Context, deviceID string) (consumerRuntimeConfigResponse, bool, error) {
	baseURL := strings.TrimRight(strings.TrimSpace(s.config.ConsumerServiceURL), "/")
	deviceID = strings.TrimSpace(deviceID)
	if baseURL == "" || deviceID == "" {
		return consumerRuntimeConfigResponse{}, false, nil
	}
	fetchCtx, cancel := context.WithTimeout(ctx, consumerRuntimeConfigTimeout)
	defer cancel()
	target := baseURL + "/internal/gateway/v1/devices/" + url.PathEscape(deviceID) + "/config"
	request, err := http.NewRequestWithContext(fetchCtx, http.MethodGet, target, nil)
	if err != nil {
		return consumerRuntimeConfigResponse{}, false, err
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return consumerRuntimeConfigResponse{}, false, err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusNotFound {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 64<<10))
		return consumerRuntimeConfigResponse{}, false, nil
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		message, _ := io.ReadAll(io.LimitReader(response.Body, 8<<10))
		return consumerRuntimeConfigResponse{}, false, fmt.Errorf("consumer config status %d: %s", response.StatusCode, strings.TrimSpace(string(message)))
	}
	var payload consumerRuntimeConfigResponse
	if err := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&payload); err != nil {
		return consumerRuntimeConfigResponse{}, false, err
	}
	return payload, true, nil
}

func (s *Server) fetchConsumerRuntimeCharacter(ctx context.Context, deviceID string) (consumerRuntimeCharacter, bool, error) {
	baseURL := strings.TrimRight(strings.TrimSpace(s.config.ConsumerServiceURL), "/")
	deviceID = strings.TrimSpace(deviceID)
	if baseURL == "" || deviceID == "" {
		return consumerRuntimeCharacter{}, false, nil
	}
	fetchCtx, cancel := context.WithTimeout(ctx, consumerRuntimeConfigTimeout)
	defer cancel()
	target := baseURL + "/internal/gateway/v1/devices/" + url.PathEscape(deviceID) + "/character"
	request, err := http.NewRequestWithContext(fetchCtx, http.MethodGet, target, nil)
	if err != nil {
		return consumerRuntimeCharacter{}, false, err
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return consumerRuntimeCharacter{}, false, err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusNotFound {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 64<<10))
		return consumerRuntimeCharacter{}, false, nil
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		message, _ := io.ReadAll(io.LimitReader(response.Body, 8<<10))
		return consumerRuntimeCharacter{}, false, fmt.Errorf("consumer character status %d: %s", response.StatusCode, strings.TrimSpace(string(message)))
	}
	var payload consumerRuntimeCharacter
	if err := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&payload); err != nil {
		return consumerRuntimeCharacter{}, false, err
	}
	return payload, true, nil
}

func ttsVoiceIDForRuntime(config consumerRuntimeTTSConfig) string {
	engine := strings.TrimSpace(config.Engine)
	voiceID := strings.TrimSpace(config.VoiceID)
	if voiceID == "" {
		return ""
	}
	if engine != "" && !strings.EqualFold(engine, "VOLC_DOUBAO_TTS") {
		return ""
	}
	return voiceID
}

type normalizedConsumerInteractionConfig struct {
	Mode                           string
	FollowupIdleSeconds            int
	FollowupPolicyMode             string
	FollowupOpenPercent            int
	InterruptSilentCooldownSeconds int
	ResponseDecisionMode           string
	ResponseDecisionPolicy         string
	AutoCompanionModeEnabled       bool
	VoiceprintEnabled              bool
}

func (c normalizedConsumerInteractionConfig) Continuous() bool {
	return c.Mode == "half_duplex" || c.Mode == "full_duplex"
}

func (c normalizedConsumerInteractionConfig) PlaybackBargeInEnabled() bool {
	return c.Mode == "full_duplex"
}

func normalizeConsumerInteractionConfig(config consumerRuntimeInteractionConfig) (normalizedConsumerInteractionConfig, bool) {
	mode := normalizeConsumerInteractionMode(config.Mode)
	if mode == "" {
		return normalizedConsumerInteractionConfig{}, false
	}
	idleSeconds := config.FollowupIdleSeconds
	if idleSeconds < 0 {
		idleSeconds = 0
	}
	policyMode := normalizeFollowupPolicyMode(config.FollowupPolicyMode)
	openPercent := config.FollowupOpenPercent
	if openPercent <= 0 {
		openPercent = defaultFollowupOpenPercent
	}
	if openPercent > 99 {
		openPercent = 99
	}
	interruptSilentCooldownSeconds := config.InterruptSilentCooldownSeconds
	if interruptSilentCooldownSeconds <= 0 {
		interruptSilentCooldownSeconds = defaultInterruptSilentCooldownSeconds
	}
	if interruptSilentCooldownSeconds < minInterruptSilentCooldownSeconds {
		interruptSilentCooldownSeconds = minInterruptSilentCooldownSeconds
	}
	if interruptSilentCooldownSeconds > maxInterruptSilentCooldownSeconds {
		interruptSilentCooldownSeconds = maxInterruptSilentCooldownSeconds
	}
	// Automatic companion mode must be explicitly enabled by the device's
	// durable consumer configuration. A missing field is not consent to enter
	// a mode that records participant observations.
	autoCompanionModeEnabled := false
	if config.AutoCompanionModeEnabled != nil {
		autoCompanionModeEnabled = *config.AutoCompanionModeEnabled
	}
	// Existing device configurations predate this field. Keep their established
	// behaviour: missing means voiceprint verification remains enabled.
	voiceprintEnabled := true
	if config.VoiceprintEnabled != nil {
		voiceprintEnabled = *config.VoiceprintEnabled
	}
	responseDecisionMode, responseDecisionPolicy := normalizeResponseDecisionConfig(config.ResponseDecision)
	return normalizedConsumerInteractionConfig{
		Mode:                           mode,
		FollowupIdleSeconds:            idleSeconds,
		FollowupPolicyMode:             policyMode,
		FollowupOpenPercent:            openPercent,
		InterruptSilentCooldownSeconds: interruptSilentCooldownSeconds,
		ResponseDecisionMode:           responseDecisionMode,
		ResponseDecisionPolicy:         responseDecisionPolicy,
		AutoCompanionModeEnabled:       autoCompanionModeEnabled,
		VoiceprintEnabled:              voiceprintEnabled,
	}, true
}

func normalizeResponseDecisionConfig(config consumerRuntimeResponseDecisionConfig) (string, string) {
	mode := strings.ToUpper(strings.TrimSpace(config.Mode))
	policy := strings.ToUpper(strings.TrimSpace(config.Policy))
	if mode == "" {
		mode = "ENFORCE"
	}
	if policy == "" {
		policy = "FAST_DECIDE_V1"
	}
	if mode == "OFF" {
		return "OFF", ""
	}
	if (mode != "SHADOW" && mode != "ENFORCE") || policy != "FAST_DECIDE_V1" {
		return "OFF", ""
	}
	return mode, policy
}

func normalizeFollowupPolicyMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(strings.ReplaceAll(mode, "-", "_"))) {
	case followupPolicyStagedWakeWord:
		return followupPolicyStagedWakeWord
	default:
		return followupPolicyOff
	}
}

func normalizeConsumerInteractionMode(mode string) string {
	switch normalizeInteractionMode(mode) {
	case "simplex", "single", "oneshot":
		return "simplex"
	case "halfduplex", "continuous", "continue":
		return "half_duplex"
	case "fullduplex", "full":
		return "full_duplex"
	default:
		return ""
	}
}

func (s *Session) applyRuntimeInteractionConfig(config normalizedConsumerInteractionConfig) {
	// ASR-only intentionally has no authenticated owner/participant boundary.
	// Never let a durable device preference or the dev-console fallback turn on
	// a feature that would collect group-participant speech in this session.
	if !s.voiceprintEnabledForSession() {
		config.AutoCompanionModeEnabled = false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.interactionKnown = true
	s.interactionContinuous = config.Continuous()
	s.interactionMode = config.Mode
	s.interactionRuntimeConfigured = true
	s.playbackBargeInEnabled = config.PlaybackBargeInEnabled()
	s.followupIdleSeconds = config.FollowupIdleSeconds
	s.autoCompanionModeEnabled = config.AutoCompanionModeEnabled
}

func (s *Session) setConsumerVoiceprintEnabled(enabled bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	// Reserved for a future, separately reviewed admission policy. Runtime
	// configuration must not silently re-enable voiceprint in the current state
	// machine because that would reintroduce an unbounded external dependency.
	s.consumerVoiceprintEnabled = false
	s.mu.Unlock()
}

func (s *Session) setConsumerTTSConfig(voiceID string, contextTexts []string, speed float64) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.consumerTTSVoiceID = strings.TrimSpace(voiceID)
	s.consumerTTSContextTexts = append([]string(nil), contextTexts...)
	s.consumerTTSSpeed = normalizeConsumerTTSSpeed(speed)
	s.mu.Unlock()
}

func normalizeConsumerTTSSpeed(speed float64) float64 {
	if speed == 0 || math.IsNaN(speed) || math.IsInf(speed, 0) {
		return 1
	}
	if speed < 0.5 {
		return 0.5
	}
	if speed > 2 {
		return 2
	}
	return math.Round(speed*10) / 10
}

func formatConsumerTTSSpeed(speed float64) string {
	return strconv.FormatFloat(normalizeConsumerTTSSpeed(speed), 'f', 1, 64)
}

func normalizeConsumerTTSContextTexts(values []string) []string {
	const maxContextTexts = 8
	const maxContextTextBytes = 1024
	result := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if len(value) > maxContextTextBytes {
			continue
		}
		result = append(result, value)
		if len(result) == maxContextTexts {
			break
		}
	}
	return result
}

func setTTSContextTextsAttribute(attributes map[string]string, values []string) {
	if len(values) == 0 {
		delete(attributes, "tts_context_texts")
		return
	}
	encoded, err := json.Marshal(values)
	if err != nil {
		delete(attributes, "tts_context_texts")
		return
	}
	attributes["tts_context_texts"] = string(encoded)
}

func (s *Session) consumerVoiceprintPolicyEnabled() bool {
	return false
}

func (s *Session) voiceprintEnabledForSession() bool {
	if s == nil || s.disableVoiceprint {
		return false
	}
	return s.consumerVoiceprintPolicyEnabled()
}

func (s *Session) applyDeviceInteractionConfigAsync(config normalizedConsumerInteractionConfig) {
	if s == nil || s.server == nil || !s.mcpEnabled() {
		return
	}
	connectionEpoch := s.currentControlEpoch()
	syncKey := firmwareInteractionSyncKey(config)
	s.mu.Lock()
	if s.deviceInteractionModeSynced == syncKey && s.deviceInteractionModeSyncedEpoch == connectionEpoch {
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()

	go func() {
		ctx, cancel := context.WithTimeout(s.Context, mcpBackgroundTimeout)
		defer cancel()
		modeTool, err := s.applyDeviceInteractionMode(ctx, config.Mode, connectionEpoch)
		if err != nil && !isOptionalMCPConfigError(err) {
			s.server.warn(s.Context, "device_gateway.consumer_config.interaction_device_mode_sync_failed", s.ID, map[string]any{
				"mode":  config.Mode,
				"error": err.Error(),
			})
			return
		}
		timeoutTool, err := s.applyDeviceFollowupIdleTimeout(ctx, config.FollowupIdleSeconds, connectionEpoch)
		if err != nil && !isOptionalMCPConfigError(err) {
			s.server.warn(s.Context, "device_gateway.consumer_config.interaction_device_timeout_sync_failed", s.ID, map[string]any{
				"followup_idle_seconds": config.FollowupIdleSeconds,
				"error":                 err.Error(),
			})
			return
		}
		if modeTool == "" && timeoutTool == "" {
			s.server.trace(s.Context, "device_gateway.consumer_config.interaction_device_sync_skipped", s.ID, map[string]any{
				"mode":                  config.Mode,
				"followup_idle_seconds": config.FollowupIdleSeconds,
				"error":                 errString(err),
			})
			return
		}
		s.controlMu.RLock()
		if ctx.Err() != nil || s.controlClosing || s.controlEpoch != connectionEpoch {
			s.controlMu.RUnlock()
			return
		}
		s.mu.Lock()
		s.deviceInteractionModeSynced = syncKey
		s.deviceInteractionModeSyncedEpoch = connectionEpoch
		s.mu.Unlock()
		s.controlMu.RUnlock()
		s.server.trace(s.Context, "device_gateway.consumer_config.interaction_device_synced", s.ID, map[string]any{
			"mode":                  config.Mode,
			"followup_idle_seconds": config.FollowupIdleSeconds,
			"mode_tool":             modeTool,
			"timeout_tool":          timeoutTool,
		})
	}()
}

func (s *Session) applyDeviceInteractionMode(ctx context.Context, mode string, connectionEpoch uint64) (string, error) {
	v2Mode, ok := firmwareInteractionModeV2(mode)
	if ok {
		_, tool, err := s.executeFirstAvailableMCPToolAtEpoch(
			ctx, connectionEpoch,
			newID("interaction_mode"),
			[]string{"ls.built_in.switch_full_duplex_v2"},
			map[string]any{"mode": v2Mode},
		)
		if err == nil {
			return tool, nil
		}
		if !errors.Is(err, ErrMCPToolNotFound) {
			return "", err
		}
	}
	legacyMode, ok := firmwareInteractionModeLegacy(mode)
	if !ok {
		return "", nil
	}
	_, tool, err := s.executeFirstAvailableMCPToolAtEpoch(
		ctx, connectionEpoch,
		newID("interaction_mode"),
		[]string{"buildin_duplex_ctrl"},
		map[string]any{"mode": legacyMode},
	)
	if err != nil {
		return "", err
	}
	return tool, nil
}

func (s *Session) applyDeviceFollowupIdleTimeout(ctx context.Context, seconds int, connectionEpoch uint64) (string, error) {
	if seconds <= 0 {
		return "", nil
	}
	_, tool, err := s.executeFirstAvailableMCPToolAtEpoch(
		ctx, connectionEpoch,
		newID("interaction_timeout"),
		[]string{"ls.built_in.set_interaction_config"},
		map[string]any{"idle_exit_timeout_ms": seconds * 1000},
	)
	if err != nil {
		return "", err
	}
	return tool, nil
}

func firmwareInteractionModeV2(mode string) (string, bool) {
	switch normalizeConsumerInteractionMode(mode) {
	case "simplex":
		return "single", true
	case "half_duplex":
		return "duplex_no_interrupt", true
	case "full_duplex":
		return "duplex", true
	default:
		return "", false
	}
}

func firmwareInteractionModeLegacy(mode string) (string, bool) {
	switch normalizeConsumerInteractionMode(mode) {
	case "simplex":
		return "single", true
	case "half_duplex", "full_duplex":
		return "full_duplex", true
	default:
		return "", false
	}
}

func firmwareInteractionSyncKey(config normalizedConsumerInteractionConfig) string {
	return fmt.Sprintf("%s:%d", config.Mode, config.FollowupIdleSeconds)
}

func isOptionalMCPConfigError(err error) bool {
	return errors.Is(err, ErrMCPNotSupported) || errors.Is(err, ErrMCPToolNotFound) || errors.Is(err, ErrMCPDeviceNotOnline)
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func boolAttribute(value bool) string {
	if value {
		return "true"
	}
	return "false"
}
