package phase6

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

type RequestContextDTO struct {
	RequestID       string            `contract:"request_id"`
	TraceID         string            `contract:"trace_id"`
	Traceparent     string            `contract:"traceparent"`
	TenantID        string            `contract:"tenant_id"`
	SubjectID       string            `contract:"subject_id"`
	DeviceID        string            `contract:"device_id"`
	SessionID       string            `contract:"session_id"`
	RunID           string            `contract:"run_id"`
	TurnID          string            `contract:"turn_id"`
	IdempotencyKey  string            `contract:"idempotency_key"`
	DeadlineUnixMS  int64             `contract:"deadline_unix_ms"`
	ContractVersion string            `contract:"contract_version"`
	Locale          string            `contract:"locale"`
	Baggage         map[string]string `contract:"baggage"`
	Caller          any               `contract:"caller"`
}

type SubjectRefDTO struct {
	TenantID  string `contract:"tenant_id"`
	SubjectID string `contract:"subject_id"`
	DeviceID  string `contract:"device_id"`
	SessionID string `contract:"session_id"`
	ProductID string `contract:"product_id"`
	CohortKey string `contract:"cohort_key"`
}

type ContentPartDTO struct {
	Text            string `contract:"text"`
	Media           any    `contract:"media"`
	JSON            any    `contract:"json"`
	DisplayArtifact any    `contract:"display_artifact"`
}

type DeviceCapabilityCard struct {
	CapabilityKey       string   `contract:"capability_key"`
	Version             string   `contract:"version"`
	DisplayName         string   `contract:"display_name"`
	SupportedOperations []string `contract:"supported_operations"`
	SafetyPolicyHash    string   `contract:"safety_policy_hash"`
	TTLMS               int64    `contract:"ttl_ms"`
	SchemaHash          string   `contract:"schema_hash"`
}

type DeviceToolDescriptorDTO struct {
	ModelExposure    string         `contract:"model_exposure"`
	Name             string         `contract:"name"`
	Version          string         `contract:"version"`
	Description      string         `contract:"description"`
	InputSchema      map[string]any `contract:"input_schema"`
	SideEffect       string         `contract:"side_effect"`
	ApprovalRequired bool           `contract:"approval_required"`
	DefaultTimeoutMS int64          `contract:"default_timeout_ms"`
	MaximumTimeoutMS int64          `contract:"max_timeout_ms"`
}

type DeviceCapabilitySnapshotDTO struct {
	SnapshotID           string                    `contract:"snapshot_id"`
	Subject              SubjectRefDTO             `contract:"subject"`
	GatewayInstanceID    string                    `contract:"gateway_instance_id"`
	ConnectionEpoch      string                    `contract:"connection_epoch"`
	ProductKey           string                    `contract:"product_key"`
	DeviceCatalogVersion string                    `contract:"device_catalog_version"`
	Capabilities         []DeviceCapabilityCard    `contract:"capabilities"`
	Tools                []DeviceToolDescriptorDTO `contract:"tools"`
	ContentSHA256        string                    `contract:"content_sha256"`
	CapturedUnixMS       int64                     `contract:"captured_unix_ms"`
}

type GatewayTurnDTO struct {
	FinalTurnID              string                      `contract:"final_turn_id"`
	ConversationID           string                      `contract:"conversation_id"`
	ClientTurnID             string                      `contract:"client_turn_id"`
	Modality                 string                      `contract:"modality"`
	Input                    []ContentPartDTO            `contract:"input"`
	InputSHA256              string                      `contract:"input_sha256"`
	DeviceCapabilitySnapshot DeviceCapabilitySnapshotDTO `contract:"device_capability_snapshot"`
	AcceptedByGatewayUnixMS  int64                       `contract:"accepted_by_gateway_unix_ms"`
	SurfaceID                string                      `contract:"surface_id"`
	SurfaceRevision          uint64                      `contract:"surface_revision"`
	Speech                   SpeechEvidenceDTO           `contract:"speech"`
	ResumeAfterDeliverySeq   uint64                      `contract:"resume_after_delivery_seq"`
}

