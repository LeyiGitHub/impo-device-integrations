package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"device-gateway/internal/config"
	"device-gateway/internal/observability"
	"device-gateway/internal/robot"
)

func TestPartnerPhysicalIdentityUsesRealAuthenticationAndCanonicalSession(t *testing.T) {
	const canonical = "dbpi_00112233445566778899aabbccddeeff"
	const physical = "f17c0a1a033ed4ad"
	const secret = "REPLACE_WITH_YOUR_SECRET"
	var revoked atomic.Bool
	var wrongProduct atomic.Bool
	platform := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Internal-Token") != "internal-test" || r.URL.Path != "/internal/partner/v1/devices/"+canonical+"/authorization" {
			w.WriteHeader(403)
			return
		}
		product := "product_dev"
		if wrongProduct.Load() {
			product = "another-product"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"device_id": canonical, "tenant_id": "tenant_dev", "product_id": product, "allowed": !revoked.Load(), "expires_at": nil})
	}))
	defer platform.Close()
	cfg := testConfig()
	cfg.Binding.ProductID = "legacy-firmware-product"
	cfg.AllowInsecureRegisteredDeviceAuth = true // Partner identities must still require a valid checksum.
	cfg.WebSocketResumeGrace = 0
	cfg.PartnerAuthorizationURL = platform.URL
	cfg.PartnerAuthorizationToken = "internal-test"
	cfg.PartnerDeviceBindings = []config.Binding{{TenantID: "tenant_dev", ProductID: "product_dev", DeviceID: canonical, RobotDeviceID: physical, Secrets: []string{secret}}}
	srv := NewServer(cfg, observability.New(io.Discard))
	if _, err := srv.resolveBinding(context.Background(), physical); err != nil {
		t.Fatalf("physical identity resolution: %v", err)
	}
	server := httptest.NewServer(srv.Routes())
	defer server.Close()
	post := func(device, product, checksum string) (*http.Response, string) {
		t.Helper()
		now := time.Now().Unix()
		if checksum == "valid" {
			checksum = robot.ExpectedChecksum(secret, device, now)
		}
		body := fmt.Sprintf(`{"productId":%q,"deviceId":%q,"curtime":%d,"checksum":%q}`, product, device, now, checksum)
		r, err := http.Post(server.URL+"/v1/auth/tokens", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		b, _ := io.ReadAll(r.Body)
		return r, string(b)
	}
	for _, checksum := range []string{"", "invalid"} {
		r, body := post(physical, "product_dev", checksum)
		if r.StatusCode != 401 {
			t.Fatalf("partner authentication bypass returned %d: %s", r.StatusCode, body)
		}
	}
	r, _ := post(physical, "another-product", "valid")
	if r.StatusCode != 401 {
		t.Fatal("wrong firmware product accepted")
	}
	r, raw := post(physical, "product_dev", "valid")
	if r.StatusCode != 200 {
		t.Fatalf("real partner authentication returned %d: %s", r.StatusCode, raw)
	}
	var token struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal([]byte(raw), &token); err != nil {
		t.Fatal(err)
	}
	claims, err := robot.VerifyToken(cfg.TokenSigningKey, token.Token, time.Now())
	if err != nil || claims.DeviceID != canonical || claims.RobotDeviceID != physical {
		t.Fatal("canonical and physical identities not preserved")
	}
	client := dialRobotWS(t, server.URL, token.Token)
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")
	wrongProduct.Store(true)
	r, _ = post(physical, "product_dev", "valid")
	if r.StatusCode != 403 {
		t.Fatalf("changed Platform membership returned %d", r.StatusCode)
	}
	wrongProduct.Store(false)
	revoked.Store(true)
	r, _ = post(physical, "product_dev", "valid")
	if r.StatusCode != 403 && r.StatusCode != 503 {
		t.Fatal("revoked grant accepted")
	}
	srv.sessionsMu.RLock()
	var sessions []*Session
	for _, s := range srv.sessions {
		sessions = append(sessions, s)
	}
	srv.sessionsMu.RUnlock()
	for _, s := range sessions {
		if s.checkPartnerAuthorization() {
			t.Error("existing partner session ignored revocation")
		}
	}
	eventually(t, func() bool { return srv.activeSessions.Load() == 0 })
}
