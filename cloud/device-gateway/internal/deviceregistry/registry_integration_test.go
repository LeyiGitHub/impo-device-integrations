package deviceregistry

import (
	"database/sql"
	"errors"
	"os"
	"testing"
)

// Temporary tables are scoped to the sole SQL connection and shadow permanent
// names. No production/device rows are read or written by this opt-in test.
func TestMySQLProductSupportInheritance(t *testing.T) {
	dsn := os.Getenv("DEVICE_GATEWAY_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("DEVICE_GATEWAY_TEST_MYSQL_DSN is not configured")
	}
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatal("open fixture SQL connection")
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	for _, query := range []string{
		`CREATE TEMPORARY TABLE product_definition (tenant_id VARCHAR(64), product_id VARCHAR(64), play_mode VARCHAR(64), deleted_at DATETIME NULL)`,
		`CREATE TEMPORARY TABLE device (tenant_id VARCHAR(64), product_id VARCHAR(64), device_id VARCHAR(64), secret JSON, deleted_at DATETIME NULL)`,
		`INSERT INTO product_definition VALUES ('tenant-a','support','customer_service',NULL),('tenant-a','ordinary','companion',NULL),('tenant-b','other-tenant','customer_service',NULL),('tenant-a','deleted','customer_service',NOW())`,
		`INSERT INTO device VALUES ('tenant-a','support','existing','["fixture-secret"]',NULL),('tenant-a','ordinary','ordinary','["fixture-secret"]',NULL),('tenant-a','missing','orphan','["fixture-secret"]',NULL),('tenant-a','other-tenant','cross-tenant','["fixture-secret"]',NULL),('tenant-a','deleted','deleted-product','["fixture-secret"]',NULL),('tenant-a','support','deleted-device','["fixture-secret"]',NOW())`,
	} {
		if _, err := db.ExecContext(t.Context(), query); err != nil {
			t.Fatalf("prepare temporary fixture: %v", err)
		}
	}
	registry := &MySQL{db: db}
	for _, tc := range []struct {
		device           string
		support, missing bool
	}{
		{"existing", true, false}, {"ordinary", false, false},
		{"orphan", false, true}, {"cross-tenant", false, true},
		{"deleted-product", false, true}, {"deleted-device", false, true},
	} {
		t.Run(tc.device, func(t *testing.T) {
			binding, err := registry.Resolve(t.Context(), tc.device)
			if tc.missing {
				if !errors.Is(err, ErrNotFound) {
					t.Fatalf("wanted unregistered binding, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if binding.SupportRequired != tc.support || binding.TenantID != "tenant-a" || binding.DeviceID != tc.device {
				t.Fatal("incorrect trusted binding")
			}
		})
	}
	if _, err := db.ExecContext(t.Context(), `INSERT INTO device VALUES ('tenant-a','support','added-later','["fixture-secret"]',NULL)`); err != nil {
		t.Fatal(err)
	}
	binding, err := registry.Resolve(t.Context(), "added-later")
	if err != nil || !binding.SupportRequired || binding.ProductID != "support" {
		t.Fatalf("new device did not inherit product: %v", err)
	}
}