type SpeechEvidenceDTO struct {
	AudioEpoch            int64   `contract:"audio_epoch"`
	FinalRevision         uint64  `contract:"final_revision"`
	SupersedesRevision    uint64  `contract:"supersedes_revision"`
	TranscriptID          string  `contract:"transcript_id"`
	SpeakerProfileID      string  `contract:"speaker_profile_id"`
	SpeakerConfidence     float64 `contract:"speaker_confidence"`
	EOUReason             string  `contract:"eou_reason"`
	ASRModelVersion       string  `contract:"asr_model_version"`
	SpeechIdentityVersion string  `contract:"speech_identity_version"`
}

type SurfaceEventDTO struct {
	SurfaceEventID     string           `contract:"surface_event_id"`
	SurfaceID          string           `contract:"surface_id"`
	Kind               string           `contract:"kind"`
	Operation          string           `contract:"operation"`
	OutputSegmentID    string           `contract:"output_segment_id"`
	SegmentRevision    uint64           `contract:"segment_revision"`
	Content            []ContentPartDTO `contract:"content"`
	SourceEventSeqs    []uint64         `contract:"source_event_seqs"`
	ModelVisible       bool             `contract:"model_visible"`
	UserVisible        bool             `contract:"user_visible"`
	DataClassification string           `contract:"data_classification"`
	OccurredUnixMS     int64            `contract:"occurred_unix_ms"`
}

type PresentationIntentDTO struct {
	SentenceExpression *SentenceExpressionDTO `contract:"sentence_expression"`
	Screen             ScreenPresentationDTO  `contract:"screen"`
	Voice              VoicePresentationDTO   `contract:"voice"`
	Motion             MotionPresentationDTO  `contract:"motion"`
	Confidence         float64                `contract:"confidence"`
	ValidUntilUnixMS   int64                  `contract:"valid_until_unix_ms"`
	PolicyVersion      string                 `contract:"policy_version"`
	ModelRoute         string                 `contract:"model_route"`
}

type SentenceExpressionDTO struct {
	ContractVersion  string `contract:"contract_version"`
	Intent           string `contract:"intent"`
	ActionConstraint string `contract:"action_constraint"`
	ValidUntilUnixMS int64  `contract:"valid_until_unix_ms"`
}

type ScreenPresentationDTO struct {
	Expression        string  `contract:"expression"`
	Intensity         float64 `contract:"intensity"`
	DisplayDurationMS int64   `contract:"display_duration_ms"`
}

type VoicePresentationDTO struct {
	Style     string  `contract:"style"`
	Intensity float64 `contract:"intensity"`
}

type MotionPresentationDTO struct {
	Cue               string  `contract:"cue"`
	Intensity         float64 `contract:"intensity"`
	DisplayDurationMS int64   `contract:"display_duration_ms"`
}

type TerminalFenceDTO struct {
	TerminalGeneration uint64 `contract:"terminal_generation"`
	FenceToken         string `contract:"fence_token"`
	Status             string `contract:"status"`
	Terminal           bool   `contract:"terminal"`
	ResultSHA256       string `contract:"result_sha256"`
	TerminalUnixMS     int64  `contract:"terminal_unix_ms"`
	Error              any    `contract:"error"`
}

type RevisionFenceDTO struct {
	ExpectedRevision uint64 `contract:"expected_revision"`
	ObservedRevision uint64 `contract:"observed_revision"`
	Generation       uint64 `contract:"generation"`
	FenceToken       string `contract:"fence_token"`
	ReasonCode       string `contract:"reason_code"`
}

type TtsSynthesisRequestDTO struct {
	EmojiExpression    *EmojiExpression      `contract:"emoji_expression"`
	OutputID           string                `contract:"output_id"`
	OutputLane         string                `contract:"output_lane"`
	FinalSentence      *bool                 `contract:"final_sentence"`
	SynthesisID        string                `contract:"synthesis_id"`
	OutputSegmentID    string                `contract:"output_segment_id"`
	Text               string                `contract:"text"`
	VoiceKey           string                `contract:"voice_key"`
	VoiceVersion       string                `contract:"voice_version"`
	PresentationIntent PresentationIntentDTO `contract:"presentation_intent"`
	DeadlineUnixMS     int64                 `contract:"deadline_unix_ms"`
}

