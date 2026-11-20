package deviceregistry

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"device-gateway/internal/config"
)

func consumerBindingFixture() config.Binding {
	return config.Binding{TenantID: "tenant-test", ProductID: "product-test", DeviceID: "canonical-device", RobotDeviceID: "firmware-device"}
}

func consumerBindingResponse() map[string]any {
	b := consumerBindingFixture()
	return map[string]any{"authority": consumerOwnershipAuthority, "user_id": "user-test", "tenant_id": b.TenantID, "product_id": b.ProductID, "device_id": b.DeviceID,
		"active": true, "unique_binding": true, "verified_at": time.Now().UTC().Format(time.RFC3339Nano)}
}

func consumerVerifier(t *testing.T, target string) *HTTPConsumerBindingVerifier {
	t.Helper()
	v, err := NewHTTPConsumerBindingVerifier(target, "consumer-test-credential")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(v.CloseIdleConnections)
	return v
}

func TestHTTPConsumerBindingVerifierAuthenticatesExactBodyAndDoesNotCache(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if r.Method != http.MethodPost || r.URL.Path != "/internal/gateway/v1/devices/canonical-device/ownership/verify" || r.URL.RawQuery != "" || r.Header.Get("X-Internal-Token") != "consumer-test-credential" || r.Header.Get("Cache-Control") != "no-store" {
			t.Error("wrong authority method/path/authentication")
			w.WriteHeader(401)
			return
		}
		var body map[string]string
		if json.NewDecoder(r.Body).Decode(&body) != nil || len(body) != 3 || body["user_id"] != "user-test" || body["tenant_id"] != "tenant-test" || body["product_id"] != "product-test" {
			t.Error("wrong expected scope or unexpected caller-controlled fields")
			w.WriteHeader(400)
			return
		}
		if n > 1 {
			w.WriteHeader(403)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(consumerBindingResponse())
	}))
	defer server.Close()
	v := consumerVerifier(t, server.URL)
	if err := v.VerifyAccountBinding(context.Background(), consumerBindingFixture(), "user-test"); err != nil {
		t.Fatal(err)
	}
	if err := v.VerifyAccountBinding(context.Background(), consumerBindingFixture(), "user-test"); !errors.Is(err, ErrAccountBindingMismatch) {
		t.Fatalf("revocation must be checked again: %v", err)
	}
	if calls.Load() != 2 {
		t.Fatal("authority result was cached")
	}
}

func TestHTTPConsumerBindingVerifierRejectsAmbiguousStaleOrWrongEvidence(t *testing.T) {
	for _, scenario := range []string{"wrong_user", "wrong_tenant", "wrong_product", "wrong_device", "wrong_authority", "inactive", "multiple", "missing_active", "missing_verified", "stale", "future", "duplicate", "extra", "trailing", "oversized", "wrong_type", "wrong_content_type"} {
		t.Run(scenario, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body := consumerBindingResponse()
				switch scenario {
				case "wrong_user":
					body["user_id"] = "other-user"
				case "wrong_tenant":
					body["tenant_id"] = "other-tenant"
				case "wrong_product":
					body["product_id"] = "other-product"
				case "wrong_device":
					body["device_id"] = "firmware-device"
				case "wrong_authority":
					body["authority"] = "saas-admin-is-not-consumer"
				case "inactive":
					body["active"] = false
				case "multiple":
					body["unique_binding"] = false
				case "missing_active":
					delete(body, "active")
				case "missing_verified":
					delete(body, "verified_at")
				case "stale":
					body["verified_at"] = time.Now().Add(-2 * time.Second).UTC().Format(time.RFC3339Nano)
				case "future":
					body["verified_at"] = time.Now().Add(2 * time.Second).UTC().Format(time.RFC3339Nano)
				case "extra":
					body["private_owner_data"] = "must-not-be-accepted"
				case "wrong_type":
					body["active"] = "true"
				}
				raw, _ := json.Marshal(body)
				if scenario == "duplicate" {
					raw = append(raw[:len(raw)-1], []byte(`,"active":true}`)...)
				}
				if scenario == "trailing" {
					raw = append(raw, []byte(` {}`)...)
				}
				if scenario == "oversized" {
					raw = []byte(strings.Repeat(" ", 8<<10) + string(raw))
				}
				w.Header().Set("Content-Type", "application/json")
				if scenario == "wrong_content_type" {
					w.Header().Set("Content-Type", "text/plain")
				}
				_, _ = w.Write(raw)
			}))
			defer server.Close()
			if err := consumerVerifier(t, server.URL).VerifyAccountBinding(context.Background(), consumerBindingFixture(), "user-test"); err == nil {
				t.Fatal("unsafe ownership evidence accepted")
			}
		})
	}
}

