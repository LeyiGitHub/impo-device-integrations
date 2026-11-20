// ls26-operation-schema is a standalone test-environment operator tool.
// It accepts no DSN, SQL, path, URL, table name or business-data input.
package main

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net"
	"os"
	"regexp"
	"strings"
	"syscall"
	"time"

	mysql "github.com/go-sql-driver/mysql"
)

const tableName = "device_gateway_ls26_operation"

// Kept byte-for-byte consistent with the only statement in the reviewed
// deploy/sql/ls26-network-control.sql. There is no dynamic SQL interpolation.
const createSQL = `CREATE TABLE IF NOT EXISTS device_gateway_ls26_operation (
  action_id VARCHAR(128) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  grant_id VARCHAR(128) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  fingerprint CHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  payload MEDIUMBLOB NOT NULL,
  PRIMARY KEY (action_id)
) ENGINE=InnoDB`

const tableSQL = `SELECT TABLE_NAME,TABLE_TYPE,COALESCE(ENGINE,'')
FROM information_schema.TABLES WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME=?`
const columnsSQL = `SELECT COLUMN_NAME,COLUMN_TYPE,IS_NULLABLE,COLUMN_DEFAULT,
COALESCE(CHARACTER_SET_NAME,''),COALESCE(COLLATION_NAME,''),EXTRA,GENERATION_EXPRESSION
FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME=? ORDER BY ORDINAL_POSITION`
const indexesSQL = `SELECT INDEX_NAME,NON_UNIQUE,SEQ_IN_INDEX,COLUMN_NAME,SUB_PART,INDEX_TYPE,EXPRESSION
FROM information_schema.STATISTICS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME=? ORDER BY INDEX_NAME,SEQ_IN_INDEX`
const constraintsSQL = `SELECT CONSTRAINT_NAME,CONSTRAINT_TYPE FROM information_schema.TABLE_CONSTRAINTS
WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME=? ORDER BY CONSTRAINT_NAME`
const triggerVisibilitySQL = `SELECT
EXISTS(SELECT 1 FROM information_schema.USER_PRIVILEGES WHERE GRANTEE=? AND PRIVILEGE_TYPE='TRIGGER') OR
EXISTS(SELECT 1 FROM information_schema.SCHEMA_PRIVILEGES WHERE GRANTEE=? AND TABLE_SCHEMA=DATABASE() AND PRIVILEGE_TYPE='TRIGGER') OR
EXISTS(SELECT 1 FROM information_schema.TABLE_PRIVILEGES WHERE GRANTEE=? AND TABLE_SCHEMA=DATABASE() AND TABLE_NAME=? AND PRIVILEGE_TYPE='TRIGGER')`
const triggersSQL = `SELECT COUNT(*) FROM information_schema.TRIGGERS
WHERE TRIGGER_SCHEMA=DATABASE() AND EVENT_OBJECT_TABLE=?`

type report struct {
	Format        string `json:"format"`
	Mode          string `json:"mode"`
	Status        string `json:"status"`
	Table         string `json:"table"`
	DSNSource     string `json:"dsn_source,omitempty"`
	DSNTransport  string `json:"dsn_transport,omitempty"`
	AddressClass  string `json:"address_class,omitempty"`
	TargetSHA256  string `json:"target_sha256,omitempty"`
	DDLAttempted  bool   `json:"ddl_attempted"`
	DDLAckUnknown bool   `json:"ddl_ack_unknown"`
	SchemaState   string `json:"schema_state"`
	ErrorCode     string `json:"error,omitempty"`
	MySQLNumber   uint16 `json:"mysql_error_number,omitempty"`
	DBErrorClass  string `json:"db_error_class,omitempty"`
}

func digest(value string) string {
	h := sha256.Sum256([]byte(value))
	return hex.EncodeToString(h[:])
}

