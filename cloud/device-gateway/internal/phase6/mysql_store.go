package phase6

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	mysqldriver "github.com/go-sql-driver/mysql"
)

const (
	phase6MigrationLock = "device_gateway_phase6_migration"
)

//go:embed migrations/0001_phase6_gateway.sql
var phase6Migration0001SQL string

//go:embed migrations/0002_runtime_terminal_outbox.sql
var phase6Migration0002SQL string

//go:embed migrations/0003_runtime_event_cursor.sql
var phase6Migration0003SQL string

//go:embed migrations/0004_runtime_terminal_claim.sql
var phase6Migration0004SQL string

//go:embed migrations/0005_presentation_cadence.sql
var phase6Migration0005SQL string

//go:embed migrations/0006_sentence_audio_binding.sql
var phase6Migration0006SQL string

//go:embed migrations/0007_sentence_device_execution.sql
var phase6Migration0007SQL string

//go:embed migrations/0008_sentence_handoff.sql
var phase6Migration0008SQL string

//go:embed migrations/0009_emoji_run_claim.sql
var phase6Migration0009SQL string

var phase6Migrations = []struct {
	version string
	sql     string
}{
	{version: "0001_phase6_gateway", sql: phase6Migration0001SQL},
	{version: "0002_runtime_terminal_outbox", sql: phase6Migration0002SQL},
	{version: "0003_runtime_event_cursor", sql: phase6Migration0003SQL},
	{version: "0004_runtime_terminal_claim", sql: phase6Migration0004SQL},
	{version: "0005_presentation_cadence", sql: phase6Migration0005SQL},
	{version: "0006_sentence_audio_binding", sql: phase6Migration0006SQL},
	{version: "0007_sentence_device_execution", sql: phase6Migration0007SQL},
	{version: "0008_sentence_handoff", sql: phase6Migration0008SQL},
	{version: "0009_emoji_run_claim", sql: phase6Migration0009SQL},
}

type MySQLStore struct {
	db                       *sql.DB
	runtimeTerminalSyncOwner string
	runtimeTerminalSyncLease atomic.Int64
}