type TtsSynthesisTerminalDTO struct {
	SynthesisID     string           `contract:"synthesis_id"`
	OutputSegmentID string           `contract:"output_segment_id"`
	AudioRef        string           `contract:"audio_ref"`
	AudioSHA256     string           `contract:"audio_sha256"`
	UsageCost       any              `contract:"usage_cost"`
	Terminal        TerminalFenceDTO `contract:"terminal"`
}

type PlaybackCommandDTO struct {
	PlaybackID      string           `contract:"playback_id"`
	SynthesisID     string           `contract:"synthesis_id"`
	OutputSegmentID string           `contract:"output_segment_id"`
	UtteranceID     string           `contract:"utterance_id"`
	SentenceSeq     uint64           `contract:"sentence_seq"`
	TTLMS           int64            `contract:"ttl_ms"`
	Fence           RevisionFenceDTO `contract:"fence"`
}

type PlaybackTerminalDTO struct {
	PlaybackID        string           `contract:"playback_id"`
	SynthesisID       string           `contract:"synthesis_id"`
	OutputSegmentID   string           `contract:"output_segment_id"`
	UtteranceID       string           `contract:"utterance_id"`
	SentenceSeq       uint64           `contract:"sentence_seq"`
	GatewayInstanceID string           `contract:"gateway_instance_id"`
	ConnectionEpoch   string           `contract:"connection_epoch"`
	Terminal          TerminalFenceDTO `contract:"terminal"`
}

type DeviceEffectCommandDTO struct {
	EffectID           string                `contract:"effect_id"`
	OutputSegmentID    string                `contract:"output_segment_id"`
	CapabilityKey      string                `contract:"capability_key"`
	CapabilityVersion  string                `contract:"capability_version"`
	PresentationIntent PresentationIntentDTO `contract:"presentation_intent"`
	TTLMS              int64                 `contract:"ttl_ms"`
	Fence              RevisionFenceDTO      `contract:"fence"`
}

type DeviceEffectTerminalDTO struct {
	EffectID          string           `contract:"effect_id"`
	OutputSegmentID   string           `contract:"output_segment_id"`
	CapabilityKey     string           `contract:"capability_key"`
	CapabilityVersion string           `contract:"capability_version"`
	GatewayInstanceID string           `contract:"gateway_instance_id"`
	ConnectionEpoch   string           `contract:"connection_epoch"`
	Terminal          TerminalFenceDTO `contract:"terminal"`
}

type DeviceToolRequestDTO struct {
	DeviceStateFence         any              `contract:"device_state_fence"`
	ActionID                 string           `contract:"action_id"`
	CallID                   string           `contract:"call_id"`
	ToolName                 string           `contract:"tool_name"`
	ToolVersion              string           `contract:"tool_version"`
	Arguments                any              `contract:"arguments"`
	CapabilitySnapshotID     string           `contract:"capability_snapshot_id"`
	CapabilitySnapshotSHA256 string           `contract:"capability_snapshot_sha256"`
	DeviceCatalogVersion     string           `contract:"device_catalog_version"`
	DeadlineUnixMS           int64            `contract:"deadline_unix_ms"`
	Execution                any              `contract:"execution"`
	RequestFence             RevisionFenceDTO `contract:"request_fence"`
}

type DeviceToolTerminalDTO struct {
	ActionID                 string           `contract:"action_id"`
	CallID                   string           `contract:"call_id"`
	ToolName                 string           `contract:"tool_name"`
	ToolVersion              string           `contract:"tool_version"`
	Result                   any              `contract:"result"`
	Error                    any              `contract:"error"`
	CapabilitySnapshotID     string           `contract:"capability_snapshot_id"`
	CapabilitySnapshotSHA256 string           `contract:"capability_snapshot_sha256"`
	DeviceCatalogVersion     string           `contract:"device_catalog_version"`
	GatewayInstanceID        string           `contract:"gateway_instance_id"`
	ConnectionEpoch          string           `contract:"connection_epoch"`
	Execution                any              `contract:"execution"`
	Terminal                 TerminalFenceDTO `contract:"terminal"`
	RequestFence             RevisionFenceDTO `contract:"request_fence"`
}