func TestHTTPConsumerBindingVerifierRejectsRedirectsAndUnavailableService(t *testing.T) {
	var leaked atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { leaked.Add(1) }))
	defer target.Close()
	for _, status := range []int{301, 302, 303, 307, 308, 401, 403, 404, 429, 500, 503} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Location", target.URL)
				w.WriteHeader(status)
				_, _ = w.Write([]byte("remote-error-consumer-test-credential"))
			}))
			defer server.Close()
			err := consumerVerifier(t, server.URL).VerifyAccountBinding(context.Background(), consumerBindingFixture(), "user-test")
			if err == nil || strings.Contains(err.Error(), "credential") || strings.Contains(err.Error(), "remote-error") || calls.Load() != 1 {
				t.Fatal("service failure must not retry or expose remote errors")
			}
		})
	}
	if leaked.Load() != 0 {
		t.Fatal("credential followed redirect to another origin")
	}
}

func TestHTTPConsumerBindingVerifierDeadlineAndTLSFailClosed(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		select {
		case <-r.Context().Done():
		case <-time.After(500 * time.Millisecond):
		}
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	started := time.Now()
	if err := consumerVerifier(t, server.URL).VerifyAccountBinding(ctx, consumerBindingFixture(), "user-test"); err == nil || time.Since(started) > time.Second || calls.Load() != 1 {
		t.Fatal("parent deadline was not enforced once")
	}
	tls := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("untrusted TLS reached authority handler") }))
	tls.Config.ErrorLog = log.New(io.Discard, "", 0)
	tls.StartTLS()
	defer tls.Close()
	if err := consumerVerifier(t, tls.URL).VerifyAccountBinding(context.Background(), consumerBindingFixture(), "user-test"); err == nil {
		t.Fatal("untrusted TLS certificate accepted")
	}
}

func TestHTTPConsumerBindingVerifierRequiresExplicitSafeConfigurationAndIDs(t *testing.T) {
	for _, target := range []string{"", "http://consumer.example", "https://user:pass@consumer.example", "https://consumer.example/path", "https://consumer.example?key=value", "https://consumer.example#fragment", "ftp://consumer-service", "http://169.254.169.254"} {
		if _, err := NewHTTPConsumerBindingVerifier(target, "test-token"); err == nil {
			t.Fatal("unsafe authority origin accepted")
		}
	}
	for _, token := range []string{"", "token\r\ninjection", "token with space"} {
		if _, err := NewHTTPConsumerBindingVerifier("http://consumer-service", token); err == nil {
			t.Fatal("invalid authority credential accepted")
		}
	}
	for _, target := range []string{"http://consumer-service", "http://consumer-service.test.svc.cluster.local", "http://10.20.1.1:80", "https://consumer.example"} {
		consumerVerifier(t, target)
	}
	v := consumerVerifier(t, "http://127.0.0.1:1")
	b := consumerBindingFixture()
	b.DeviceID = "device/another-target"
	if err := v.VerifyAccountBinding(context.Background(), b, "user-test"); err == nil {
		t.Fatal("path injection accepted")
	}
	if _, fallback := any(&MySQL{}).(AccountBindingVerifier); fallback {
		t.Fatal("platform registry must never imply Consumer ownership")
	}
}
