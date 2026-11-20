package deviceregistry

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"device-gateway/internal/config"
)

var ErrServiceUnauthorized = errors.New("device service authorization expired or unavailable")

// PartnerAuthorizer is deliberately separate from cached identity resolution.
// A cached binding or a previously signed token cannot extend a seven-day trial.
type PartnerAuthorizer interface {
	ServiceAuthorization(context.Context, config.Binding) (time.Time, error)
}

func IsPartnerDevice(deviceID string) bool { return strings.HasPrefix(deviceID, "dbpi_") }

func (r *MySQL) ServiceAuthorization(ctx context.Context, binding config.Binding) (time.Time, error) {
	if !IsPartnerDevice(binding.DeviceID) {
		return time.Time{}, nil
	}
	var tenant, product string
	var allowed bool
	var expires sql.NullString
	err := r.db.QueryRowContext(ctx, `SELECT tenant_id, product_id, allowed,
DATE_FORMAT(expires_at,'%Y-%m-%dT%H:%i:%s.%fZ')
FROM databerrypi_service_authorization WHERE internal_device_id=? LIMIT 1`, binding.DeviceID).Scan(&tenant, &product, &allowed, &expires)
	if err != nil || !allowed || tenant != binding.TenantID || product != binding.ProductID {
		return time.Time{}, ErrServiceUnauthorized
	}
	if expires.Valid {
		deadline, err := time.Parse(time.RFC3339Nano, expires.String)
		if err != nil || !time.Now().UTC().Before(deadline) {
			return time.Time{}, ErrServiceUnauthorized
		}
		return deadline, nil
	}
	return time.Time{}, nil
}
