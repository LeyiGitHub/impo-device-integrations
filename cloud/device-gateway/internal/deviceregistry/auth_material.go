package deviceregistry

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"

	"device-gateway/internal/config"
)

// authMaterial is deployment-owned, never supplied by a device or SaaS user.
// Ref is an opaque key, not a filename or network URL to dereference.
type authMaterial struct {
	TenantID string   `json:"tenant_id"`
	DeviceID string   `json:"device_id"`
	KeyID    string   `json:"key_id"`
	Ref      string   `json:"auth_material_ref"`
	Secrets  []string `json:"secrets"`
}

var errAuthMaterial = errors.New("device authentication material unavailable")

func readAuthMaterials(path string) ([]authMaterial, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, errAuthMaterial
	}
	defer f.Close()
	info, err := f.Stat()
	// Permit group-readable secret volumes; reject globally accessible material.
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0007 != 0 || info.Size() > 1<<20 {
		return nil, errAuthMaterial
	}
	decoder := json.NewDecoder(io.LimitReader(f, (1<<20)+1))
	decoder.DisallowUnknownFields()
	var entries []authMaterial
	if decoder.Decode(&entries) != nil {
		return nil, errAuthMaterial
	}
	var trailing any
	if decoder.Decode(&trailing) != io.EOF {
		return nil, errAuthMaterial
	}
	seen := map[[4]string]bool{}
	for _, entry := range entries {
		key := [4]string{entry.TenantID, entry.DeviceID, entry.KeyID, entry.Ref}
		for _, value := range key {
			if strings.TrimSpace(value) == "" || value != strings.TrimSpace(value) {
				return nil, errAuthMaterial
			}
		}
		if seen[key] || len(entry.Secrets) == 0 {
			return nil, errAuthMaterial
		}
		seen[key] = true
		for _, secret := range entry.Secrets {
			if strings.TrimSpace(secret) == "" || secret != strings.TrimSpace(secret) {
				return nil, errAuthMaterial
			}
		}
	}
	return entries, nil
}

func (r *MySQL) resolveReferenced(ctx context.Context, deviceID string) (config.Binding, error) {
	var binding config.Binding
	var keyID, ref string
	// Membership comes from the current device row, and must match the auth
	// projection. An old projection cannot move a device across products/tenants.
	err := r.db.QueryRowContext(ctx, `
SELECT d.tenant_id, d.product_id, d.device_id, a.key_id, a.auth_material_ref,
       COALESCE(p.play_mode = 'customer_service', FALSE)
FROM device d
JOIN product_definition p ON p.tenant_id=d.tenant_id AND p.product_id=d.product_id
JOIN device_auth_snapshot a ON a.device_id=d.device_id AND a.tenant_id=d.tenant_id AND a.product_id=d.product_id
JOIN device_credential c ON c.device_id=d.device_id AND c.key_id=a.key_id
WHERE d.device_id=? AND d.deleted_at IS NULL AND p.deleted_at IS NULL
 AND a.device_status='active' AND c.status='active' AND c.deleted_at IS NULL
 AND c.credential_type='secret'
LIMIT 1`, deviceID).Scan(&binding.TenantID, &binding.ProductID, &binding.DeviceID, &keyID, &ref, &binding.SupportRequired)
	if errors.Is(err, sql.ErrNoRows) {
		return config.Binding{}, ErrNotFound
	}
	if err != nil {
		return config.Binding{}, errors.New("device credential registry unavailable")
	}
	entries, err := readAuthMaterials(r.authMaterialFile)
	if err != nil {
		return config.Binding{}, err
	}
	for _, entry := range entries {
		if entry.TenantID == binding.TenantID && entry.DeviceID == binding.DeviceID && entry.KeyID == keyID && entry.Ref == ref {
			binding.RobotDeviceID = deviceID
			binding.Secrets = append([]string(nil), entry.Secrets...)
			return binding, nil
		}
	}
	return config.Binding{}, ErrNotFound
}
