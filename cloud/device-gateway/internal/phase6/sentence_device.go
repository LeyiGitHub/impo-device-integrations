package phase6

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"device-gateway/internal/robot"
)

var (
	ErrSentenceDeviceContext     = errors.New("sentence device context mismatch")
	ErrSentenceDeviceUnsupported = errors.New("sentence device capability unsupported")
	ErrSentenceDeviceExpired     = errors.New("sentence device dispatch expired")
	ErrSentenceExecutionConflict = errors.New("sentence execution conflict")
)

// SentenceDeviceContext is captured at the ORIGINAL media egress, not when an
// asynchronous effect worker happens to run. It never substitutes Runtime's
// generation for the physical player's generation in SentenceAudioBinding.
type SentenceDeviceContext struct {
	DeviceBootID, CapabilityRevision, LogicalSessionID            string
	SessionGeneration, CoordinatorEpoch, ControlEpoch, MediaEpoch uint64
	SentenceSeq, SegmentOrder                                     uint64
}

type SentenceOwner struct {
	LogicalSessionID   string `json:"logical_session_id"`
	SessionGeneration  uint64 `json:"session_generation,string"`
	CoordinatorEpoch   uint64 `json:"coordinator_epoch,string"`
	PlaybackGeneration uint64 `json:"playback_generation,string"`
	TurnID             string `json:"turn_id"`
	DeliveryID         string `json:"delivery_id"`
	OutputID           string `json:"output_id"`
	SentenceSeq        uint64 `json:"sentence_seq,string"`
	SegmentOrder       uint64 `json:"segment_order,string"`
}

type SentenceContextOwner struct {
	LogicalSessionID  string `json:"logical_session_id"`
	SessionGeneration uint64 `json:"session_generation,string"`
	CoordinatorEpoch  uint64 `json:"coordinator_epoch,string"`
}

type SentenceContextAdvertisement struct {
	SchemaVersion      uint32               `json:"schema_version"`
	DeviceBootID       string               `json:"device_boot_id"`
	CapabilityRevision string               `json:"capability_revision"`
	Owner              SentenceContextOwner `json:"owner"`
	ControlEpoch       uint64               `json:"control_epoch,string"`
}

type SentenceDeviceSegment struct {
	SchemaVersion      uint32        `json:"schema_version"`
	DeviceBootID       string        `json:"device_boot_id"`
	CapabilityRevision string        `json:"capability_revision"`
	ControlEpoch       uint64        `json:"control_epoch,string"`
	MediaEpoch         uint64        `json:"media_epoch,string"`
	ContentVersion     string        `json:"content_version"`
	Owner              SentenceOwner `json:"owner"`
}

type SentenceDeviceCue struct {
	CueID            string `json:"cue_id"`
	Modality         string `json:"modality"`
	SemanticToken    string `json:"semantic_token"`
	ActionConstraint string `json:"action_constraint,omitempty"`
	Intensity        string `json:"intensity"`
	Anchor           string `json:"anchor"`
	OffsetMS         uint32 `json:"offset_ms"`
	SyncPoint        string `json:"sync_point"`
	TimingBasis      string `json:"timing_basis"`
	HoldMS           uint32 `json:"hold_ms,omitempty"`
	HandoffPolicy    string `json:"handoff_policy,omitempty"`
}

type SentenceDeviceSchedule struct {
	Action             string              `json:"action"`
	Event              string              `json:"event"`
	SchemaVersion      uint32              `json:"schema_version"`
	CommandID          string              `json:"command_id"`
	PlanID             string              `json:"plan_id"`
	DeviceBootID       string              `json:"device_boot_id"`
	CapabilityRevision string              `json:"capability_revision"`
	ContentVersion     string              `json:"content_version"`
	Owner              SentenceOwner       `json:"owner"`
	AcceptTTLMS        uint32              `json:"accept_ttl_ms"`
	MaxWaitAudioMS     uint32              `json:"max_wait_audio_ms"`
	MaxPlanLifetimeMS  uint32              `json:"max_plan_lifetime_ms"`
	Cues               []SentenceDeviceCue `json:"cues"`
}

