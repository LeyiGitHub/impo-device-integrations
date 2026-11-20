package phase6

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
)

const (
	GatewayPolicyVersion      = "device_gateway.phase6.v1"
	SurfaceEventVersion       = "surface.events.v1"
	CapabilitySnapshotVersion = "device.capability_snapshot.v1"
	SpeechIdentityVersion     = "speech-identity.grpc.v1"
)

var (
	ErrInvalidScope          = errors.New("phase6 scope is incomplete")
	ErrMissingPort           = errors.New("phase6 required port is missing")
	ErrScopeMismatch         = errors.New("phase6 scope mismatch")
	ErrCapabilityMismatch    = errors.New("phase6 capability snapshot mismatch")
	ErrStaleConnectionEpoch  = errors.New("phase6 stale connection epoch")
	ErrTerminalAlreadyFinal  = errors.New("phase6 terminal already recorded")
	ErrIdempotencyConflict   = errors.New("phase6 idempotency conflict")
	ErrInvalidCommand        = errors.New("phase6 command is incomplete")
	ErrUnsupportedEffect     = errors.New("phase6 device effect is unsupported")
	ErrRuntimeBodyLeak       = errors.New("phase6 runtime turn contains non-final audio payload")
	ErrLateTerminalIsolated  = errors.New("phase6 late terminal was isolated")
	ErrCapabilityUnavailable = errors.New("phase6 capability snapshot unavailable")
)

type Scope struct {
	RequestID         string
	TraceID           string
	Traceparent       string
	TenantID          string
	SubjectID         string
	DeviceID          string
	SessionID         string
	RunID             string
	TurnID            string
	ConversationID    string
	ClientTurnID      string
	SurfaceID         string
	GatewayInstanceID string
	ContractVersion   string
	Locale            string
	IdempotencyKey    string
	ConnectionEpoch   uint64
}

func (s Scope) Validate() error {
	if strings.TrimSpace(s.RequestID) == "" ||
		strings.TrimSpace(s.TraceID) == "" ||
		strings.TrimSpace(s.DeviceID) == "" ||
		strings.TrimSpace(s.SessionID) == "" ||
		strings.TrimSpace(s.RunID) == "" ||
		strings.TrimSpace(s.TurnID) == "" ||
		strings.TrimSpace(s.IdempotencyKey) == "" ||
		s.ConnectionEpoch == 0 {
		return ErrInvalidScope
	}
	return nil
}

type DeviceClass string

const (
	DeviceClassSpeaker DeviceClass = "speaker"
	DeviceClassTablet  DeviceClass = "tablet"
	DeviceClassReachy  DeviceClass = "reachy"
)

type CapabilitySnapshot struct {
	SnapshotID              string
	Version                 string
	DeviceID                string
	SessionID               string
	TenantID                string
	SubjectID               string
	ProductID               string
	GatewayInstanceID       string
	Product                 string
	ProductKey              string
	DeviceCatalogVersion    string
	DeviceClass             DeviceClass
	ConnectionEpoch         uint64
	ConnectionEpochToken    string
	SupportsVoice           bool
	SupportsScreen          bool
	SupportsMotion          bool
	SupportsPlayback        bool
	CapabilityCards         []DeviceCapabilityCard
	DeviceTools             []DeviceToolDescriptor
	SupportedScreenEffects  []string
	SupportedMotionEffects  []string
	ContentSHA256           string
	CapturedUnixMS          int64
	Source                  string
	RealDeviceEvidenceState string
}

type DeviceToolDescriptor struct {
	ModelExposure    string
	Name             string
	Version          string
	Description      string
	InputSchema      map[string]any
	SideEffect       string
	ApprovalRequired bool
	DefaultTimeoutMS int64
	MaximumTimeoutMS int64
}