func OpenMySQLStore(ctx context.Context, dsn string) (*MySQLStore, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	parsed, err := mysqldriver.ParseDSN(strings.TrimSpace(dsn))
	if err != nil {
		return nil, fmt.Errorf("parse phase6 MySQL DSN: %w", err)
	}
	if strings.TrimSpace(parsed.DBName) == "" {
		return nil, errors.New("phase6 MySQL DSN must select a database")
	}
	parsed.ParseTime = true
	parsed.MultiStatements = true
	db, err := sql.Open("mysql", parsed.FormatDSN())
	if err != nil {
		return nil, fmt.Errorf("open phase6 MySQL: %w", err)
	}
	db.SetMaxOpenConns(20)
	db.SetMaxIdleConns(10)
	db.SetConnMaxLifetime(30 * time.Minute)
	db.SetConnMaxIdleTime(5 * time.Minute)
	store := &MySQLStore{
		db:                       db,
		runtimeTerminalSyncOwner: NewRuntimeTerminalOwner("sync"),
	}
	store.runtimeTerminalSyncLease.Store(int64(runtimeTerminalSynchronousLeaseDuration))
	if err := store.Ready(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := store.migrate(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return store, nil
}

func (s *MySQLStore) Ready(ctx context.Context) error {
	if s == nil || s.db == nil {
		return ErrMissingPort
	}
	if err := s.db.PingContext(ctx); err != nil {
		return fmt.Errorf("phase6 MySQL readiness: %w", err)
	}
	return nil
}

func (s *MySQLStore) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

func (s *MySQLStore) SetRuntimeTerminalSynchronousLease(leaseDuration time.Duration) {
	if s == nil || leaseDuration <= 0 {
		return
	}
	s.runtimeTerminalSyncLease.Store(int64(leaseDuration))
}

func (s *MySQLStore) migrate(ctx context.Context) error {
	if s == nil || s.db == nil {
		return ErrMissingPort
	}
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("open phase6 migration connection: %w", err)
	}
	defer conn.Close()
	var acquired sql.NullInt64
	if err := conn.QueryRowContext(ctx, "SELECT GET_LOCK(?, 15)", phase6MigrationLock).Scan(&acquired); err != nil {
		return fmt.Errorf("acquire phase6 migration lock: %w", err)
	}
	if !acquired.Valid || acquired.Int64 != 1 {
		return errors.New("phase6 migration lock was not acquired")
	}
	defer func() {
		releaseCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_, _ = conn.ExecContext(releaseCtx, "SELECT RELEASE_LOCK(?)", phase6MigrationLock)
	}()

	// Bootstrap only the migration registry. Versioned application tables remain
	// owned by immutable migration files below.
	if _, err := conn.ExecContext(ctx, `
CREATE TABLE IF NOT EXISTS device_gateway_phase6_schema_migrations (
  id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
  version VARCHAR(64) NOT NULL,
  checksum_sha256 CHAR(64) NOT NULL,
  applied_at TIMESTAMP(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  created_at TIMESTAMP(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  updated_at TIMESTAMP(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6) ON UPDATE CURRENT_TIMESTAMP(6),
  deleted_at TIMESTAMP(6) NULL,
  PRIMARY KEY (id),
  UNIQUE KEY uk_phase6_schema_version (version)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`); err != nil {
		return fmt.Errorf("bootstrap phase6 migration registry: %w", err)
	}
	for _, migration := range phase6Migrations {
		checksum := stableHash(migration.sql)
		var appliedChecksum string
		err := conn.QueryRowContext(ctx, `
SELECT checksum_sha256
FROM device_gateway_phase6_schema_migrations
WHERE version = ? AND deleted_at IS NULL`, migration.version).Scan(&appliedChecksum)
		switch {
		case err == nil:
			if appliedChecksum != checksum {
				return fmt.Errorf("phase6 migration %s checksum mismatch: database=%s binary=%s", migration.version, appliedChecksum, checksum)
			}
			continue
		case !errors.Is(err, sql.ErrNoRows):
			return fmt.Errorf("read phase6 migration %s: %w", migration.version, err)
		}
		if _, err := conn.ExecContext(ctx, migration.sql); err != nil {
			return fmt.Errorf("apply phase6 migration %s: %w", migration.version, err)
		}
		if _, err := conn.ExecContext(ctx, `
INSERT INTO device_gateway_phase6_schema_migrations (version, checksum_sha256)
VALUES (?, ?)`, migration.version, checksum); err != nil {
			return fmt.Errorf("record phase6 migration %s: %w", migration.version, err)
		}
	}
	return nil
}

func (s *MySQLStore) SetConnectionEpoch(ctx context.Context, sessionID string, epoch uint64) error {
	if s == nil || s.db == nil {
		return ErrMissingPort
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" || epoch == 0 {
		return ErrInvalidScope
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO device_gateway_phase6_connection_fences (session_id, connection_epoch)
VALUES (?, ?)
ON DUPLICATE KEY UPDATE
  connection_epoch = GREATEST(connection_epoch, VALUES(connection_epoch)),
  deleted_at = NULL`, sessionID, epoch)
	if err != nil {
		return fmt.Errorf("set phase6 connection epoch: %w", err)
	}
	return nil
}

func (s *MySQLStore) Record(ctx context.Context, terminal TerminalRecord) (TerminalRecord, bool, error) {
	if s == nil || s.db == nil {
		return TerminalRecord{}, false, ErrMissingPort
	}
	if err := validateTerminalRecord(terminal); err != nil {
		return TerminalRecord{}, false, err
	}
	terminal.PolicyVersion = firstNonEmpty(terminal.PolicyVersion, GatewayPolicyVersion)
	payload, err := marshalTerminalPayload(terminal)
	if err != nil {
		return TerminalRecord{}, false, fmt.Errorf("encode phase6 terminal: %w", err)
	}
	keyHash := stableHash(terminalKey(terminal))
	fingerprint := terminalFingerprint(terminal)
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return TerminalRecord{}, false, fmt.Errorf("begin phase6 terminal transaction: %w", err)
	}
	defer tx.Rollback()
	if err := fenceSessionTx(ctx, tx, terminal.SessionID, terminal.ConnectionEpoch); err != nil {
		return TerminalRecord{}, false, err
	}

	var existingPayload []byte
	var existingFingerprint string
	var existingStatus string
	err = tx.QueryRowContext(ctx, `
SELECT payload, fingerprint_sha256, terminal_status
FROM device_gateway_phase6_terminals
WHERE terminal_key_sha256 = ? AND deleted_at IS NULL
FOR UPDATE`, keyHash).Scan(&existingPayload, &existingFingerprint, &existingStatus)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return TerminalRecord{}, false, fmt.Errorf("read phase6 terminal: %w", err)
	}
	if err == nil {
		var existing TerminalRecord
		if decodeErr := unmarshalTerminalPayload(existingPayload, &existing); decodeErr != nil {
			return TerminalRecord{}, false, fmt.Errorf("decode phase6 terminal: %w", decodeErr)
		}
		if existingFingerprint == fingerprint {
			if err := s.enqueueRuntimeTerminalTx(ctx, tx, existing); err != nil {
				return TerminalRecord{}, false, err
			}
			existing.Duplicate = true
			if err := tx.Commit(); err != nil {
				return TerminalRecord{}, false, fmt.Errorf("commit duplicate phase6 terminal: %w", err)
			}
			return existing, true, nil
		}
		if IsFinalStatus(TerminalStatus(existingStatus)) {
			return existing, false, fmt.Errorf("%w: %s", ErrTerminalAlreadyFinal, keyHash)
		}
		if _, err := tx.ExecContext(ctx, `
UPDATE device_gateway_phase6_terminals
SET fingerprint_sha256 = ?, terminal_status = ?, connection_epoch = ?, payload = ?, deleted_at = NULL
WHERE terminal_key_sha256 = ?`, fingerprint, terminal.Status, terminal.ConnectionEpoch, payload, keyHash); err != nil {
			return TerminalRecord{}, false, fmt.Errorf("advance phase6 terminal: %w", err)
		}
	} else {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO device_gateway_phase6_terminals (
  terminal_key_sha256, fingerprint_sha256, terminal_kind, terminal_status,
  session_id, run_id, turn_id, delivery_id, command_id, generation,
  connection_epoch, payload
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			keyHash, fingerprint, terminal.Kind, terminal.Status,
			terminal.SessionID, terminal.RunID, terminal.TurnID, terminal.DeliveryID,
			terminal.CommandID, terminal.Generation, terminal.ConnectionEpoch, payload); err != nil {
			return TerminalRecord{}, false, fmt.Errorf("insert phase6 terminal: %w", err)
		}
	}
	if err := s.enqueueRuntimeTerminalTx(ctx, tx, terminal); err != nil {
		return TerminalRecord{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return TerminalRecord{}, false, fmt.Errorf("commit phase6 terminal: %w", err)
	}
	return terminal, false, nil
}

func (s *MySQLStore) CancelTerminal(ctx context.Context, terminal TerminalRecord, reasonCode string, now time.Time) (TerminalRecord, bool, error) {
	terminal.Status = TerminalStatusCancelled
	terminal.ReasonCode = firstNonEmpty(reasonCode, "delivery_cancelled")
	if terminal.StartedUnixMS == 0 {
		terminal.StartedUnixMS = now.UnixMilli()
	}
	terminal.CompletedUnixMS = now.UnixMilli()
	terminal.DurationMS = now.Sub(time.UnixMilli(terminal.StartedUnixMS)).Milliseconds()
	return s.Record(ctx, terminal)
}

func (s *MySQLStore) ReserveCommand(ctx context.Context, command DeviceCommand) (DeviceCommand, bool, error) {
	if s == nil || s.db == nil {
		return DeviceCommand{}, false, ErrMissingPort
	}
	command = normalizeDeviceCommand(command)
	if err := validateDeviceCommand(command); err != nil {
		return DeviceCommand{}, false, err
	}
	if command.PayloadSHA256 == "" {
		command.PayloadSHA256 = commandFingerprint(command)
	}
	fingerprint := commandFingerprint(command)
	payload, err := json.Marshal(command)
	if err != nil {
		return DeviceCommand{}, false, fmt.Errorf("encode phase6 device command: %w", err)
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return DeviceCommand{}, false, fmt.Errorf("begin phase6 command transaction: %w", err)
	}
	defer tx.Rollback()
	if err := fenceSessionTx(ctx, tx, command.SessionID, command.ConnectionEpoch); err != nil {
		return DeviceCommand{}, false, err
	}
	var existingPayload []byte
	var existingFingerprint string
	err = tx.QueryRowContext(ctx, `
SELECT payload, fingerprint_sha256
FROM device_gateway_phase6_device_commands
WHERE command_id = ? AND deleted_at IS NULL
FOR UPDATE`, command.CommandID).Scan(&existingPayload, &existingFingerprint)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return DeviceCommand{}, false, fmt.Errorf("read phase6 command: %w", err)
	}
	if err == nil {
		var existing DeviceCommand
		if decodeErr := json.Unmarshal(existingPayload, &existing); decodeErr != nil {
			return DeviceCommand{}, false, fmt.Errorf("decode phase6 command: %w", decodeErr)
		}
		if existingFingerprint != fingerprint {
			return existing, false, fmt.Errorf("%w: command %s", ErrIdempotencyConflict, command.CommandID)
		}
		if err := tx.Commit(); err != nil {
			return DeviceCommand{}, false, fmt.Errorf("commit duplicate phase6 command: %w", err)
		}
		return existing, true, nil
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO device_gateway_phase6_device_commands (
  command_id, session_id, idempotency_key, fingerprint_sha256,
  connection_epoch, payload
) VALUES (?, ?, ?, ?, ?, ?)`, command.CommandID, command.SessionID,
		command.IdempotencyKey, fingerprint, command.ConnectionEpoch, payload); err != nil {
		return DeviceCommand{}, false, fmt.Errorf("insert phase6 command: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return DeviceCommand{}, false, fmt.Errorf("commit phase6 command: %w", err)
	}
	return command, false, nil
}

func (s *MySQLStore) FindTerminal(ctx context.Context, lookup TerminalLookup) (TerminalRecord, bool, error) {
	if s == nil || s.db == nil {
		return TerminalRecord{}, false, ErrMissingPort
	}
	lookup.SessionID = strings.TrimSpace(lookup.SessionID)
	lookup.DeliveryID = strings.TrimSpace(lookup.DeliveryID)
	lookup.CommandID = strings.TrimSpace(lookup.CommandID)
	if lookup.SessionID == "" || lookup.Kind == "" || lookup.Generation == 0 || (lookup.DeliveryID == "" && lookup.CommandID == "") {
		return TerminalRecord{}, false, ErrInvalidScope
	}
	query := `
SELECT payload
FROM device_gateway_phase6_terminals
WHERE session_id = ? AND terminal_kind = ? AND generation = ? AND deleted_at IS NULL`
	args := []any{lookup.SessionID, lookup.Kind, lookup.Generation}
	if lookup.DeliveryID != "" {
		query += " AND delivery_id = ?"
		args = append(args, lookup.DeliveryID)
	} else {
		query += " AND command_id = ?"
		args = append(args, lookup.CommandID)
	}
	query += " ORDER BY id DESC LIMIT 1"
	var payload []byte
	if err := s.db.QueryRowContext(ctx, query, args...).Scan(&payload); errors.Is(err, sql.ErrNoRows) {
		return TerminalRecord{}, false, nil
	} else if err != nil {
		return TerminalRecord{}, false, fmt.Errorf("find phase6 terminal: %w", err)
	}
	var terminal TerminalRecord
	if err := unmarshalTerminalPayload(payload, &terminal); err != nil {
		return TerminalRecord{}, false, fmt.Errorf("decode found phase6 terminal: %w", err)
	}
	return terminal, true, nil
}

func (s *MySQLStore) Terminals(ctx context.Context, kind TerminalKind) ([]TerminalRecord, error) {
	if s == nil || s.db == nil {
		return nil, ErrMissingPort
	}
	query := "SELECT payload FROM device_gateway_phase6_terminals WHERE deleted_at IS NULL"
	var args []any
	if kind != "" {
		query += " AND terminal_kind = ?"
		args = append(args, kind)
	}
	query += " ORDER BY id"
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list phase6 terminals: %w", err)
	}
	defer rows.Close()
	var terminals []TerminalRecord
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			return nil, fmt.Errorf("scan phase6 terminal: %w", err)
		}
		var terminal TerminalRecord
		if err := unmarshalTerminalPayload(payload, &terminal); err != nil {
			return nil, fmt.Errorf("decode listed phase6 terminal: %w", err)
		}
		terminals = append(terminals, terminal)
	}
	return terminals, rows.Err()
}