type RuntimeAcceptedDTO struct {
	RunID        string `contract:"run_id"`
	TurnID       string `contract:"turn_id"`
	Generation   uint64 `contract:"generation"`
	StateVersion uint64 `contract:"state_version"`
	Duplicate    bool   `contract:"duplicate"`
}

type GatewayRuntimeCommandDTO struct {
	Context              RequestContextDTO        `contract:"context"`
	GatewaySeq           uint64                   `contract:"gateway_seq"`
	Turn                 *GatewayTurnDTO          `contract:"turn"`
	PlaybackTerminal     *PlaybackTerminalDTO     `contract:"playback_terminal"`
	DeviceEffectTerminal *DeviceEffectTerminalDTO `contract:"device_effect_terminal"`
	SurfaceAck           *SurfaceEventDTO         `contract:"surface_ack"`
	DeviceToolTerminal   *DeviceToolTerminalDTO   `contract:"device_tool_terminal"`
}

type GatewayRuntimeEventDTO struct {
	Context             RequestContextDTO       `contract:"context"`
	RuntimeSeq          uint64                  `contract:"runtime_seq"`
	EventID             string                  `contract:"event_id"`
	DeliverySeq         uint64                  `contract:"delivery_seq"`
	SurfaceEvent        *SurfaceEventDTO        `contract:"surface_event"`
	TtsRequest          *TtsSynthesisRequestDTO `contract:"tts_request"`
	PlaybackCommand     *PlaybackCommandDTO     `contract:"playback_command"`
	DeviceEffectCommand *DeviceEffectCommandDTO `contract:"device_effect_command"`
	Error               any                     `contract:"error"`
	RuntimeAccepted     *RuntimeAcceptedDTO     `contract:"runtime_accepted"`
	DeviceToolRequest   *DeviceToolRequestDTO   `contract:"device_tool_request"`
}

type SubmitPlaybackTerminalRequestDTO struct {
	Context  RequestContextDTO   `contract:"context"`
	Terminal PlaybackTerminalDTO `contract:"terminal"`
}

type SubmitDeviceEffectTerminalRequestDTO struct {
	Context  RequestContextDTO       `contract:"context"`
	Terminal DeviceEffectTerminalDTO `contract:"terminal"`
}

type SubmitDeviceToolTerminalRequestDTO struct {
	Context  RequestContextDTO     `contract:"context"`
	Terminal DeviceToolTerminalDTO `contract:"terminal"`
}

type GetSurfaceStateRequestDTO struct {
	Context         RequestContextDTO `contract:"context"`
	SurfaceID       string            `contract:"surface_id"`
	MinimumRevision uint64            `contract:"minimum_revision"`
}

type SurfaceStateResponseDTO struct {
	SurfaceID string            `contract:"surface_id"`
	Revision  uint64            `contract:"revision"`
	Events    []SurfaceEventDTO `contract:"events"`
	Error     any               `contract:"error"`
}

func (s Scope) RequestContextDTO(deadlineUnixMS int64) RequestContextDTO {
	return RequestContextDTO{
		RequestID:       s.RequestID,
		TraceID:         s.TraceID,
		Traceparent:     s.Traceparent,
		TenantID:        s.TenantID,
		SubjectID:       s.SubjectID,
		DeviceID:        s.DeviceID,
		SessionID:       s.SessionID,
		RunID:           s.RunID,
		TurnID:          s.TurnID,
		IdempotencyKey:  s.IdempotencyKey,
		DeadlineUnixMS:  deadlineUnixMS,
		ContractVersion: firstNonEmpty(s.ContractVersion, GatewayPolicyVersion),
		Locale:          s.Locale,
	}
}

