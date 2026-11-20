package robot

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

const PresentationCapabilitiesVersion = "presentation-capabilities.v1"
const SemanticCapabilitiesVersion = "presentation-capabilities.v2"
const SemanticCapabilityRevision = "semantic-intents.v1"
const SemanticResultCapabilityRevision = "semantic-intents.v2"
const ExpressiveIntentCapabilityRevision = "semantic-intents.v3"
const ExtendedIntentCapabilityRevision = "semantic-intents.v4"
const EmojiPerformanceCapabilityRevision = "emoji-performances.v1"
const LocalEmojiCapabilityRevision = "emoji-performances.v2"

func DirectEmojiRevision(v string) bool {
	return v == EmojiPerformanceCapabilityRevision || v == LocalEmojiCapabilityRevision
}

func ExpressiveIntentRevision(v string) bool {
	return v == ExpressiveIntentCapabilityRevision || v == ExtendedIntentCapabilityRevision || DirectEmojiRevision(v)
}

func SemanticResultRevision(v string) bool {
	return v == SemanticResultCapabilityRevision || ExpressiveIntentRevision(v)
}

// The first expressive protocol deliberately negotiates a fixed minimum set,
// not arbitrary device-provided model instructions.
func (m PresentationCapabilities) ExpressiveIntents() bool {
	if !m.SemanticDelivery() || !ExpressiveIntentRevision(m.CapabilityRevision) {
		return false
	}
	if m.CapabilityRevision == LocalEmojiCapabilityRevision {
		return true // Protocol support only; rendering support belongs to the device.
	}
	if m.CapabilityRevision == EmojiPerformanceCapabilityRevision {
		return len(m.SemanticTokens["MOTION"]) > 0
	}
	for _, token := range []string{"AFFIRM", "DISAGREE", "INQUIRE", "GREET", "NOD", "SHAKE_HEAD", "TILT_HEAD"} {
		if !slices.Contains(m.SemanticTokens["MOTION"], token) {
			return false
		}
	}
	return true
}

// Phase vocabulary is discoverable but not a sentence capability: the device
// runs LISTEN/THINK from voice_state, not an AUDIO_STARTED schedule.
func (m PresentationCapabilities) SentenceIntentExtensions() []string {
	if !m.ExpressiveIntents() || m.CapabilityRevision != ExtendedIntentCapabilityRevision {
		return nil
	}
	var intents []string
	for _, intent := range []string{"THANK", "COMFORT", "CELEBRATE"} {
		if slices.Contains(m.SemanticTokens["MOTION"], intent) {
			intents = append(intents, intent)
		}
	}
	return intents
}

const maxPresentationAdvertisementBytes = 8192

// PresentationAdvertisement is canonical JSON, held by value. Session copies
// cannot alias mutable device capability maps. Only the connection handshake
// accepts it; it is not proof of execution or a replacement for authentication.
type PresentationAdvertisement string

type PresentationCapabilities struct {
	PreparationProtocol  string              `json:"preparation_protocol,omitempty"`
	SemanticTokens       map[string][]string `json:"semantic_tokens,omitempty"`
	SchemaVersion        string              `json:"schema_version"`
	DeviceBootID         string              `json:"device_boot_id"`
	CapabilityRevision   string              `json:"capability_revision"`
	CoordinationProtocol string              `json:"coordination_protocol"`
	LocalBehaviorLayers  []string            `json:"local_behavior_layers"`
	ExpressionTokens     []string            `json:"expression_tokens"`
	TimingMode           string              `json:"timing_mode,omitempty"`
	MotionPreviewTokens  []string            `json:"motion_preview_tokens,omitempty"`
	MotionProfiles       []string            `json:"motion_profiles"`
	ChannelResources     map[string][]string `json:"channel_resources"`
	ContentClock         string              `json:"content_clock"`
	CompletionEvidence   []string            `json:"completion_evidence"`
	SegmentIdentity      bool                `json:"segment_identity"`
	UnifiedCancel        bool                `json:"unified_cancel"`
	MaxCuesPerPlan       uint32              `json:"max_cues_per_plan"`
}