func (s *MySQLStore) Append(ctx context.Context, event SurfaceEvent) (SurfaceEvent, error) {
	if s == nil || s.db == nil {
		return SurfaceEvent{}, ErrMissingPort
	}
	event.Version = firstNonEmpty(event.Version, SurfaceEventVersion)
	event.CreatedUnixMS = firstNonEmptyUnixMS(event.CreatedUnixMS)
	event.SessionID = strings.TrimSpace(event.SessionID)
	if event.SessionID == "" || event.Type == "" {
		return SurfaceEvent{}, ErrInvalidScope
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return SurfaceEvent{}, fmt.Errorf("begin phase6 surface transaction: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `
INSERT INTO device_gateway_phase6_surface_heads (session_id, revision)
VALUES (?, 0)
ON DUPLICATE KEY UPDATE deleted_at = NULL`, event.SessionID); err != nil {
		return SurfaceEvent{}, fmt.Errorf("ensure phase6 surface head: %w", err)
	}
	var current uint64
	if err := tx.QueryRowContext(ctx, `
SELECT revision
FROM device_gateway_phase6_surface_heads
WHERE session_id = ? AND deleted_at IS NULL
FOR UPDATE`, event.SessionID).Scan(&current); err != nil {
		return SurfaceEvent{}, fmt.Errorf("lock phase6 surface head: %w", err)
	}
	event.Revision = current + 1
	payload, err := json.Marshal(event)
	if err != nil {
		return SurfaceEvent{}, fmt.Errorf("encode phase6 surface event: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE device_gateway_phase6_surface_heads
SET revision = ?
WHERE session_id = ?`, event.Revision, event.SessionID); err != nil {
		return SurfaceEvent{}, fmt.Errorf("advance phase6 surface head: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO device_gateway_phase6_surface_events (session_id, revision, event_type, payload)
VALUES (?, ?, ?, ?)`, event.SessionID, event.Revision, event.Type, payload); err != nil {
		return SurfaceEvent{}, fmt.Errorf("insert phase6 surface event: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return SurfaceEvent{}, fmt.Errorf("commit phase6 surface event: %w", err)
	}
	return event, nil
}

func (s *MySQLStore) Resume(ctx context.Context, sessionID string, afterRevision uint64) ([]SurfaceEvent, error) {
	if s == nil || s.db == nil {
		return nil, ErrMissingPort
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil, ErrInvalidScope
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT payload
FROM device_gateway_phase6_surface_events
WHERE session_id = ? AND revision > ? AND deleted_at IS NULL
ORDER BY revision`, sessionID, afterRevision)
	if err != nil {
		return nil, fmt.Errorf("resume phase6 surface events: %w", err)
	}
	defer rows.Close()
	var events []SurfaceEvent
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			return nil, fmt.Errorf("scan phase6 surface event: %w", err)
		}
		var event SurfaceEvent
		if err := json.Unmarshal(payload, &event); err != nil {
			return nil, fmt.Errorf("decode phase6 surface event: %w", err)
		}
		events = append(events, event)
	}
	return events, rows.Err()
}

