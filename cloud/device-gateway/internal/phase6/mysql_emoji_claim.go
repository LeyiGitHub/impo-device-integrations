package phase6

import (
	"context"
	"database/sql"
	"encoding/json"
)

func (s *MySQLStore) ClaimEmoji(ctx context.Context, c EmojiClaim) (bool, error) {
	if err := c.validate(); err != nil {
		return false, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var epoch uint64
	if err = tx.QueryRowContext(ctx, `SELECT connection_epoch FROM device_gateway_phase6_connection_fences WHERE session_id=? AND deleted_at IS NULL FOR UPDATE`, c.SessionID).Scan(&epoch); err != nil {
		return false, err
	}
	if epoch != c.ConnectionEpoch {
		return false, ErrStaleConnectionEpoch
	}
	payload, err := json.Marshal(c)
	if err != nil {
		return false, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT IGNORE INTO device_gateway_emoji_run_claim (tenant_id,run_key,content_hash,payload) VALUES (?,?,?,?)`, c.TenantID, c.key(), c.fingerprint(), payload); err != nil {
		return false, err
	}
	var hash string
	var oldPayload []byte
	if err = tx.QueryRowContext(ctx, `SELECT content_hash,payload FROM device_gateway_emoji_run_claim WHERE tenant_id=? AND run_key=? FOR UPDATE`, c.TenantID, c.key()).Scan(&hash, &oldPayload); err != nil {
		return false, err
	}
	var old EmojiClaim
	if err = json.Unmarshal(oldPayload, &old); err != nil {
		return false, err
	}
	if old.Marker.MarkerID == c.Marker.MarkerID && (hash != c.fingerprint() || old != c) {
		return false, ErrSentenceBindingConflict
	}
	if err = tx.Commit(); err != nil {
		return false, err
	}
	return old == c, nil
}
