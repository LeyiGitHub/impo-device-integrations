package phase6

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

func (s *MySQLStore) RegisterSentenceHandoff(ctx context.Context, h SentenceHandoff) error {
	if s == nil || s.db == nil {
		return ErrMissingPort
	}
	if err := h.validate(); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	b := h.Binding
	var raw []byte
	// Historical ownership registration does not authorize another send. It
	// requires the EXACT already-frozen binding, even after a reconnect.
	if err = tx.QueryRowContext(ctx, `SELECT payload FROM device_gateway_sentence_audio_binding WHERE tenant_id=? AND binding_key=?`, b.TenantID, b.key()).Scan(&raw); err != nil {
		return err
	}
	var bound SentenceAudioBinding
	if json.Unmarshal(raw, &bound) != nil || bound != b {
		return ErrSentenceBindingConflict
	}
	data, _ := json.Marshal(h)
	if _, err = tx.ExecContext(ctx, `INSERT IGNORE INTO device_gateway_sentence_handoff (tenant_id,command_id,device_id,session_id,payload) VALUES (?,?,?,?,?)`, b.TenantID, h.Terminal.CommandID, b.DeviceID, b.SessionID, data); err != nil {
		return err
	}
	if err = tx.QueryRowContext(ctx, `SELECT payload FROM device_gateway_sentence_handoff WHERE tenant_id=? AND command_id=? AND device_id=? AND session_id=? FOR UPDATE`, b.TenantID, h.Terminal.CommandID, b.DeviceID, b.SessionID).Scan(&raw); err != nil {
		return err
	}
	var old SentenceHandoff
	if json.Unmarshal(raw, &old) != nil {
		return ErrSentenceBindingConflict
	}
	// A delivery replay may observe a later wall clock, never renew its budget.
	h.Terminal.StartedUnixMS, h.DeadlineUnixMS = old.Terminal.StartedUnixMS, old.DeadlineUnixMS
	a, _ := json.Marshal(h)
	c, _ := json.Marshal(old)
	if string(a) != string(c) {
		return ErrSentenceBindingConflict
	}
	return tx.Commit()
}

func (s *MySQLStore) ReconcileSentenceHandoffs(ctx context.Context, limit int) (int, error) {
	if s == nil || s.db == nil {
		return 0, ErrMissingPort
	}
	limit = min(max(limit, 1), 100)
	completed := 0
	for range limit {
		found, closed, err := s.reconcileSentenceHandoff(ctx)
		if err != nil {
			return completed, err
		}
		if !found {
			break
		}
		if closed {
			completed++
		}
	}
	return completed, nil
}

func (s *MySQLStore) reconcileSentenceHandoff(ctx context.Context) (bool, bool, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return false, false, err
	}
	defer tx.Rollback()
	var raw []byte
	err = tx.QueryRowContext(ctx, `SELECT payload FROM device_gateway_sentence_handoff WHERE terminal_payload IS NULL AND next_check_at<=UTC_TIMESTAMP(3) ORDER BY next_check_at LIMIT 1 FOR UPDATE SKIP LOCKED`).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	var h SentenceHandoff
	if json.Unmarshal(raw, &h) != nil || h.validate() != nil {
		return true, false, ErrSentenceBindingConflict
	}
	scope := SentenceReceiptScope{h.Binding.TenantID, h.Binding.DeviceID, h.Binding.SessionID}
	commandID := h.Terminal.CommandID
	err = tx.QueryRowContext(ctx, `SELECT payload FROM device_gateway_sentence_device_command WHERE tenant_id=? AND command_id=? AND device_id=? AND session_id=? FOR UPDATE`, scope.TenantID, commandID, scope.DeviceID, scope.SessionID).Scan(&raw)
	out := SentenceExecutionOutcome{Status: TerminalStatusUnevaluable, ReasonCode: "sentence_execution_not_observed"}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return true, false, err
	}
	if err == nil {
		var f FrozenSentenceCommand
		if json.Unmarshal(raw, &f) != nil || f.Binding != h.Binding {
			return true, false, ErrSentenceBindingConflict
		}
		rows, err := tx.QueryContext(ctx, `SELECT payload FROM device_gateway_sentence_device_execution WHERE tenant_id=? AND command_id=? ORDER BY event_seq`, scope.TenantID, commandID)
		if err != nil {
			return true, false, err
		}
		var events []SentenceDeviceExecution
		for rows.Next() {
			var e SentenceDeviceExecution
			if err = rows.Scan(&raw); err != nil {
				rows.Close()
				return true, false, err
			}
			if len(events) >= 16 || json.Unmarshal(raw, &e) != nil {
				rows.Close()
				return true, false, ErrSentenceExecutionConflict
			}
			events = append(events, e)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return true, false, err
		}
		out, err = SummarizeSentenceExecution(f, scope, events)
		if err != nil {
			return true, false, err
		}
	} else if h.Binding.Expression.Intent == "INTENT_NONE" && h.Binding.Expression.Emoji == "" && h.Binding.ScreenExpression == "" {
		out.Closed, out.Status, out.ReasonCode = true, TerminalStatusSkipped, "no_device_effect"
	}
	now := time.Now().UTC()
	if !out.Closed && now.UnixMilli() < h.DeadlineUnixMS {
		_, err = tx.ExecContext(ctx, `UPDATE device_gateway_sentence_handoff SET next_check_at=UTC_TIMESTAMP(3)+INTERVAL 1 SECOND WHERE tenant_id=? AND command_id=?`, scope.TenantID, commandID)
		if err != nil {
			return true, false, err
		}
		return true, false, tx.Commit()
	}
	t := h.Terminal
	t.Status, t.ReasonCode = out.Status, out.ReasonCode
	if !out.Closed {
		t.Status, t.ReasonCode = TerminalStatusUnevaluable, "sentence_execution_receipt_timeout"
	}
	t.Unevaluable = t.Status == TerminalStatusUnevaluable
	t.CompletedUnixMS = now.UnixMilli()
	t.DurationMS = max(0, t.CompletedUnixMS-t.StartedUnixMS)
	if err = validateTerminalRecord(t); err != nil {
		return true, false, err
	}
	data, _ := json.Marshal(t)
	// This historical observation deliberately does NOT advance/check the live
	// connection fence: authority comes from the locked original handoff and
	// exact command journal. It cannot dispatch any device operation.
	_, err = tx.ExecContext(ctx, `INSERT INTO device_gateway_phase6_terminals (terminal_key_sha256,fingerprint_sha256,terminal_kind,terminal_status,session_id,run_id,turn_id,delivery_id,command_id,generation,connection_epoch,payload) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`, stableHash(terminalKey(t)), terminalFingerprint(t), t.Kind, t.Status, t.SessionID, t.RunID, t.TurnID, t.DeliveryID, t.CommandID, t.Generation, t.ConnectionEpoch, data)
	if err != nil {
		return true, false, err
	}
	if err = s.enqueueRuntimeTerminalTx(ctx, tx, t); err != nil {
		return true, false, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE device_gateway_sentence_handoff SET terminal_payload=? WHERE tenant_id=? AND command_id=?`, data, scope.TenantID, commandID); err != nil {
		return true, false, err
	}
	return true, true, tx.Commit()
}

var _ SentenceHandoffStore = (*MySQLStore)(nil)