// FrozenSentenceCommand is an immutable by-value record. Neither receipt replay
// nor loading a saved record constitutes permission to send it again.
type FrozenSentenceCommand struct {
	// Zero is the historical encoder (missing expression hold fields). Keep
	// its original fingerprint verifiable for reconciliation, never re-send.
	EncoderRevision uint32 `json:",omitempty"`
	Fingerprint     string
	Binding         SentenceAudioBinding
	Device          SentenceDeviceContext
	CommandID       string
	FrozenUnixMS    int64
	Payload         string
	// Frozen original advertisement; optional for pre-closeout motion-only records.
	Advertisement robot.PresentationAdvertisement `json:",omitempty"`
}

func sentenceWireID(v string, limit int) bool {
	if len(v) == 0 || len(v) > limit {
		return false
	}
	for _, c := range v {
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || strings.ContainsRune("._:-", c)) {
			return false
		}
	}
	return true
}

func (d SentenceDeviceContext) Advertisement() (SentenceContextAdvertisement, error) {
	if !sentenceWireID(d.DeviceBootID, 128) || !robot.ExpressiveIntentRevision(d.CapabilityRevision) ||
		!sentenceWireID(d.LogicalSessionID, 128) || d.SessionGeneration == 0 || d.CoordinatorEpoch == 0 || d.ControlEpoch == 0 {
		return SentenceContextAdvertisement{}, ErrSentenceDeviceContext
	}
	return SentenceContextAdvertisement{1, d.DeviceBootID, d.CapabilityRevision,
		SentenceContextOwner{d.LogicalSessionID, d.SessionGeneration, d.CoordinatorEpoch}, d.ControlEpoch}, nil
}

func (d SentenceDeviceContext) Segment(b SentenceAudioBinding) (SentenceDeviceSegment, error) {
	if err := b.Validate(); err != nil {
		return SentenceDeviceSegment{}, err
	}
	// In the cutover architecture Scope.SessionID is the logical Session ID
	// and Scope.ConnectionEpoch is its Control epoch (not a Runtime revision).
	if d.LogicalSessionID != b.SessionID || d.ControlEpoch != b.ConnectionEpoch {
		return SentenceDeviceSegment{}, ErrSentenceDeviceContext
	}
	if _, err := d.Advertisement(); err != nil {
		return SentenceDeviceSegment{}, err
	}
	if d.MediaEpoch == 0 || d.SentenceSeq == 0 || d.SegmentOrder == 0 || d.SegmentOrder > 256 || b.DevicePlaybackGeneration > (1<<53)-1 {
		return SentenceDeviceSegment{}, ErrSentenceDeviceContext
	}
	for _, id := range []string{b.TurnID, b.OutputID, b.ContentVersion} {
		if !sentenceWireID(id, 128) {
			return SentenceDeviceSegment{}, ErrSentenceDeviceContext
		}
	}
	if !sentenceWireID(b.DeliveryID, 127) {
		return SentenceDeviceSegment{}, ErrSentenceDeviceContext
	}
	return SentenceDeviceSegment{1, d.DeviceBootID, d.CapabilityRevision, d.ControlEpoch, d.MediaEpoch, b.ContentVersion,
		SentenceOwner{d.LogicalSessionID, d.SessionGeneration, d.CoordinatorEpoch, b.DevicePlaybackGeneration, b.TurnID, b.DeliveryID, b.OutputID, d.SentenceSeq, d.SegmentOrder}}, nil
}

