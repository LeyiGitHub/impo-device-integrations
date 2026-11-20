package phase6

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
)

var ErrSentenceBindingConflict = errors.New("sentence audio binding conflict")

// PlaybackAudioIdentity is obtained from the original playback stream, never
// inferred from Runtime revision or looked up from a later active connection.
// It proves local audio association, NOT device egress, acceptance or execution.
type PlaybackAudioIdentity struct {
	DeliveryID               string
	RunID                    string
	TurnID                   string
	OutputID                 string
	TextSHA256               string
	RuntimeGeneration        uint64
	DevicePlaybackGeneration uint64
	AudioEpoch               uint64
}

type SentenceBoundPlaybackStream interface {
	SentenceAudioIdentity() (PlaybackAudioIdentity, error)
}

// SentenceAudioBinding is immutable, tenant-scoped, body-free association with
// the original audio stream. The egress path may prepare it immediately before
// the first PCM enqueue; this is not playback evidence. Device boot/control/
// media ownership needs its own egress fence before any presentation/schedule.
type SentenceAudioBinding struct {
	TenantID                 string
	DeviceID                 string
	SessionID                string
	RunID                    string
	TurnID                   string
	OutputID                 string
	OutputSegmentID          string
	DeliveryID               string
	TextSHA256               string
	ContentVersion           string
	ConnectionEpoch          uint64
	RuntimeGeneration        uint64
	DevicePlaybackGeneration uint64
	AudioEpoch               uint64
	Expression               SentenceExpression
	ScreenExpression         string `json:",omitempty"`
}

type SentenceBindingStore interface {
	FreezeSentenceBinding(context.Context, SentenceAudioBinding) (SentenceAudioBinding, bool, error)
}

func NewSentenceAudioBinding(request PlaybackRequest, identity PlaybackAudioIdentity, expression SentenceExpression) (SentenceAudioBinding, error) {
	return newSentenceAudioBinding(request, identity, expression, false)
}

// NewExternalSentenceAudioBinding preserves an observed microphone fence,
// including the cold-idle zero baseline, for an already admitted external
// output. The caller must own a durable, authenticated output lease. This
// audio-only declaration cannot authorize canonical ASR or presentation work;
// the ordinary constructor and Validate retain their positive capture fence.
func NewExternalSentenceAudioBinding(request PlaybackRequest, identity PlaybackAudioIdentity) (SentenceAudioBinding, error) {
	return newSentenceAudioBinding(request, identity, SentenceExpression{}, true)
}

func newSentenceAudioBinding(request PlaybackRequest, identity PlaybackAudioIdentity, expression SentenceExpression, external bool) (SentenceAudioBinding, error) {
	if identity.DeliveryID != request.DeliveryID || identity.RunID != request.Scope.RunID || identity.TurnID != request.Scope.TurnID || identity.OutputID != request.OutputID ||
		identity.RuntimeGeneration != request.Generation || identity.AudioEpoch != request.AudioEpoch || identity.TextSHA256 != stableHash(request.Text) {
		return SentenceAudioBinding{}, ErrSentenceBindingConflict
	}
	b := SentenceAudioBinding{TenantID: request.Scope.TenantID, DeviceID: request.Scope.DeviceID,
		SessionID: request.Scope.SessionID, RunID: request.Scope.RunID, TurnID: request.Scope.TurnID,
		OutputID: request.OutputID, OutputSegmentID: request.OutputSegmentID, DeliveryID: request.DeliveryID,
		TextSHA256: identity.TextSHA256, ConnectionEpoch: request.Scope.ConnectionEpoch,
		RuntimeGeneration: request.Generation, DevicePlaybackGeneration: identity.DevicePlaybackGeneration,
		AudioEpoch: request.AudioEpoch, Expression: expression, ScreenExpression: request.ScreenExpression}
	// The version identifies content, not a renewable dispatch lease.
	b.ContentVersion = "sentence_" + stableHash(b.TenantID, b.DeviceID, b.SessionID, b.RunID, b.OutputSegmentID, b.TextSHA256)
	return b, b.validate(external)
}

func (b SentenceAudioBinding) Validate() error {
	return b.validate(false)
}

func (b SentenceAudioBinding) validate(external bool) error {
	for _, id := range []string{b.TenantID, b.DeviceID, b.SessionID, b.RunID, b.TurnID, b.OutputID, b.OutputSegmentID, b.DeliveryID, b.ContentVersion} {
		if strings.TrimSpace(id) == "" || len(id) > 191 || strings.ContainsRune(id, '\x00') {
			return ErrInvalidScope
		}
	}
	hash, err := hex.DecodeString(b.TextSHA256)
	// Zero expression is an audio-only segment declaration, never dispatch
	// permission. This covers Quick and unannotated sentences without inventing
	// a model intention or a renewable synthetic action expiry.
	validExpression := b.Expression == (SentenceExpression{}) || (b.Expression.ContractVersion == SentenceExpressionVersion && b.Expression.ValidUntilUnixMS > 0)
	if err != nil || len(hash) != 32 || b.ConnectionEpoch == 0 || b.RuntimeGeneration == 0 || b.DevicePlaybackGeneration == 0 || (!external && b.AudioEpoch == 0) || !validExpression || (external && (b.Expression != (SentenceExpression{}) || b.ScreenExpression != "")) {
		return ErrInvalidScope
	}
	if b.ContentVersion != "sentence_"+stableHash(b.TenantID, b.DeviceID, b.SessionID, b.RunID, b.OutputSegmentID, b.TextSHA256) {
		return ErrSentenceBindingConflict
	}
	return nil
}