func (s CapabilitySnapshot) ValidateForScope(scope Scope) error {
	if strings.TrimSpace(s.SnapshotID) == "" ||
		strings.TrimSpace(s.Version) == "" ||
		strings.TrimSpace(s.DeviceID) == "" ||
		strings.TrimSpace(s.SessionID) == "" ||
		strings.TrimSpace(s.Product) == "" ||
		s.ConnectionEpoch == 0 {
		return ErrCapabilityUnavailable
	}
	if s.DeviceID != scope.DeviceID || s.SessionID != scope.SessionID {
		return fmt.Errorf("%w: capability belongs to %s/%s, scope is %s/%s",
			ErrCapabilityMismatch, s.DeviceID, s.SessionID, scope.DeviceID, scope.SessionID)
	}
	if s.ConnectionEpoch != scope.ConnectionEpoch {
		return fmt.Errorf("%w: capability epoch %d, scope epoch %d",
			ErrStaleConnectionEpoch, s.ConnectionEpoch, scope.ConnectionEpoch)
	}
	return nil
}

type PCMFrame struct {
	Seq            uint64
	CapturedUnixMS int64
	PCM            []byte
	Codec          string
	SampleRate     uint32
	Channels       uint32
	SHA256         string
}

type SpeechRequest struct {
	Scope         Scope
	AudioEpoch    uint64
	Frames        []PCMFrame
	Capability    CapabilitySnapshot
	StartedUnixMS int64
}

type VoiceIdentity struct {
	SpeakerID   string
	Decision    string
	Confidence  float64
	EvidenceSHA string
}

type RuntimeInputModality string

const (
	RuntimeInputModalityVoice RuntimeInputModality = "VOICE"
	RuntimeInputModalityEvent RuntimeInputModality = "EVENT"
)

type FinalTurn struct {
	Scope                 Scope
	AudioEpoch            uint64
	Revision              uint64
	SupersedesRevision    uint64
	UtteranceID           string
	TranscriptID          string
	Text                  string
	Modality              RuntimeInputModality
	ContentSHA256         string
	EOUReason             string
	ASRModelVersion       string
	SpeechIdentityVersion string
	VoiceIdentity         VoiceIdentity
	ShouldSubmit          bool
	PolicyVersion         string
	Capability            CapabilitySnapshot
	IdempotencyKey        string
}

type SpeechEvidence struct {
	AudioEpoch            int64
	FinalRevision         uint64
	SupersedesRevision    uint64
	TranscriptID          string
	SpeakerProfileID      string
	SpeakerConfidence     float64
	EOUReason             string
	ASRModelVersion       string
	SpeechIdentityVersion string
}

func (t FinalTurn) ValidateForRuntime(scope Scope, capability CapabilitySnapshot) error {
	if t.Scope.DeviceID != scope.DeviceID || t.Scope.SessionID != scope.SessionID ||
		t.Scope.RunID != scope.RunID || t.Scope.TurnID != scope.TurnID ||
		t.Scope.ConnectionEpoch != scope.ConnectionEpoch {
		return ErrScopeMismatch
	}
	if err := capability.ValidateForScope(scope); err != nil {
		return err
	}
	if t.Capability.SnapshotID != "" && t.Capability.SnapshotID != capability.SnapshotID {
		return ErrCapabilityMismatch
	}
	if t.AudioEpoch == 0 || t.Revision == 0 || strings.TrimSpace(t.UtteranceID) == "" {
		return ErrInvalidScope
	}
	if strings.TrimSpace(t.Text) == "" || strings.TrimSpace(t.ContentSHA256) == "" {
		return ErrInvalidScope
	}
	return nil
}