func FreezeSentenceCommand(b SentenceAudioBinding, d SentenceDeviceContext, ad robot.PresentationAdvertisement, now time.Time) (FrozenSentenceCommand, error) {
	segment, err := d.Segment(b)
	if err != nil {
		return FrozenSentenceCommand{}, err
	}
	// Decode again at this trust boundary: a caller can construct the string
	// type without passing through the authenticated handshake decoder.
	var checked robot.PresentationAdvertisement
	if json.Unmarshal([]byte(ad), &checked) != nil {
		return FrozenSentenceCommand{}, ErrSentenceDeviceUnsupported
	}
	caps, ok := checked.Snapshot()
	if !ok || !caps.ExpressiveIntents() || caps.DeviceBootID != d.DeviceBootID || caps.CapabilityRevision != d.CapabilityRevision {
		return FrozenSentenceCommand{}, ErrSentenceDeviceUnsupported
	}
	intent := strings.TrimPrefix(b.Expression.Intent, "INTENT_")
	direct := b.Expression.Emoji != ""
	if direct {
		_, known := robot.DirectEmojiMeanings[b.Expression.Emoji]
		if !robot.DirectEmojiRevision(caps.CapabilityRevision) || !known || b.Expression.EmojiMapping != robot.DirectEmojiMappingVersion ||
			b.Expression.Intent != "INTENT_NONE" || b.Expression.ActionConstraint != "ACTION_CONSTRAINT_UNSPECIFIED" || b.ScreenExpression != "" ||
			(caps.CapabilityRevision == robot.EmojiPerformanceCapabilityRevision && !slices.Contains(caps.SemanticTokens["MOTION"], b.Expression.Emoji)) {
			return FrozenSentenceCommand{}, ErrSentenceDeviceUnsupported
		}
	} else if b.Expression.EmojiMapping != "" {
		return FrozenSentenceCommand{}, ErrSentenceDeviceUnsupported
	}
	switch b.Expression.Intent {
	case "INTENT_NONE":
	case "INTENT_AFFIRM", "INTENT_DISAGREE", "INTENT_INQUIRE", "INTENT_GREET":
	case "INTENT_THANK", "INTENT_COMFORT", "INTENT_CELEBRATE":
		if !slices.Contains(caps.SentenceIntentExtensions(), intent) {
			return FrozenSentenceCommand{}, ErrSentenceDeviceUnsupported
		}
	default:
		return FrozenSentenceCommand{}, ErrSentenceDeviceUnsupported
	}
	constraint := ""
	switch b.Expression.ActionConstraint {
	case "ACTION_CONSTRAINT_UNSPECIFIED":
	case "ACTION_CONSTRAINT_NOD", "ACTION_CONSTRAINT_SHAKE_HEAD", "ACTION_CONSTRAINT_TILT_HEAD":
		constraint = strings.TrimPrefix(b.Expression.ActionConstraint, "ACTION_CONSTRAINT_")
	default:
		return FrozenSentenceCommand{}, ErrSentenceDeviceUnsupported
	}
	if (intent == "NONE" && constraint != "") || (intent != "NONE" && !slices.Contains(caps.SemanticTokens["MOTION"], intent)) || (constraint != "" && !slices.Contains(caps.SemanticTokens["MOTION"], constraint)) {
		return FrozenSentenceCommand{}, ErrSentenceDeviceUnsupported
	}
	cues := []SentenceDeviceCue{}
	if direct {
		cues = append(cues, SentenceDeviceCue{CueID: "motion_" + b.key(), Modality: "MOTION", SemanticToken: b.Expression.Emoji,
			Intensity: "0.5", Anchor: "AUDIO_STARTED", SyncPoint: "START", TimingBasis: "SENTENCE_BOUNDARY"})
	}
	if intent != "NONE" {
		cues = append(cues, SentenceDeviceCue{CueID: "motion_" + b.key(), Modality: "MOTION", SemanticToken: intent, ActionConstraint: constraint,
			Intensity: "0.5", Anchor: "AUDIO_STARTED", SyncPoint: "START", TimingBasis: "SENTENCE_BOUNDARY"})
	}
	if token := strings.TrimPrefix(b.ScreenExpression, "SCREEN_EXPRESSION_"); token != "" && token != "UNSPECIFIED" && token != "NONE" {
		if !slices.Contains(caps.SemanticTokens["EXPRESSION"], token) {
			return FrozenSentenceCommand{}, ErrSentenceDeviceUnsupported
		}
		cues = append(cues, SentenceDeviceCue{CueID: "expression_" + b.key(), Modality: "EXPRESSION", SemanticToken: token,
			Intensity: "0.5", Anchor: "AUDIO_STARTED", SyncPoint: "START", TimingBasis: "SENTENCE_BOUNDARY",
			HoldMS: 3000, HandoffPolicy: "HOLD_UNTIL_NEXT_SEGMENT"})
	}
	if len(cues) == 0 || uint32(len(cues)) > caps.MaxCuesPerPlan {
		return FrozenSentenceCommand{}, ErrSentenceDeviceUnsupported
	}
	if now.UnixMilli() <= 0 || now.UnixMilli() >= b.Expression.ValidUntilUnixMS {
		return FrozenSentenceCommand{}, ErrSentenceDeviceExpired
	}
	commandID := "sentence_cmd_" + b.key()
	w := SentenceDeviceSchedule{Action: "presentation", Event: "schedule", SchemaVersion: 2,
		CommandID: commandID, PlanID: "sentence_plan_" + b.key(), DeviceBootID: d.DeviceBootID, CapabilityRevision: d.CapabilityRevision,
		ContentVersion: b.ContentVersion, Owner: segment.Owner, AcceptTTLMS: uint32(min(int64(2000), b.Expression.ValidUntilUnixMS-now.UnixMilli())),
		MaxWaitAudioMS: 3000, MaxPlanLifetimeMS: 15000,
		Cues: cues}
	encoded, err := json.Marshal(w)
	if err != nil {
		return FrozenSentenceCommand{}, err
	}
	f := FrozenSentenceCommand{EncoderRevision: 1, Binding: b, Device: d, CommandID: commandID, FrozenUnixMS: now.UnixMilli(), Payload: string(encoded)}
	if b.ScreenExpression != "" || d.CapabilityRevision == robot.ExtendedIntentCapabilityRevision || robot.DirectEmojiRevision(d.CapabilityRevision) {
		f.Advertisement = checked
	}
	proof, _ := json.Marshal(f)
	f.Fingerprint = stableHash(string(proof))
	return f, nil
}

