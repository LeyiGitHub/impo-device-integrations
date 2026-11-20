package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net"
	"os"
	"strings"
	"testing"

	mysql "github.com/go-sql-driver/mysql"
)

// The test fixture alone may remove/create fixture objects. The operator never
// accepts this test DSN variable and contains no destructive SQL path.
func schemaFixture(t *testing.T) *sql.DB {
	t.Helper()
	raw := os.Getenv("LS26_OPERATION_SCHEMA_TEST_DSN")
	if raw == "" {
		t.Skip("disposable loopback MySQL fixture not configured")
	}
	cfg, err := mysql.ParseDSN(raw)
	if err != nil {
		t.Fatal("invalid fixture DSN")
	}
	host, _, err := net.SplitHostPort(cfg.Addr)
	if err != nil || cfg.Net != "tcp" || (host != "127.0.0.1" && host != "::1") || cfg.DBName != "ls26_operation_schema_test" {
		t.Fatal("refusing non-disposable fixture")
	}
	cfg.MultiStatements, cfg.InterpolateParams, cfg.AllowAllFiles = false, false, false
	cfg.Params = nil
	db, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		t.Fatal("fixture connection failed")
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec(`DROP TABLE IF EXISTS device_gateway_ls26_operation`); err != nil {
		t.Fatal("fixture reset failed")
	}
	t.Cleanup(func() { _, _ = db.Exec(`DROP TABLE IF EXISTS device_gateway_ls26_operation`) })
	return db
}

func TestMySQLMissingCheckApplyAndExistingRowsRemainUntouched(t *testing.T) {
	db := schemaFixture(t)
	ctx := context.Background()
	r, code := operate(ctx, db, report{}, false)
	if code != 2 || r.Status != "missing_no_change" || r.DDLAttempted {
		t.Fatal("check created a missing table")
	}
	r, code = operate(ctx, db, report{}, true)
	if code != 0 || r.Status != "compatible_after_apply" || !r.DDLAttempted || r.SchemaState != "compatible" {
		t.Fatalf("fixed creation failed: %s/%s/%d", r.ErrorCode, r.SchemaState, r.MySQLNumber)
	}
	payload := []byte("fixture immutable operation bytes")
	if _, err := db.Exec(`INSERT INTO device_gateway_ls26_operation(action_id,grant_id,fingerprint,payload) VALUES('action','grant',?,?)`, strings.Repeat("a", 64), payload); err != nil {
		t.Fatal("fixture operation insert failed")
	}
	for _, apply := range []bool{false, true} {
		r, code = operate(ctx, db, report{}, apply)
		if code != 0 || r.Status != "compatible_no_change" || r.DDLAttempted {
			t.Fatal("compatible table was changed")
		}
	}
	var actual []byte
	if err := db.QueryRow(`SELECT payload FROM device_gateway_ls26_operation WHERE action_id='action'`).Scan(&actual); err != nil || string(actual) != string(payload) {
		t.Fatal("existing operation was changed")
	}
}

func TestMySQLIncompatibleExistingSchemasAreNeverRepaired(t *testing.T) {
	for _, variant := range []string{"type", "extra-column", "extra-index", "trigger", "foreign-key"} {
		t.Run(variant, func(t *testing.T) {
			db := schemaFixture(t)
			statement := createSQL
			if variant == "type" {
				statement = strings.Replace(statement, "payload MEDIUMBLOB", "payload BLOB", 1)
			}
			if _, err := db.Exec(statement); err != nil {
				t.Fatal("incompatible fixture create failed")
			}
			switch variant {
			case "extra-column":
				_, err := db.Exec(`ALTER TABLE device_gateway_ls26_operation ADD unexpected INT`)
				if err != nil {
					t.Fatal("fixture extra column failed")
				}
			case "extra-index":
				_, err := db.Exec(`CREATE INDEX unexpected ON device_gateway_ls26_operation(grant_id)`)
				if err != nil {
					t.Fatal("fixture extra index failed")
				}
			case "trigger":
				_, err := db.Exec(`CREATE TRIGGER unexpected BEFORE INSERT ON device_gateway_ls26_operation FOR EACH ROW SET NEW.payload=NEW.payload`)
				if err != nil {
					t.Fatal("fixture trigger failed")
				}
			case "foreign-key":
				// A self-reference avoids adding any other table to the fixture.
				_, err := db.Exec(`ALTER TABLE device_gateway_ls26_operation ADD CONSTRAINT unexpected FOREIGN KEY (grant_id) REFERENCES device_gateway_ls26_operation(action_id)`)
				if err != nil {
					t.Fatal("fixture FK failed")
				}
			}
			for _, apply := range []bool{false, true} {
				r, code := operate(context.Background(), db, report{}, apply)
				if code == 0 || r.ErrorCode != "existing_schema_incompatible" || r.DDLAttempted || r.SchemaState != "incompatible" {
					t.Fatal("incompatible schema was altered or accepted")
				}
			}
		})
	}
}