func (t FinalTurn) RuntimeTurn() RuntimeTurn {
	inputHash := firstNonEmpty(t.ContentSHA256, stableHash(t.Text))
	surfaceID := firstNonEmpty(t.Scope.SurfaceID, stableID("surface", t.Scope.SessionID))
	modality := t.Modality
	if modality == "" {
		modality = RuntimeInputModalityVoice
	}
	return RuntimeTurn{
		FinalTurnID:    stableID("final_turn", t.Scope.SessionID, t.Scope.RunID, t.Scope.TurnID, t.Revision, inputHash),
		ConversationID: firstNonEmpty(t.Scope.ConversationID, t.Scope.SessionID),
		ClientTurnID:   firstNonEmpty(t.Scope.ClientTurnID, t.Scope.TurnID),
		RequestID:      t.Scope.RequestID,
		TraceID:        t.Scope.TraceID,
		Traceparent:    t.Scope.Traceparent,
		TenantID:       t.Scope.TenantID,
		SubjectID:      t.Scope.SubjectID,
		DeviceID:       t.Scope.DeviceID,
		SessionID:      t.Scope.SessionID,
		RunID:          t.Scope.RunID,
		TurnID:         t.Scope.TurnID,
		UtteranceID:    t.UtteranceID,
		Text:           strings.TrimSpace(t.Text),
		Modality:       modality,
		TextSHA256:     inputHash,
		InputSHA256:    inputHash,
		AudioEpoch:     t.AudioEpoch,
		InputRevision:  t.Revision,
		EOUReason:      t.EOUReason,
		VoiceIdentity:  t.VoiceIdentity,
		Speech: SpeechEvidence{
			AudioEpoch:            int64(t.AudioEpoch),
			FinalRevision:         t.Revision,
			SupersedesRevision:    t.SupersedesRevision,
			TranscriptID:          firstNonEmpty(t.TranscriptID, stableID("transcript", t.Scope.SessionID, t.AudioEpoch, t.UtteranceID, t.Revision)),
			SpeakerProfileID:      t.VoiceIdentity.SpeakerID,
			SpeakerConfidence:     t.VoiceIdentity.Confidence,
			EOUReason:             t.EOUReason,
			ASRModelVersion:       t.ASRModelVersion,
			SpeechIdentityVersion: firstNonEmpty(t.SpeechIdentityVersion, t.PolicyVersion),
		},
		IdempotencyKey:           firstNonEmpty(t.IdempotencyKey, t.Scope.IdempotencyKey),
		ConnectionEpoch:          t.Scope.ConnectionEpoch,
		ConnectionEpochToken:     firstNonEmpty(t.Capability.ConnectionEpochToken, fmt.Sprint(t.Scope.ConnectionEpoch)),
		GatewayInstanceID:        t.Scope.GatewayInstanceID,
		PolicyVersion:            GatewayPolicyVersion,
		CapabilityRef:            t.Capability.SnapshotID,
		DeviceCapabilitySnapshot: t.Capability,
		AcceptedByGatewayUnixMS:  time.Now().UTC().UnixMilli(),
		SurfaceID:                surfaceID,
		SurfaceRevision:          0,
		ContainsPCMBytes:         false,
	}
}

type RuntimeTurn struct {
	FinalTurnID              string
	ConversationID           string
	ClientTurnID             string
	RequestID                string
	TraceID                  string
	Traceparent              string
	TenantID                 string
	SubjectID                string
	DeviceID                 string
	SessionID                string
	RunID                    string
	TurnID                   string
	UtteranceID              string
	Text                     string
	Modality                 RuntimeInputModality
	TextSHA256               string
	InputSHA256              string
	AudioEpoch               uint64
	InputRevision            uint64
	EOUReason                string
	VoiceIdentity            VoiceIdentity
	Speech                   SpeechEvidence
	IdempotencyKey           string
	ConnectionEpoch          uint64
	ConnectionEpochToken     string
	GatewayInstanceID        string
	PolicyVersion            string
	CapabilityRef            string
	DeviceCapabilitySnapshot CapabilitySnapshot
	AcceptedByGatewayUnixMS  int64
	SurfaceID                string
	SurfaceRevision          uint64
	ResumeAfterDeliverySeq   uint64
	ContainsPCMBytes         bool
}

func (t RuntimeTurn) ValidateFinalOnly() error {
	if t.ContainsPCMBytes {
		return ErrRuntimeBodyLeak
	}
	if strings.TrimSpace(t.Text) == "" || strings.TrimSpace(t.TextSHA256) == "" ||
		t.AudioEpoch == 0 || t.InputRevision == 0 || t.ConnectionEpoch == 0 {
		return ErrInvalidScope
	}
	return nil
}

