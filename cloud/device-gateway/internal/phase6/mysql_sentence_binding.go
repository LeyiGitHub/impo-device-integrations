package phase6

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

func (s *MySQLStore) FreezeSentenceBinding(ctx context.Context, b SentenceAudioBinding) (SentenceAudioBinding, bool, error) {
	if err := b.Validate(); err != nil {
		return SentenceAudioBinding{}, false, err
	}
	if s == nil || s.db == nil {
		return SentenceAudioBinding{}, false, ErrMissingPort
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return SentenceAudioBinding{}, false, err
	}
	defer tx.Rollback()
	// The binding cannot advance a connection fence. Session admission owns it.
	var epoch uint64
	if err := tx.QueryRowContext(ctx, `SELECT connection_epoch FROM device_gateway_phase6_connection_fences WHERE session_id=? AND deleted_at IS NULL FOR UPDATE`, b.SessionID).Scan(&epoch); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return SentenceAudioBinding{}, false, ErrStaleConnectionEpoch
		}
		return SentenceAudioBinding{}, false, err
	}
	if epoch != b.ConnectionEpoch {
		return SentenceAudioBinding{}, false, ErrStaleConnectionEpoch
	}
	payload, err := json.Marshal(b)
	if err != nil {
		return SentenceAudioBinding{}, false, err
	}
	// Existing bytes are never updated. The fingerprint check below rejects a
	// duplicate whose owner, content, constraint or original expiry changed.
	result, err := tx.ExecContext(ctx, `INSERT IGNORE INTO device_gateway_sentence_audio_binding (tenant_id,binding_key,content_hash,payload) VALUES (?,?,?,?)`, b.TenantID, b.key(), b.fingerprint(), payload)
	if err != nil {
		return SentenceAudioBinding{}, false, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return SentenceAudioBinding{}, false, err
	}
	var previousHash string
	var previousPayload []byte
	if err := tx.QueryRowContext(ctx, `SELECT content_hash,payload FROM device_gateway_sentence_audio_binding WHERE tenant_id=? AND binding_key=? FOR UPDATE`, b.TenantID, b.key()).Scan(&previousHash, &previousPayload); err != nil {
		return SentenceAudioBinding{}, false, err
	}
	var previous SentenceAudioBinding
	if err := json.Unmarshal(previousPayload, &previous); err != nil {
		return SentenceAudioBinding{}, false, err
	}
	if previousHash != b.fingerprint() || previous != b {
		return SentenceAudioBinding{}, false, ErrSentenceBindingConflict
	}
	if err := tx.Commit(); err != nil {
		return SentenceAudioBinding{}, false, err
	}
	return previous, affected == 0, nil
}
