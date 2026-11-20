package deviceregistry

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestAuthMaterialRejectsUnsafeAndAmbiguousInput(t *testing.T) {
	for _, body := range []string{
		`[{"tenant_id":"a","device_id":"d","key_id":"k","auth_material_ref":"r","secrets":[]}]`,
		`[{"tenant_id":"a","device_id":"d","key_id":"k","auth_material_ref":"r","secrets":["s"],"extra":"secret"}]`,
		`[] {}`, `[{"secrets":["s"]}]`,
	} {
		path := filepath.Join(t.TempDir(), "material.json")
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := readAuthMaterials(path); !errors.Is(err, errAuthMaterial) {
			t.Fatal("invalid file accepted")
		}
	}
	path := filepath.Join(t.TempDir(), "material.json")
	if err := os.WriteFile(path, []byte(`[]`), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := readAuthMaterials(path); err == nil {
		t.Fatal("world-readable secret accepted")
	}
}

func TestMySQLReferencedCredentials(t *testing.T) {
	dsn := os.Getenv("DEVICE_GATEWAY_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("DEVICE_GATEWAY_TEST_MYSQL_DSN is not configured")
	}
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatal("open isolated test database")
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	// No legacy secret column: this exercises the actual Platform contract.
	for _, q := range []string{
		`CREATE TEMPORARY TABLE device (tenant_id VARCHAR(64), product_id VARCHAR(64), device_id VARCHAR(64), deleted_at DATETIME NULL)`,
		`CREATE TEMPORARY TABLE product_definition (tenant_id VARCHAR(64), product_id VARCHAR(64), play_mode VARCHAR(64), deleted_at DATETIME NULL)`,
		`CREATE TEMPORARY TABLE device_auth_snapshot (tenant_id VARCHAR(64), product_id VARCHAR(64), device_id VARCHAR(64), key_id VARCHAR(64), auth_material_ref VARCHAR(255), device_status VARCHAR(32))`,
		`CREATE TEMPORARY TABLE device_credential (device_id VARCHAR(64), key_id VARCHAR(64), credential_type VARCHAR(32), status VARCHAR(32), deleted_at DATETIME NULL)`,
		`INSERT INTO device VALUES ('a','p','d',NULL)`,
		`INSERT INTO product_definition VALUES ('a','p','customer_service',NULL)`,
		`INSERT INTO device_auth_snapshot VALUES ('a','p','d','k','opaque:r','active')`,
		`INSERT INTO device_credential VALUES ('d','k','secret','active',NULL)`,
	} {
		if _, err := db.ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(t.TempDir(), "material.json")
	entry := authMaterial{TenantID: "a", DeviceID: "d", KeyID: "k", Ref: "opaque:r", Secrets: []string{"test-only-secret"}}
	write := func(entries []authMaterial) {
		t.Helper()
		b, _ := json.Marshal(entries)
		if err := os.WriteFile(path, b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write([]authMaterial{entry})
	registry := &MySQL{db: db, authMaterialFile: path}
	binding, err := registry.Resolve(t.Context(), "d")
	if err != nil || !binding.SupportRequired || binding.ProductID != "p" || len(binding.Secrets) != 1 {
		t.Fatal("reference binding failed")
	}
	for _, tc := range []struct{ name, update, restore string }{
		{"revoked credential", `UPDATE device_credential SET status='revoked'`, `UPDATE device_credential SET status='active'`},
		{"disabled device", `UPDATE device_auth_snapshot SET device_status='disabled'`, `UPDATE device_auth_snapshot SET device_status='active'`},
		{"wrong projection tenant", `UPDATE device_auth_snapshot SET tenant_id='b'`, `UPDATE device_auth_snapshot SET tenant_id='a'`},
		{"stale product", `UPDATE device_auth_snapshot SET product_id='old'`, `UPDATE device_auth_snapshot SET product_id='p'`},
		{"deleted product", `UPDATE product_definition SET deleted_at=NOW()`, `UPDATE product_definition SET deleted_at=NULL`},
		{"rotated key", `UPDATE device_auth_snapshot SET key_id='next'`, `UPDATE device_auth_snapshot SET key_id='k'`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := db.ExecContext(t.Context(), tc.update); err != nil {
				t.Fatal(err)
			}
			if _, err := registry.Resolve(t.Context(), "d"); !errors.Is(err, ErrNotFound) {
				t.Fatal("invalid registration accepted")
			}
			if _, err := db.ExecContext(t.Context(), tc.restore); err != nil {
				t.Fatal(err)
			}
		})
	}
	entry.TenantID = "b"
	write([]authMaterial{entry})
	if _, err := registry.Resolve(t.Context(), "d"); !errors.Is(err, ErrNotFound) {
		t.Fatal("cross-tenant material accepted")
	}
	entry.TenantID = "a"
	entry.Ref = "opaque:wrong"
	write([]authMaterial{entry})
	if _, err := registry.Resolve(t.Context(), "d"); !errors.Is(err, ErrNotFound) {
		t.Fatal("wrong credential reference accepted")
	}
	entry.Ref = "opaque:r"
	entry.Secrets = []string{"rotated-test-secret"}
	write([]authMaterial{entry})
	binding, err = registry.Resolve(t.Context(), "d")
	if err != nil || len(binding.Secrets) != 1 || binding.Secrets[0] != "rotated-test-secret" {
		t.Fatal("rotated material was not reloaded")
	}
	write([]authMaterial{entry, entry})
	if _, err := registry.Resolve(t.Context(), "d"); !errors.Is(err, errAuthMaterial) {
		t.Fatal("ambiguous material accepted")
	}
	write(nil)
	if _, err := registry.Resolve(t.Context(), "d"); !errors.Is(err, ErrNotFound) {
		t.Fatal("removed material cached")
	}
	for _, q := range []string{
		`INSERT INTO device VALUES ('a','p','new-device',NULL)`,
		`INSERT INTO device_auth_snapshot VALUES ('a','p','new-device','new-key','opaque:new','active')`,
		`INSERT INTO device_credential VALUES ('new-device','new-key','secret','active',NULL)`,
	} {
		if _, err := db.ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	entry.DeviceID, entry.KeyID, entry.Ref = "new-device", "new-key", "opaque:new"
	write([]authMaterial{entry})
	binding, err = registry.Resolve(t.Context(), "new-device")
	if err != nil || !binding.SupportRequired || binding.ProductID != "p" {
		t.Fatal("new device did not inherit trusted product mode")
	}
	if _, err := db.ExecContext(t.Context(), `UPDATE product_definition SET play_mode='companion'`); err != nil {
		t.Fatal(err)
	}
	binding, err = registry.Resolve(t.Context(), "new-device")
	if err != nil || binding.SupportRequired {
		t.Fatal("ordinary product acquired support mode")
	}
}