func (a *PresentationAdvertisement) UnmarshalJSON(data []byte) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		*a = ""
		return nil
	}
	if len(data) > maxPresentationAdvertisementBytes {
		return errors.New("presentation advertisement too large")
	}
	if err := ValidateUniqueJSON(data); err != nil {
		return err
	}
	// Preserve all unknown-version fields for reconnect comparison without
	// interpreting a future schema as v1. UseNumber avoids rounding 64-bit IDs.
	var object map[string]any
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(&object); err != nil {
		return err
	}
	if object == nil {
		return errors.New("presentation must be an object")
	}
	version, ok := object["schema_version"].(string)
	if !ok || !capabilityID(version) {
		return errors.New("invalid presentation schema_version")
	}
	var canonical []byte
	var err error
	if version == PresentationCapabilitiesVersion || version == SemanticCapabilitiesVersion {
		if version == SemanticCapabilitiesVersion {
			for key := range object {
				switch key {
				case "schema_version", "device_boot_id", "capability_revision", "coordination_protocol", "semantic_tokens", "segment_identity", "unified_cancel", "max_cues_per_plan", "preparation_protocol":
				default:
					return errors.New("implementation field in semantic capabilities")
				}
			}
		}
		var m PresentationCapabilities
		dec = json.NewDecoder(bytes.NewReader(data))
		dec.DisallowUnknownFields()
		if err = dec.Decode(&m); err != nil {
			return err
		}
		if err = m.normalize(); err != nil {
			return err
		}
		canonical, err = json.Marshal(m)
	} else {
		canonical, err = json.Marshal(object)
	}
	if err != nil {
		return err
	}
	*a = PresentationAdvertisement(canonical)
	return nil
}

func (a PresentationAdvertisement) MarshalJSON() ([]byte, error) {
	if a == "" {
		return []byte("null"), nil
	}
	return []byte(a), nil
}

// Snapshot returns fresh ownership, never an alias into a live Session.
func (a PresentationAdvertisement) Snapshot() (PresentationCapabilities, bool) {
	var m PresentationCapabilities
	if a == "" || json.Unmarshal([]byte(a), &m) != nil || (m.SchemaVersion != PresentationCapabilitiesVersion && m.SchemaVersion != SemanticCapabilitiesVersion) {
		return m, false
	}
	return m, true
}

// CanResume only permits a declared boot to survive transport replacement.
// Legacy clients retain their existing grace-window behavior. Unknown schemas
// and unavailable boot IDs force a new Session while preserving ordinary audio.
func (a PresentationAdvertisement) CanResume() bool {
	if a == "" {
		return true
	}
	m, ok := a.Snapshot()
	return ok && m.DeviceBootID != ""
}

func (a PresentationAdvertisement) Status() string {
	if a == "" {
		return "legacy"
	}
	m, ok := a.Snapshot()
	if !ok {
		return "unsupported_schema"
	}
	if m.DeviceBootID == "" {
		return "missing_boot_id"
	}
	if m.CoordinationProtocol == "" {
		return "local_only"
	}
	return "advertised" // Discovery only; Agent agreement and runtime gates still required.
}

func capabilityID(s string) bool {
	if len(s) == 0 || len(s) > 128 {
		return false
	}
	for _, r := range s {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || strings.ContainsRune("._:-", r)) {
			return false
		}
	}
	return true
}

func normalizeCapabilitySet(values *[]string) error {
	if len(*values) > 32 {
		return errors.New("capability set too large")
	}
	for _, value := range *values {
		if !capabilityID(value) {
			return fmt.Errorf("invalid capability identifier")
		}
	}
	slices.Sort(*values)
	if len(slices.Compact(*values)) != len(*values) {
		return errors.New("duplicate capability identifier")
	}
	if len(*values) == 0 {
		*values = nil
	}
	return nil
}