func TestMySQLTargetConfirmationPrecedesDDL(t *testing.T) {
	db := schemaFixture(t)
	env := map[string]string{"DEVICE_GATEWAY_ENV": "test", "DEVICE_GATEWAY_LS26_CONTROL_MYSQL_DSN": os.Getenv("LS26_OPERATION_SCHEMA_TEST_DSN")}
	lookup := func(name string) (string, bool) { value, present := env[name]; return value, present }
	var output bytes.Buffer
	if run(nil, lookup, &output) != 2 {
		t.Fatal("missing read-only check failed")
	}
	var observed report
	if json.Unmarshal(output.Bytes(), &observed) != nil || len(observed.TargetSHA256) != 64 || observed.DDLAttempted {
		t.Fatal("actual authenticated target digest missing")
	}
	output.Reset()
	if run([]string{"--apply=" + tableName, "--expect-target-sha256=" + strings.Repeat("f", 64)}, lookup, &output) == 0 {
		t.Fatal("wrong target hash admitted DDL")
	}
	var denied report
	if json.Unmarshal(output.Bytes(), &denied) != nil || denied.ErrorCode != "target_hash_mismatch" || denied.DDLAttempted {
		t.Fatal("target mismatch was not rejected before DDL")
	}
	if state, err := inspect(context.Background(), db); err != nil || state != "missing" {
		t.Fatal("wrong target hash changed schema")
	}
	output.Reset()
	if run([]string{"--apply=" + tableName, "--expect-target-sha256=" + observed.TargetSHA256}, lookup, &output) != 0 {
		t.Fatal("confirmed target did not create fixed schema")
	}
	if _, err := inspectTarget(context.Background(), db, "different-database"); err == nil {
		t.Fatal("actual DATABASE mismatch accepted")
	}
}

func TestMySQLHiddenTriggerMetadataIsNotAccepted(t *testing.T) {
	db := schemaFixture(t)
	for _, statement := range []string{createSQL, `CREATE TRIGGER unexpected BEFORE INSERT ON device_gateway_ls26_operation FOR EACH ROW SET NEW.payload=NEW.payload`, `CREATE USER IF NOT EXISTS 'schema_fixture_reader'@'%'`, `GRANT SELECT,CREATE ON ls26_operation_schema_test.* TO 'schema_fixture_reader'@'%'`} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal("limited-metadata fixture setup failed")
		}
	}
	t.Cleanup(func() { _, _ = db.Exec(`DROP USER IF EXISTS 'schema_fixture_reader'@'%'`) })
	cfg, err := mysql.ParseDSN(os.Getenv("LS26_OPERATION_SCHEMA_TEST_DSN"))
	if err != nil {
		t.Fatal("fixture DSN invalid")
	}
	cfg.User, cfg.Passwd = "schema_fixture_reader", ""
	limited, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		t.Fatal("limited fixture open failed")
	}
	defer limited.Close()
	for _, apply := range []bool{false, true} {
		r, code := operate(context.Background(), limited, report{}, apply)
		if code == 0 || r.SchemaState != "unknown" || r.DDLAttempted || r.ErrorCode != "schema_inspection_failed" {
			t.Fatal("hidden trigger metadata was mistaken for an empty trigger list")
		}
	}
}

type lostSchemaAcknowledgement struct {
	*sql.DB
	commits  bool
	attempts int
}

func (s *lostSchemaAcknowledgement) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	s.attempts++
	if s.commits {
		if _, err := s.DB.ExecContext(ctx, query, args...); err != nil {
			return nil, err
		}
	}
	return nil, io.ErrUnexpectedEOF
}

func TestMySQLAmbiguousDDLAcknowledgementOnlyRechecks(t *testing.T) {
	for _, commits := range []bool{false, true} {
		t.Run(map[bool]string{false: "absent", true: "committed"}[commits], func(t *testing.T) {
			db := schemaFixture(t)
			lost := &lostSchemaAcknowledgement{DB: db, commits: commits}
			r, code := operate(context.Background(), lost, report{}, true)
			wantState := "missing"
			if commits {
				wantState = "compatible"
			}
			if code == 0 || !r.DDLAttempted || !r.DDLAckUnknown || r.ErrorCode != "apply_result_unknown_recheck_only" || r.SchemaState != wantState || lost.attempts != 1 {
				t.Fatal("ambiguous CREATE was retried or reported as rolled back")
			}
		})
	}
}
