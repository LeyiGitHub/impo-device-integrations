package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"device-gateway/internal/config"
	"device-gateway/internal/deviceregistry"
	"device-gateway/internal/observability"
	"device-gateway/internal/phase6"
	"device-gateway/internal/robot"
	"device-gateway/internal/ws"
)

// These registry fixtures establish the device identity boundary only. No
// model, knowledge retrieval, Control publication, audio or hardware is tested.
type productInheritanceRegistry map[string]config.Binding

func (r productInheritanceRegistry) Resolve(_ context.Context, id string) (config.Binding, error) {
	if binding, ok := r[id]; ok {
		return binding, nil
	}
	return config.Binding{}, deviceregistry.ErrNotFound
}
func (productInheritanceRegistry) Ready(context.Context) error { return nil }
func (productInheritanceRegistry) Close() error                { return nil }

func TestPhase6ExistingAndNewDevicesInheritRegistryProductIdentity(t *testing.T) {
	cfg := testConfig()
	// The firmware authentication alias can differ from the SaaS product. Neither
	// this alias nor a cached model/tool catalog may select the Control product.
	cfg.Binding.ProductID = "ls26-firmware-alias"
	cfg.Phase6Gateway.Mode = config.Phase6GatewayModeCutover
	registry := productInheritanceRegistry{}
	srv := NewServerWithDependencies(cfg, observability.New(io.Discard), Dependencies{DeviceRegistry: registry})
	t.Cleanup(func() { _ = srv.Close() })
	for _, test := range []struct {
		device, tenant, product string
		required                bool
	}{
		{"device-existing", "tenant-a", "support-product", true},
		{"device-added-later", "tenant-a", "support-product", true},
		{"device-other-product", "tenant-a", "ordinary-product", false},
		{"device-other-tenant", "tenant-b", "support-product", true},
	} {
		t.Run(test.device, func(t *testing.T) {
			registry[test.device] = config.Binding{SupportRequired: test.required, TenantID: test.tenant, ProductID: test.product, DeviceID: test.device, RobotDeviceID: test.device, Secrets: []string{"fixture-device-secret"}}
			now := time.Now()
			// Try both suppressing the mandatory mode and enabling it for an
			// ordinary product. Unknown client fields cannot become trusted claims.
			body := fmt.Sprintf(`{"productId":"ls26-firmware-alias","deviceId":%q,"curtime":%d,"checksum":%q,"support_required":%t,"tenant_id":"forged-tenant","baggage":{"product_id":"forged-product","support_required":%q}}`, test.device, now.Unix(), robot.ExpectedChecksum("fixture-device-secret", test.device, now.Unix()), !test.required, fmt.Sprint(!test.required))
			response := httptest.NewRecorder()
			srv.Routes().ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/v1/auth/tokens", strings.NewReader(body)))
			if response.Code != http.StatusOK {
				t.Fatalf("authentication status=%d", response.Code)
			}
			var issued struct {
				Token string `json:"token"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &issued); err != nil {
				t.Fatal(err)
			}
			verified, err := robot.VerifyToken(cfg.TokenSigningKey, issued.Token, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			session := &Session{server: srv, SupportRequired: verified.SupportRequired, TenantID: verified.TenantID, ProductID: verified.ProductID, DeviceID: verified.DeviceID, RobotDeviceID: verified.RobotDeviceID, ID: "session-" + test.device}
			// A different configured firmware alias cannot replace the trusted product.
			scope := phase6.Scope{TenantID: session.TenantID, SubjectID: session.DeviceID, DeviceID: session.DeviceID, SessionID: session.ID, ConnectionEpoch: 1}
			capabilities, err := (phase6SessionCapabilities{session: session}).Resolve(t.Context(), scope)
			if err != nil {
				t.Fatal(err)
			}
			turn := phase6.RuntimeTurn{TenantID: scope.TenantID, SubjectID: scope.SubjectID, DeviceID: scope.DeviceID, SessionID: scope.SessionID, Text: "hello", TextSHA256: "fixture-hash", AudioEpoch: 1, InputRevision: 1, ConnectionEpoch: 1, DeviceCapabilitySnapshot: capabilities}
			command, err := phase6GatewayTurnCommand(turn, "fixture-gateway-workload", now.Add(time.Minute).UnixMilli(), session.SupportRequired)
			if err != nil {
				t.Fatal(err)
			}
			if (command.Context.Baggage["support_required"] == "true") != test.required {
				t.Fatalf("support-required grant changed: %v", command.Context.Baggage)
			}
			if _, present := command.Context.Baggage["support_required"]; !test.required && present {
				t.Fatal("ordinary product must not receive a support mode claim")
			}
			wantBaggage := 1
			if test.required {
				wantBaggage++
			}
			// Only registered identity and product mode cross this boundary;
			// device persona/character/knowledge metadata is not forwarded.
			if len(command.Context.Baggage) != wantBaggage {
				t.Fatalf("unexpected device configuration overrides: %v", command.Context.Baggage)
			}
			if command.Context.TenantId != test.tenant || command.Context.Baggage["product_id"] != test.product || capabilities.ProductID != test.product || command.Context.DeviceId != test.device {
				t.Fatalf("registered identity changed: tenant=%q product=%q device=%q", command.Context.TenantId, command.Context.Baggage["product_id"], command.Context.DeviceId)
			}
		})
	}
}

func TestSupportProductRequiresRegisteredBinding(t *testing.T) {
	cfg := testConfig()
	cfg.Binding.SupportRequired = true
	server := NewServerWithDependencies(cfg, observability.New(io.Discard), Dependencies{DeviceRegistry: productInheritanceRegistry{}})
	t.Cleanup(func() { _ = server.Close() })
	now := time.Now().Unix()
	body := fmt.Sprintf(`{"productId":%q,"deviceId":%q,"curtime":%d,"checksum":%q,"support_required":false}`, cfg.Binding.ProductID, cfg.Binding.RobotDeviceID, now, robot.ExpectedChecksum(cfg.Binding.Secrets[0], cfg.Binding.RobotDeviceID, now))
	response := httptest.NewRecorder()
	server.Routes().ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/v1/auth/tokens", strings.NewReader(body)))
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("unregistered device authenticated through configured fallback: status=%d", response.Code)
	}
}

func TestSupportProductSessionKeepsAuthenticatedModeAndRejectsIncompatibleResume(t *testing.T) {
	cfg := testConfig()
	server := NewServerWithDependencies(cfg, observability.New(io.Discard), Dependencies{})
	t.Cleanup(func() { _ = server.Close() })
	binding := cfg.Binding
	binding.SupportRequired = true
	session := newSessionWithProtocolAndAgentID(t.Context(), server, binding, nil, robot.InteractionParam{}, "", "", sessionProtocolAIUI)
	t.Cleanup(session.shutdown)
	if !session.SupportRequired {
		t.Fatal("session discarded authenticated support mode")
	}
	session.sessionKind = "robot-aiui"
	server.sessions[session.ID] = session
	binding.SupportRequired = false
	resumed, _ := server.resumeControlSession(binding, &ws.Conn{}, robot.InteractionParam{}, session.AgentID, "robot-aiui", "", "", false, sessionProtocolAIUI)
	if resumed != nil {
		t.Fatal("session resumed with a different authenticated product mode")
	}
}

func TestSupportProductCannotFallBackToLegacyRuntime(t *testing.T) {
	for _, mode := range []config.Phase6GatewayMode{config.Phase6GatewayModeDisabled, config.Phase6GatewayModeShadow} {
		t.Run(string(mode), func(t *testing.T) {
			cfg := testConfig()
			cfg.Phase6Gateway.Mode = mode
			cfg.XiaozhiOTABootstrapEnabled = true
			cfg.XiaozhiDevBootstrapToken = "fixture-bootstrap"
			binding := cfg.Binding
			binding.SupportRequired = true
			server := NewServerWithDependencies(cfg, observability.New(io.Discard), Dependencies{DeviceRegistry: productInheritanceRegistry{binding.RobotDeviceID: binding}})
			t.Cleanup(func() { _ = server.Close() })
			now := time.Now()
			body := fmt.Sprintf(`{"productId":%q,"deviceId":%q,"curtime":%d,"checksum":%q}`, binding.ProductID, binding.RobotDeviceID, now.Unix(), robot.ExpectedChecksum(binding.Secrets[0], binding.RobotDeviceID, now.Unix()))
			response := httptest.NewRecorder()
			server.Routes().ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/v1/auth/tokens", strings.NewReader(body)))
			assertUnavailable := func(response *httptest.ResponseRecorder) {
				t.Helper()
				if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), "support_runtime_unavailable") {
					t.Fatalf("required support fell through: status=%d body=%s", response.Code, response.Body.String())
				}
			}
			assertUnavailable(response)
			request := httptest.NewRequest(http.MethodPost, "/xiaozhi/ota/?bootstrap=fixture-bootstrap", nil)
			request.Header.Set("Device-Id", binding.RobotDeviceID)
			response = httptest.NewRecorder()
			server.Routes().ServeHTTP(response, request)
			assertUnavailable(response)
			// A valid token minted before a rollout also cannot reconnect to a
			// server which would route its conversation through the legacy agent.
			token, err := robot.IssueToken(cfg.TokenSigningKey, robot.TokenPayload{SupportRequired: true, TenantID: binding.TenantID, ProductID: binding.ProductID, DeviceID: binding.DeviceID, RobotDeviceID: binding.RobotDeviceID, SessionKind: "robot-aiui", IssuedAt: now.Unix(), ExpiresAt: now.Add(time.Minute).Unix(), TokenID: "fixture-token"})
			if err != nil {
				t.Fatal(err)
			}
			for _, protocol := range []sessionProtocol{sessionProtocolAIUI, sessionProtocolXiaozhi} {
				request = httptest.NewRequest(http.MethodGet, "/fixture-websocket", nil)
				request.Header.Set("Authorization", "Bearer "+token)
				response = httptest.NewRecorder()
				server.handleRobotWebSocketWithProtocol(response, request, robot.InteractionParam{}, protocol)
				assertUnavailable(response)
			}
		})
	}
}
