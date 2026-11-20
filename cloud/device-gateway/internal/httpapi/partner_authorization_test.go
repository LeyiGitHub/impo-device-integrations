package httpapi

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"device-gateway/internal/config"
	"device-gateway/internal/deviceregistry"
	"device-gateway/internal/observability"
	"device-gateway/internal/robot"
)

type partnerTestRegistry struct {
	deviceregistry.Static
	expires atomic.Int64
	denied  atomic.Bool
}

func (r *partnerTestRegistry) ServiceAuthorization(_ context.Context, _ config.Binding) (time.Time, error) {
	if r.denied.Load() {
		return time.Time{}, deviceregistry.ErrServiceUnauthorized
	}
	n := r.expires.Load()
	if n == 0 {
		return time.Time{}, nil
	}
	deadline := time.Unix(0, n)
	if !time.Now().Before(deadline) {
		return time.Time{}, deviceregistry.ErrServiceUnauthorized
	}
	return deadline, nil
}
func partnerTestServer(t *testing.T) (*Server, *httptest.Server, *partnerTestRegistry, string) {
	t.Helper()
	cfg := testConfig()
	cfg.WebSocketResumeGrace = 0
	binding := cfg.Binding
	binding.DeviceID = "dbpi_00112233445566778899aabbccddeeff"
	binding.RobotDeviceID = binding.DeviceID
	registry := &partnerTestRegistry{Static: deviceregistry.Static{Binding: binding}}
	srv := NewServerWithDependencies(cfg, observability.New(io.Discard), Dependencies{DeviceRegistry: registry})
	httpServer := httptest.NewServer(srv.Routes())
	t.Cleanup(httpServer.Close)
	token, err := robot.IssueToken(cfg.TokenSigningKey, robot.TokenPayload{TenantID: binding.TenantID, ProductID: binding.ProductID, DeviceID: binding.DeviceID, RobotDeviceID: binding.RobotDeviceID, SessionKind: "robot-aiui", IssuedAt: time.Now().Unix(), ExpiresAt: time.Now().Add(time.Hour).Unix(), TokenID: "partner-test"})
	if err != nil {
		t.Fatal(err)
	}
	return srv, httpServer, registry, token
}
func TestPartnerExpiredGrantRejectsPreviouslySignedToken(t *testing.T) {
	_, server, registry, token := partnerTestServer(t)
	registry.denied.Store(true)
	r, err := http.NewRequest("GET", server.URL+"/v1/websocket", nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Authorization", "Bearer "+token)
	response, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != 403 {
		t.Fatalf("expired grant returned %d", response.StatusCode)
	}
	response, err = http.Post(server.URL+"/v1/auth/tokens", "application/json", strings.NewReader(`{"productId":"product_dev","deviceId":"dbpi_00112233445566778899aabbccddeeff","curtime":1,"checksum":"invalid"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != 403 {
		t.Fatalf("token grant gate returned %d", response.StatusCode)
	}
}
func TestPartnerExistingConnectionClosesAtTrialDeadline(t *testing.T) {
	srv, server, registry, token := partnerTestServer(t)
	registry.expires.Store(time.Now().Add(300 * time.Millisecond).UnixNano())
	client := dialRobotWS(t, server.URL, token)
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")
	eventually(t, func() bool { return srv.activeSessions.Load() == 0 })
}
func TestPartnerFormalActivationRemovesExistingTrialDeadline(t *testing.T) {
	srv, server, registry, token := partnerTestServer(t)
	registry.expires.Store(time.Now().Add(300 * time.Millisecond).UnixNano())
	client := dialRobotWS(t, server.URL, token)
	defer client.close()
	expectAction(t, client.readJSON(t), "connected")
	registry.expires.Store(0)
	time.Sleep(500 * time.Millisecond)
	if srv.activeSessions.Load() != 1 {
		t.Fatal("formal activation retained stale trial deadline")
	}
	registry.denied.Store(true)
	srv.sessionsMu.RLock()
	var session *Session
	for _, s := range srv.sessions {
		session = s
		break
	}
	srv.sessionsMu.RUnlock()
	if session == nil || session.checkPartnerAuthorization() {
		t.Fatal("revoked grant passed the turn gate")
	}
	eventually(t, func() bool { return srv.activeSessions.Load() == 0 })
}
func TestPartnerAuthorizationNeverUsesStaticOrCachedIdentityAsEntitlement(t *testing.T) {
	srv := NewServer(testConfig(), observability.New(io.Discard))
	_, err := srv.partnerAuthorization(context.Background(), config.Binding{DeviceID: "dbpi_unregistered"})
	if err == nil {
		t.Fatal("missing authorizer must fail closed")
	}
	if _, err = srv.partnerAuthorization(context.Background(), config.Binding{DeviceID: "ordinary-device"}); err != nil {
		t.Fatal("ordinary device behavior changed")
	}
}