func (m *PresentationCapabilities) normalize() error {
	if m.PreparationProtocol != "" && (m.PreparationProtocol != "emoji-preparation.v1" || m.CapabilityRevision != LocalEmojiCapabilityRevision || !m.SemanticDelivery()) {
		return errors.New("unsupported presentation preparation protocol")
	}
	if m.SemanticDelivery() {
		if (m.CapabilityRevision != SemanticCapabilityRevision && !SemanticResultRevision(m.CapabilityRevision)) || !capabilityID(m.DeviceBootID) || m.CoordinationProtocol != "multimodal.v1" ||
			!m.SegmentIdentity || !m.UnifiedCancel || m.MaxCuesPerPlan == 0 || m.MaxCuesPerPlan > 8 || (len(m.SemanticTokens) == 0 && m.CapabilityRevision != LocalEmojiCapabilityRevision) || len(m.SemanticTokens) > 2 ||
			m.TimingMode != "" || m.ContentClock != "" || len(m.LocalBehaviorLayers)+len(m.ExpressionTokens)+len(m.MotionPreviewTokens)+len(m.MotionProfiles)+len(m.ChannelResources)+len(m.CompletionEvidence) != 0 {
			return errors.New("invalid semantic presentation prerequisites")
		}
		for modality, tokens := range m.SemanticTokens {
			if m.CapabilityRevision == LocalEmojiCapabilityRevision && modality == "MOTION" {
				return errors.New("local emoji profile must not advertise a motion list")
			}
			if (modality != "EXPRESSION" && modality != "MOTION") || len(tokens) == 0 {
				return errors.New("invalid semantic modality")
			}
			if m.CapabilityRevision == EmojiPerformanceCapabilityRevision && modality == "MOTION" {
				if len(tokens) > len(DirectEmojiMeanings) {
					return errors.New("emoji capability set too large")
				}
				for _, token := range tokens {
					if _, ok := DirectEmojiMeanings[token]; !ok {
						return errors.New("unsupported Main emoji")
					}
				}
				slices.Sort(tokens)
				if len(slices.Compact(tokens)) != len(tokens) {
					return errors.New("duplicate emoji")
				}
			} else if err := normalizeCapabilitySet(&tokens); err != nil {
				return err
			}
			m.SemanticTokens[modality] = tokens
		}
		return nil
	}
	if len(m.SemanticTokens) != 0 {
		return errors.New("semantic tokens require capabilities v2")
	}
	if (m.DeviceBootID != "" && !capabilityID(m.DeviceBootID)) || !capabilityID(m.CapabilityRevision) {
		return errors.New("invalid presentation boot/revision")
	}
	if m.CoordinationProtocol != "" && m.CoordinationProtocol != "multimodal.v1" {
		return errors.New("unsupported coordination_protocol in v1")
	}
	if m.ContentClock != "NONE" && m.ContentClock != "SOURCE_PCM_CONSUMED" {
		return errors.New("invalid presentation content_clock")
	}
	if m.TimingMode != "" && m.TimingMode != "TTS_SEGMENT" {
		return errors.New("invalid presentation timing_mode")
	}
	if m.TimingMode == "TTS_SEGMENT" && (m.ContentClock != "NONE" || len(m.MotionProfiles) != 0 || len(m.ChannelResources) != 0) {
		return errors.New("segment preview cannot advertise physical motion or a content clock")
	}
	if m.TimingMode == "" && len(m.MotionPreviewTokens) != 0 {
		return errors.New("motion preview requires segment timing")
	}
	if m.MaxCuesPerPlan > 8 || len(m.ChannelResources) > 32 {
		return errors.New("presentation capacity exceeds v1 limit")
	}
	for _, values := range []*[]string{&m.LocalBehaviorLayers, &m.ExpressionTokens, &m.MotionProfiles, &m.MotionPreviewTokens, &m.CompletionEvidence} {
		if err := normalizeCapabilitySet(values); err != nil {
			return err
		}
	}
	for _, layer := range m.LocalBehaviorLayers {
		if layer != "BASE_LIFE" && layer != "SESSION_STATE" && layer != "SEMANTIC" {
			return errors.New("invalid local behavior layer")
		}
	}
	for _, evidence := range m.CompletionEvidence {
		if m.TimingMode == "TTS_SEGMENT" && evidence != "UI_SUBMITTED" {
			return errors.New("segment preview only supports UI submission evidence")
		}
		switch evidence {
		case "UI_SUBMITTED", "DISPLAY_FLUSHED", "OPEN_LOOP_SEQUENCE", "POSITION_CONFIRMED", "SIMULATED":
		default:
			return errors.New("invalid completion evidence capability")
		}
	}
	for channel, resources := range m.ChannelResources {
		if !capabilityID(channel) || len(resources) == 0 {
			return errors.New("invalid channel resource mapping")
		}
		if err := normalizeCapabilitySet(&resources); err != nil {
			return err
		}
		m.ChannelResources[channel] = resources
	}
	if len(m.ChannelResources) == 0 {
		m.ChannelResources = nil
	}
	// Local animations and legacy telemetry must never imply scheduled execution.
	if m.CoordinationProtocol == "" && (m.TimingMode != "" || len(m.MotionPreviewTokens) != 0 || m.MaxCuesPerPlan != 0 || m.SegmentIdentity || m.UnifiedCancel ||
		len(m.ExpressionTokens) != 0 || len(m.MotionProfiles) != 0 || len(m.ChannelResources) != 0 || len(m.CompletionEvidence) != 0) {
		return errors.New("scheduled capabilities require coordination_protocol")
	}
	if m.CoordinationProtocol != "" && (m.DeviceBootID == "" || m.MaxCuesPerPlan == 0 || !m.SegmentIdentity || !m.UnifiedCancel || !m.SupportsPresentationTiming() || len(m.CompletionEvidence) == 0) {
		return errors.New("incomplete coordination prerequisites")
	}
	return nil
}

