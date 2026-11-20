// Fixed test-only readonly diagnosis. Raw credentials are never emitted. The
// explicit production Resolve diagnostic holds its usual values only in RAM.
package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"time"

	"device-gateway/internal/config"
	"device-gateway/internal/deviceregistry"
	mysql "github.com/go-sql-driver/mysql"
)

const target = "f17c0a1a033ed4ad"
const tenant = "tenant-test"
const product = "prod_support_425b98a24c2841f2a4583a27bb96f59a"

// EXPLAIN validates the exact legacy Resolve SQL without executing its SELECT
// or fetching the d.secret value. The query plan itself is not emitted.
const legacyExplain = `EXPLAIN SELECT d.tenant_id,d.product_id,d.device_id,d.secret,
COALESCE(p.play_mode='customer_service',FALSE)
FROM device d JOIN product_definition p ON p.tenant_id=d.tenant_id AND p.product_id=d.product_id
WHERE d.device_id=? AND d.deleted_at IS NULL AND p.deleted_at IS NULL LIMIT 1`
const referencedExplain = `EXPLAIN SELECT d.tenant_id,d.product_id,d.device_id,a.key_id,a.auth_material_ref,
COALESCE(p.play_mode='customer_service',FALSE)
FROM device d JOIN product_definition p ON p.tenant_id=d.tenant_id AND p.product_id=d.product_id
JOIN device_auth_snapshot a ON a.device_id=d.device_id AND a.tenant_id=d.tenant_id AND a.product_id=d.product_id
JOIN device_credential c ON c.device_id=d.device_id AND c.key_id=a.key_id
WHERE d.device_id=? AND d.deleted_at IS NULL AND p.deleted_at IS NULL
AND a.device_status='active' AND c.status='active' AND c.deleted_at IS NULL AND c.credential_type='secret' LIMIT 1`
const identityQuery = `SELECT d.tenant_id,d.product_id,d.device_id,COALESCE(p.play_mode='customer_service',FALSE)
FROM device d JOIN product_definition p ON p.tenant_id=d.tenant_id AND p.product_id=d.product_id
WHERE d.device_id=? AND d.deleted_at IS NULL AND p.deleted_at IS NULL LIMIT 2`

// These expressions are evaluated inside MySQL. Only booleans cross the wire;
// neither the secret value nor its length is selected or included in the report.
// ASCII SQL TRIM is a diagnostic classification, not Go TrimSpace equivalence.
const secretShapeQuery = `SELECT
(d.secret IS NULL OR TRIM(d.secret)='' OR TRIM(d.secret)='null'),
COALESCE(JSON_VALID(d.secret),FALSE),
CASE WHEN JSON_VALID(d.secret) THEN JSON_TYPE(d.secret)='ARRAY' ELSE FALSE END,
CASE WHEN JSON_VALID(d.secret) THEN JSON_TYPE(d.secret)='NULL' ELSE FALSE END,
CASE WHEN JSON_VALID(d.secret) THEN CASE WHEN JSON_TYPE(d.secret)='ARRAY' THEN JSON_LENGTH(d.secret)>0 ELSE FALSE END ELSE FALSE END,
CASE WHEN JSON_VALID(d.secret) THEN CASE WHEN JSON_TYPE(d.secret)='ARRAY' THEN NOT EXISTS (
 SELECT 1 FROM JSON_TABLE(d.secret,'$[*]' COLUMNS(ord FOR ORDINALITY)) elements
 WHERE JSON_TYPE(JSON_EXTRACT(d.secret,CONCAT('$[',elements.ord-1,']')))<>'STRING'
 OR CHAR_LENGTH(TRIM(JSON_UNQUOTE(JSON_EXTRACT(d.secret,CONCAT('$[',elements.ord-1,']')))))=0
) ELSE FALSE END ELSE FALSE END
FROM device d JOIN product_definition p ON p.tenant_id=d.tenant_id AND p.product_id=d.product_id
WHERE d.device_id=? AND d.deleted_at IS NULL AND p.deleted_at IS NULL LIMIT 2`
const metadataQuery = `SELECT TABLE_NAME,COLUMN_NAME FROM information_schema.COLUMNS
WHERE TABLE_SCHEMA=DATABASE() AND
((TABLE_NAME='device' AND COLUMN_NAME IN ('tenant_id','product_id','device_id','secret','deleted_at')) OR
(TABLE_NAME='product_definition' AND COLUMN_NAME IN ('tenant_id','product_id','play_mode','deleted_at')) OR
(TABLE_NAME='device_auth_snapshot' AND COLUMN_NAME IN ('tenant_id','product_id','device_id','key_id','auth_material_ref','device_status')) OR
(TABLE_NAME='device_credential' AND COLUMN_NAME IN ('device_id','key_id','status','deleted_at','credential_type')))
ORDER BY TABLE_NAME,COLUMN_NAME LIMIT 32`

