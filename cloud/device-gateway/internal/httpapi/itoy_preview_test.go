package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"device-gateway/internal/observability"
	"device-gateway/internal/robot"
)

func TestIToyPreviewSessionUsesSignedBusinessIdentity(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	request := httptest.NewRequest(http.MethodPost, "/internal/platform/v1/itoy/conversation-sessions", strings.NewReader(`{
		"tenant_id":"tenant_customer","product_id":"browser-device",
		"device_id":"vdev_itoy_123","agent_id":"phoneclaw",
		"voice_id":"voice-a","duplex_mode":"full_duplex"
	}`))
	request.Header.Set(internalTokenHeader, "test-internal-token")
	response := httptest.NewRecorder()

	server.Routes().ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
	var body struct {
		Token         string `json:"token"`
		SessionID     string `json:"session_id"`
		WebSocketPath string `json:"websocket_path"`
	}
	if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	payload, err := robot.VerifyToken("token-signing-key", body.Token, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if payload.SessionKind != itoyPreviewSessionKind || payload.DeviceID != "vdev_itoy_123" ||
		payload.AgentID != "phoneclaw" || payload.VoiceID != "voice-a" || body.SessionID != payload.TokenID ||
		body.WebSocketPath != itoyPreviewWSPath {
		t.Fatalf("unexpected preview session: payload=%+v body=%+v", payload, body)
	}
}

func TestIToyPreviewSessionRequiresInternalAuth(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	request := httptest.NewRequest(http.MethodPost, "/internal/platform/v1/itoy/conversation-sessions", strings.NewReader(`{}`))
	response := httptest.NewRecorder()

	server.Routes().ServeHTTP(response, request)

	if response.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusUnauthorized)
	}
}

func TestIToyPreviewSessionEchoesRuntimeEvidenceAndAdaptsScopedCookie(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	request := httptest.NewRequest(http.MethodPost, "/internal/platform/v1/itoy/conversation-sessions", strings.NewReader(`{
		"tenant_id":"tenant_customer","preview_project_id":"itoy_prj_1",
		"product_id":"browser-device","product_context_revision":0,
		"device_id":"vdev_itoy_123","agent_id":"phoneclaw",
		"preview_binding_id":"itoy_prb_1","runtime_binding_revision":39,
		"runtime_snapshot_hash":"sha256:runtime","runtime_mode":"chatbot",
		"expected_persona_revision":77,"expected_persona_hash":"sha256:persona",
		"session_generation":4,"creative_contract_mode":"required",
		"creative_revision_id":"creative-1","creative_manifest_hash":"sha256:manifest",
		"creative_renderer_mode":"dynamic_2d","creative_manifest_schema_version":"itoy.creative/v1",
		"voice_id":"voice-a","duplex_mode":"full_duplex"
	}`))
	request.Header.Set(internalTokenHeader, "test-internal-token")
	response := httptest.NewRecorder()

	server.Routes().ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
	var body map[string]any
	if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body["preview_binding_id"] != "itoy_prb_1" || body["runtime_mode"] != "chatbot" ||
		body["creative_revision_id"] != "creative-1" || body["transport_mode"] != "device_gateway_dual_ws" {
		t.Fatalf("unexpected runtime evidence: %#v", body)
	}
	tokenID, _ := body["session_id"].(string)
	token, _ := body["token"].(string)
	websocket := httptest.NewRequest(http.MethodGet, "/v1/interaction?itoy_session_id="+tokenID, nil)
	websocket.AddCookie(&http.Cookie{Name: itoyPreviewCookieName + "_" + tokenID, Value: token})
	authorized, ok := server.withIToyPreviewCookie(httptest.NewRecorder(), websocket)
	if !ok || authorized.Header.Get("Authorization") != "Bearer "+token {
		t.Fatal("scoped iToy cookie was not adapted to the gateway bearer token")
	}
}

func TestIToyPreviewSessionRevokeReturnsMatchingEvidence(t *testing.T) {
	server := NewServer(testConfig(), observability.New(io.Discard))
	request := httptest.NewRequest(http.MethodPost,
		"/internal/platform/v1/itoy/conversation-sessions/itoyws_1:revoke", strings.NewReader(`{
		"tenant_id":"tenant_customer","preview_project_id":"itoy_prj_1",
		"virtual_device_id":"vdev_itoy_123","agent_id":"phoneclaw","product_id":"browser-device",
		"product_context_revision":0,"preview_binding_id":"itoy_prb_1","runtime_binding_revision":39,
		"runtime_snapshot_hash":"sha256:runtime","session_generation":4,
		"creative_contract_mode":"required","creative_revision_id":"creative-1",
		"creative_manifest_hash":"sha256:manifest","creative_renderer_mode":"dynamic_2d",
		"creative_manifest_schema_version":"itoy.creative/v1",
		"token_id":"itoyws_1","session_id":"itoyws_1"
	}`))
	request.Header.Set(internalTokenHeader, "test-internal-token")
	response := httptest.NewRecorder()

	server.Routes().ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
	var body map[string]any
	if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body["revoked"] != true || body["token_id"] != "itoyws_1" ||
		body["creative_revision_id"] != "creative-1" {
		t.Fatalf("unexpected revoke ack: %#v", body)
	}
}