func configuredDSN(lookup func(string) (string, bool)) (*mysql.Config, string, error) {
	environment, _ := lookup("DEVICE_GATEWAY_ENV")
	if environment != "test" {
		return nil, "", errors.New("test_environment_required")
	}
	for _, name := range []string{"DEVICE_GATEWAY_LS26_CONTROL_MYSQL_DSN", "DEVICE_GATEWAY_MYSQL_DSN", "AGENT_MYSQL_DSN"} {
		raw, present := lookup(name)
		if !present {
			continue
		}
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return nil, name, errors.New("existing_dsn_empty")
		}
		cfg, err := mysql.ParseDSN(raw)
		if err != nil || cfg.DBName == "" {
			return nil, name, errors.New("existing_dsn_invalid")
		}
		cfg.Timeout, cfg.ReadTimeout, cfg.WriteTimeout = 3*time.Second, 5*time.Second, 5*time.Second
		cfg.MultiStatements, cfg.InterpolateParams, cfg.AllowAllFiles = false, false, false
		// Do not permit DSN session-variable statements or file loading. The
		// original environment remains unchanged, and is never printed/saved.
		cfg.Params = nil
		return cfg, name, nil
	}
	for _, name := range []string{"DB_URL", "DB_USERNAME", "DB_PASSWORD"} {
		if _, present := lookup(name); present {
			return nil, "", errors.New("registry_jdbc_only_not_supported")
		}
	}
	return nil, "", errors.New("existing_dsn_missing")
}

func inspectTarget(ctx context.Context, db metadataDB, expectedDatabase string) (string, error) {
	var serverUUID, database, principal string
	if err := db.QueryRowContext(ctx, `SELECT @@server_uuid,DATABASE(),CURRENT_USER()`).Scan(&serverUUID, &database, &principal); err != nil {
		return "", err
	}
	if !regexp.MustCompile(`^[a-fA-F0-9]{8}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{12}$`).MatchString(serverUUID) || database == "" || database != expectedDatabase || principal == "" {
		return "", errors.New("actual_target_metadata_invalid")
	}
	// JSON-array canonicalization prevents delimiter ambiguity. Raw values
	// remain in process memory only; they are never printed or persisted.
	return targetDigest(serverUUID, database, principal), nil
}

func targetDigest(serverUUID, database, principal string) string {
	canonical, _ := json.Marshal([]string{"ls26-operation-schema-target-v1", serverUUID, database, principal})
	return digest(string(canonical))
}

type metadataDB interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