type result struct {
	Success    bool    `json:"success"`
	MySQLError *uint16 `json:"mysql_error_number"`
	Timeout    bool    `json:"timeout"`
}
type report struct {
	Format                     string          `json:"format"`
	ObservedAt                 string          `json:"observed_at"`
	FixedTarget                bool            `json:"fixed_target"`
	Readonly                   bool            `json:"readonly_transaction"`
	DeviceSecretValuesSelected bool            `json:"device_secret_values_selected"`
	AuthMaterialConfigured     bool            `json:"auth_material_configured"`
	RegistryModel              string          `json:"configured_registry_model"`
	Metadata                   result          `json:"metadata"`
	Columns                    map[string]bool `json:"columns_present"`
	RegistryExplain            result          `json:"configured_registry_explain"`
	Identity                   result          `json:"fresh_identity_query"`
	IdentityRows               int             `json:"identity_rows"`
	ExactScope                 bool            `json:"identity_matches_fixed_scope"`
	Support                    bool            `json:"customer_service_product"`
	SecretShape                result          `json:"derived_secret_shape_query"`
	Shape                      *secretShape    `json:"derived_secret_shape,omitempty"`
	ProductionResolve          result          `json:"production_resolve"`
	ProductionErrorClass       string          `json:"production_resolve_error_class"`
	ProductionScopeMatches     bool            `json:"production_resolve_scope_matches"`
	ProductionSecretsPresent   bool            `json:"production_resolve_secrets_present"`
	ConfigProvenance           map[string]bool `json:"configuration_provenance"`
	Failure                    string          `json:"failure,omitempty"`
}

type secretShape struct {
	BlankOrNull          bool `json:"blank_or_null"`
	JSONValid            bool `json:"json_valid"`
	JSONArray            bool `json:"json_array"`
	JSONNull             bool `json:"json_null"`
	NonemptyArray        bool `json:"nonempty_array"`
	ArrayNonemptyStrings bool `json:"array_elements_strings_nonempty_ascii_trim"`
}

func classify(err error) result {
	r := result{Success: err == nil, Timeout: errors.Is(err, context.DeadlineExceeded)}
	var e *mysql.MySQLError
	if errors.As(err, &e) {
		n := e.Number
		r.MySQLError = &n
	}
	return r
}
func inspect(ctx context.Context, db *sql.DB, referenced bool) report {
	r := report{Format: "ls26-fixed-identity-inspect-v3", ObservedAt: time.Now().UTC().Format(time.RFC3339Nano), FixedTarget: true, AuthMaterialConfigured: referenced, RegistryModel: "legacy_inline_secret", Columns: map[string]bool{}}
	if referenced {
		r.RegistryModel = "referenced_auth_material"
	}
	for _, key := range []string{"device.tenant_id", "device.product_id", "device.device_id", "device.secret", "device.deleted_at", "product_definition.tenant_id", "product_definition.product_id", "product_definition.play_mode", "product_definition.deleted_at", "device_auth_snapshot.tenant_id", "device_auth_snapshot.product_id", "device_auth_snapshot.device_id", "device_auth_snapshot.key_id", "device_auth_snapshot.auth_material_ref", "device_auth_snapshot.device_status", "device_credential.device_id", "device_credential.key_id", "device_credential.status", "device_credential.deleted_at", "device_credential.credential_type"} {
		r.Columns[key] = false
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		r.Failure = "readonly_transaction_unavailable"
		r.Metadata = classify(err)
		return r
	}
	defer tx.Rollback()
	r.Readonly = true
	rows, err := tx.QueryContext(ctx, metadataQuery)
	r.Metadata = classify(err)
	if err == nil {
		for rows.Next() {
			var table, column string
			if e := rows.Scan(&table, &column); e != nil {
				r.Metadata = classify(e)
				break
			}
			key := table + "." + column
			if _, ok := r.Columns[key]; !ok {
				r.Metadata.Success = false
				break
			}
			r.Columns[key] = true
		}
		if e := rows.Err(); e != nil {
			r.Metadata = classify(e)
		}
		rows.Close()
	}
	query := legacyExplain
	if referenced {
		query = referencedExplain
	}
	rows, err = tx.QueryContext(ctx, query, target)
	r.RegistryExplain = classify(err)
	if err == nil {
		rows.Close()
	}
	rows, err = tx.QueryContext(ctx, identityQuery, target)
	r.Identity = classify(err)
	if err == nil {
		for rows.Next() {
			var t, p, d string
			var support bool
			if e := rows.Scan(&t, &p, &d, &support); e != nil {
				r.Identity = classify(e)
				break
			}
			r.IdentityRows++
			r.ExactScope = r.IdentityRows == 1 && t == tenant && p == product && d == target
			r.Support = support
		}
		if e := rows.Err(); e != nil {
			r.Identity = classify(e)
		}
		rows.Close()
		if r.IdentityRows != 1 {
			r.ExactScope = false
		}
	}
	rows, err = tx.QueryContext(ctx, secretShapeQuery, target)
	r.SecretShape = classify(err)
	if err == nil {
		count := 0
		var shape secretShape
		for rows.Next() {
			count++
			if e := rows.Scan(&shape.BlankOrNull, &shape.JSONValid, &shape.JSONArray, &shape.JSONNull, &shape.NonemptyArray, &shape.ArrayNonemptyStrings); e != nil {
				r.SecretShape = classify(e)
				break
			}
		}
		if e := rows.Err(); e != nil {
			r.SecretShape = classify(e)
		}
		rows.Close()
		if r.SecretShape.Success && count == 1 {
			r.Shape = &shape
		} else {
			r.SecretShape.Success = false
		}
	}
	return r
}

