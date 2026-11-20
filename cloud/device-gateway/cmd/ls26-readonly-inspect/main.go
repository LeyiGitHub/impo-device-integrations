// ls26-readonly-inspect performs a fixed, single-device ownership inspection.
// It exposes no API, accepts no SQL and never reads device credentials.
package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	mysql "github.com/go-sql-driver/mysql"
)

const targetDevice = "f17c0a1a033ed4ad"

// Evidence: Platform V1__init_platform_schema.sql, tables device and
// product_definition. No secret/config/credential columns are selected.
const deviceSQL = `SELECT d.device_id,d.tenant_id,d.product_id,d.lifecycle_status,d.bind_status,
COALESCE(d.external_consumer_user_ref,''),COALESCE(p.play_mode,''),
(p.product_id IS NOT NULL AND p.deleted_at IS NULL)
FROM device d LEFT JOIN product_definition p ON p.tenant_id=d.tenant_id AND p.product_id=d.product_id
WHERE d.device_id=? AND d.deleted_at IS NULL LIMIT 17`

// Evidence: Consumer migrations/0001_consumer_identity.sql and
// internal/httpapi/device_bindings.go. Inactive/deleted account rows are kept
// visible as disqualifying evidence, never substituted for an active owner.
const consumerSQL = `SELECT b.user_id,b.bind_status,b.source,
COALESCE(DATE_FORMAT(b.updated_at,'%Y-%m-%dT%H:%i:%s.%f'),''),
COALESCE(u.status,''),(u.user_id IS NOT NULL AND u.deleted_at IS NULL)
FROM consumer_user_device_binding b LEFT JOIN consumer_user u ON u.user_id=b.user_id
WHERE b.device_id=? AND b.bind_status='bound' AND b.deleted_at IS NULL
ORDER BY b.id LIMIT 17`

// Optional corroboration only. Platform V9__itoy_device_studio.sql defines
// this exact owner field. It is not Consumer ownership or a grant decision.
const studioSQL = `SELECT user_id,bind_status,source
FROM itoy_user_device_binding WHERE device_id=? LIMIT 17`

// Fixed metadata-only allowlist in the current DSN database. Names are source
// schema evidence, not row data; credentials and other columns are excluded.
const schemaTablesSQL = `SELECT TABLE_NAME FROM information_schema.TABLES
WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME IN (?,?,?,?,?)
ORDER BY TABLE_NAME LIMIT 6`

const schemaColumnsSQL = `SELECT TABLE_NAME,COLUMN_NAME FROM information_schema.COLUMNS
WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME IN (?,?,?,?,?)
AND COLUMN_NAME IN ('id','device_id','tenant_id','product_id','lifecycle_status',
'bind_status','external_consumer_user_ref','play_mode','deleted_at','user_id',
'source','updated_at','status')
ORDER BY TABLE_NAME,ORDINAL_POSITION LIMIT 66`

var schemaRequired = map[string][]string{
	"device":                       {"device_id", "tenant_id", "product_id", "lifecycle_status", "bind_status", "external_consumer_user_ref", "deleted_at"},
	"product_definition":           {"product_id", "tenant_id", "play_mode", "deleted_at"},
	"consumer_user_device_binding": {"id", "user_id", "device_id", "bind_status", "source", "updated_at", "deleted_at"},
	"consumer_user":                {"user_id", "status", "deleted_at"},
	"itoy_user_device_binding":     {"user_id", "device_id", "bind_status", "source"},
}

func schemaTableArgs() []any {
	return []any{"device", "product_definition", "consumer_user_device_binding", "consumer_user", "itoy_user_device_binding"}
}

type deviceRow struct {
	DeviceID             string `json:"device_id"`
	TenantID             string `json:"tenant_id"`
	ProductID            string `json:"product_id"`
	LifecycleStatus      string `json:"lifecycle_status"`
	BindStatus           string `json:"bind_status"`
	UnverifiedAccountRef string `json:"unverified_external_consumer_user_ref"`
	PlayMode             string `json:"play_mode"`
	ProductActive        bool   `json:"product_active"`
}

type consumerRow struct {
	UserID          string `json:"user_id"`
	BindStatus      string `json:"bind_status"`
	Source          string `json:"source"`
	UpdatedAtRaw    string `json:"updated_at_raw_database_wall_time"`
	UserStatus      string `json:"user_status"`
	UserNotDeleted  bool   `json:"user_exists_and_not_deleted"`
	QualifyingOwner bool   `json:"qualifying_active_consumer_owner"`
}

