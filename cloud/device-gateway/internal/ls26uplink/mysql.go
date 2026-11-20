package ls26uplink

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"device-gateway/internal/ls26control"
	mysqldriver "github.com/go-sql-driver/mysql"
)

// MySQL has no schema creation or in-memory fallback. All transitions lock the
// original reservation, so cancellation and claim/reply cannot resurrect it.
type MySQL struct{ db *sql.DB }

func OpenMySQL(ctx context.Context, dsn string) (*MySQL, error) {
	cfg, err := mysqldriver.ParseDSN(dsn)
	if err != nil || dsn == "" {
		return nil, errors.New("uplink_store_configuration")
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = 3 * time.Second
	}
	if cfg.ReadTimeout == 0 {
		cfg.ReadTimeout = 5 * time.Second
	}
	if cfg.WriteTimeout == 0 {
		cfg.WriteTimeout = 5 * time.Second
	}
	db, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		return nil, errors.New("uplink_store_unavailable")
	}
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(2)
	s := &MySQL{db: db}
	if err = s.Ready(ctx); err != nil {
		db.Close()
		return nil, errors.New("uplink_schema_unavailable")
	}
	return s, nil
}

func (s *MySQL) Ready(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx, "SELECT record_key,scope_hash,session_id,run_id,fingerprint,state,deadline_ms,payload FROM device_gateway_ls26_uplink LIMIT 0")
	if err != nil {
		return err
	}
	if err = rows.Close(); err != nil {
		return err
	}
	var engine string
	if err = s.db.QueryRowContext(ctx, "SELECT ENGINE FROM information_schema.TABLES WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='device_gateway_ls26_uplink'").Scan(&engine); err != nil {
		return err
	}
	rows, err = s.db.QueryContext(ctx, "SELECT INDEX_NAME,NON_UNIQUE,SEQ_IN_INDEX,COLUMN_NAME,SUB_PART FROM information_schema.STATISTICS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='device_gateway_ls26_uplink' ORDER BY INDEX_NAME,SEQ_IN_INDEX")
	if err != nil {
		return err
	}
	defer rows.Close()
	var indexes []uplinkIndexColumn
	for rows.Next() {
		var column uplinkIndexColumn
		if err = rows.Scan(&column.name, &column.nonUnique, &column.sequence, &column.column, &column.prefix); err != nil {
			return err
		}
		indexes = append(indexes, column)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	return validateUplinkSchema(engine, indexes)
}

// Column presence alone cannot establish the locking and uniqueness guarantees
// used by Reserve and mutate. Inspect metadata without creating or repairing it.
type uplinkIndexColumn struct {
	name      string
	nonUnique int
	sequence  int
	column    sql.NullString
	prefix    sql.NullInt64
}

func validateUplinkSchema(engine string, columns []uplinkIndexColumn) error {
	invalid := errors.New("uplink_schema_invalid")
	if !strings.EqualFold(engine, "InnoDB") {
		return invalid
	}
	indexes := make(map[string][]uplinkIndexColumn)
	for _, column := range columns {
		previous := indexes[column.name]
		if column.name == "" || (column.nonUnique != 0 && column.nonUnique != 1) ||
			column.sequence != len(previous)+1 || (len(previous) > 0 && column.nonUnique != previous[0].nonUnique) {
			return invalid
		}
		indexes[column.name] = append(previous, column)
	}
	matches := func(index []uplinkIndexColumn, names ...string) bool {
		if len(index) != len(names) {
			return false
		}
		for i, name := range names {
			if index[i].nonUnique != 0 || !index[i].column.Valid || index[i].column.String != name || index[i].prefix.Valid {
				return false
			}
		}
		return true
	}
	if !matches(indexes["PRIMARY"], "record_key") {
		return invalid
	}
	for name, index := range indexes {
		if name != "PRIMARY" && matches(index, "session_id", "run_id") {
			return nil
		}
	}
	return invalid
}

func (s *MySQL) Close() error { return s.db.Close() }

const columns = "record_key,scope_hash,session_id,run_id,fingerprint,state,deadline_ms,payload"

type scanner interface{ Scan(...any) error }

func scanRecord(row scanner) (Record, error) {
	var r Record
	var key, scopeHash, session, run, fingerprint, state string
	var deadline int64
	var payload []byte
	err := row.Scan(&key, &scopeHash, &session, &run, &fingerprint, &state, &deadline, &payload)
	if errors.Is(err, sql.ErrNoRows) {
		return r, ErrNotFound
	}
	if err != nil {
		return r, err
	}
	if len(payload) > 64*1024 || json.Unmarshal(payload, &r) != nil {
		return Record{}, ErrInvalid
	}
	d, e := time.Parse(time.RFC3339Nano, r.DeadlineAt)
	if e != nil || r.Key != key || digest(r.Scope) != scopeHash || r.SessionID != session || r.RunID != run || r.State != state || d.UnixMilli() != deadline || immutableFingerprint(r) != fingerprint {
		return Record{}, ErrInvalid
	}
	return r, nil
}