type schemaDB interface {
	metadataDB
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

// inspect reads only the fixed table's metadata, never operation payloads or
// any business table. A missing table is the only state eligible for CREATE.
func inspect(ctx context.Context, db metadataDB) (string, error) {
	rows, err := db.QueryContext(ctx, tableSQL, tableName)
	if err != nil {
		return "unknown", err
	}
	count := 0
	compatible := true
	for rows.Next() {
		var name, kind, engine string
		if err := rows.Scan(&name, &kind, &engine); err != nil {
			rows.Close()
			return "unknown", err
		}
		count++
		compatible = compatible && name == tableName && kind == "BASE TABLE" && engine == "InnoDB"
		if count > 1 {
			break
		}
	}
	err = rows.Err()
	if closeErr := rows.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "unknown", err
	}
	if count == 0 {
		return "missing", nil
	}
	if count != 1 || !compatible {
		return "incompatible", nil
	}
	rows, err = db.QueryContext(ctx, columnsSQL, tableName)
	if err != nil {
		return "unknown", err
	}
	expected := [][4]string{{"action_id", "varchar(128)", "ascii", "ascii_bin"}, {"grant_id", "varchar(128)", "ascii", "ascii_bin"}, {"fingerprint", "char(64)", "ascii", "ascii_bin"}, {"payload", "mediumblob", "", ""}}
	count = 0
	for rows.Next() {
		var name, kind, nullable, charset, collation, extra, generation string
		var defaultValue sql.NullString
		if err := rows.Scan(&name, &kind, &nullable, &defaultValue, &charset, &collation, &extra, &generation); err != nil {
			rows.Close()
			return "unknown", err
		}
		if count >= len(expected) || expected[count] != [4]string{name, kind, charset, collation} || nullable != "NO" || defaultValue.Valid || extra != "" || generation != "" {
			compatible = false
		}
		count++
		if count > len(expected) {
			break
		}
	}
	err = rows.Err()
	if closeErr := rows.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "unknown", err
	}
	if count != len(expected) || !compatible {
		return "incompatible", nil
	}
	rows, err = db.QueryContext(ctx, indexesSQL, tableName)
	if err != nil {
		return "unknown", err
	}
	count = 0
	for rows.Next() {
		var name, kind string
		var nonUnique, sequence int
		var column, expression sql.NullString
		var prefix sql.NullInt64
		if err := rows.Scan(&name, &nonUnique, &sequence, &column, &prefix, &kind, &expression); err != nil {
			rows.Close()
			return "unknown", err
		}
		compatible = compatible && name == "PRIMARY" && nonUnique == 0 && sequence == 1 && column.Valid && column.String == "action_id" && !prefix.Valid && kind == "BTREE" && !expression.Valid
		count++
		if count > 1 {
			break
		}
	}
	err = rows.Err()
	if closeErr := rows.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "unknown", err
	}
	if count != 1 || !compatible {
		return "incompatible", nil
	}
	rows, err = db.QueryContext(ctx, constraintsSQL, tableName)
	if err != nil {
		return "unknown", err
	}
	count = 0
	for rows.Next() {
		var name, kind string
		if err := rows.Scan(&name, &kind); err != nil {
			rows.Close()
			return "unknown", err
		}
		compatible = compatible && name == "PRIMARY" && kind == "PRIMARY KEY"
		count++
		if count > 1 {
			break
		}
	}
	err = rows.Err()
	if closeErr := rows.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "unknown", err
	}
	if count != 1 || !compatible {
		return "incompatible", nil
	}
	// information_schema.TRIGGERS hides rows without TRIGGER privilege. A zero
	// count alone cannot prove absence. Roles not represented by a directly
	// visible grant are deliberately unsupported rather than guessed safe.
	var principal string
	if err := db.QueryRowContext(ctx, `SELECT CURRENT_USER()`).Scan(&principal); err != nil {
		return "unknown", err
	}
	separator := strings.LastIndex(principal, "@")
	if separator < 1 || separator == len(principal)-1 {
		return "unknown", errors.New("trigger_visibility_unverified")
	}
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }
	grantee := quote(principal[:separator]) + "@" + quote(principal[separator+1:])
	var visibility bool
	if err := db.QueryRowContext(ctx, triggerVisibilitySQL, grantee, grantee, grantee, tableName).Scan(&visibility); err != nil {
		return "unknown", err
	}
	if !visibility {
		return "unknown", errors.New("trigger_visibility_unverified")
	}
	var triggers int
	if err := db.QueryRowContext(ctx, triggersSQL, tableName).Scan(&triggers); err != nil {
		return "unknown", err
	}
	if triggers != 0 {
		return "incompatible", nil
	}
	return "compatible", nil
}

func failure(r report, label string, err error) (report, int) {
	r.Status, r.ErrorCode = "refused", label
	r.DBErrorClass = dbErrorClass(err)
	var number *mysql.MySQLError
	if errors.As(err, &number) {
		r.MySQLNumber = number.Number
	}
	return r, 1
}

// Report only fixed type classes; error text and network addresses can contain
// credentials or private DSN values and must never enter diagnostic output.
func dbErrorClass(err error) string {
	if err == nil {
		return ""
	}
	var dns *net.DNSError
	var certificate *tls.CertificateVerificationError
	var authority x509.UnknownAuthorityError
	var invalid x509.CertificateInvalidError
	var mysqlError *mysql.MySQLError
	var network net.Error
	switch {
	case errors.As(err, &dns):
		return "dns"
	case errors.As(err, &certificate), errors.As(err, &authority), errors.As(err, &invalid):
		return "tls_certificate"
	case errors.Is(err, context.DeadlineExceeded):
		return "context_deadline"
	case errors.Is(err, context.Canceled):
		return "context_cancelled"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "connection_refused"
	case errors.Is(err, syscall.ENETUNREACH), errors.Is(err, syscall.EHOSTUNREACH):
		return "network_unreachable"
	case errors.As(err, &mysqlError):
		return "mysql_server"
	case errors.As(err, &network) && network.Timeout():
		return "network_timeout"
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "connection_closed"
	case os.IsNotExist(err):
		return "local_dependency_missing"
	default:
		return "unclassified"
	}
}