type studioRow struct {
	UserID     string `json:"user_id"`
	BindStatus string `json:"bind_status"`
	Source     string `json:"source"`
}

type report struct {
	Format                  string        `json:"format"`
	QueriedAt               string        `json:"queried_at"`
	Environment             string        `json:"environment"`
	TargetDevice            string        `json:"target_device"`
	ReadOnlyTransaction     bool          `json:"read_only_transaction"`
	CredentialsPersisted    bool          `json:"credentials_persisted"`
	DeviceRows              []deviceRow   `json:"device_rows"`
	ConsumerBindings        []consumerRow `json:"consumer_bound_rows"`
	ConsumerQueryCompleted  bool          `json:"consumer_binding_query_completed"`
	QualifyingConsumerCount int           `json:"qualifying_active_consumer_owner_count"`
	StudioQueried           bool          `json:"platform_studio_queried"`
	StudioBindings          []studioRow   `json:"platform_studio_rows,omitempty"`
	StudioQueryCompleted    bool          `json:"platform_studio_query_completed"`
	Errors                  []string      `json:"errors"`
	GrantIssued             bool          `json:"grant_issued"`
}

type queryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

type schemaTable struct {
	Present                bool     `json:"present"`
	Columns                []string `json:"allowed_columns_present"`
	MissingRequiredColumns []string `json:"missing_required_columns"`
}

type schemaReport struct {
	Format               string                 `json:"format"`
	QueriedAt            string                 `json:"queried_at"`
	Environment          string                 `json:"environment"`
	CurrentDatabaseOnly  bool                   `json:"current_database_only"`
	ReadOnlyTransaction  bool                   `json:"read_only_transaction"`
	TablesQueryCompleted bool                   `json:"tables_query_completed"`
	ColumnsQueryComplete bool                   `json:"columns_query_completed"`
	Tables               map[string]schemaTable `json:"tables"`
	Errors               []string               `json:"errors"`
}

func inspectSchema(ctx context.Context, tx queryer) schemaReport {
	r := schemaReport{Format: "ls26-fixed-schema-inspect-v1", QueriedAt: time.Now().UTC().Format(time.RFC3339Nano), Environment: "test", CurrentDatabaseOnly: true, ReadOnlyTransaction: true, Tables: map[string]schemaTable{}, Errors: []string{}}
	for table := range schemaRequired {
		r.Tables[table] = schemaTable{Columns: []string{}, MissingRequiredColumns: []string{}}
	}
	rows, err := tx.QueryContext(ctx, schemaTablesSQL, schemaTableArgs()...)
	if err != nil {
		r.Errors = append(r.Errors, queryFailure("schema_tables_select_failed", err))
	} else {
		complete, count := true, 0
		for rows.Next() {
			var table string
			if rows.Scan(&table) != nil {
				r.Errors = append(r.Errors, "schema_tables_scan_failed")
				complete = false
				break
			}
			entry, ok := r.Tables[table]
			if !ok || count >= 5 {
				r.Errors = append(r.Errors, "schema_tables_unexpected_metadata")
				complete = false
				break
			}
			entry.Present = true
			r.Tables[table] = entry
			count++
		}
		if rows.Err() != nil {
			r.Errors = append(r.Errors, "schema_tables_iteration_failed")
			complete = false
		}
		rows.Close()
		r.TablesQueryCompleted = complete
	}
	rows, err = tx.QueryContext(ctx, schemaColumnsSQL, schemaTableArgs()...)
	if err != nil {
		r.Errors = append(r.Errors, queryFailure("schema_columns_select_failed", err))
	} else {
		complete, count := true, 0
		for rows.Next() {
			var table, column string
			if rows.Scan(&table, &column) != nil {
				r.Errors = append(r.Errors, "schema_columns_scan_failed")
				complete = false
				break
			}
			entry, ok := r.Tables[table]
			if !ok || count >= 65 {
				r.Errors = append(r.Errors, "schema_columns_unexpected_metadata")
				complete = false
				break
			}
			entry.Columns = append(entry.Columns, column)
			r.Tables[table] = entry
			count++
		}
		if rows.Err() != nil {
			r.Errors = append(r.Errors, "schema_columns_iteration_failed")
			complete = false
		}
		rows.Close()
		r.ColumnsQueryComplete = complete
	}
	if r.TablesQueryCompleted && r.ColumnsQueryComplete {
		for table, required := range schemaRequired {
			entry := r.Tables[table]
			present := map[string]bool{}
			for _, column := range entry.Columns {
				present[column] = true
			}
			for _, column := range required {
				if !present[column] {
					entry.MissingRequiredColumns = append(entry.MissingRequiredColumns, column)
				}
			}
			r.Tables[table] = entry
		}
	}
	return r
}