// SupportsPresentationTiming requires an explicit coarse mode; NONE by itself
// never weakens the original exact-clock prerequisite. Call on normalized caps.
func (m PresentationCapabilities) SupportsPresentationTiming() bool {
	return m.SemanticDelivery() || (m.TimingMode == "" && m.ContentClock == "SOURCE_PCM_CONSUMED") ||
		(m.TimingMode == "TTS_SEGMENT" && m.ContentClock == "NONE")
}

func (m PresentationCapabilities) SemanticDelivery() bool {
	return m.SchemaVersion == SemanticCapabilitiesVersion
}

func (m PresentationCapabilities) MarshalJSON() ([]byte, error) {
	type plain PresentationCapabilities
	if !m.SemanticDelivery() {
		return json.Marshal(plain(m))
	}
	return json.Marshal(struct {
		PreparationProtocol  string              `json:"preparation_protocol,omitempty"`
		SchemaVersion        string              `json:"schema_version"`
		DeviceBootID         string              `json:"device_boot_id"`
		CapabilityRevision   string              `json:"capability_revision"`
		CoordinationProtocol string              `json:"coordination_protocol"`
		SemanticTokens       map[string][]string `json:"semantic_tokens"`
		SegmentIdentity      bool                `json:"segment_identity"`
		UnifiedCancel        bool                `json:"unified_cancel"`
		MaxCuesPerPlan       uint32              `json:"max_cues_per_plan"`
	}{m.PreparationProtocol, m.SchemaVersion, m.DeviceBootID, m.CapabilityRevision, m.CoordinationProtocol, m.SemanticTokens, m.SegmentIdentity, m.UnifiedCancel, m.MaxCuesPerPlan})
}
