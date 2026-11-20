package ls26control

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	mysqldriver "github.com/go-sql-driver/mysql"
)

// MySQL shares reservations across Gateway replicas and process restarts.
// Opening never creates or changes schema: the reviewed migration is separate.
type MySQL struct{ db *sql.DB }

func OpenMySQL(ctx context.Context, dsn string) (*MySQL, error) {
	cfg, err := mysqldriver.ParseDSN(dsn)
	if err != nil || dsn == "" {
		return nil, errors.New("invalid operation store configuration")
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
		return nil, errors.New("operation store unavailable")
	}
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(2)
	s := &MySQL{db: db}
	if err := s.Ready(ctx); err != nil {
		db.Close()
		return nil, errors.New("operation store schema unavailable")
	}
	return s, nil
}

func (s *MySQL) Ready(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx, `SELECT action_id,grant_id,fingerprint,payload FROM device_gateway_ls26_operation LIMIT 0`)
	if err == nil {
		err = rows.Close()
	}
	return err
}

func (s *MySQL) Reserve(ctx context.Context, op Operation) (Operation, bool, error) {
	payload, err := json.Marshal(op)
	if err != nil {
		return Operation{}, false, err
	}
	// A globally unique action_id cannot be reused under a different grant.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Operation{}, false, err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `INSERT IGNORE INTO device_gateway_ls26_operation
(action_id,grant_id,fingerprint,payload) VALUES (?,?,?,?)`, op.ActionID, op.GrantID, op.Fingerprint, payload)
	if err != nil {
		return Operation{}, false, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return Operation{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return Operation{}, false, err
	}
	if n == 1 {
		return op, true, nil
	}
	previous, err := s.Get(ctx, op.ActionID)
	return previous, false, err
}

func (s *MySQL) Get(ctx context.Context, actionID string) (Operation, error) {
	var op Operation
	var payload []byte
	err := s.db.QueryRowContext(ctx, `SELECT grant_id,fingerprint,payload FROM device_gateway_ls26_operation WHERE action_id=?`, actionID).Scan(&op.GrantID, &op.Fingerprint, &payload)
	if errors.Is(err, sql.ErrNoRows) {
		return Operation{}, ErrNotFound
	}
	if err != nil {
		return Operation{}, err
	}
	if err := json.Unmarshal(payload, &op); err != nil {
		return Operation{}, err
	}
	return op, nil
}

func (s *MySQL) Finish(ctx context.Context, op Operation) error {
	payload, err := json.Marshal(op)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `UPDATE device_gateway_ls26_operation SET payload=?
WHERE action_id=? AND grant_id=? AND fingerprint=?`, payload, op.ActionID, op.GrantID, op.Fingerprint)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errors.New("operation reservation changed")
	}
	return tx.Commit()
}

func (s *MySQL) Close() error { return s.db.Close() }