func hash(value string) string {
	if value == "" {
		return ""
	}
	h := sha256.Sum256([]byte(value))
	return hex.EncodeToString(h[:])
}

func queryFailure(label string, err error) string {
	var number *mysql.MySQLError
	if errors.As(err, &number) {
		return fmt.Sprintf("%s_mysql_%d", label, number.Number)
	}
	return label + "_driver_error"
}

func inspect(ctx context.Context, tx queryer, includeStudio bool) report {
	r := report{Format: "ls26-fixed-readonly-inspect-v1", QueriedAt: time.Now().UTC().Format(time.RFC3339Nano), Environment: "test", TargetDevice: targetDevice, ReadOnlyTransaction: true,
		DeviceRows: []deviceRow{}, ConsumerBindings: []consumerRow{}, Errors: []string{}}
	rows, err := tx.QueryContext(ctx, deviceSQL, targetDevice)
	if err != nil {
		r.Errors = append(r.Errors, queryFailure("device_product_select_failed", err))
		return r
	}
	for rows.Next() {
		var d deviceRow
		if rows.Scan(&d.DeviceID, &d.TenantID, &d.ProductID, &d.LifecycleStatus, &d.BindStatus, &d.UnverifiedAccountRef, &d.PlayMode, &d.ProductActive) != nil {
			r.Errors = append(r.Errors, "device_product_scan_failed")
			break
		}
		r.DeviceRows = append(r.DeviceRows, d)
	}
	if rows.Err() != nil {
		r.Errors = append(r.Errors, "device_product_iteration_failed")
	}
	rows.Close()
	if len(r.Errors) != 0 || len(r.DeviceRows) != 1 || !r.DeviceRows[0].ProductActive {
		r.Errors = append(r.Errors, "canonical_device_product_not_unique_active")
		return r
	}
	rows, err = tx.QueryContext(ctx, consumerSQL, targetDevice)
	if err != nil {
		r.Errors = append(r.Errors, queryFailure("consumer_binding_select_failed", err))
	} else {
		complete := true
		for rows.Next() {
			var b consumerRow
			if rows.Scan(&b.UserID, &b.BindStatus, &b.Source, &b.UpdatedAtRaw, &b.UserStatus, &b.UserNotDeleted) != nil {
				r.Errors = append(r.Errors, "consumer_binding_scan_failed")
				complete = false
				break
			}
			b.QualifyingOwner = b.UserID != "" && b.BindStatus == "bound" && b.UserStatus == "active" && b.UserNotDeleted
			if b.QualifyingOwner {
				r.QualifyingConsumerCount++
			}
			r.ConsumerBindings = append(r.ConsumerBindings, b)
		}
		if rows.Err() != nil {
			r.Errors = append(r.Errors, "consumer_binding_iteration_failed")
			complete = false
		}
		rows.Close()
		if len(r.ConsumerBindings) >= 17 {
			r.Errors = append(r.Errors, "consumer_binding_limit_reached_not_authoritative")
			complete = false
		}
		r.ConsumerQueryCompleted = complete
	}
	if includeStudio {
		r.StudioQueried = true
		rows, err = tx.QueryContext(ctx, studioSQL, targetDevice)
		if err != nil {
			r.Errors = append(r.Errors, queryFailure("platform_studio_select_failed", err))
			return r
		}
		complete := true
		for rows.Next() {
			var b studioRow
			if rows.Scan(&b.UserID, &b.BindStatus, &b.Source) != nil {
				r.Errors = append(r.Errors, "platform_studio_scan_failed")
				complete = false
				break
			}
			r.StudioBindings = append(r.StudioBindings, b)
		}
		if rows.Err() != nil {
			r.Errors = append(r.Errors, "platform_studio_iteration_failed")
			complete = false
		}
		rows.Close()
		r.StudioQueryCompleted = complete
		if len(r.StudioBindings) >= 17 {
			r.Errors = append(r.Errors, "platform_studio_limit_reached_not_authoritative")
			r.StudioQueryCompleted = false
		}
	}
	return r
}

