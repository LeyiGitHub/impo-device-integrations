package deviceregistry

import (
	"context"
	"device-gateway/internal/config"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestHTTPPartnerDirectoryChecksIdentityAuthorizationAndExpiry(t *testing.T) {
	id := "dbpi_00112233445566778899aabbccddeeff"
	binding := config.Binding{TenantID: "tenant-test", ProductID: "product-test", DeviceID: id, RobotDeviceID: id}
	for _, tc := range []struct {
		name, tenant, expiry string
		allowed              bool
		wantError            bool
	}{
		{"permanent", "tenant-test", "", true, false},
		{"trial", "tenant-test", time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano), true, false},
		{"expired", "tenant-test", time.Now().Add(-time.Second).UTC().Format(time.RFC3339Nano), true, true},
		{"revoked", "tenant-test", "", false, true},
		{"wrong tenant", "other-tenant", "", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("X-Internal-Token") != "test-internal-token" {
					t.Error("missing internal authentication")
					w.WriteHeader(401)
					return
				}
				var expiry *string
				if tc.expiry != "" {
					expiry = &tc.expiry
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"device_id": id, "tenant_id": tc.tenant, "product_id": "product-test", "allowed": tc.allowed, "expires_at": expiry})
			}))
			defer server.Close()
			directory := NewHTTPPartnerDirectory(server.URL, "test-internal-token")
			_, err := directory.ServiceAuthorization(context.Background(), binding)
			if (err != nil) != tc.wantError {
				t.Fatalf("grant result error=%v wantedError=%v", err, tc.wantError)
			}
		})
	}
}
func TestHTTPPartnerDirectoryDoesNotFollowRedirectsOrAcceptMissingCredentials(t *testing.T) {
	calls := 0
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++; w.WriteHeader(200) }))
	defer target.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target.URL, 302) }))
	defer source.Close()
	id := "dbpi_00112233445566778899aabbccddeeff"
	if _, err := NewHTTPPartnerDirectory(source.URL, "secret-test").Resolve(context.Background(), id); err == nil {
		t.Fatal("redirect must fail closed")
	}
	if calls != 0 {
		t.Fatal("internal credential sent to redirect destination")
	}
	if _, err := NewHTTPPartnerDirectory(source.URL, "").Resolve(context.Background(), id); err == nil {
		t.Fatal("blank token accepted")
	}
}
