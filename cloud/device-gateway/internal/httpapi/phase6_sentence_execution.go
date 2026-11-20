package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"device-gateway/internal/phase6"
	"device-gateway/internal/ws"
)

// A bounded, original-Control inbox: database latency must never block an
// interruption. Overflow or failed persistence yields no positive ACK, so the
// device can replay the same fact. Receipts cannot enable the dispatch gate.
func (s *Session) sentenceExecutionInbox(conn *ws.Conn, epoch uint64) (func([]byte) bool, func()) {
	var store phase6.SentenceCommandStore
	if s.server != nil {
		store, _ = s.server.phase6Store.(phase6.SentenceCommandStore)
	}
	caps, ok := s.param.Presentation.Snapshot()
	if !ok || !caps.ExpressiveIntents() || store == nil || conn == nil {
		return func([]byte) bool { return false }, func() {}
	}
	ctx, cancel := context.WithCancel(s.Context)
	in := make(chan phase6.SentenceDeviceExecution, 4)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-ctx.Done():
				return
			case e := <-in:
				if ctx.Err() != nil || !s.isCurrentControl(conn, epoch) {
					return
				}
				raw, _ := json.Marshal(e)
				writeCtx, stop := context.WithTimeout(ctx, time.Second)
				ack, err := phase6.PersistSentenceExecution(writeCtx, store, phase6.SentenceReceiptScope{TenantID: s.TenantID, DeviceID: s.DeviceID, SessionID: s.ID}, raw)
				stop()
				if err == nil && (e.Phase == "TERMINAL" || (e.Phase == "INITIAL" && e.State != "STARTED")) {
					s.agentStateMu.Lock()
					if d := s.sentenceIssued[e.CommandID]; d != nil {
						if d.completedCues == nil {
							d.completedCues = map[string]bool{}
						}
						d.completedCues[e.CueID] = true
						var plan phase6.SentenceDeviceSchedule
						if json.Unmarshal([]byte(d.command.Payload), &plan) == nil && len(d.completedCues) == len(plan.Cues) {
							delete(s.sentenceIssued, e.CommandID)
						}
					}
					s.agentStateMu.Unlock()
				}
				status := "NOT_STORED"
				reason := "sentence_execution_store_unavailable"
				if err == nil {
					status = ack.Status
					reason = ""
				} else if errors.Is(err, phase6.ErrSentenceExecutionConflict) || errors.Is(err, phase6.ErrSentenceBindingConflict) {
					reason = "sentence_execution_conflict"
				} else if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
					reason = "sentence_execution_context_closed"
				}
				s.server.log(s.Context, "device_gateway.phase6.sentence_execution", s.ID, map[string]any{
					"tenant_id": s.TenantID, "device_id": s.DeviceID, "trace_id": s.TraceID, "command_id": e.CommandID,
					"event_seq": e.EventSeq, "state": e.State, "phase": e.Phase, "status": status, "reason_code": reason, "control_epoch": epoch})
				s.recordDebugPresentation(debugPresentationEvent{Stage: "device_execution", CommandID: e.CommandID,
					CueID: e.CueID, Phase: e.Phase, State: e.State, ReceiptStatus: status, ReasonCode: reason})
				if err != nil || ctx.Err() != nil || !s.isCurrentControl(conn, epoch) {
					continue
				}
				payload, _ := json.Marshal(ack)
				// Never use s.writeJSON: that may choose a replacement connection.
				_ = conn.TryWriteTextWithin(payload, 50*time.Millisecond)
			}
		}
	}()
	accept := func(raw []byte) bool {
		var header struct {
			Action string `json:"action"`
			Event  string `json:"event"`
		}
		if len(raw) > 4096 || json.Unmarshal(raw, &header) != nil || header.Action != "presentation" || header.Event != "execution" {
			return false
		}
		e, err := phase6.DecodeSentenceExecution(raw)
		if err != nil || e.DeviceBootID != caps.DeviceBootID || e.CapabilityRevision != caps.CapabilityRevision {
			return true
		}
		select {
		case in <- e:
		default:
		}
		return true
	}
	return accept, func() { cancel(); <-done }
}
