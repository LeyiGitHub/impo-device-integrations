package config

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
	"strings"
)

// This file is an operator-owned Secret, never partner request data. Physical
// chip IDs remain unchanged; the canonical ID selects the live service grant.
func loadPartnerDeviceBindings(path string) ([]Binding, error) {
	if path == "" {
		return nil, nil
	}
	invalid := errors.New("invalid partner device identity material")
	f, err := os.Open(path)
	if err != nil {
		return nil, invalid
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0007 != 0 || info.Size() > 1<<20 {
		return nil, invalid
	}
	var entries []struct {
		TenantID      string   `json:"tenant_id"`
		ProductID     string   `json:"product_id"`
		DeviceID      string   `json:"device_id"`
		RobotDeviceID string   `json:"robot_device_id"`
		Secrets       []string `json:"secrets"`
	}
	d := json.NewDecoder(io.LimitReader(f, (1<<20)+1))
	d.DisallowUnknownFields()
	if d.Decode(&entries) != nil || len(entries) == 0 || len(entries) > 128 {
		return nil, invalid
	}
	var extra any
	if d.Decode(&extra) != io.EOF {
		return nil, invalid
	}
	canonical := regexp.MustCompile(`^dbpi_[a-f0-9]{32}$`)
	physical := regexp.MustCompile(`^[a-f0-9]{16}$`)
	seen := map[string]bool{}
	result := make([]Binding, 0, len(entries))
	for _, e := range entries {
		if !canonical.MatchString(e.DeviceID) || !physical.MatchString(e.RobotDeviceID) || seen[e.DeviceID] || seen[e.RobotDeviceID] ||
			e.TenantID == "" || e.ProductID == "" || len(e.TenantID) > 64 || len(e.ProductID) > 64 ||
			strings.TrimSpace(e.TenantID) != e.TenantID || strings.TrimSpace(e.ProductID) != e.ProductID || len(e.Secrets) < 1 || len(e.Secrets) > 5 {
			return nil, invalid
		}
		for _, secret := range e.Secrets {
			if len(secret) < 32 || len(secret) > 512 || strings.TrimSpace(secret) != secret {
				return nil, invalid
			}
		}
		seen[e.DeviceID], seen[e.RobotDeviceID] = true, true
		result = append(result, Binding{TenantID: e.TenantID, ProductID: e.ProductID, DeviceID: e.DeviceID, RobotDeviceID: e.RobotDeviceID, Secrets: append([]string(nil), e.Secrets...)})
	}
	return result, nil
}
