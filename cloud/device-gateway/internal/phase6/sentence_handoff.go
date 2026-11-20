package phase6

import (
	"context"
	"slices"
	"time"
)

// Immutable original execution metadata, without transcript or device tools.
// It survives Runtime delivery ACK and Gateway restart, independently of an
// optional command claim. Recovery reports facts; it NEVER resends a schedule.
type SentenceHandoff struct {
	Binding        SentenceAudioBinding
	Terminal       TerminalRecord
	DeadlineUnixMS int64
}

type SentenceHandoffStore interface {
	RegisterSentenceHandoff(context.Context, SentenceHandoff) error
	ReconcileSentenceHandoffs(context.Context, int) (int, error)
}

func SentenceExpressionCapabilityCard() DeviceCapabilityCard {
	return DeviceCapabilityCard{CapabilityKey: SentenceExpressionVersion, Version: SentenceExpressionVersion, DisplayName: "句段表达意图",
		SupportedOperations: []string{"intent:AFFIRM", "intent:DISAGREE", "intent:INQUIRE", "intent:GREET", "constraint:NOD", "constraint:SHAKE_HEAD", "constraint:TILT_HEAD"}}
}

func (c CapabilitySnapshot) SupportsSentenceExpression() bool {
	count := 0
	for _, card := range c.CapabilityCards {
		if card.CapabilityKey != SentenceExpressionVersion {
			continue
		}
		count++
		if card.Version != SentenceExpressionVersion {
			return false
		}
		if slices.Contains(card.SupportedOperations, "emoji_direct:emoji-direct.v1") {
			continue
		}
		for _, op := range SentenceExpressionCapabilityCard().SupportedOperations {
			if !slices.Contains(card.SupportedOperations, op) {
				return false
			}
		}
	}
	return count == 1
}

func NewSentenceHandoff(cap CapabilitySnapshot, intent PresentationIntent, exec ExecutionRef) (SentenceHandoff, error) {
	if exec.SentenceBinding == nil || !exec.SentenceBinding.matches(exec, intent) || exec.Scope.Validate() != nil {
		return SentenceHandoff{}, ErrSentenceBindingConflict
	}
	b := *exec.SentenceBinding
	if err := b.Validate(); err != nil {
		return SentenceHandoff{}, err
	}
	if cap.DeviceID != b.DeviceID || cap.SessionID != b.SessionID || cap.TenantID != b.TenantID || cap.ConnectionEpoch != b.ConnectionEpoch ||
		cap.SnapshotID == "" || cap.ContentSHA256 == "" || !cap.SupportsSentenceExpression() || exec.StartedUnixMS <= 0 {
		return SentenceHandoff{}, ErrSentenceDeviceContext
	}
	t := TerminalRecord{Kind: TerminalKindDeviceEffect, ActionID: "device_effect", OutputID: exec.OutputID, OutputSegmentID: exec.OutputSegmentID,
		CommandID: SentenceCommandID(b), EffectID: SentenceCommandID(b), DeliveryID: b.DeliveryID,
		CapabilityKey: SentenceExpressionVersion, CapabilityVersion: SentenceExpressionVersion,
		CapabilitySnapshotID: cap.SnapshotID, CapabilitySnapshotSHA256: cap.ContentSHA256, DeviceCatalogVersion: cap.DeviceCatalogVersion,
		Adapter: "session_product_adapter", Product: cap.Product, Generation: exec.Generation, AudioEpoch: exec.AudioEpoch,
		ConnectionEpoch: exec.Scope.ConnectionEpoch, StartedUnixMS: exec.StartedUnixMS, PolicyVersion: GatewayPolicyVersion}.WithScope(exec.Scope)
	original := exec.Scope
	t.OriginalScope = &original
	t.ConnectionEpochToken = firstNonEmpty(cap.ConnectionEpochToken, t.ConnectionEpochToken)
	// Dispatch validity and execution observation have different deadlines.
	// 3s audio wait + 15s plan lifetime + 2s receipt grace; never renewable.
	return SentenceHandoff{b, t, max(exec.StartedUnixMS, b.Expression.ValidUntilUnixMS) + (20 * time.Second).Milliseconds()}, nil
}

func (h SentenceHandoff) validate() error {
	if err := h.Binding.Validate(); err != nil {
		return err
	}
	t, b := h.Terminal, h.Binding
	if t.Kind != TerminalKindDeviceEffect || t.CommandID != SentenceCommandID(b) || t.EffectID != t.CommandID ||
		t.OriginalScope == nil || t.OriginalScope.TenantID != b.TenantID || t.DeviceID != b.DeviceID || t.SessionID != b.SessionID || t.RunID != b.RunID || t.TurnID != b.TurnID ||
		t.OutputID != b.OutputID || t.OutputSegmentID != b.OutputSegmentID || t.DeliveryID != b.DeliveryID ||
		t.Generation != b.RuntimeGeneration || t.AudioEpoch != b.AudioEpoch || t.ConnectionEpoch != b.ConnectionEpoch ||
		t.Status != "" || t.CompletedUnixMS != 0 || t.StartedUnixMS <= 0 || h.DeadlineUnixMS <= t.StartedUnixMS ||
		t.CapabilitySnapshotID == "" || t.CapabilitySnapshotSHA256 == "" {
		return ErrSentenceBindingConflict
	}
	s := t.OriginalScope
	if s.Validate() != nil || s.DeviceID != b.DeviceID || s.SessionID != b.SessionID || s.RunID != b.RunID || s.TurnID != b.TurnID || s.ConnectionEpoch != b.ConnectionEpoch ||
		s.RequestID != t.RequestID || s.TraceID != t.TraceID || s.IdempotencyKey != t.IdempotencyKey {
		return ErrSentenceBindingConflict
	}
	return nil
}