func resolveErrorClass(err error) string {
	if err == nil {
		return "none"
	}
	var mysqlError *mysql.MySQLError
	if errors.As(err, &mysqlError) {
		return "mysql_error"
	}
	if errors.Is(err, deviceregistry.ErrNotFound) {
		return "not_found"
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return "context_done"
	}
	if strings.Contains(err.Error(), "resolve device binding: invalid secret data for device ") {
		return "legacy_secret_decode_error"
	}
	return "unclassified_registry_error"
}

func productionResolve(cfg config.Config, r *report) {
	r.ConfigProvenance = map[string]bool{
		"explicit_config_path":     os.Getenv("DEVICE_GATEWAY_CONFIG_FILE") != "",
		"explicit_env_path":        os.Getenv("DEVICE_GATEWAY_ENV_FILE") != "",
		"default_config_present":   regularFile(config.DefaultConfigPath),
		"default_env_present":      regularFile(config.DefaultEnvPath),
		"registry_dsn_env_present": os.Getenv("DEVICE_GATEWAY_MYSQL_DSN") != "",
		"agent_dsn_env_present":    os.Getenv("AGENT_MYSQL_DSN") != "",
		"jdbc_url_env_present":     os.Getenv("DB_URL") != "",
	}
	if cwd, err := os.Getwd(); err == nil {
		r.ConfigProvenance["working_directory_is_app"] = cwd == "/app"
	}
	registry, err := deviceregistry.OpenWithAuthMaterial(cfg.DeviceRegistry.MySQLDSN, cfg.DeviceRegistry.AuthMaterialFile)
	if err != nil {
		r.ProductionResolve = classify(err)
		r.ProductionErrorClass = "registry_construction_failed"
		return
	}
	defer registry.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	// Explicitly authorized diagnostic of the original production implementation.
	// Its credential values remain transient process memory only. No value,
	// length, count, digest, raw error or caller-supplied scope is emitted.
	r.DeviceSecretValuesSelected = !deviceregistry.IsPartnerDevice(target)
	b, err := registry.Resolve(ctx, target)
	r.ProductionResolve = classify(err)
	r.ProductionErrorClass = resolveErrorClass(err)
	if err == nil {
		r.ProductionScopeMatches = b.TenantID == tenant && b.ProductID == product && b.DeviceID == target && b.RobotDeviceID == target
		r.ProductionSecretsPresent = len(b.Secrets) > 0
	}
	for i := range b.Secrets {
		b.Secrets[i] = ""
	}
	b = config.Binding{}
	_ = registry.Close()
}

func regularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func main() {
	output := json.NewEncoder(os.Stdout)
	output.SetEscapeHTML(true)
	cfg, err := config.Load()
	if err != nil || cfg.Environment != "test" || strings.TrimSpace(cfg.DeviceRegistry.MySQLDSN) == "" {
		_ = output.Encode(map[string]any{"format": "ls26-fixed-identity-inspect-v3", "failure": "test_registry_configuration_unavailable"})
		return
	}
	db, err := sql.Open("mysql", cfg.DeviceRegistry.MySQLDSN)
	if err != nil {
		_ = output.Encode(map[string]any{"format": "ls26-fixed-identity-inspect-v3", "failure": "registry_driver_unavailable"})
		return
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	r := inspect(ctx, db, cfg.DeviceRegistry.AuthMaterialFile != "")
	productionResolve(cfg, &r)
	_ = output.Encode(r)
}
