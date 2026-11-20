package httpapi

import (
	"context"
	"device-gateway/internal/config"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestManagedOTAIdentifierVariantsCannotEnterLegacyRoutes(t *testing.T) {
	s := NewServerWithDependencies(config.Config{ManagedOTADeviceIDs: []string{"physical"}, AllowInsecureRegisteredDeviceAuth: true}, nil, Dependencies{})
	for _, field := range []string{"X-OTA-Device-ID", "X-DeviceID", "device_id"} {
		for _, alias := range []string{"PHYSICAL", " Physical "} {
			t.Run(field+alias, func(t *testing.T) {
				r := httptest.NewRequest(http.MethodGet, "/external/device/configurations?product_id=product", nil)
				if field == "device_id" {
					q := r.URL.Query()
					q.Set(field, alias)
					r.URL.RawQuery = q.Encode()
				} else {
					r.Header.Set(field, alias)
				}
				w := httptest.NewRecorder()
				s.Routes().ServeHTTP(w, r)
				if w.Code != 401 || !strings.Contains(w.Body.String(), "ota_credential_required") {
					t.Fatalf("managed alias entered legacy route: %d %s", w.Code, w.Body)
				}
			})
		}
	}
}

// Match MySQL's accent-insensitive resolution while preserving the supplied
// RobotDeviceID, as the real registry does. The canonical DeviceID is authority.
type managedOTAAliasRegistry struct{}

func (managedOTAAliasRegistry) Resolve(_ context.Context, alias string) (config.Binding, error) {
	return config.Binding{DeviceID: "physical", RobotDeviceID: alias, TenantID: "tenant", ProductID: "product"}, nil
}
func (managedOTAAliasRegistry) Ready(context.Context) error { return nil }
func (managedOTAAliasRegistry) Close() error                { return nil }

func TestManagedOTACanonicalRegistryIdentityFencesAccentAliases(t *testing.T) {
	s := NewServerWithDependencies(config.Config{Environment: config.EnvironmentTest, ManagedOTADeviceIDs: []string{"physical"}, AllowInsecureRegisteredDeviceAuth: true}, nil, Dependencies{DeviceRegistry: managedOTAAliasRegistry{}})
	for _, alias := range []string{"physicál", "ｐhysical"} {
		for _, endpoint := range []string{"/external/device/configurations", "/v1/ota/packages"} {
			t.Run(endpoint+alias, func(t *testing.T) {
				q := url.Values{"product_id": {"product"}, "device_id": {alias}}
				r := httptest.NewRequest(http.MethodGet, endpoint+"?"+q.Encode(), nil)
				r.Header.Set("X-DeviceID", alias)
				r.Header.Set("X-ProductID", "product")
				r.Header.Set("X-CurTime", strconv.FormatInt(time.Now().Unix(), 10))
				w := httptest.NewRecorder()
				s.Routes().ServeHTTP(w, r)
				if w.Code != 401 || !strings.Contains(w.Body.String(), "ota_credential_required") {
					t.Fatalf("canonical managed device escaped fence: %d %s", w.Code, w.Body)
				}
			})
		}
	}
}