func (f FrozenSentenceCommand) validate() error {
	// Recreate only for validation, never to renew the dispatch TTL. The complete
	// minimum semantic catalog is fixed by this profile; the handshake was
	// independently checked when the original command was frozen.
	caps := robot.PresentationCapabilities{SchemaVersion: robot.SemanticCapabilitiesVersion, DeviceBootID: f.Device.DeviceBootID,
		CapabilityRevision: robot.ExpressiveIntentCapabilityRevision, CoordinationProtocol: "multimodal.v1", SegmentIdentity: true, UnifiedCancel: true, MaxCuesPerPlan: 1,
		SemanticTokens: map[string][]string{"MOTION": {"AFFIRM", "DISAGREE", "INQUIRE", "GREET", "NOD", "SHAKE_HEAD", "TILT_HEAD"}}}
	raw, _ := json.Marshal(caps)
	ad := robot.PresentationAdvertisement(raw)
	if f.Advertisement != "" {
		ad = f.Advertisement
	}
	expected, err := FreezeSentenceCommand(f.Binding, f.Device, ad, time.UnixMilli(f.FrozenUnixMS))
	if err != nil {
		return err
	}
	if f.EncoderRevision == 0 {
		var plan SentenceDeviceSchedule
		if json.Unmarshal([]byte(expected.Payload), &plan) != nil {
			return ErrSentenceBindingConflict
		}
		for i := range plan.Cues {
			plan.Cues[i].HoldMS, plan.Cues[i].HandoffPolicy = 0, ""
		}
		raw, _ := json.Marshal(plan)
		expected.Payload, expected.EncoderRevision, expected.Fingerprint = string(raw), 0, ""
		proof, _ := json.Marshal(expected)
		expected.Fingerprint = stableHash(string(proof))
	}
	if expected != f {
		return ErrSentenceBindingConflict
	}
	return nil
}

func SentenceCommandID(b SentenceAudioBinding) string { return "sentence_cmd_" + b.key() }