func (s *MySQL) Get(ctx context.Context, key string) (Record, error) {
	if !ls26control.ValidID(key) {
		return Record{}, ErrInvalid
	}
	return scanRecord(s.db.QueryRowContext(ctx, "SELECT "+columns+" FROM device_gateway_ls26_uplink WHERE record_key=?", key))
}
func (s *MySQL) GetByRun(ctx context.Context, session, run string) (Record, error) {
	if !ls26control.ValidID(session) || !ls26control.ValidID(run) {
		return Record{}, ErrInvalid
	}
	return scanRecord(s.db.QueryRowContext(ctx, "SELECT "+columns+" FROM device_gateway_ls26_uplink WHERE session_id=? AND run_id=?", session, run))
}

func (s *MySQL) Reserve(ctx context.Context, r Record) (Record, bool, error) {
	now := time.Now()
	if err := validateRecord(r, now); err != nil {
		return Record{}, false, err
	}
	// Do not allow expiry to hide an existing conflicting or cancelled owner.
	prior, err := s.Get(ctx, r.Key)
	if err == nil {
		if immutableFingerprint(prior) != immutableFingerprint(r) {
			return prior, false, ErrConflict
		}
		return prior, false, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return Record{}, false, err
	}
	if expired(r, now) {
		return Record{}, false, ErrExpired
	}
	payload, err := json.Marshal(r)
	if err != nil {
		return Record{}, false, ErrInvalid
	}
	deadline, _ := time.Parse(time.RFC3339Nano, r.DeadlineAt)
	result, err := s.db.ExecContext(ctx, "INSERT IGNORE INTO device_gateway_ls26_uplink ("+columns+") VALUES (?,?,?,?,?,?,?,?)", r.Key, digest(r.Scope), r.SessionID, r.RunID, immutableFingerprint(r), r.State, deadline.UnixMilli(), payload)
	if err != nil {
		return Record{}, false, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return Record{}, false, err
	}
	if n == 1 {
		return r, true, nil
	}
	prior, err = s.Get(ctx, r.Key)
	if errors.Is(err, ErrNotFound) {
		return Record{}, false, ErrConflict
	}
	if err != nil {
		return Record{}, false, err
	}
	if immutableFingerprint(prior) != immutableFingerprint(r) {
		return prior, false, ErrConflict
	}
	return prior, false, nil
}

func (s *MySQL) Next(ctx context.Context, scope Scope, limit int) ([]Record, error) {
	if !validScope(scope) || limit < 1 || limit > 32 {
		return nil, ErrInvalid
	}
	rows, err := s.db.QueryContext(ctx, "SELECT "+columns+" FROM device_gateway_ls26_uplink WHERE scope_hash=? AND state=? AND deadline_ms>? ORDER BY deadline_ms,record_key LIMIT ?", digest(scope), StateAccepted, time.Now().UnixMilli(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Record{}
	for rows.Next() {
		r, e := scanRecord(rows)
		if e != nil {
			return nil, e
		}
		if r.Scope != scope {
			return nil, ErrConflict
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *MySQL) mutate(ctx context.Context, key string, fn func(Record) (Record, bool, error)) (Record, bool, error) {
	if !ls26control.ValidID(key) {
		return Record{}, false, ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Record{}, false, err
	}
	defer tx.Rollback()
	r, err := scanRecord(tx.QueryRowContext(ctx, "SELECT "+columns+" FROM device_gateway_ls26_uplink WHERE record_key=? FOR UPDATE", key))
	if err != nil {
		return Record{}, false, err
	}
	next, fresh, err := fn(r)
	if err != nil {
		return r, false, err
	}
	if immutableFingerprint(next) != immutableFingerprint(r) {
		return r, false, ErrConflict
	}
	payload, err := json.Marshal(next)
	if err != nil {
		return r, false, err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE device_gateway_ls26_uplink SET state=?,payload=? WHERE record_key=?", next.State, payload, key); err != nil {
		return r, false, err
	}
	if err = tx.Commit(); err != nil {
		return r, false, err
	}
	return next, fresh, nil
}

func (s *MySQL) SetReply(ctx context.Context, key, proof string, reply Reply) (Record, error) {
	r, _, err := s.mutate(ctx, key, func(r Record) (Record, bool, error) {
		n, e := setReply(r, proof, reply, time.Now())
		return n, false, e
	})
	return r, err
}
func (s *MySQL) ClaimOutput(ctx context.Context, key, proof, process string) (Record, bool, error) {
	return s.mutate(ctx, key, func(r Record) (Record, bool, error) { return claimOutput(r, proof, process, time.Now()) })
}
func (s *MySQL) Cancel(ctx context.Context, key, proof, reason string) (Record, error) {
	r, _, err := s.mutate(ctx, key, func(r Record) (Record, bool, error) { n, e := cancel(r, proof, reason); return n, false, e })
	return r, err
}

var _ Store = (*MySQL)(nil)