func configuredDSN() (string, error) {
	// Only reuse existing Gateway environment credentials, never argv or files.
	raw := os.Getenv("DEVICE_GATEWAY_MYSQL_DSN")
	if raw == "" {
		raw = os.Getenv("AGENT_MYSQL_DSN")
	}
	cfg, err := mysql.ParseDSN(raw)
	if raw == "" || err != nil || cfg.DBName == "" {
		return "", errors.New("existing_mysql_dsn_unavailable")
	}
	cfg.Timeout, cfg.ReadTimeout, cfg.WriteTimeout = 3*time.Second, 5*time.Second, 3*time.Second
	cfg.MultiStatements, cfg.InterpolateParams, cfg.AllowAllFiles = false, false, false
	return cfg.FormatDSN(), nil
}

func save(path string, r any) error {
	if !filepath.IsAbs(path) || filepath.Dir(path) != "/tmp" || !strings.HasPrefix(filepath.Base(path), "ls26-readonly-inspect-") || !strings.HasSuffix(path, ".json") {
		return errors.New("private_output_must_be_new_fixed_prefix_tmp_json")
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return errors.New("private_output_create_failed")
	}
	defer f.Close()
	e := json.NewEncoder(f)
	e.SetIndent("", "  ")
	if e.Encode(r) != nil || f.Sync() != nil {
		return errors.New("private_output_write_failed")
	}
	return nil
}

func run() error {
	output := flag.String("private-output", "", "New 0600 /tmp/ls26-readonly-inspect-*.json evidence file")
	studio := flag.Bool("include-platform-studio", false, "Also inspect only this target's source-verified Platform studio owner field")
	schemaOnly := flag.Bool("schema-only", false, "Inspect only current-database fixed table/column metadata, without ownership row reads")
	flag.Parse()
	if flag.NArg() != 0 || os.Getenv("DEVICE_GATEWAY_ENV") != "test" || *output == "" || (*studio && *schemaOnly) {
		return errors.New("test_environment_and_private_output_required_no_positional_arguments")
	}
	dsn, err := configuredDSN()
	if err != nil {
		return err
	}
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		return errors.New("existing_mysql_open_failed")
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(0)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return errors.New("read_only_transaction_begin_failed")
	}
	defer tx.Rollback()
	if *schemaOnly {
		r := inspectSchema(ctx, tx)
		if tx.Rollback() != nil {
			r.Errors = append(r.Errors, "read_only_transaction_close_unconfirmed")
		}
		if err := save(*output, r); err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]any{"status": "read_only_schema_inspection_saved", "tables_query_completed": r.TablesQueryCompleted, "columns_query_completed": r.ColumnsQueryComplete, "tables": r.Tables, "errors": r.Errors, "grant_issued": false, "device_commands_sent": false})
	}
	r := inspect(ctx, tx, *studio)
	if tx.Rollback() != nil {
		r.Errors = append(r.Errors, "read_only_transaction_close_unconfirmed")
	}
	if err := save(*output, r); err != nil {
		return err
	}
	hashes := []string{}
	for _, b := range r.ConsumerBindings {
		hashes = append(hashes, hash(b.UserID))
	}
	studioHashes := []string{}
	for _, b := range r.StudioBindings {
		studioHashes = append(studioHashes, hash(b.UserID))
	}
	// Raw account IDs, DSNs and database error messages never reach stdout.
	return json.NewEncoder(os.Stdout).Encode(map[string]any{"status": "read_only_inspection_saved", "device_rows": len(r.DeviceRows),
		"consumer_binding_query_completed": r.ConsumerQueryCompleted, "consumer_bound_rows": len(r.ConsumerBindings), "qualifying_active_consumer_owner_count": r.QualifyingConsumerCount,
		"consumer_user_sha256": hashes, "platform_studio_queried": r.StudioQueried,
		"platform_studio_query_completed": r.StudioQueryCompleted, "platform_studio_rows": len(r.StudioBindings),
		"platform_studio_user_sha256": studioHashes, "errors": r.Errors, "grant_issued": false, "device_commands_sent": false})
}

func main() {
	if err := run(); err != nil {
		// All run errors are fixed, credential-free labels; do not wrap SQL/DSN errors.
		fmt.Fprintln(os.Stderr, "read_only_inspection_failed:", err)
		os.Exit(1)
	}
}