func (s CapabilitySnapshot) DTO(scope Scope) DeviceCapabilitySnapshotDTO {
	connectionEpoch := firstNonEmpty(s.ConnectionEpochToken, fmt.Sprint(firstNonZero(s.ConnectionEpoch, scope.ConnectionEpoch)))
	cards := append([]DeviceCapabilityCard(nil), s.CapabilityCards...)
	if len(cards) == 0 {
		cards = defaultCapabilityCards(s)
	}
	productKey := firstNonEmpty(s.ProductKey, s.Product, string(s.DeviceClass))
	tools := make([]DeviceToolDescriptorDTO, 0, len(s.DeviceTools))
	for _, tool := range s.DeviceTools {
		tools = append(tools, DeviceToolDescriptorDTO{
			Name: tool.Name, Version: tool.Version, Description: tool.Description,
			InputSchema: tool.InputSchema, SideEffect: tool.SideEffect,
			ApprovalRequired: tool.ApprovalRequired, DefaultTimeoutMS: tool.DefaultTimeoutMS,
			MaximumTimeoutMS: tool.MaximumTimeoutMS, ModelExposure: tool.ModelExposure,
		})
	}
	dto := DeviceCapabilitySnapshotDTO{
		SnapshotID:           s.SnapshotID,
		Subject:              SubjectRefDTO{TenantID: firstNonEmpty(s.TenantID, scope.TenantID), SubjectID: firstNonEmpty(s.SubjectID, scope.SubjectID), DeviceID: s.DeviceID, SessionID: s.SessionID, ProductID: firstNonEmpty(s.ProductID, productKey)},
		GatewayInstanceID:    firstNonEmpty(s.GatewayInstanceID, scope.GatewayInstanceID),
		ConnectionEpoch:      connectionEpoch,
		ProductKey:           productKey,
		DeviceCatalogVersion: firstNonEmpty(s.DeviceCatalogVersion, CapabilitySnapshotVersion),
		Capabilities:         cards,
		Tools:                tools,
		ContentSHA256:        s.ContentSHA256,
		CapturedUnixMS:       s.CapturedUnixMS,
	}
	if dto.ContentSHA256 == "" {
		dto.ContentSHA256 = stableHash(dto.SnapshotID, dto.Subject.DeviceID, dto.Subject.SessionID, dto.ConnectionEpoch, dto.ProductKey, dto.DeviceCatalogVersion, len(dto.Capabilities))
	}
	return dto
}

func (t RuntimeTurn) GatewayTurnDTO() GatewayTurnDTO {
	text := strings.TrimSpace(t.Text)
	inputSHA := firstNonEmpty(t.InputSHA256, t.TextSHA256, stableHash(text))
	modality := "INPUT_MODALITY_VOICE"
	if t.Modality == RuntimeInputModalityEvent {
		modality = "INPUT_MODALITY_EVENT"
	}
	accepted := t.AcceptedByGatewayUnixMS
	if accepted == 0 {
		accepted = time.Now().UTC().UnixMilli()
	}
	return GatewayTurnDTO{
		FinalTurnID:              firstNonEmpty(t.FinalTurnID, stableID("final_turn", t.SessionID, t.RunID, t.TurnID, t.InputRevision, inputSHA)),
		ConversationID:           firstNonEmpty(t.ConversationID, t.SessionID),
		ClientTurnID:             firstNonEmpty(t.ClientTurnID, t.TurnID),
		Modality:                 modality,
		Input:                    []ContentPartDTO{{Text: text}},
		InputSHA256:              inputSHA,
		DeviceCapabilitySnapshot: t.DeviceCapabilitySnapshot.DTO(Scope{TenantID: t.TenantID, SubjectID: t.SubjectID, DeviceID: t.DeviceID, SessionID: t.SessionID, ConnectionEpoch: t.ConnectionEpoch, GatewayInstanceID: t.GatewayInstanceID}),
		AcceptedByGatewayUnixMS:  accepted,
		SurfaceID:                firstNonEmpty(t.SurfaceID, stableID("surface", t.SessionID)),
		SurfaceRevision:          t.SurfaceRevision,
		ResumeAfterDeliverySeq:   t.ResumeAfterDeliverySeq,
		Speech: SpeechEvidenceDTO{
			AudioEpoch: t.Speech.AudioEpoch, FinalRevision: t.Speech.FinalRevision,
			SupersedesRevision: t.Speech.SupersedesRevision, TranscriptID: t.Speech.TranscriptID,
			SpeakerProfileID: t.Speech.SpeakerProfileID, SpeakerConfidence: t.Speech.SpeakerConfidence,
			EOUReason: t.Speech.EOUReason, ASRModelVersion: t.Speech.ASRModelVersion,
			SpeechIdentityVersion: t.Speech.SpeechIdentityVersion,
		},
	}
}