type RuntimeEventType string

const (
	RuntimeEventOutput        RuntimeEventType = "output"
	RuntimeEventPresentation  RuntimeEventType = "presentation"
	RuntimeEventAgentTerminal RuntimeEventType = "agent_terminal"
	RuntimeEventSurface       RuntimeEventType = "surface"
)

type RuntimeEvent struct {
	// DeliveryBinding is a local, authenticated speech transport recovery. It
	// never changes Runtime admission or authorizes a stale device tool call.
	DeliveryBinding *RuntimeDeliveryBinding
	Emoji           *EmojiExpression
	Type            RuntimeEventType
	RunID           string
	TurnID          string
	Output          TextOutput
	Presentation    *PresentationIntent
	AgentTerminal   *TerminalRecord
	Surface         *SurfaceEvent
	OccurredUnixMS  int64
	// Delivery can defer the transport checkpoint until asynchronous side effects
	// have durable terminal evidence. It is local coordination, not a wire field.
	Delivery *RuntimeDeliveryReceipt
}

type RuntimeDeliveryBinding struct {
	Scope      Scope
	AudioEpoch uint64
}

type TextOutput struct {
	OutputLane      string
	OutputID        string
	OutputSegmentID string
	Text            string
	TextSHA256      string
	Final           bool
	// ContinuePlayback keeps the device player open across answer segments.
	// The zero value preserves legacy per-segment final playback.
	ContinuePlayback     bool
	SuppressSurface      bool
	SuppressDeviceEffect bool
}

func (o TextOutput) normalized(fallbackOutputID, fallbackSegmentID string) TextOutput {
	o.OutputID = firstNonEmpty(o.OutputID, fallbackOutputID)
	o.OutputSegmentID = firstNonEmpty(o.OutputSegmentID, fallbackSegmentID)
	o.Text = strings.TrimSpace(o.Text)
	o.TextSHA256 = firstNonEmpty(o.TextSHA256, stableHash(o.Text))
	return o
}

type PresentationIntent struct {
	SentenceExpression *SentenceExpression
	IntentID           string
	ScreenExpression   string
	VoiceStyle         string
	MotionCue          string
	DeviceEffect       string
	Confidence         float64
	ValidUntilUnixMS   int64
	PolicyVersion      string
	SourceOutputID     string
	SourceSegmentID    string
	UnsupportedReason  string
}

// SentenceExpression carries the Runtime's semantic decision, never a concrete
// actuator or an emotion-to-motion mapping. A non-nil NONE is not legacy input.
type SentenceExpression struct {
	// Direct emoji is Gateway-owned metadata. Empty fields preserve historical
	// JSON fingerprints; they are never accepted as Runtime intent enums.
	Emoji            string `json:",omitempty"`
	EmojiMapping     string `json:",omitempty"`
	ContractVersion  string
	Intent           string
	ActionConstraint string
	ValidUntilUnixMS int64
}

const SentenceExpressionVersion = "sentence-expression.v1"

type ExecutionRef struct {
	SentenceBinding *SentenceAudioBinding
	Scope           Scope
	ActionID        string
	OutputID        string
	OutputSegmentID string
	Generation      uint64
	AudioEpoch      uint64
	DeliveryID      string
	IdempotencyKey  string
	StartedUnixMS   int64
}

type SpeechIntent struct {
	OutputLane         string
	Scope              Scope
	SynthesisID        string
	OutputID           string
	OutputSegmentID    string
	UtteranceID        string
	DeliveryID         string
	Text               string
	VoiceKey           string
	VoiceVersion       string
	SemanticVoiceStyle string
	Presentation       PresentationIntent
	FinalSentence      bool
	ValidUntilUnixMS   int64
	AudioEpoch         uint64
	PlaybackGeneration uint64
	IdempotencyKey     string
	Execution          ExecutionRef
}