// A production implementation must pin original boot/control/media/logical and
// playback identities under the SAME fence as the actual socket write, and
// require the original segment not to have started. A lookup of latest state
// followed by an unlocked write is not an implementation of this contract.
type SentenceScheduleEgress interface {
	SendSentenceSchedule(context.Context, FrozenSentenceCommand) error
}

type SentenceCommandStore interface {
	ClaimSentenceCommand(context.Context, FrozenSentenceCommand) (duplicate bool, err error)
	RecordSentenceExecution(context.Context, SentenceReceiptScope, SentenceDeviceExecution) (duplicate bool, err error)
}

// DispatchSentenceCommand is deliberately one-shot. A durable claim survives
// failed/ambiguous writes and process restarts; duplicates are NOT resent. A
// write or claim is never ACCEPTED/STARTED/COMPLETED evidence.
func DispatchSentenceCommand(ctx context.Context, store SentenceCommandStore, egress SentenceScheduleEgress, f FrozenSentenceCommand, now func() time.Time) (bool, error) {
	if store == nil || egress == nil || now == nil {
		return false, ErrMissingPort
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if err := f.validate(); err != nil {
		return false, err
	}
	if f.EncoderRevision != 1 {
		return false, ErrSentenceDeviceUnsupported // historical records are audit-only
	}
	if now().UnixMilli() >= f.Binding.Expression.ValidUntilUnixMS {
		return false, ErrSentenceDeviceExpired
	}
	duplicate, err := store.ClaimSentenceCommand(ctx, f)
	if err != nil || duplicate {
		return false, err
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if now().UnixMilli() >= f.Binding.Expression.ValidUntilUnixMS {
		return false, ErrSentenceDeviceExpired
	}
	if err := egress.SendSentenceSchedule(ctx, f); err != nil {
		return false, err
	}
	return true, nil
}

type SentenceReceiptScope struct{ TenantID, DeviceID, SessionID string }

type SentenceDeviceExecution struct {
	Action             string        `json:"action"`
	Event              string        `json:"event"`
	SchemaVersion      uint32        `json:"schema_version"`
	CommandID          string        `json:"command_id"`
	PlanID             string        `json:"plan_id"`
	DeviceBootID       string        `json:"device_boot_id"`
	CapabilityRevision string        `json:"capability_revision"`
	ContentVersion     string        `json:"content_version"`
	Owner              SentenceOwner `json:"owner"`
	CueID              string        `json:"cue_id"`
	EventSeq           uint64        `json:"event_seq,string"`
	State              string        `json:"state"`
	ReasonCode         string        `json:"reason_code,omitempty"`
	Phase              string        `json:"phase"`
	Modality           string        `json:"modality"`
	DeviceMonotonicMS  uint64        `json:"device_monotonic_ms,string"`
}

func DecodeSentenceExecution(raw []byte) (SentenceDeviceExecution, error) {
	var e SentenceDeviceExecution
	if len(raw) == 0 || len(raw) > 4096 || robot.ValidateUniqueJSON(raw) != nil {
		return e, ErrSentenceExecutionConflict
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&e) != nil || e.Action != "presentation" || e.Event != "execution" || e.SchemaVersion != 4 || !robot.ExpressiveIntentRevision(e.CapabilityRevision) ||
		e.EventSeq == 0 || e.EventSeq > 16 || e.DeviceMonotonicMS == 0 || e.Owner.SessionGeneration == 0 || e.Owner.CoordinatorEpoch == 0 || e.Owner.PlaybackGeneration == 0 ||
		e.Owner.SentenceSeq == 0 || e.Owner.SegmentOrder == 0 || e.Owner.SegmentOrder > 256 || (e.Modality != "MOTION" && e.Modality != "EXPRESSION") {
		return e, ErrSentenceExecutionConflict
	}
	for _, id := range []string{e.CommandID, e.PlanID, e.DeviceBootID, e.ContentVersion, e.CueID, e.Owner.LogicalSessionID, e.Owner.TurnID, e.Owner.OutputID} {
		if !sentenceWireID(id, 128) {
			return e, ErrSentenceExecutionConflict
		}
	}
	if !sentenceWireID(e.Owner.DeliveryID, 127) || !validSentenceExecutionState(e) {
		return e, ErrSentenceExecutionConflict
	}
	return e, nil
}

func validSentenceExecutionState(e SentenceDeviceExecution) bool {
	if e.Phase == "INITIAL" {
		switch e.State {
		case "STARTED":
			return e.ReasonCode == ""
		case "SKIPPED":
			if e.CapabilityRevision == robot.LocalEmojiCapabilityRevision && e.Modality == "MOTION" && e.ReasonCode == "UNSUPPORTED_EMOJI" {
				return true
			}
			return slices.Contains([]string{"SEGMENT_PASSED", "CUE_LATE", "PLAN_EXPIRED"}, e.ReasonCode)
		case "FAILED":
			return e.ReasonCode == "EXECUTION_FAILED"
		case "CANCELLED":
			return e.ReasonCode == "CANCELLED" || e.ReasonCode == "CONTEXT_INVALIDATED"
		}
	}
	if e.Phase == "TERMINAL" {
		switch e.State {
		case "COMPLETED":
			return e.ReasonCode == ""
		case "FAILED":
			return e.ReasonCode == "EXECUTION_FAILED"
		case "CANCELLED":
			return slices.Contains([]string{"CANCELLED", "REPLACED", "CONTEXT_INVALIDATED"}, e.ReasonCode)
		}
	}
	return false
}

func (f FrozenSentenceCommand) ValidateExecutionPrefix(scope SentenceReceiptScope, events []SentenceDeviceExecution) error {
	if scope != (SentenceReceiptScope{f.Binding.TenantID, f.Binding.DeviceID, f.Binding.SessionID}) || len(events) > 16 {
		return ErrSentenceExecutionConflict
	}
	if err := f.validate(); err != nil {
		return err
	}
	var w SentenceDeviceSchedule
	if json.Unmarshal([]byte(f.Payload), &w) != nil {
		return ErrSentenceExecutionConflict
	}
	seen := map[string]SentenceDeviceExecution{}
	var previous uint64
	for i, e := range events {
		raw, _ := json.Marshal(e)
		if _, err := DecodeSentenceExecution(raw); err != nil {
			return err
		}
		if e.EventSeq != uint64(i+1) || e.DeviceMonotonicMS < previous || e.CommandID != w.CommandID || e.PlanID != w.PlanID || e.DeviceBootID != w.DeviceBootID ||
			e.CapabilityRevision != w.CapabilityRevision || e.ContentVersion != w.ContentVersion || e.Owner != w.Owner {
			return ErrSentenceExecutionConflict
		}
		declared := false
		for _, cue := range w.Cues {
			if cue.CueID == e.CueID && cue.Modality == e.Modality {
				declared = true
			}
		}
		if !declared {
			return ErrSentenceExecutionConflict
		}
		old, exists := seen[e.CueID]
		if e.Phase == "TERMINAL" {
			if !exists || old.Phase != "INITIAL" || old.State != "STARTED" {
				return ErrSentenceExecutionConflict
			}
		} else if exists {
			return ErrSentenceExecutionConflict
		}
		seen[e.CueID] = e
		previous = e.DeviceMonotonicMS
	}
	return nil
}

type SentenceExecutionAck struct {
	SentenceDeviceExecution
	Status string `json:"status"`
}

// On storage or validation failure return NO positive ACK. The transport owns
// the bounded inbox and must write this ACK only on the receiving connection.
func PersistSentenceExecution(ctx context.Context, store SentenceCommandStore, scope SentenceReceiptScope, raw []byte) (SentenceExecutionAck, error) {
	if store == nil {
		return SentenceExecutionAck{}, ErrMissingPort
	}
	e, err := DecodeSentenceExecution(raw)
	if err != nil {
		return SentenceExecutionAck{}, err
	}
	duplicate, err := store.RecordSentenceExecution(ctx, scope, e)
	if err != nil {
		return SentenceExecutionAck{}, err
	}
	e.Event = "execution_ack"
	status := "STORED"
	if duplicate {
		status = "DUPLICATE"
	}
	return SentenceExecutionAck{e, status}, nil
}
