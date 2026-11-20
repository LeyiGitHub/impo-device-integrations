package httpapi

import (
	"context"
	"errors"
	"time"

	"device-gateway/internal/phase6"
)

func (a phase6SessionProductAdapter) HandoffSentencePresentation(ctx context.Context, snapshot phase6.CapabilitySnapshot, intent phase6.PresentationIntent, exec phase6.ExecutionRef) (bool, error) {
	if a.session == nil || a.session.server == nil || (!a.session.server.sentenceEgressEnabled && !snapshot.SupportsSentenceExpression()) {
		return false, nil
	}
	store, ok := a.session.server.phase6Store.(phase6.SentenceHandoffStore)
	if !ok {
		return true, phase6.ErrMissingPort
	}
	h, err := phase6.NewSentenceHandoff(snapshot, intent, exec)
	if err != nil {
		return true, err
	}
	_, _, err = a.session.server.phase6Store.FreezeSentenceBinding(ctx, h.Binding)
	if err != nil && !errors.Is(err, phase6.ErrStaleConnectionEpoch) {
		return true, err
	}
	err = store.RegisterSentenceHandoff(ctx, h)
	if err == nil {
		a.session.server.log(ctx, "device_gateway.phase6.sentence_handoff", h.Binding.SessionID, map[string]any{
			"tenant_id": h.Binding.TenantID, "device_id": h.Binding.DeviceID, "trace_id": exec.Scope.TraceID, "run_id": h.Binding.RunID,
			"command_id": h.Terminal.CommandID, "output_segment_id": h.Binding.OutputSegmentID, "deadline_unix_ms": h.DeadlineUnixMS})
	}
	return true, err
}

// Unbound, disabled and standalone effects remain non-executing. Executable
// sentences use durable handoff plus the ORIGINAL media writer, never MCP.
func (a phase6SessionProductAdapter) unavailableSentenceExpression(ctx context.Context, snapshot phase6.CapabilitySnapshot, intent phase6.PresentationIntent, exec phase6.ExecutionRef) phase6.DeviceEffectResult {
	now := time.Now().UTC()
	status, reason := sentenceExpressionUnavailableReason(intent.SentenceExpression, now)
	if a.session != nil && a.session.server != nil && a.session.server.sentenceEgressEnabled && intent.SentenceExpression.Intent == "INTENT_NONE" && exec.SentenceBinding == nil {
		status, reason = phase6.TerminalStatusSkipped, "sentence_standalone_without_audio"
	}
	if ctx.Err() != nil {
		status, reason = phase6StatusForError(ctx.Err()), "sentence_expression_context_closed"
	}
	commandID, effectID := a.PresentationExecutionIdentity(intent, exec)
	return phase6.DeviceEffectResult{Terminal: phase6.TerminalRecord{
		Kind: phase6.TerminalKindDeviceEffect, Status: status, ReasonCode: reason,
		Unevaluable: status == phase6.TerminalStatusUnevaluable,
		ActionID:    "device_effect", OutputID: exec.OutputID, OutputSegmentID: exec.OutputSegmentID,
		CommandID: commandID, EffectID: effectID,
		CapabilityKey: phase6.SentenceExpressionVersion, CapabilityVersion: intent.SentenceExpression.ContractVersion,
		CapabilitySnapshotID: snapshot.SnapshotID, CapabilitySnapshotSHA256: snapshot.ContentSHA256,
		DeviceCatalogVersion: snapshot.DeviceCatalogVersion,
		Adapter:              "session_product_adapter", Product: snapshot.Product,
		Generation: exec.Generation, AudioEpoch: exec.AudioEpoch, ConnectionEpoch: exec.Scope.ConnectionEpoch,
		StartedUnixMS: exec.StartedUnixMS, CompletedUnixMS: now.UnixMilli(),
		DurationMS: max(0, now.UnixMilli()-exec.StartedUnixMS),
	}.WithScope(exec.Scope)}
}

func sentenceExpressionUnavailableReason(expression *phase6.SentenceExpression, now time.Time) (phase6.TerminalStatus, string) {
	if expression.ContractVersion != phase6.SentenceExpressionVersion {
		return phase6.TerminalStatusDowngraded, "sentence_expression_version_unsupported"
	}
	switch expression.Intent {
	case "INTENT_NONE", "INTENT_AFFIRM", "INTENT_DISAGREE", "INTENT_INQUIRE", "INTENT_GREET", "INTENT_THANK", "INTENT_COMFORT", "INTENT_CELEBRATE":
	default:
		return phase6.TerminalStatusDowngraded, "sentence_expression_intent_invalid"
	}
	switch expression.ActionConstraint {
	case "ACTION_CONSTRAINT_UNSPECIFIED", "ACTION_CONSTRAINT_NOD", "ACTION_CONSTRAINT_SHAKE_HEAD", "ACTION_CONSTRAINT_TILT_HEAD":
	default:
		return phase6.TerminalStatusDowngraded, "sentence_expression_constraint_invalid"
	}
	if expression.Intent == "INTENT_NONE" && expression.ActionConstraint != "ACTION_CONSTRAINT_UNSPECIFIED" {
		return phase6.TerminalStatusDowngraded, "sentence_expression_none_with_constraint"
	}
	if expression.ValidUntilUnixMS <= now.UnixMilli() {
		return phase6.TerminalStatusTimedOut, "sentence_expression_expired"
	}
	// Even NONE may carry a screen intent. Do not claim that screen completed
	// while this new profile has no executable device scheduler.
	return phase6.TerminalStatusUnevaluable, "sentence_expression_scheduler_unavailable"
}