type PlaybackRequest struct {
	OutputLane       string
	ContinuePlayback bool
	// Declared before the first PCM enqueue, not discovered by an effect worker.
	SentenceExpression *SentenceExpression

	SentenceCapability CapabilitySnapshot
	ScreenExpression   string
	Scope              Scope
	OutputID           string
	OutputSegmentID    string
	DeliveryID         string
	Text               string
	Generation         uint64
	AudioEpoch         uint64
	Chunks             []PCMFrame
	IdempotencyKey     string
	StartedUnixMS      int64
}

type CancelRequest struct {
	Scope             Scope
	OutputID          string
	OutputSegmentID   string
	DeliveryID        string
	CommandID         string
	Generation        uint64
	RuntimeGeneration uint64
	ReasonCode        string
}

type TerminalKind string

const (
	TerminalKindAgent        TerminalKind = "agent"
	TerminalKindTTS          TerminalKind = "tts"
	TerminalKindPlayback     TerminalKind = "playback"
	TerminalKindDeviceEffect TerminalKind = "device_effect"
	TerminalKindDeviceTool   TerminalKind = "device_tool"
)

type TerminalStatus string

const (
	TerminalStatusAccepted    TerminalStatus = "ACCEPTED"
	TerminalStatusCompleted   TerminalStatus = "COMPLETED"
	TerminalStatusFailed      TerminalStatus = "FAILED"
	TerminalStatusCancelled   TerminalStatus = "CANCELLED"
	TerminalStatusTimedOut    TerminalStatus = "TIMED_OUT"
	TerminalStatusDowngraded  TerminalStatus = "DOWNGRADED"
	TerminalStatusSkipped     TerminalStatus = "SKIPPED"
	TerminalStatusUnevaluable TerminalStatus = "UNEVALUABLE"
)

type TerminalRecord struct {
	OriginalScope            *Scope `json:",omitempty"`
	Kind                     TerminalKind
	Status                   TerminalStatus
	ReasonCode               string
	RequestID                string
	TraceID                  string
	DeviceID                 string
	SessionID                string
	RunID                    string
	TurnID                   string
	ActionID                 string
	ExecutionID              string
	CallID                   string
	ToolName                 string
	ToolVersion              string
	OutputID                 string
	OutputSegmentID          string
	UtteranceID              string
	DeliveryID               string
	SynthesisID              string
	PlaybackID               string
	CommandID                string
	EffectID                 string
	CapabilityKey            string
	CapabilityVersion        string
	CapabilitySnapshotID     string
	CapabilitySnapshotSHA256 string
	DeviceCatalogVersion     string
	RequestExpectedRevision  uint64
	RequestObservedRevision  uint64
	RequestFenceToken        string
	RequestFenceReasonCode   string
	ResultJSON               json.RawMessage
	ResultSHA256             string
	ErrorMessage             string
	IdempotencyKey           string
	Product                  string
	Adapter                  string
	GatewayInstanceID        string
	PolicyVersion            string
	ConnectionEpoch          uint64
	ConnectionEpochToken     string
	AudioEpoch               uint64
	Generation               uint64
	SentenceSeq              uint64
	Revision                 uint64
	StartedUnixMS            int64
	CompletedUnixMS          int64
	DurationMS               int64
	TotalChunks              uint64
	TotalBytes               int
	Unevaluable              bool
	Duplicate                bool
}

func (t TerminalRecord) WithScope(scope Scope) TerminalRecord {
	t.RequestID = firstNonEmpty(t.RequestID, scope.RequestID)
	t.TraceID = firstNonEmpty(t.TraceID, scope.TraceID)
	t.DeviceID = firstNonEmpty(t.DeviceID, scope.DeviceID)
	t.SessionID = firstNonEmpty(t.SessionID, scope.SessionID)
	t.RunID = firstNonEmpty(t.RunID, scope.RunID)
	t.TurnID = firstNonEmpty(t.TurnID, scope.TurnID)
	t.IdempotencyKey = firstNonEmpty(t.IdempotencyKey, scope.IdempotencyKey)
	t.GatewayInstanceID = firstNonEmpty(t.GatewayInstanceID, scope.GatewayInstanceID)
	if t.ConnectionEpoch == 0 {
		t.ConnectionEpoch = scope.ConnectionEpoch
	}
	t.ConnectionEpochToken = firstNonEmpty(t.ConnectionEpochToken, fmt.Sprint(t.ConnectionEpoch))
	if t.PolicyVersion == "" {
		t.PolicyVersion = GatewayPolicyVersion
	}
	return t
}