func (s *MySQLStore) CurrentRuntimeRevision(ctx context.Context, sessionID string) (uint64, error) {
	if s == nil || s.db == nil {
		return 0, ErrMissingPort
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return 0, ErrInvalidScope
	}
	var revision uint64
	err := s.db.QueryRowContext(ctx, `
SELECT runtime_revision
FROM device_gateway_phase6_runtime_surface_checkpoints
WHERE session_id = ? AND deleted_at IS NULL`, sessionID).Scan(&revision)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read phase6 surface revision: %w", err)
	}
	return revision, nil
}

func (s *MySQLStore) SetRuntimeRevision(ctx context.Context, sessionID string, revision uint64) error {
	if s == nil || s.db == nil {
		return ErrMissingPort
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return ErrInvalidScope
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO device_gateway_phase6_runtime_surface_checkpoints (session_id, runtime_revision)
VALUES (?, ?)
ON DUPLICATE KEY UPDATE runtime_revision = GREATEST(runtime_revision, VALUES(runtime_revision)), deleted_at = NULL`, sessionID, revision)
	if err != nil {
		return fmt.Errorf("checkpoint phase6 surface revision: %w", err)
	}
	return nil
}

func (s *MySQLStore) CurrentRuntimeEventCursor(ctx context.Context, sessionID, clientTurnID string) (RuntimeEventCursor, error) {
	if s == nil || s.db == nil {
		return RuntimeEventCursor{}, ErrMissingPort
	}
	if _, err := runtimeEventCursorKey(sessionID, clientTurnID); err != nil {
		return RuntimeEventCursor{}, err
	}
	cursor := RuntimeEventCursor{
		SessionID: strings.TrimSpace(sessionID), ClientTurnID: strings.TrimSpace(clientTurnID),
	}
	err := s.db.QueryRowContext(ctx, `
SELECT runtime_run_id, delivery_sequence
FROM device_gateway_phase6_runtime_event_cursors
WHERE session_id = ? AND client_turn_id = ? AND deleted_at IS NULL`, cursor.SessionID, cursor.ClientTurnID).
		Scan(&cursor.RuntimeRunID, &cursor.DeliverySequence)
	if errors.Is(err, sql.ErrNoRows) {
		return cursor, nil
	}
	if err != nil {
		return RuntimeEventCursor{}, fmt.Errorf("read phase6 Runtime event cursor: %w", err)
	}
	return cursor, nil
}

func (s *MySQLStore) SetRuntimeEventCursor(ctx context.Context, cursor RuntimeEventCursor) error {
	if s == nil || s.db == nil {
		return ErrMissingPort
	}
	if _, err := runtimeEventCursorKey(cursor.SessionID, cursor.ClientTurnID); err != nil || cursor.DeliverySequence == 0 {
		return ErrInvalidScope
	}
	cursor.SessionID = strings.TrimSpace(cursor.SessionID)
	cursor.ClientTurnID = strings.TrimSpace(cursor.ClientTurnID)
	cursor.RuntimeRunID = strings.TrimSpace(cursor.RuntimeRunID)
	_, err := s.db.ExecContext(ctx, `
INSERT INTO device_gateway_phase6_runtime_event_cursors
    (session_id, client_turn_id, runtime_run_id, delivery_sequence)
VALUES (?, ?, ?, ?)
ON DUPLICATE KEY UPDATE
    runtime_run_id = IF(VALUES(delivery_sequence) >= delivery_sequence, VALUES(runtime_run_id), runtime_run_id),
    delivery_sequence = GREATEST(delivery_sequence, VALUES(delivery_sequence)),
    deleted_at = NULL`, cursor.SessionID, cursor.ClientTurnID, cursor.RuntimeRunID, cursor.DeliverySequence)
	if err != nil {
		return fmt.Errorf("checkpoint phase6 Runtime event cursor: %w", err)
	}
	return nil
}

func (s *MySQLStore) PendingRuntimeTerminals(ctx context.Context, limit int) ([]TerminalRecord, error) {
	if s == nil || s.db == nil {
		return nil, ErrMissingPort
	}
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT payload
FROM device_gateway_phase6_runtime_terminal_outbox
WHERE delivery_status = 'PENDING'
  AND next_attempt_at <= CURRENT_TIMESTAMP(6)
  AND deleted_at IS NULL
ORDER BY id
LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("list pending phase6 Runtime terminals: %w", err)
	}
	defer rows.Close()
	out := make([]TerminalRecord, 0, limit)
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			return nil, fmt.Errorf("scan pending phase6 Runtime terminal: %w", err)
		}
		var terminal TerminalRecord
		if err := unmarshalTerminalPayload(payload, &terminal); err != nil {
			return nil, fmt.Errorf("decode pending phase6 Runtime terminal: %w", err)
		}
		out = append(out, terminal)
	}
	return out, rows.Err()
}

func (s *MySQLStore) ClaimRuntimeTerminals(ctx context.Context, owner string, leaseDuration time.Duration, limit int) ([]RuntimeTerminalClaim, error) {
	if s == nil || s.db == nil {
		return nil, ErrMissingPort
	}
	owner = strings.TrimSpace(owner)
	if owner == "" || len(owner) > 191 || leaseDuration <= 0 {
		return nil, ErrInvalidScope
	}
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	leaseMicroseconds := leaseDuration.Microseconds()
	if leaseMicroseconds <= 0 {
		leaseMicroseconds = 1
	}
	token := newRuntimeTerminalLeaseToken(owner)
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return nil, fmt.Errorf("begin phase6 Runtime terminal claim: %w", err)
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `
UPDATE device_gateway_phase6_runtime_terminal_outbox
SET lease_owner = ?, lease_token = ?,
    lease_expires_at = TIMESTAMPADD(MICROSECOND, ?, CURRENT_TIMESTAMP(6))
WHERE delivery_status = 'PENDING'
  AND next_attempt_at <= CURRENT_TIMESTAMP(6)
  AND (lease_expires_at IS NULL OR lease_expires_at <= CURRENT_TIMESTAMP(6))
  AND deleted_at IS NULL
ORDER BY id
LIMIT ?`, owner, token, leaseMicroseconds, limit)
	if err != nil {
		return nil, fmt.Errorf("claim pending phase6 Runtime terminals: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return nil, fmt.Errorf("read phase6 Runtime terminal claim result: %w", err)
	}
	if affected == 0 {
		if err := tx.Commit(); err != nil {
			return nil, fmt.Errorf("commit empty phase6 Runtime terminal claim: %w", err)
		}
		return nil, nil
	}
	rows, err := tx.QueryContext(ctx, `
SELECT payload, lease_expires_at
FROM device_gateway_phase6_runtime_terminal_outbox
WHERE delivery_status = 'PENDING'
  AND lease_owner = ? AND lease_token = ?
  AND deleted_at IS NULL
ORDER BY id`, owner, token)
	if err != nil {
		return nil, fmt.Errorf("read claimed phase6 Runtime terminals: %w", err)
	}
	claims := make([]RuntimeTerminalClaim, 0, affected)
	for rows.Next() {
		var payload []byte
		var leaseExpiresAt time.Time
		if err := rows.Scan(&payload, &leaseExpiresAt); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("scan claimed phase6 Runtime terminal: %w", err)
		}
		var terminal TerminalRecord
		if err := unmarshalTerminalPayload(payload, &terminal); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("decode claimed phase6 Runtime terminal: %w", err)
		}
		claims = append(claims, RuntimeTerminalClaim{
			Terminal: terminal, Owner: owner, Token: token, LeaseExpiresAt: leaseExpiresAt.UTC(),
		})
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("iterate claimed phase6 Runtime terminals: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close claimed phase6 Runtime terminals: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit phase6 Runtime terminal claim: %w", err)
	}
	return claims, nil
}

func (s *MySQLStore) MarkRuntimeTerminalSubmitted(ctx context.Context, terminal TerminalRecord) error {
	if s == nil || s.db == nil {
		return ErrMissingPort
	}
	return s.markRuntimeTerminalSubmitted(ctx, terminal, s.runtimeTerminalSyncOwner, "")
}

func (s *MySQLStore) MarkRuntimeTerminalAttempt(ctx context.Context, terminal TerminalRecord, lastError string, nextAttempt time.Time) error {
	if s == nil || s.db == nil {
		return ErrMissingPort
	}
	return s.markRuntimeTerminalAttempt(ctx, terminal, s.runtimeTerminalSyncOwner, "", lastError, nextAttempt)
}

func (s *MySQLStore) MarkRuntimeTerminalDeadLetter(ctx context.Context, terminal TerminalRecord, lastError string) error {
	if s == nil || s.db == nil {
		return ErrMissingPort
	}
	return s.markRuntimeTerminalDeadLetter(ctx, terminal, s.runtimeTerminalSyncOwner, "", lastError)
}

func (s *MySQLStore) MarkClaimedRuntimeTerminalSubmitted(ctx context.Context, claim RuntimeTerminalClaim) error {
	if s == nil || s.db == nil {
		return ErrMissingPort
	}
	if err := validateRuntimeTerminalClaim(claim); err != nil {
		return err
	}
	return s.markRuntimeTerminalSubmitted(ctx, claim.Terminal, claim.Owner, claim.Token)
}

func (s *MySQLStore) MarkClaimedRuntimeTerminalAttempt(ctx context.Context, claim RuntimeTerminalClaim, lastError string, nextAttempt time.Time) error {
	if s == nil || s.db == nil {
		return ErrMissingPort
	}
	if err := validateRuntimeTerminalClaim(claim); err != nil {
		return err
	}
	return s.markRuntimeTerminalAttempt(ctx, claim.Terminal, claim.Owner, claim.Token, lastError, nextAttempt)
}

func (s *MySQLStore) MarkClaimedRuntimeTerminalDeadLetter(ctx context.Context, claim RuntimeTerminalClaim, lastError string) error {
	if s == nil || s.db == nil {
		return ErrMissingPort
	}
	if err := validateRuntimeTerminalClaim(claim); err != nil {
		return err
	}
	return s.markRuntimeTerminalDeadLetter(ctx, claim.Terminal, claim.Owner, claim.Token, lastError)
}

func (s *MySQLStore) markRuntimeTerminalSubmitted(ctx context.Context, terminal TerminalRecord, owner, token string) error {
	keyHash := stableHash(terminalKey(terminal))
	query := `
UPDATE device_gateway_phase6_runtime_terminal_outbox
SET delivery_status = 'SUBMITTED', submitted_at = CURRENT_TIMESTAMP(6),
    last_error = '', lease_owner = '', lease_token = '', lease_expires_at = NULL,
    deleted_at = NULL
WHERE terminal_key_sha256 = ? AND delivery_status = 'PENDING'
  AND lease_owner = ? AND lease_expires_at > CURRENT_TIMESTAMP(6)
  AND deleted_at IS NULL`
	args := []any{keyHash, owner}
	if token != "" {
		query += " AND lease_token = ?"
		args = append(args, token)
	}
	result, err := s.db.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("mark phase6 Runtime terminal submitted: %w", err)
	}
	if affected, err := result.RowsAffected(); err != nil {
		return fmt.Errorf("read phase6 Runtime terminal submit result: %w", err)
	} else if affected == 1 {
		return nil
	}
	deliveryStatus, err := s.runtimeTerminalDeliveryStatus(ctx, keyHash)
	if err != nil {
		return err
	}
	if deliveryStatus == "SUBMITTED" {
		return nil
	}
	return ErrRuntimeTerminalLeaseLost
}

func (s *MySQLStore) markRuntimeTerminalAttempt(
	ctx context.Context,
	terminal TerminalRecord,
	owner string,
	token string,
	lastError string,
	nextAttempt time.Time,
) error {
	if nextAttempt.IsZero() {
		nextAttempt = time.Now().UTC().Add(time.Second)
	}
	keyHash := stableHash(terminalKey(terminal))
	query := `
UPDATE device_gateway_phase6_runtime_terminal_outbox
SET attempt_count = attempt_count + 1, next_attempt_at = ?, last_error = ?,
    lease_owner = '', lease_token = '', lease_expires_at = NULL
WHERE terminal_key_sha256 = ? AND delivery_status = 'PENDING'
  AND lease_owner = ? AND lease_expires_at > CURRENT_TIMESTAMP(6)
  AND deleted_at IS NULL`
	args := []any{nextAttempt.UTC(), truncateMySQLText(lastError, 1024), keyHash, owner}
	if token != "" {
		query += " AND lease_token = ?"
		args = append(args, token)
	}
	result, err := s.db.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("mark phase6 Runtime terminal attempt: %w", err)
	}
	if affected, err := result.RowsAffected(); err != nil {
		return fmt.Errorf("read phase6 Runtime terminal attempt result: %w", err)
	} else if affected == 1 {
		return nil
	}
	if _, err := s.runtimeTerminalDeliveryStatus(ctx, keyHash); err != nil {
		return err
	}
	return ErrRuntimeTerminalLeaseLost
}

func (s *MySQLStore) markRuntimeTerminalDeadLetter(ctx context.Context, terminal TerminalRecord, owner, token, lastError string) error {
	keyHash := stableHash(terminalKey(terminal))
	query := `
UPDATE device_gateway_phase6_runtime_terminal_outbox
SET delivery_status = 'DEAD_LETTER', attempt_count = attempt_count + 1,
    last_error = ?, submitted_at = NULL,
    lease_owner = '', lease_token = '', lease_expires_at = NULL
WHERE terminal_key_sha256 = ? AND delivery_status = 'PENDING'
  AND lease_owner = ? AND lease_expires_at > CURRENT_TIMESTAMP(6)
  AND deleted_at IS NULL`
	args := []any{truncateMySQLText(lastError, 1024), keyHash, owner}
	if token != "" {
		query += " AND lease_token = ?"
		args = append(args, token)
	}
	result, err := s.db.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("dead-letter phase6 Runtime terminal: %w", err)
	}
	if affected, err := result.RowsAffected(); err != nil {
		return fmt.Errorf("read phase6 Runtime terminal dead-letter result: %w", err)
	} else if affected == 1 {
		return nil
	}
	deliveryStatus, err := s.runtimeTerminalDeliveryStatus(ctx, keyHash)
	if err != nil {
		return err
	}
	if deliveryStatus == "DEAD_LETTER" {
		return nil
	}
	return ErrRuntimeTerminalLeaseLost
}

func (s *MySQLStore) runtimeTerminalDeliveryStatus(ctx context.Context, keyHash string) (string, error) {
	var deliveryStatus string
	err := s.db.QueryRowContext(ctx, `
SELECT delivery_status
FROM device_gateway_phase6_runtime_terminal_outbox
WHERE terminal_key_sha256 = ? AND deleted_at IS NULL`, keyHash).Scan(&deliveryStatus)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrInvalidScope
	}
	if err != nil {
		return "", fmt.Errorf("read phase6 Runtime terminal delivery state: %w", err)
	}
	return deliveryStatus, nil
}

func (s *MySQLStore) enqueueRuntimeTerminalTx(ctx context.Context, tx *sql.Tx, terminal TerminalRecord) error {
	if !shouldSubmitRuntimeTerminal(terminal) {
		return nil
	}
	payload, err := marshalTerminalPayload(terminal)
	if err != nil {
		return fmt.Errorf("encode phase6 Runtime terminal outbox: %w", err)
	}
	leaseDuration := time.Duration(s.runtimeTerminalSyncLease.Load())
	if leaseDuration <= 0 {
		leaseDuration = runtimeTerminalSynchronousLeaseDuration
	}
	leaseMicroseconds := leaseDuration.Microseconds()
	if leaseMicroseconds <= 0 {
		leaseMicroseconds = 1
	}
	leaseToken := newRuntimeTerminalLeaseToken(s.runtimeTerminalSyncOwner)
	_, err = tx.ExecContext(ctx, `
INSERT INTO device_gateway_phase6_runtime_terminal_outbox (
  terminal_key_sha256, terminal_kind, delivery_status, payload,
  lease_owner, lease_token, lease_expires_at
) VALUES (?, ?, 'PENDING', ?, ?, ?, TIMESTAMPADD(MICROSECOND, ?, CURRENT_TIMESTAMP(6)))
ON DUPLICATE KEY UPDATE
  terminal_kind = VALUES(terminal_kind),
  payload = VALUES(payload),
	lease_owner = IF(
	  delivery_status = 'PENDING' AND (lease_expires_at IS NULL OR lease_expires_at <= CURRENT_TIMESTAMP(6)),
	  VALUES(lease_owner), lease_owner
	),
	lease_token = IF(
	  delivery_status = 'PENDING' AND (lease_expires_at IS NULL OR lease_expires_at <= CURRENT_TIMESTAMP(6)),
	  VALUES(lease_token), lease_token
	),
		lease_expires_at = IF(
		  delivery_status = 'PENDING' AND (lease_expires_at IS NULL OR lease_expires_at <= CURRENT_TIMESTAMP(6)),
		  VALUES(lease_expires_at), lease_expires_at
		),
	  deleted_at = NULL`, stableHash(terminalKey(terminal)), terminal.Kind, payload,
		s.runtimeTerminalSyncOwner, leaseToken, leaseMicroseconds)
	if err != nil {
		return fmt.Errorf("enqueue phase6 Runtime terminal: %w", err)
	}
	return nil
}

func truncateMySQLText(value string, limit int) string {
	value = strings.TrimSpace(value)
	if limit <= 0 || len(value) <= limit {
		return value
	}
	return value[:limit]
}

func fenceSessionTx(ctx context.Context, tx *sql.Tx, sessionID string, epoch uint64) error {
	if strings.TrimSpace(sessionID) == "" || epoch == 0 {
		return ErrInvalidScope
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO device_gateway_phase6_connection_fences (session_id, connection_epoch)
VALUES (?, ?)
ON DUPLICATE KEY UPDATE
  connection_epoch = GREATEST(connection_epoch, VALUES(connection_epoch)),
  deleted_at = NULL`, sessionID, epoch); err != nil {
		return fmt.Errorf("upsert phase6 connection fence: %w", err)
	}
	var current uint64
	if err := tx.QueryRowContext(ctx, `
SELECT connection_epoch
FROM device_gateway_phase6_connection_fences
WHERE session_id = ? AND deleted_at IS NULL
FOR UPDATE`, sessionID).Scan(&current); err != nil {
		return fmt.Errorf("lock phase6 connection fence: %w", err)
	}
	if epoch < current {
		return fmt.Errorf("%w: terminal epoch %d, current epoch %d", ErrStaleConnectionEpoch, epoch, current)
	}
	return nil
}

