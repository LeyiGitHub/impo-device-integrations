package phase6

import (
	"context"
	"database/sql"
)

func (s *MySQLStore) ClaimPresentationCadence(ctx context.Context, claim PresentationCadenceClaim) (bool, string, error) {
	if err := validatePresentationCadence(claim); err != nil {
		return false, "", err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return false, "", err
	}
	defer tx.Rollback()
	if err := fenceSessionTx(ctx, tx, claim.Scope.SessionID, claim.Scope.ConnectionEpoch); err != nil {
		return false, "", err
	}
	key := stableHash(claim.Scope.DeviceID + "\x00" + claim.Family)
	if _, err := tx.ExecContext(ctx, `INSERT IGNORE INTO device_gateway_presentation_cadence (cadence_key) VALUES (?)`, key); err != nil {
		return false, "", err
	}
	var state presentationCadenceState
	var now int64
	if err := tx.QueryRowContext(ctx, `SELECT semantic_value,next_allowed_ms,repeat_until_ms,CAST(UNIX_TIMESTAMP(CURRENT_TIMESTAMP(3))*1000 AS UNSIGNED) FROM device_gateway_presentation_cadence WHERE cadence_key=? FOR UPDATE`, key).Scan(&state.Semantic, &state.NextAllowed, &state.RepeatUntil, &now); err != nil {
		return false, "", err
	}
	if reason := presentationCadenceReason(state, claim, now); reason != "" {
		return false, reason, tx.Commit()
	}
	_, err = tx.ExecContext(ctx, `UPDATE device_gateway_presentation_cadence SET semantic_value=?,next_allowed_ms=?,repeat_until_ms=? WHERE cadence_key=?`, claim.Semantic, now+claim.Cooldown.Milliseconds(), now+claim.RepeatWindow.Milliseconds(), key)
	if err != nil {
		return false, "", err
	}
	return true, "", tx.Commit()
}