func IsFinalStatus(status TerminalStatus) bool {
	switch status {
	case TerminalStatusCompleted, TerminalStatusFailed, TerminalStatusCancelled,
		TerminalStatusTimedOut, TerminalStatusDowngraded, TerminalStatusSkipped,
		TerminalStatusUnevaluable:
		return true
	default:
		return false
	}
}

type DeviceCommand struct {
	CommandID            string
	SessionID            string
	IdempotencyKey       string
	ProductAdapter       string
	CapabilitySnapshotID string
	EffectKind           string
	SemanticValue        string
	PayloadSHA256        string
	Generation           uint64
	ConnectionEpoch      uint64
	Unsupported          bool
}

type DeviceEffectResult struct {
	Terminal           TerminalRecord
	Commands           []DeviceCommand
	UnsupportedEffects []string
}

type SurfaceEventType string

const (
	SurfaceEventOutput       SurfaceEventType = "output"
	SurfaceEventPresentation SurfaceEventType = "presentation"
	SurfaceEventTerminal     SurfaceEventType = "terminal"
)

type SurfaceEvent struct {
	Version         string
	Revision        uint64
	Type            SurfaceEventType
	SurfaceEventID  string
	SurfaceID       string
	SurfaceKind     string
	Operation       string
	SegmentRevision uint64
	ModelVisible    bool
	UserVisible     bool
	RequestID       string
	TraceID         string
	DeviceID        string
	SessionID       string
	RunID           string
	TurnID          string
	OutputID        string
	OutputSegmentID string
	Text            string
	TextSHA256      string
	Presentation    *PresentationIntent
	Terminal        *TerminalRecord
	CreatedUnixMS   int64
}

type ProcessPCMRequest struct {
	Scope         Scope
	AudioEpoch    uint64
	Frames        []PCMFrame
	StartedUnixMS int64
}

type ProcessResult struct {
	TypedTurn              RuntimeTurn
	Capability             CapabilitySnapshot
	SurfaceRevision        uint64
	AgentTerminals         []TerminalRecord
	TTSTerminals           []TerminalRecord
	PlaybackTerminals      []TerminalRecord
	DeviceEffectTerminals  []TerminalRecord
	SurfaceEvents          []SurfaceEvent
	UnsupportedDowngrades  []string
	DeliveryErrors         []string
	RealDeviceEvidenceNote string
}

type SpeechIdentityPort interface {
	FinalTurn(context.Context, SpeechRequest) (FinalTurn, error)
}

type RuntimePort interface {
	RunFinalTurn(context.Context, RuntimeTurn, func(RuntimeEvent) error) error
	CancelRuntimeTurn(context.Context, CancelRequest) error
}

type SpeechSynthesisPort interface {
	Synthesize(context.Context, SpeechIntent, func(PCMFrame) error) (TerminalRecord, error)
	Cancel(context.Context, CancelRequest) error
}

// StreamingPlaybackPort is an optional playback capability. The coordinator
// uses it when available so synthesized PCM can be handed to the device as it
// arrives while retaining PlaybackPort as the compatibility fallback.
type StreamingPlaybackPort interface {
	BeginStream(context.Context, PlaybackRequest, PCMFrame) (PlaybackStream, error)
}

// Optional, best-effort read-only device preparation. This must not allocate a
// playback generation, dispatch a schedule, or wait for device readiness.
type SentencePreparationPort interface {
	PrepareSentence(context.Context, PlaybackRequest)
}

