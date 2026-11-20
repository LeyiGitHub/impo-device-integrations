package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPartnerDeviceIdentityMaterialValidation(t *testing.T) {
	valid := `[{"tenant_id":"tenant-test","product_id":"product-test","device_id":"dbpi_00112233445566778899aabbccddeeff","robot_device_id":"f17c0a1a033ed4ad","secrets":["0123456789abcdef0123456789abcdef"]}]`
	for _, tc := range []struct {
		name, body string
		mode       os.FileMode
		want       bool
	}{
		{"valid", valid, 0600, true},
		{"world readable", valid, 0644, false},
		{"unknown field", strings.Replace(valid, `"tenant_id"`, `"extra":true,"tenant_id"`, 1), 0600, false},
		{"duplicate physical identity", strings.TrimSuffix(valid, "]") + "," + valid[1:], 0600, false},
		{"non partner canonical", strings.Replace(valid, "dbpi_00112233445566778899aabbccddeeff", "ordinary-device", 1), 0600, false},
		{"weak credential", strings.Replace(valid, "0123456789abcdef0123456789abcdef", "short", 1), 0600, false},
		{"trailing document", valid + `{}`, 0600, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "identities.json")
			if err := os.WriteFile(path, []byte(tc.body), tc.mode); err != nil {
				t.Fatal(err)
			}
			rows, err := loadPartnerDeviceBindings(path)
			if (err == nil) != tc.want {
				t.Fatalf("valid=%v want=%v", err == nil, tc.want)
			}
			if tc.want {
				b, _ := json.Marshal(Config{PartnerDeviceBindings: rows})
				if strings.Contains(string(b), "0123456789abcdef0123456789abcdef") {
					t.Fatal("credential exposed through config JSON")
				}
			}
		})
	}
	if rows, err := loadPartnerDeviceBindings(""); err != nil || len(rows) != 0 {
		t.Fatal("default must remain disabled")
	}
}
