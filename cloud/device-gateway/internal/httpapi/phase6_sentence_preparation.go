package httpapi

import (
	"context"
	"encoding/json"
	"strconv"
	"time"

	"device-gateway/internal/phase6"
	"device-gateway/internal/robot"
)

// Runs before Synthesize, not at first PCM. No database writes, pendingTTS,
// physical generation allocation, schedule, media start or execution receipt.
func (p phase6SessionPlaybackPort) PrepareSentence(ctx context.Context, r phase6.PlaybackRequest) {
	s := p.session
	if s == nil || s.server == nil || !s.server.sentenceEgressEnabled || ctx.Err() != nil {
		return
	}
	caps, ok := s.param.Presentation.Snapshot()
	e := r.SentenceExpression
	if !ok || !caps.ExpressiveIntents() || caps.PreparationProtocol != "emoji-preparation.v1" ||
		!s.param.VoiceStateSnapshot || !s.mediaWebSocketRequired() || e == nil ||
		e.EmojiMapping != robot.DirectEmojiMappingVersion || e.ValidUntilUnixMS <= time.Now().UnixMilli() ||
		r.Scope.TenantID != s.TenantID || r.Scope.DeviceID != s.DeviceID || r.Scope.SessionID != s.ID {
		return
	}
	if _, ok := robot.DirectEmojiMeanings[e.Emoji]; !ok {
		return
	}
	s.logicalSessionMu.Lock()
	defer s.logicalSessionMu.Unlock()
	s.agentStateMu.Lock()
	defer s.agentStateMu.Unlock()
	s.controlMu.RLock()
	defer s.controlMu.RUnlock()
	if s.Context.Err() != nil || ctx.Err() != nil || s.controlClosing || s.conn == nil ||
		s.controlEpoch != r.Scope.ConnectionEpoch || s.phase6RecalledRuns[r.Scope.RunID] || s.isInterruptedPlaybackRunLocked(r.Scope.RunID) {
		return
	}
	ttl := min(int64(3000), e.ValidUntilUnixMS-time.Now().UnixMilli())
	if ttl <= 0 {
		return
	}
	frame := map[string]any{
		"action": "presentation", "event": "prepare", "schema_version": 1,
		"device_boot_id": caps.DeviceBootID, "capability_revision": caps.CapabilityRevision,
		"control_epoch": strconv.FormatUint(s.controlEpoch, 10),
		"owner":         phase6.SentenceContextOwner{LogicalSessionID: s.ID, SessionGeneration: s.sessionGeneration.Load(), CoordinatorEpoch: s.coordinatorEpoch},
		"cue_id":        phase6.SentencePreparationCueID(r), "emoji": e.Emoji,
		"delivery_id": r.DeliveryID, "ttl_ms": ttl,
	}
	raw, err := json.Marshal(frame)
	if err != nil {
		return
	}
	// Contended Control skips the optional hint. Audio never waits for an ACK
	// or preparation; a slow socket gets at most this small write budget.
	if err = s.conn.TryWriteTextWithin(raw, 25*time.Millisecond); err != nil {
		s.recordDebugPresentation(debugPresentationEvent{Stage: "prepare_not_sent", RunID: r.Scope.RunID,
			OutputSegmentID: r.OutputSegmentID, DeliveryID: r.DeliveryID, ReasonCode: "preparation_control_unavailable"})
		return
	}
	s.server.log(ctx, "device_gateway.phase6.sentence_prepare_sent", s.ID, map[string]any{
		"tenant_id": s.TenantID, "device_id": s.DeviceID, "trace_id": r.Scope.TraceID, "run_id": r.Scope.RunID,
		"delivery_id": r.DeliveryID, "cue_id": phase6.SentencePreparationCueID(r)})
	s.recordDebugPresentation(debugPresentationEvent{Stage: "prepare_sent", RunID: r.Scope.RunID,
		OutputSegmentID: r.OutputSegmentID, DeliveryID: r.DeliveryID, CueID: phase6.SentencePreparationCueID(r)})
}