func (i SpeechIntent) TtsSynthesisRequestDTO(presentation PresentationIntentDTO) TtsSynthesisRequestDTO {
	return TtsSynthesisRequestDTO{
		OutputID:           i.OutputID,
		OutputLane:         i.OutputLane,
		FinalSentence:      &i.FinalSentence,
		SynthesisID:        firstNonEmpty(i.SynthesisID, i.DeliveryID),
		OutputSegmentID:    i.OutputSegmentID,
		Text:               i.Text,
		VoiceKey:           firstNonEmpty(i.VoiceKey, "default"),
		VoiceVersion:       i.VoiceVersion,
		PresentationIntent: presentation,
		DeadlineUnixMS:     i.ValidUntilUnixMS,
	}
}

func (t TerminalRecord) PlaybackTerminalDTO() PlaybackTerminalDTO {
	return PlaybackTerminalDTO{
		PlaybackID:        firstNonEmpty(t.PlaybackID, t.DeliveryID),
		SynthesisID:       firstNonEmpty(t.SynthesisID, t.DeliveryID),
		OutputSegmentID:   t.OutputSegmentID,
		UtteranceID:       t.UtteranceID,
		SentenceSeq:       firstNonZero(t.SentenceSeq, 1),
		GatewayInstanceID: t.GatewayInstanceID,
		ConnectionEpoch:   firstNonEmpty(t.ConnectionEpochToken, fmt.Sprint(t.ConnectionEpoch)),
		Terminal:          t.TerminalFenceDTO(),
	}
}

func (t TerminalRecord) DeviceEffectTerminalDTO() DeviceEffectTerminalDTO {
	return DeviceEffectTerminalDTO{
		EffectID:          firstNonEmpty(t.EffectID, t.CommandID),
		OutputSegmentID:   t.OutputSegmentID,
		CapabilityKey:     t.CapabilityKey,
		CapabilityVersion: t.CapabilityVersion,
		GatewayInstanceID: t.GatewayInstanceID,
		ConnectionEpoch:   firstNonEmpty(t.ConnectionEpochToken, fmt.Sprint(t.ConnectionEpoch)),
		Terminal:          t.TerminalFenceDTO(),
	}
}

func (t TerminalRecord) TerminalFenceDTO() TerminalFenceDTO {
	return TerminalFenceDTO{
		TerminalGeneration: t.Generation,
		FenceToken:         firstNonEmpty(t.IdempotencyKey, stableID("fence", t.SessionID, t.RunID, t.TurnID, t.Kind, t.Generation)),
		Status:             terminalActionStatus(t.Status),
		Terminal:           IsFinalStatus(t.Status),
		ResultSHA256:       stableHash(t.Kind, t.Status, t.ReasonCode, t.OutputSegmentID, t.DeliveryID, t.CommandID, t.TotalChunks, t.TotalBytes),
		TerminalUnixMS:     t.CompletedUnixMS,
	}
}

