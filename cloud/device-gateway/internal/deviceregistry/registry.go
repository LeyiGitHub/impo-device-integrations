// Package deviceregistry resolves robot identities from the platform database.
package deviceregistry

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"device-gateway/internal/config"

	_ "github.com/go-sql-driver/mysql"
)

// Registry is the trusted source for a robot's canonical platform binding.
type Registry interface {
	Resolve(context.Context, string) (config.Binding, error)
	Ready(context.Context) error
	Close() error
}

var ErrNotFound = errors.New("device not found")

// MySQL resolves the firmware's device ID against the platform `device` table.
type MySQL struct {
	db               *sql.DB
	authMaterialFile string
}

func Open(dsn string) (*MySQL, error) {
	return OpenWithAuthMaterial(dsn, "")
}

func OpenWithAuthMaterial(dsn, materialFile string) (*MySQL, error) {
	if materialFile != "" {
		if _, err := readAuthMaterials(materialFile); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(dsn) == "" {
		return nil, errors.New("device registry MySQL DSN is required")
	}
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		return nil, fmt.Errorf("open device registry: %w", err)
	}
	db.SetMaxOpenConns(10)
	db.SetMaxIdleConns(5)
	db.SetConnMaxLifetime(30 * time.Minute)
	db.SetConnMaxIdleTime(5 * time.Minute)
	return &MySQL{db: db, authMaterialFile: materialFile}, nil
}

func (r *MySQL) Resolve(ctx context.Context, robotDeviceID string) (config.Binding, error) {
	robotDeviceID = strings.TrimSpace(robotDeviceID)
	if robotDeviceID == "" {
		return config.Binding{}, ErrNotFound
	}
	if IsPartnerDevice(robotDeviceID) {
		// Management enrollment creates the trusted identity in Platform. Device
		// credentials remain a separate provisioning step; never use dev bypass.
		var binding config.Binding
		err := r.db.QueryRowContext(ctx, `SELECT a.tenant_id,a.product_id,a.internal_device_id,
COALESCE(p.play_mode='customer_service',FALSE)
FROM databerrypi_service_authorization a JOIN product_definition p
ON p.tenant_id=a.tenant_id AND p.product_id=a.product_id
WHERE a.internal_device_id=? AND p.deleted_at IS NULL LIMIT 1`, robotDeviceID).Scan(&binding.TenantID, &binding.ProductID, &binding.DeviceID, &binding.SupportRequired)
		if errors.Is(err, sql.ErrNoRows) {
			return config.Binding{}, ErrNotFound
		}
		if err != nil {
			return config.Binding{}, ErrServiceUnauthorized
		}
		binding.RobotDeviceID = robotDeviceID
		return binding, nil
	}
	if r.authMaterialFile != "" {
		return r.resolveReferenced(ctx, robotDeviceID)
	}
	var binding config.Binding
	var rawSecrets sql.NullString
	err := r.db.QueryRowContext(ctx, `
SELECT d.tenant_id, d.product_id, d.device_id, d.secret,
       COALESCE(p.play_mode = 'customer_service', FALSE)
FROM device d
JOIN product_definition p ON p.tenant_id = d.tenant_id AND p.product_id = d.product_id
WHERE d.device_id = ? AND d.deleted_at IS NULL AND p.deleted_at IS NULL
LIMIT 1`, robotDeviceID).Scan(&binding.TenantID, &binding.ProductID, &binding.DeviceID, &rawSecrets, &binding.SupportRequired)
	if errors.Is(err, sql.ErrNoRows) {
		return config.Binding{}, ErrNotFound
	}
	if err != nil {
		return config.Binding{}, fmt.Errorf("resolve device binding: %w", err)
	}
	binding.Secrets, err = decodeSecrets(rawSecrets)
	if err != nil {
		return config.Binding{}, fmt.Errorf("resolve device binding: invalid secret data for device %q: %w", robotDeviceID, err)
	}
	binding.RobotDeviceID = robotDeviceID
	return binding, nil
}

func decodeSecrets(raw sql.NullString) ([]string, error) {
	if !raw.Valid || strings.TrimSpace(raw.String) == "" || strings.TrimSpace(raw.String) == "null" {
		return nil, nil
	}
	var values []string
	if err := json.Unmarshal([]byte(raw.String), &values); err != nil {
		return nil, errors.New("expected a JSON string array")
	}
	secrets := make([]string, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		secret := strings.TrimSpace(value)
		if secret == "" {
			return nil, errors.New("secret array contains an empty value")
		}
		if _, exists := seen[secret]; exists {
			continue
		}
		seen[secret] = struct{}{}
		secrets = append(secrets, secret)
	}
	if len(secrets) == 0 {
		return nil, errors.New("secret array must contain at least one value")
	}
	return secrets, nil
}

func (r *MySQL) Ready(ctx context.Context) error { return r.db.PingContext(ctx) }

func (r *MySQL) Close() error {
	if r == nil || r.db == nil {
		return nil
	}
	return r.db.Close()
}

// Static is reserved for focused tests and callers that explicitly inject a
// fixed binding. Production construction always uses MySQL.
type Static struct{ Binding config.Binding }

func (r Static) Resolve(_ context.Context, robotDeviceID string) (config.Binding, error) {
	if strings.TrimSpace(robotDeviceID) == "" || robotDeviceID != r.Binding.RobotDeviceID {
		return config.Binding{}, ErrNotFound
	}
	return r.Binding, nil
}

func (Static) Ready(context.Context) error { return nil }
func (Static) Close() error                { return nil }
