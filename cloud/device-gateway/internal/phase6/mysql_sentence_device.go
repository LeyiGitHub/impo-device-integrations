package phase6

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

// Claim is a durable one-shot send reservation, NOT a device acknowledgement.
// Lock order matches binding admission: connection -> binding -> command.
func (s *MySQLStore) ClaimSentenceCommand(ctx context.Context, f FrozenSentenceCommand) (bool, error) {
	if err := f.validate(); err != nil {
		return false, err
	}
	if s == nil || s.db == nil {
		return false, ErrMissingPort
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var epoch uint64
	err = tx.QueryRowContext(ctx, `SELECT connection_epoch FROM device_gateway_phase6_connection_fences WHERE session_id=? AND deleted_at IS NULL FOR UPDATE`, f.Binding.SessionID).Scan(&epoch)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrStaleConnectionEpoch
	}
	if err != nil {
		return false, err
	}
	if epoch != f.Binding.ConnectionEpoch {
		return false, ErrStaleConnectionEpoch
	}
	var raw []byte
	err = tx.QueryRowContext(ctx, `SELECT payload FROM device_gateway_sentence_audio_binding WHERE tenant_id=? AND binding_key=? FOR UPDATE`, f.Binding.TenantID, f.Binding.key()).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrSentenceBindingConflict
	}
	if err != nil {
		return false, err
	}
	var b SentenceAudioBinding
	if json.Unmarshal(raw, &b) != nil || b != f.Binding {
		return false, ErrSentenceBindingConflict
	}
	payload, err := json.Marshal(f)
	if err != nil {
		return false, err
	}
	result, err := tx.ExecContext(ctx, `INSERT IGNORE INTO device_gateway_sentence_device_command (tenant_id,command_id,device_id,session_id,payload) VALUES (?,?,?,?,?)`, b.TenantID, f.CommandID, b.DeviceID, b.SessionID, payload)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	err = tx.QueryRowContext(ctx, `SELECT payload FROM device_gateway_sentence_device_command WHERE tenant_id=? AND command_id=? AND device_id=? AND session_id=? FOR UPDATE`, b.TenantID, f.CommandID, b.DeviceID, b.SessionID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrSentenceBindingConflict
	}
	if err != nil {
		return false, err
	}
	var previous FrozenSentenceCommand
	if json.Unmarshal(raw, &previous) != nil || previous != f {
		return false, ErrSentenceBindingConflict
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return n == 0, nil
}

func (s *MySQLStore) RecordSentenceExecution(ctx context.Context, scope SentenceReceiptScope, e SentenceDeviceExecution) (bool, error) {
	if s == nil || s.db == nil {
		return false, ErrMissingPort
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	// Original authenticated scope, not current generation/TTL: a late fact may
	// close an old command but can never authorize new output on a new socket.
	var raw []byte
	err = tx.QueryRowContext(ctx, `SELECT payload FROM device_gateway_sentence_device_command WHERE tenant_id=? AND command_id=? AND device_id=? AND session_id=? FOR UPDATE`, scope.TenantID, e.CommandID, scope.DeviceID, scope.SessionID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrSentenceExecutionConflict
	}
	if err != nil {
		return false, err
	}
	var command FrozenSentenceCommand
	if json.Unmarshal(raw, &command) != nil {
		return false, ErrSentenceExecutionConflict
	}
	rows, err := tx.QueryContext(ctx, `SELECT payload FROM device_gateway_sentence_device_execution WHERE tenant_id=? AND command_id=? ORDER BY event_seq`, scope.TenantID, e.CommandID)
	if err != nil {
		return false, err
	}
	events := make([]SentenceDeviceExecution, 0, 2)
	for rows.Next() {
		var data []byte
		var old SentenceDeviceExecution
		if err := rows.Scan(&data); err != nil {
			rows.Close()
			return false, err
		}
		if json.Unmarshal(data, &old) != nil || len(events) >= 16 {
			rows.Close()
			return false, ErrSentenceExecutionConflict
		}
		events = append(events, old)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return false, err
	}
	duplicate := false
	if e.EventSeq > 0 && e.EventSeq <= uint64(len(events)) {
		if events[e.EventSeq-1] != e {
			return false, ErrSentenceExecutionConflict
		}
		duplicate = true
	} else {
		events = append(events, e)
	}
	if err := command.ValidateExecutionPrefix(scope, events); err != nil {
		return false, err
	}
	if !duplicate {
		data, err := json.Marshal(e)
		if err != nil {
			return false, err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO device_gateway_sentence_device_execution (tenant_id,command_id,event_seq,payload) VALUES (?,?,?,?)`, scope.TenantID, e.CommandID, e.EventSeq, data); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return duplicate, nil
}

var _ SentenceCommandStore = (*MySQLStore)(nil)