func presentationDTO(intent PresentationIntent) PresentationIntentDTO {
	var expression *SentenceExpressionDTO
	if source := intent.SentenceExpression; source != nil {
		expression = &SentenceExpressionDTO{ContractVersion: source.ContractVersion, Intent: source.Intent,
			ActionConstraint: source.ActionConstraint, ValidUntilUnixMS: source.ValidUntilUnixMS}
	}
	return PresentationIntentDTO{
		SentenceExpression: expression,
		Screen:             ScreenPresentationDTO{Expression: firstNonEmpty(intent.ScreenExpression, "SCREEN_EXPRESSION_NEUTRAL"), Intensity: intent.Confidence},
		Voice:              VoicePresentationDTO{Style: firstNonEmpty(intent.VoiceStyle, "VOICE_STYLE_NEUTRAL"), Intensity: intent.Confidence},
		Motion:             MotionPresentationDTO{Cue: firstNonEmpty(intent.MotionCue, "MOTION_CUE_NONE"), Intensity: intent.Confidence},
		Confidence:         intent.Confidence,
		ValidUntilUnixMS:   intent.ValidUntilUnixMS,
		PolicyVersion:      intent.PolicyVersion,
	}
}

func defaultCapabilityCards(snapshot CapabilitySnapshot) []DeviceCapabilityCard {
	var cards []DeviceCapabilityCard
	// Adapt V1 photo tool identities into V2's declarative camera contract.
	// Preserve the negotiated name so Runtime dispatches the exact operation.
	var cameraOperations []string
	seen := make(map[string]bool)
	for _, tool := range snapshot.DeviceTools {
		name := strings.TrimSpace(tool.Name)
		switch strings.ReplaceAll(strings.ToLower(name), ".", "_") {
		case "ls_built_in_take_photo", "camera_take_photo", "take_photo", "camera", "camera_capture":
			if !seen[name] {
				cameraOperations = append(cameraOperations, name)
				seen[name] = true
			}
		}
	}
	if len(cameraOperations) > 0 {
		sort.Strings(cameraOperations)
		cards = append(cards, DeviceCapabilityCard{CapabilityKey: "camera", Version: "v1", DisplayName: "Camera", SupportedOperations: cameraOperations, TTLMS: 30_000, SchemaHash: stableHash("camera", "v1", cameraOperations)})
	}
	if snapshot.SupportsPlayback {
		cards = append(cards, DeviceCapabilityCard{CapabilityKey: "playback", Version: "v1", DisplayName: "Playback", SupportedOperations: []string{"play"}, TTLMS: 30_000, SchemaHash: stableHash("playback", "v1")})
	}
	if snapshot.SupportsVoice {
		cards = append(cards, DeviceCapabilityCard{CapabilityKey: "voice", Version: "v1", DisplayName: "Voice", SupportedOperations: []string{"speak"}, TTLMS: 30_000, SchemaHash: stableHash("voice", "v1")})
	}
	if snapshot.SupportsScreen {
		cards = append(cards, DeviceCapabilityCard{CapabilityKey: "screen_expression", Version: "v1", DisplayName: "Screen Expression", SupportedOperations: append([]string(nil), snapshot.SupportedScreenEffects...), TTLMS: 10_000, SchemaHash: stableHash("screen_expression", "v1")})
	}
	if snapshot.SupportsMotion {
		cards = append(cards, DeviceCapabilityCard{CapabilityKey: "motion_cue", Version: "v1", DisplayName: "Motion Cue", SupportedOperations: append([]string(nil), snapshot.SupportedMotionEffects...), TTLMS: 10_000, SchemaHash: stableHash("motion_cue", "v1")})
	}
	return cards
}

func terminalActionStatus(status TerminalStatus) string {
	switch status {
	case TerminalStatusCompleted, TerminalStatusDowngraded:
		return "ACTION_STATUS_SUCCEEDED"
	case TerminalStatusCancelled:
		return "ACTION_STATUS_CANCELLED"
	case TerminalStatusTimedOut:
		return "ACTION_STATUS_TIMED_OUT"
	case TerminalStatusAccepted:
		return "ACTION_STATUS_RUNNING"
	default:
		return "ACTION_STATUS_FAILED"
	}
}

func firstNonZero[T ~uint64 | ~int64](values ...T) T {
	var zero T
	for _, value := range values {
		if value != zero {
			return value
		}
	}
	return zero
}