func operate(ctx context.Context, db schemaDB, r report, apply bool) (report, int) {
	state, err := inspect(ctx, db)
	r.SchemaState = state
	if err != nil {
		return failure(r, "schema_inspection_failed", err)
	}
	if state == "compatible" {
		r.Status = "compatible_no_change"
		return r, 0
	}
	if state != "missing" {
		return failure(r, "existing_schema_incompatible", nil)
	}
	if !apply {
		r.Status = "missing_no_change"
		return r, 2
	}
	r.DDLAttempted = true
	_, err = db.ExecContext(ctx, createSQL)
	if err != nil {
		// DDL is not transactional; an interrupted acknowledgement does not
		// prove CREATE failed. Do not retry or promise rollback.
		r.DDLAckUnknown = true
		checkCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if observed, checkErr := inspect(checkCtx, db); checkErr == nil {
			r.SchemaState = observed
		} else {
			r.SchemaState = "unknown"
		}
		return failure(r, "apply_result_unknown_recheck_only", err)
	}
	r.SchemaState, err = inspect(ctx, db)
	if err != nil {
		return failure(r, "post_apply_inspection_failed_recheck_only", err)
	}
	if r.SchemaState != "compatible" {
		return failure(r, "post_apply_schema_incompatible", nil)
	}
	r.Status = "compatible_after_apply"
	return r, 0
}

func run(args []string, lookup func(string) (string, bool), output io.Writer) int {
	r := report{Format: "ls26-operation-schema-v1", Mode: "check", Table: tableName, SchemaState: "unknown"}
	emit := func(r report, code int) int { _ = json.NewEncoder(output).Encode(r); return code }
	flags := flag.NewFlagSet("ls26-operation-schema", flag.ContinueOnError)
	flags.SetOutput(io.Discard) // flag errors can contain untrusted argv values.
	apply := flags.String("apply", "", "Only the fixed operation table name is accepted")
	expect := flags.String("expect-target-sha256", "", "Actual server/database/authenticated-account hash from a prior check")
	if flags.Parse(args) != nil || flags.NArg() != 0 || (*apply != "" && *apply != tableName) || (*apply == "" && *expect != "") {
		return emit(failure(r, "invalid_fixed_arguments", nil))
	}
	if *apply != "" {
		r.Mode = "apply"
	}
	if *apply != "" && !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(*expect) {
		return emit(failure(r, "target_hash_confirmation_required", nil))
	}
	cfg, source, err := configuredDSN(lookup)
	r.DSNSource = source
	if err != nil {
		return emit(failure(r, err.Error(), nil)) // configuredDSN emits fixed labels only.
	}
	switch cfg.Net {
	case "tcp", "tcp4", "tcp6":
		r.DSNTransport = "tcp"
		host, _, splitErr := net.SplitHostPort(cfg.Addr)
		ip := net.ParseIP(host)
		switch {
		case splitErr != nil:
			r.AddressClass = "invalid_tcp_address"
		case ip == nil:
			r.AddressClass = "dns_name"
		case ip.IsLoopback():
			r.AddressClass = "loopback"
		case ip.IsPrivate():
			r.AddressClass = "private_ip"
		default:
			r.AddressClass = "other_ip"
		}
	case "unix":
		r.DSNTransport, r.AddressClass = "unix", "unix_socket"
	default:
		r.DSNTransport, r.AddressClass = "unsupported", "unknown"
	}
	db, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		return emit(failure(r, "existing_mysql_open_failed", nil))
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(0)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	// Pin the authenticated connection: target proof and CREATE must not be
	// routed to different servers or principals by a reconnect/load balancer.
	// sql.Conn.ExecContext does not use sql.DB's automatic ErrBadConn retry.
	conn, err := db.Conn(ctx)
	if err != nil {
		return emit(failure(r, "existing_mysql_connect_failed", err))
	}
	defer conn.Close()
	r.TargetSHA256, err = inspectTarget(ctx, conn, cfg.DBName)
	if err != nil {
		return emit(failure(r, "actual_target_verification_failed", err))
	}
	if *apply != "" && *expect != r.TargetSHA256 {
		return emit(failure(r, "target_hash_mismatch", nil))
	}
	return emit(operate(ctx, conn, r, *apply != ""))
}

func main() {
	if code := run(os.Args[1:], os.LookupEnv, os.Stdout); code != 0 {
		os.Exit(code)
	}
}