func validateTerminalRecord(terminal TerminalRecord) error {
	if terminal.Kind == "" || terminal.Status == "" || terminal.Generation == 0 ||
		strings.TrimSpace(terminal.SessionID) == "" || strings.TrimSpace(terminal.RunID) == "" ||
		strings.TrimSpace(terminal.TurnID) == "" || terminal.ConnectionEpoch == 0 || terminalIdentity(terminal) == "" {
		return ErrInvalidScope
	}
	return nil
}

func normalizeDeviceCommand(command DeviceCommand) DeviceCommand {
	command.CommandID = strings.TrimSpace(command.CommandID)
	command.SessionID = strings.TrimSpace(command.SessionID)
	command.IdempotencyKey = strings.TrimSpace(command.IdempotencyKey)
	command.ProductAdapter = strings.TrimSpace(command.ProductAdapter)
	command.CapabilitySnapshotID = strings.TrimSpace(command.CapabilitySnapshotID)
	command.EffectKind = strings.TrimSpace(command.EffectKind)
	command.SemanticValue = strings.TrimSpace(command.SemanticValue)
	return command
}

func validateDeviceCommand(command DeviceCommand) error {
	if command.CommandID == "" || command.SessionID == "" || command.IdempotencyKey == "" ||
		command.ProductAdapter == "" || command.CapabilitySnapshotID == "" || command.EffectKind == "" ||
		command.SemanticValue == "" || command.Generation == 0 || command.ConnectionEpoch == 0 {
		return ErrInvalidCommand
	}
	return nil
}