func (b SentenceAudioBinding) key() string {
	// Deliberately exclude generation/connection/expiry: a replay cannot create
	// a second binding for the same sentence by relabelling any of these.
	return stableHash(b.TenantID, b.DeviceID, b.SessionID, b.RunID, b.OutputSegmentID)
}

func (b SentenceAudioBinding) fingerprint() string {
	data, _ := json.Marshal(b) // only scalar fields
	return stableHash(string(data))
}

func (b SentenceAudioBinding) matches(exec ExecutionRef, intent PresentationIntent) bool {
	return intent.SentenceExpression != nil && b.Expression == *intent.SentenceExpression && b.ScreenExpression == intent.ScreenExpression &&
		b.TenantID == exec.Scope.TenantID && b.DeviceID == exec.Scope.DeviceID && b.SessionID == exec.Scope.SessionID &&
		b.RunID == exec.Scope.RunID && b.TurnID == exec.Scope.TurnID && b.OutputID == exec.OutputID && b.OutputSegmentID == exec.OutputSegmentID &&
		b.ConnectionEpoch == exec.Scope.ConnectionEpoch && b.RuntimeGeneration == exec.Generation && b.AudioEpoch == exec.AudioEpoch
}

func (l *TerminalLedger) FreezeSentenceBinding(ctx context.Context, b SentenceAudioBinding) (SentenceAudioBinding, bool, error) {
	if l == nil {
		return SentenceAudioBinding{}, false, ErrMissingPort
	}
	if err := ctx.Err(); err != nil {
		return SentenceAudioBinding{}, false, err
	}
	if err := b.Validate(); err != nil {
		return SentenceAudioBinding{}, false, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if epoch := l.currentEpoch[b.SessionID]; epoch != b.ConnectionEpoch {
		return SentenceAudioBinding{}, false, ErrStaleConnectionEpoch
	}
	if l.sentenceBindings == nil {
		l.sentenceBindings = make(map[string]SentenceAudioBinding)
	}
	if old, ok := l.sentenceBindings[b.key()]; ok {
		if old != b {
			return SentenceAudioBinding{}, false, ErrSentenceBindingConflict
		}
		return old, true, nil
	}
	l.sentenceBindings[b.key()] = b
	return b, false, nil
}

func (c *Coordinator) freezeSentenceExecution(ctx context.Context, intent PresentationIntent, exec ExecutionRef) (TerminalStatus, string) {
	if intent.SentenceExpression == nil {
		return "", ""
	}
	if ctx.Err() != nil {
		return statusForContext(ctx, TerminalStatusCancelled), "sentence_audio_context_closed"
	}
	if intent.SentenceExpression.ValidUntilUnixMS <= c.now().UnixMilli() {
		return TerminalStatusTimedOut, "sentence_expression_expired"
	}
	if exec.SentenceBinding == nil {
		if intent.SentenceExpression.Intent == "INTENT_NONE" && intent.SentenceExpression.Emoji == "" {
			return "", ""
		} // standalone listening expression, still gated in adapter
		return TerminalStatusUnevaluable, "sentence_audio_binding_missing"
	}
	if !exec.SentenceBinding.matches(exec, intent) {
		return TerminalStatusFailed, "sentence_audio_binding_conflict"
	}
	store, ok := c.Terminals.(SentenceBindingStore)
	if !ok {
		return TerminalStatusUnevaluable, "sentence_audio_store_unavailable"
	}
	frozen, duplicate, err := store.FreezeSentenceBinding(ctx, *exec.SentenceBinding)
	switch {
	case err == nil:
		if c.Logger != nil {
			c.Logger.Log(ctx, slog.LevelInfo, "device_gateway.phase6.sentence_audio_bound",
				"tenant_id", frozen.TenantID, "device_id", frozen.DeviceID, "session_id", frozen.SessionID,
				"trace_id", exec.Scope.TraceID, "run_id", frozen.RunID, "turn_id", frozen.TurnID,
				"binding_id", frozen.key(), "output_segment_id", frozen.OutputSegmentID, "delivery_id", frozen.DeliveryID,
				"runtime_generation", frozen.RuntimeGeneration, "device_playback_generation", frozen.DevicePlaybackGeneration,
				"connection_epoch", frozen.ConnectionEpoch, "audio_epoch", frozen.AudioEpoch,
				"duplicate", duplicate, "valid_until_unix_ms", frozen.Expression.ValidUntilUnixMS)
		}
		return "", ""
	case errors.Is(err, ErrSentenceBindingConflict):
		return TerminalStatusFailed, "sentence_audio_binding_conflict"
	case errors.Is(err, ErrStaleConnectionEpoch):
		return TerminalStatusCancelled, "sentence_audio_stale_connection"
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return statusForContext(ctx, TerminalStatusTimedOut), "sentence_audio_context_closed"
	default:
		return TerminalStatusUnevaluable, "sentence_audio_store_unavailable"
	}
}