type PlaybackStream interface {
	Write(context.Context, PCMFrame) error
	Finish(context.Context, TerminalStatus, string) (TerminalRecord, error)
}

type PlaybackPort interface {
	Play(context.Context, PlaybackRequest) (TerminalRecord, error)
	Cancel(context.Context, CancelRequest) error
}

// SurfaceDeliveryPort projects an already-persisted SurfaceEvent to the live
// user surface. Durable SurfaceRepository replay remains authoritative when a
// live connection is absent or delivery fails.
type SurfaceDeliveryPort interface {
	Deliver(context.Context, SurfaceEvent) error
}

type DeviceEffectTerminalPort interface {
	SubmitDeviceEffectTerminal(context.Context, TerminalRecord) error
}

type CapabilityResolver interface {
	Resolve(context.Context, Scope) (CapabilitySnapshot, error)
}

type ProductAdapter interface {
	Name() string
	ExecutePresentation(context.Context, CapabilitySnapshot, PresentationIntent, ExecutionRef) (DeviceEffectResult, error)
}

type Logger interface {
	Log(context.Context, slog.Level, string, ...any)
}

func terminalFromExecution(kind TerminalKind, status TerminalStatus, reason string, exec ExecutionRef, completedAt time.Time) TerminalRecord {
	started := exec.StartedUnixMS
	if started == 0 {
		started = completedAt.UnixMilli()
	}
	return TerminalRecord{
		Kind:            kind,
		Status:          status,
		ReasonCode:      firstNonEmpty(reason, string(status)),
		ActionID:        exec.ActionID,
		OutputID:        exec.OutputID,
		OutputSegmentID: exec.OutputSegmentID,
		DeliveryID:      exec.DeliveryID,
		IdempotencyKey:  firstNonEmpty(exec.IdempotencyKey, exec.Scope.IdempotencyKey),
		PolicyVersion:   GatewayPolicyVersion,
		ConnectionEpoch: exec.Scope.ConnectionEpoch,
		AudioEpoch:      exec.AudioEpoch,
		Generation:      exec.Generation,
		StartedUnixMS:   started,
		CompletedUnixMS: completedAt.UnixMilli(),
		DurationMS:      completedAt.Sub(time.UnixMilli(started)).Milliseconds(),
	}.WithScope(exec.Scope)
}

func statusForContext(ctx context.Context, fallback TerminalStatus) TerminalStatus {
	if errors.Is(ctx.Err(), context.Canceled) {
		return TerminalStatusCancelled
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return TerminalStatusTimedOut
	}
	return fallback
}

func reasonForContext(ctx context.Context, fallback string) string {
	if errors.Is(ctx.Err(), context.Canceled) {
		return "caller_cancelled"
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return "deadline_exceeded"
	}
	return fallback
}

func clonePCMFrames(frames []PCMFrame) []PCMFrame {
	out := make([]PCMFrame, len(frames))
	for i, frame := range frames {
		out[i] = frame
		out[i].PCM = append([]byte(nil), frame.PCM...)
		if out[i].SHA256 == "" && len(out[i].PCM) > 0 {
			out[i].SHA256 = stableHashBytes(out[i].PCM)
		}
	}
	return out
}

func cloneSurfaceEvent(event SurfaceEvent) SurfaceEvent {
	if event.Presentation != nil {
		presentation := *event.Presentation
		event.Presentation = &presentation
	}
	if event.Terminal != nil {
		terminal := *event.Terminal
		event.Terminal = &terminal
	}
	return event
}

func stableID(prefix string, values ...any) string {
	hash := stableHash(values...)
	if len(hash) > 24 {
		hash = hash[:24]
	}
	if strings.TrimSpace(prefix) == "" {
		return hash
	}
	return prefix + "_" + hash
}

func stableHash(values ...any) string {
	parts := make([]string, 0, len(values))
	for _, value := range values {
		parts = append(parts, fmt.Sprint(value))
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])
}

func stableHashBytes(value []byte) string {
	sum := sha256.Sum256(value)
	return hex.EncodeToString(sum[:])
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
