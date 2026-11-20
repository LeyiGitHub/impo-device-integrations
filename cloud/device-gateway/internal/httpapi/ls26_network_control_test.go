package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"device-gateway/internal/config"
	"device-gateway/internal/deviceregistry"
	"device-gateway/internal/ls26control"
	"device-gateway/internal/observability"
)

// A test-only durable-store substitute: production never falls back to memory.
type ls26MemoryStore struct {
	mu          sync.Mutex
	records     map[string]ls26control.Operation
	finishError bool
	onReserve   func()
}

func ls26CloneOperation(op ls26control.Operation) ls26control.Operation {
	raw, _ := json.Marshal(op)
	var copied ls26control.Operation
	_ = json.Unmarshal(raw, &copied)
	copied.GrantID, copied.Fingerprint = op.GrantID, op.Fingerprint
	return copied
}

func (m *ls26MemoryStore) Reserve(_ context.Context, op ls26control.Operation) (ls26control.Operation, bool, error) {
	m.mu.Lock()
	previous, found := m.records[op.ActionID]
	if !found {
		m.records[op.ActionID] = ls26CloneOperation(op)
	}
	m.mu.Unlock()
	if found {
		return ls26CloneOperation(previous), false, nil
	}
	if m.onReserve != nil {
		m.onReserve()
	}
	return op, true, nil
}
func (m *ls26MemoryStore) Get(_ context.Context, id string) (ls26control.Operation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	op, found := m.records[id]
	if !found {
		return op, ls26control.ErrNotFound
	}
	return ls26CloneOperation(op), nil
}
func (m *ls26MemoryStore) Finish(_ context.Context, op ls26control.Operation) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.finishError {
		return errors.New("simulated store failure")
	}
	m.records[op.ActionID] = ls26CloneOperation(op)
	return nil
}
func (*ls26MemoryStore) Ready(context.Context) error { return nil }
func (*ls26MemoryStore) Close() error                { return nil }

const ls26TestToken = "test-only-independent-grant-credential-1234"

type ls26OwnedRegistry struct {
	deviceregistry.Registry
	ownershipError error
}

func (r ls26OwnedRegistry) VerifyAccountBinding(_ context.Context, _ config.Binding, user string) error {
	if r.ownershipError != nil {
		return r.ownershipError
	}
	if user != "user-test" {
		return deviceregistry.ErrAccountBindingMismatch
	}
	return nil
}

func ls26TestGrant() ls26control.Grant {
	hash := sha256.Sum256([]byte(ls26TestToken))
	return ls26control.Grant{Scope: ls26control.Scope{UserID: "user-test", TenantID: "tenant_dev", ProductID: "product_dev", DeviceID: "device_dev", RobotDeviceID: "robot_dev"}, GrantID: "grant-test", SourceNodeID: "impo-node-test", TokenSHA256: hex.EncodeToString(hash[:]), VerifiedAt: time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano), ExpiresAt: time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano), AllowVolumeSet: true}
}
func ls26WriteGrant(t *testing.T, path string, g ls26control.Grant) {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{"version": 1, "grants": []ls26control.Grant{g}})
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
}
func newLS26ControlServer(t *testing.T) (*Server, *httptest.Server, *ls26MemoryStore) {
	t.Helper()
	cfg := testConfig()
	cfg.LS26ControlGrantFile = filepath.Join(t.TempDir(), "grants.json")
	ls26WriteGrant(t, cfg.LS26ControlGrantFile, ls26TestGrant())
	store := &ls26MemoryStore{records: map[string]ls26control.Operation{}}
	registry := ls26OwnedRegistry{Registry: deviceregistry.Static{Binding: cfg.Binding}}
	srv := NewServerWithDependencies(cfg, observability.New(io.Discard), Dependencies{LS26ControlStore: store, DeviceRegistry: registry, AccountBindingVerifier: registry})
	httpServer := httptest.NewServer(srv.Routes())
	t.Cleanup(httpServer.Close)
	return srv, httpServer, store
}
func ls26HTTP(t *testing.T, base, method, path string, payload any, token string) (int, map[string]any) {
	t.Helper()
	raw, _ := json.Marshal(payload)
	if request, ok := payload.(ls26control.Request); ok && request.ToolName == "speaker.say" && request.AudioEpoch == 0 {
		var fields map[string]any
		_ = json.Unmarshal(raw, &fields)
		fields["audio_epoch"] = 0
		raw, _ = json.Marshal(fields)
	}
	req, _ := http.NewRequest(method, base+path, bytes.NewReader(raw))
	req.Header.Set("Authorization", "Bearer "+token)
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var body map[string]any
	if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, body
}

const ls26Base = "/internal/integrations/v1/ls26"

func ls26Connect(t *testing.T, srv *Server, serverURL string) (*testWSClient, *Session) {
	t.Helper()
	client := dialRobotWS(t, serverURL, issueTokenForTest(t))
	t.Cleanup(client.close)
	expectAction(t, client.readJSON(t), "connected")
	session := srv.latestSession("tenant_dev", "device_dev")
	if session == nil {
		t.Fatal("missing authenticated test session")
	}
	session.setMCPCatalog(map[string]MCPTool{"ls.set_volume": {Name: "ls.set_volume"}, "ls.get_device_info": {Name: "ls.get_device_info"}, "unrelated.shell": {Name: "unrelated.shell"}}, time.Now())
	srv.ls26CatalogEpochs.Store(session.ID, session.currentControlEpoch())
	return client, session
}
func ls26Request(session *Session, id, tool string) ls26control.Request {
	args := map[string]any{"intent": "set", "value": "30", "unit": "百分比"}
	if tool == "ls.get_device_info" {
		args = map[string]any{"fields": []any{"volume"}}
	}
	return ls26control.Request{RequestID: "request-" + id, InvokeID: "invoke-" + id, SourceNodeID: "impo-node-test", ActionID: id, SessionID: session.ID, ConnectionEpoch: session.currentControlEpoch(), CatalogVersion: session.capabilitySnapshot().CatalogVersion, DeadlineAt: time.Now().Add(3 * time.Second).UTC().Format(time.RFC3339Nano), ToolName: tool, Arguments: args}
}

func TestLS26ControlContextRequiresIndependentGrantAndCurrentRegistry(t *testing.T) {
	srv, hs, _ := newLS26ControlServer(t)
	client, session := ls26Connect(t, srv, hs.URL)
	for _, token := range []string{"", "test-debug-token", "test-internal-token"} {
		if status, _ := ls26HTTP(t, hs.URL, "GET", ls26Base+"/context", nil, token); status != 401 {
			t.Fatalf("unauthorized status %d", status)
		}
	}
	status, body := ls26HTTP(t, hs.URL, "GET", ls26Base+"/context", nil, ls26TestToken)
	if status != 200 || body["online"] != true || body["session_id"] != session.ID || body["user_id"] != "user-test" || body["source_node_id"] != "impo-node-test" || len(body["tools"].([]any)) != 2 {
		t.Fatalf("context %d %+v", status, body)
	}
	changed := testConfig().Binding
	changed.TenantID = "other-tenant"
	srv.devices = deviceregistry.Static{Binding: changed}
	if status, body := ls26HTTP(t, hs.URL, "GET", ls26Base+"/context", nil, ls26TestToken); status != 403 || body["error"] != "grant_target_mismatch" {
		t.Fatalf("mismatch %d %+v", status, body)
	}
	assertNoDeviceWebSocketFrame(t, client)
}

func TestLS26ControlRequiresCurrentAccountOwnershipVerifier(t *testing.T) {
	srv, hs, _ := newLS26ControlServer(t)
	client, _ := ls26Connect(t, srv, hs.URL)
	srv.devices = deviceregistry.Static{Binding: testConfig().Binding}
	srv.accountVerifier = nil
	if status, body := ls26HTTP(t, hs.URL, "GET", ls26Base+"/context", nil, ls26TestToken); status != 503 || body["error"] != "ownership_verification_unavailable" {
		t.Fatal(status, body)
	}
	srv.accountVerifier = ls26OwnedRegistry{ownershipError: deviceregistry.ErrAccountBindingMismatch}
	if status, body := ls26HTTP(t, hs.URL, "GET", ls26Base+"/context", nil, ls26TestToken); status != 403 || body["error"] != "grant_target_mismatch" {
		t.Fatal(status, body)
	}
	assertNoDeviceWebSocketFrame(t, client)
}

func TestLS26ControlChecksConsumerServiceAuthorityWithoutRegistryFallback(t *testing.T) {
	var checks atomic.Int32
	var revoked atomic.Bool
	consumer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/internal/gateway/v1/devices/device_dev/ownership/verify" {
			// Existing session startup independently probes Consumer config/character.
			w.WriteHeader(http.StatusNotFound)
			return
		}
		checks.Add(1)
		var expected map[string]string
		if r.Method != "POST" || r.URL.Path != "/internal/gateway/v1/devices/device_dev/ownership/verify" || r.Header.Get("X-Internal-Token") != "consumer-authority-test-token" || json.NewDecoder(r.Body).Decode(&expected) != nil || expected["user_id"] != "user-test" || expected["tenant_id"] != "tenant_dev" || expected["product_id"] != "product_dev" {
			t.Error("incorrect trusted Consumer verification request")
			w.WriteHeader(401)
			return
		}
		if revoked.Load() {
			w.WriteHeader(403)
			return
		}
		writeJSON(w, 200, map[string]any{"authority": "consumer_active_binding_v1", "user_id": "user-test", "tenant_id": "tenant_dev", "product_id": "product_dev", "device_id": "device_dev", "active": true, "unique_binding": true, "verified_at": time.Now().UTC().Format(time.RFC3339Nano)})
	}))
	defer consumer.Close()
	cfg := testConfig()
	cfg.LS26ControlGrantFile = filepath.Join(t.TempDir(), "grants.json")
	ls26WriteGrant(t, cfg.LS26ControlGrantFile, ls26TestGrant())
	cfg.ConsumerServiceURL, cfg.ConsumerInternalToken = consumer.URL, "consumer-authority-test-token"
	srv := NewServerWithDependencies(cfg, observability.New(io.Discard), Dependencies{LS26ControlStore: &ls26MemoryStore{records: map[string]ls26control.Operation{}}, DeviceRegistry: deviceregistry.Static{Binding: cfg.Binding}})
	t.Cleanup(func() { _ = srv.Close() })
	hs := httptest.NewServer(srv.Routes())
	t.Cleanup(hs.Close)
	client, session := ls26Connect(t, srv, hs.URL)
	if status, body := ls26HTTP(t, hs.URL, "GET", ls26Base+"/context", nil, ls26TestToken); status != 200 || body["online"] != true || checks.Load() != 1 {
		t.Fatal(status, body, checks.Load())
	}
	// Revoking Consumer ownership after context must block the setter before
	// durable dispatch reservation, even while the same physical socket is live.
	revoked.Store(true)
	req := ls26Request(session, "consumer-revoked-setter", "ls.set_volume")
	if status, body := ls26HTTP(t, hs.URL, "POST", ls26Base+"/operations", req, ls26TestToken); status != 403 || body["error"] != "grant_target_mismatch" || checks.Load() != 2 {
		t.Fatal(status, body, checks.Load())
	}
	if _, err := srv.ls26Operations.Get(context.Background(), req.ActionID); !errors.Is(err, ls26control.ErrNotFound) {
		t.Fatal("revoked owner reserved an executable operation")
	}
	assertNoDeviceWebSocketFrame(t, client)
}

func TestLS26ControlStableIDACKReadbackAndCollision(t *testing.T) {
	srv, hs, _ := newLS26ControlServer(t)
	client, session := ls26Connect(t, srv, hs.URL)
	req := ls26Request(session, "action-write", "ls.set_volume")
	done := make(chan map[string]any, 1)
	go func() {
		_, body := ls26HTTP(t, hs.URL, "POST", ls26Base+"/operations", req, ls26TestToken)
		done <- body
	}()
	frame := client.readJSON(t)["data"].(map[string]any)
	if frame["id"] != req.ActionID || frame["params"].(map[string]any)["name"] != req.ToolName {
		t.Fatalf("wrong actual dispatch %+v", frame)
	}
	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"tools/call","result":{"tool":"ls.set_volume","content":[{"type":"text","text":"已设置音量为30%%"}],"isError":false}}`, req.ActionID))
	result := (<-done)["operation"].(map[string]any)
	if result["status"] != "device_received" || result["device_received"] != true || result["execution_completed"] != nil || result["reported_volume"] != float64(30) || result["invoke_id"] != req.InvokeID {
		t.Fatalf("wrong ACK evidence %+v", result)
	}
	if status, _ := ls26HTTP(t, hs.URL, "POST", ls26Base+"/operations", req, ls26TestToken); status != 200 {
		t.Fatal(status)
	}
	changed := req
	changed.Arguments = map[string]any{"intent": "set", "value": "31", "unit": "百分比"}
	if status, _ := ls26HTTP(t, hs.URL, "POST", ls26Base+"/operations", changed, ls26TestToken); status != 409 {
		t.Fatal(status)
	}
	if status, body := ls26HTTP(t, hs.URL, "GET", ls26Base+"/operations/"+req.ActionID, nil, ls26TestToken); status != 200 || body["operation"].(map[string]any)["deadline_at"] != req.DeadlineAt {
		t.Fatalf("lookup %d %+v", status, body)
	}
	read := ls26Request(session, "action-independent-read", "ls.get_device_info")
	go func() {
		_, body := ls26HTTP(t, hs.URL, "POST", ls26Base+"/operations", read, ls26TestToken)
		done <- body
	}()
	frame = client.readJSON(t)["data"].(map[string]any)
	if frame["id"] != read.ActionID || frame["params"].(map[string]any)["name"] != "ls.get_device_info" {
		t.Fatal(frame)
	}
	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"tools/call","result":{"tool":"ls.get_device_info","content":[{"type":"text","text":"{\"volume\":29}"}],"isError":false}}`, read.ActionID))
	result = (<-done)["operation"].(map[string]any)
	if result["status"] != "completed" || result["reported_volume"] != float64(29) || result["completion_scope"] != "device_volume_read" {
		t.Fatalf("readback must use actual device reply %+v", result)
	}
}

func TestLS26ControlRejectsStaleTargetEpochCatalogAndBadArgumentsBeforeDispatch(t *testing.T) {
	srv, hs, _ := newLS26ControlServer(t)
	client, session := ls26Connect(t, srv, hs.URL)
	for _, change := range []func(*ls26control.Request){
		func(r *ls26control.Request) { r.SourceNodeID = "wrong-source" }, func(r *ls26control.Request) { r.SessionID = "old-session" },
		func(r *ls26control.Request) { r.ConnectionEpoch++ }, func(r *ls26control.Request) { r.CatalogVersion = "old-catalog" },
		func(r *ls26control.Request) { r.Arguments["value"] = "0" }, func(r *ls26control.Request) { r.ToolName = "unrelated.shell" },
		func(r *ls26control.Request) { r.DeadlineAt = time.Now().Add(-time.Second).Format(time.RFC3339Nano) },
		func(r *ls26control.Request) { r.DeadlineAt = time.Now().Add(time.Minute).Format(time.RFC3339Nano) },
	} {
		req := ls26Request(session, "rejected-action", "ls.set_volume")
		change(&req)
		status, body := ls26HTTP(t, hs.URL, "POST", ls26Base+"/operations", req, ls26TestToken)
		if status < 400 || body["not_dispatched"] != true {
			t.Fatalf("rejected %d %+v", status, body)
		}
	}
	assertNoDeviceWebSocketFrame(t, client)
}

func TestLS26ControlTimeoutDuplicateAndRestartNeverRedispatch(t *testing.T) {
	srv, hs, store := newLS26ControlServer(t)
	client, session := ls26Connect(t, srv, hs.URL)
	req := ls26Request(session, "lost-reply", "ls.set_volume")
	req.DeadlineAt = time.Now().Add(120 * time.Millisecond).UTC().Format(time.RFC3339Nano)
	done := make(chan map[string]any, 1)
	go func() {
		_, body := ls26HTTP(t, hs.URL, "POST", ls26Base+"/operations", req, ls26TestToken)
		done <- body
	}()
	frame := client.readJSON(t)["data"].(map[string]any)
	if frame["id"] != req.ActionID {
		t.Fatal(frame)
	}
	if op := (<-done)["operation"].(map[string]any); op["status"] != "unknown" || op["execution_completed"] != nil {
		t.Fatal(op)
	}
	// New Gateway instance, same durable store/grant, no connected device at all.
	other := NewServerWithDependencies(srv.config, observability.New(io.Discard), Dependencies{LS26ControlStore: store})
	otherHTTP := httptest.NewServer(other.Routes())
	defer otherHTTP.Close()
	status, body := ls26HTTP(t, otherHTTP.URL, "POST", ls26Base+"/operations", req, ls26TestToken)
	if status != 200 || body["operation"].(map[string]any)["status"] != "unknown" {
		t.Fatalf("restart replay %d %+v", status, body)
	}
	assertNoDeviceWebSocketFrame(t, client)
}

func TestLS26ControlReservationPrecedesDispatchAndRevocationFailsClosed(t *testing.T) {
	srv, hs, store := newLS26ControlServer(t)
	client, session := ls26Connect(t, srv, hs.URL)
	store.onReserve = func() {
		g := ls26TestGrant()
		g.ExpiresAt = time.Now().Add(-time.Second).Format(time.RFC3339Nano)
		ls26WriteGrant(t, srv.config.LS26ControlGrantFile, g)
	}
	req := ls26Request(session, "revoked-before-write", "ls.set_volume")
	status, body := ls26HTTP(t, hs.URL, "POST", ls26Base+"/operations", req, ls26TestToken)
	op := body["operation"].(map[string]any)
	if status != 200 || op["status"] != "failed" || op["not_dispatched"] != true || op["dispatch_intent_recorded"] != true {
		t.Fatalf("revocation %d %+v", status, body)
	}
	assertNoDeviceWebSocketFrame(t, client)
}

func TestLS26ControlUnknownIntentAndWrongGrantLookupStayIsolated(t *testing.T) {
	srv, hs, store := newLS26ControlServer(t)
	client, session := ls26Connect(t, srv, hs.URL)
	req := ls26Request(session, "crashed-after-reservation", "ls.set_volume")
	g := ls26TestGrant()
	intent := ls26control.Operation{Request: req, Scope: g.Scope, GrantID: g.GrantID, Fingerprint: ls26control.Digest(g.GrantID, g.Scope, req), Status: "unknown", Reason: "dispatch_reserved", DispatchIntentRecorded: true}
	store.records[req.ActionID] = intent
	if status, body := ls26HTTP(t, hs.URL, "POST", ls26Base+"/operations", req, ls26TestToken); status != 200 || body["operation"].(map[string]any)["status"] != "unknown" {
		t.Fatal(status, body)
	}
	g.GrantID = "different-grant"
	ls26WriteGrant(t, srv.config.LS26ControlGrantFile, g)
	if status, _ := ls26HTTP(t, hs.URL, "GET", ls26Base+"/operations/"+req.ActionID, nil, ls26TestToken); status != 404 {
		t.Fatal(status)
	}
	if status, _ := ls26HTTP(t, hs.URL, "POST", ls26Base+"/operations", req, ls26TestToken); status != 409 {
		t.Fatal(status)
	}
	assertNoDeviceWebSocketFrame(t, client)
}

func TestLS26ControlDoesNotTrustScopeInRequestOrDeviceFailureContent(t *testing.T) {
	srv, hs, _ := newLS26ControlServer(t)
	client, session := ls26Connect(t, srv, hs.URL)
	req := ls26Request(session, "bad-body", "ls.set_volume")
	raw, _ := json.Marshal(req)
	var body map[string]any
	json.Unmarshal(raw, &body)
	body["user_id"] = "attacker"
	if status, _ := ls26HTTP(t, hs.URL, "POST", ls26Base+"/operations", body, ls26TestToken); status != 400 {
		t.Fatal(status)
	}
	for _, result := range []map[string]any{
		{"mcp": map[string]any{"tool": "ls.get_device_info", "content": []any{map[string]any{"type": "text", "text": `{"volume":75}`}}, "isError": true}},
		{"mcp": map[string]any{"tool": "wrong-tool", "content": []any{map[string]any{"type": "text", "text": `{"volume":75}`}}}},
		{"mcp": map[string]any{"tool": "ls.get_device_info", "content": []any{map[string]any{"type": "text", "text": `{"volume":75,"private":"unrequested"}`}}}},
		{"mcp": map[string]any{"tool": "ls.get_device_info", "content": []any{map[string]any{"type": "text", "text": `{"volume":25,"volume":99}`}}}},
	} {
		if _, ok := ls26VolumeReceipt("ls.get_device_info", result); ok {
			t.Fatal("accepted invalid receipt")
		}
	}
	assertNoDeviceWebSocketFrame(t, client)
}

func TestLS26ControlRejectsExistingCoreActionFromAnotherDevice(t *testing.T) {
	srv, hs, _ := newLS26ControlServer(t)
	client, session := ls26Connect(t, srv, hs.URL)
	id := "colliding-core-action"
	srv.commands.CreateMCP("tenant_dev", "other-product", "other-device", id, "tools/call", map[string]any{"name": "ls.get_device_info", "arguments": map[string]any{"fields": []any{"volume"}}}, time.Now())
	srv.commands.Dispatched("tenant_dev", id, "other-session", id, time.Now())
	srv.commands.AckSuccess("tenant_dev", id, map[string]any{"mcp": map[string]any{"tool": "ls.get_device_info", "content": []any{map[string]any{"type": "text", "text": `{"volume":99}`}}}}, time.Now())
	req := ls26Request(session, id, "ls.get_device_info")
	status, body := ls26HTTP(t, hs.URL, "POST", ls26Base+"/operations", req, ls26TestToken)
	op, ok := body["operation"].(map[string]any)
	if status != 200 || !ok || op["status"] != "failed" || op["reason"] != "core_action_conflict" || op["reported_volume"] != nil {
		t.Fatal(status, body)
	}
	assertNoDeviceWebSocketFrame(t, client)
}

func TestLS26ControlRaceWithIdenticalGenericCoreActionCannotBecomeFreshReadback(t *testing.T) {
	srv, hs, store := newLS26ControlServer(t)
	client, session := ls26Connect(t, srv, hs.URL)
	req := ls26Request(session, "same-scope-core-race", "ls.get_device_info")
	store.onReserve = func() {
		params := map[string]any{"name": req.ToolName, "arguments": req.Arguments}
		_, fresh, err := srv.commands.ReserveMCP("tenant_dev", "product_dev", "device_dev", session.ID, req.ConnectionEpoch, req.ActionID, "tools/call", params, time.Now())
		if err != nil || !fresh {
			t.Fatal("cannot simulate concurrent generic action")
		}
		srv.commands.Dispatched("tenant_dev", req.ActionID, session.ID, req.ActionID, time.Now())
		srv.commands.AckSuccess("tenant_dev", req.ActionID, map[string]any{"mcp": map[string]any{"tool": req.ToolName, "content": []any{map[string]any{"type": "text", "text": `{"volume":99}`}}}}, time.Now())
	}
	status, body := ls26HTTP(t, hs.URL, "POST", ls26Base+"/operations", req, ls26TestToken)
	op := body["operation"].(map[string]any)
	if status != 200 || op["status"] != "failed" || op["reason"] != "core_action_conflict" || op["reported_volume"] != nil || op["execution_completed"] != nil {
		t.Fatal(status, body)
	}
	assertNoDeviceWebSocketFrame(t, client)
}

func TestLS26ControlReadsActualCatalogForNewControlEpoch(t *testing.T) {
	srv, hs, _ := newLS26ControlServer(t)
	client, session := ls26Connect(t, srv, hs.URL)
	srv.ls26CatalogEpochs.Delete(session.ID)
	done := make(chan map[string]any, 1)
	go func() { _, body := ls26HTTP(t, hs.URL, "GET", ls26Base+"/context", nil, ls26TestToken); done <- body }()
	frame := client.readJSON(t)["data"].(map[string]any)
	if frame["method"] != "tools/list" {
		t.Fatalf("expected a real device catalog request, got %+v", frame)
	}
	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"tools/list","result":{"tools":[{"name":"ls.get_device_info","inputSchema":{"type":"object"}}]}}`, frame["id"]))
	body := <-done
	if body["online"] != true || len(body["tools"].([]any)) != 1 || body["catalog_version"] == "" || body["catalog_observed_at"] == "" {
		t.Fatalf("catalog evidence %+v", body)
	}
	request := ls26Request(session, "not-advertised-anymore", "ls.set_volume")
	if status, body := ls26HTTP(t, hs.URL, "POST", ls26Base+"/operations", request, ls26TestToken); status != 400 || body["error"] != "unsupported_tool" {
		t.Fatal(status, body)
	}
	assertNoDeviceWebSocketFrame(t, client)
}

func TestLS26ControlSilentContextProbesOnlyRealCatalogACK(t *testing.T) {
	srv, hs, _ := newLS26ControlServer(t)
	client, session := ls26Connect(t, srv, hs.URL)
	srv.twins.UpdateLastSeen(session.TenantID, session.DeviceID, time.Now().Add(-time.Hour))
	// A POST cannot turn a stale observation into permission to set volume.
	req := ls26Request(session, "silent-write-rejected", "ls.set_volume")
	if status, body := ls26HTTP(t, hs.URL, "POST", ls26Base+"/operations", req, ls26TestToken); status != 503 || body["error"] != "device_offline" {
		t.Fatal(status, body)
	}
	done := make(chan map[string]any, 1)
	go func() { _, body := ls26HTTP(t, hs.URL, "GET", ls26Base+"/context", nil, ls26TestToken); done <- body }()
	frame := client.readJSON(t)["data"].(map[string]any)
	if frame["method"] != "tools/list" {
		t.Fatalf("silent context must only probe catalog, got %+v", frame)
	}
	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"tools/list","result":{"tools":[{"name":"ls.get_device_info","inputSchema":{"type":"object"}}]}}`, frame["id"]))
	body := <-done
	ack, found := srv.commands.Get(session.TenantID, frame["id"].(string))
	if !found || ack.AcknowledgedAt.IsZero() || body["online"] != true || body["session_id"] != session.ID || body["last_seen_at"] != ack.AcknowledgedAt.UTC().Format(time.RFC3339Nano) || body["catalog_observed_at"] != body["last_seen_at"] {
		t.Fatalf("must expose actual matched ACK time, got %+v; ack %+v", body, ack)
	}
	assertNoDeviceWebSocketFrame(t, client)
}

func TestLS26ControlSilentProbeFailsClosedWithoutCurrentReply(t *testing.T) {
	for _, scenario := range []string{"unmatched_reply", "epoch_replaced", "session_replaced"} {
		t.Run(scenario, func(t *testing.T) {
			srv, hs, _ := newLS26ControlServer(t)
			client, session := ls26Connect(t, srv, hs.URL)
			stale := time.Now().Add(-time.Hour).UTC()
			srv.twins.UpdateLastSeen(session.TenantID, session.DeviceID, stale)
			ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
			defer cancel()
			type reply struct {
				current ls26Context
				failure *ls26Error
			}
			done := make(chan reply, 1)
			go func() { c, _, e := srv.ls26Current(ctx, ls26TestGrant(), true); done <- reply{c, e} }()
			frame := client.readJSON(t)["data"].(map[string]any)
			if frame["method"] != "tools/list" {
				t.Fatal(frame)
			}
			id := frame["id"]
			switch scenario {
			case "unmatched_reply":
				id = "unmatched-catalog-response"
			case "epoch_replaced":
				session.controlMu.Lock()
				session.controlEpoch++
				session.controlMu.Unlock()
			case "session_replaced":
				srv.twins.MarkOnline(testConfig().Binding, "replacement-session", "trace-replacement", time.Now())
			}
			client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"tools/list","result":{"tools":[{"name":"ls.get_device_info"}]}}`, id))
			result := <-done
			if result.failure == nil || result.current.Online || result.current.SessionID != "" || result.current.CatalogObservedAt != "" || result.current.LastSeenAt != stale.Format(time.RFC3339Nano) {
				t.Fatalf("failed probe cannot refresh identity or time: %+v, %+v", result.current, result.failure)
			}
		})
	}
}

func TestLS26ControlSilentContextNeverSelectsReplacementSession(t *testing.T) {
	srv, hs, _ := newLS26ControlServer(t)
	client, session := ls26Connect(t, srv, hs.URL)
	srv.twins.MarkOnline(testConfig().Binding, "missing-replacement-session", "trace-replacement", time.Now().Add(-time.Hour))
	status, body := ls26HTTP(t, hs.URL, "GET", ls26Base+"/context", nil, ls26TestToken)
	if status != 200 || body["online"] != false || body["session_id"] != "" {
		t.Fatal(status, body)
	}
	if session.controlConnection() == nil {
		t.Fatal("test needs an existing but superseded socket")
	}
	assertNoDeviceWebSocketFrame(t, client)
}

func TestLS26ControlDeadlineAfterReservationNeverWritesDevice(t *testing.T) {
	srv, hs, store := newLS26ControlServer(t)
	client, session := ls26Connect(t, srv, hs.URL)
	store.onReserve = func() { time.Sleep(90 * time.Millisecond) }
	req := ls26Request(session, "expired-after-intent", "ls.set_volume")
	req.DeadlineAt = time.Now().Add(50 * time.Millisecond).UTC().Format(time.RFC3339Nano)
	status, body := ls26HTTP(t, hs.URL, "POST", ls26Base+"/operations", req, ls26TestToken)
	op := body["operation"].(map[string]any)
	if status != 200 || op["status"] != "failed" || op["reason"] != "deadline_expired" || op["not_dispatched"] != true {
		t.Fatal(status, body)
	}
	assertNoDeviceWebSocketFrame(t, client)
}

func TestLS26ControlPersistenceFailureLeavesOriginalIntentUnknown(t *testing.T) {
	srv, hs, store := newLS26ControlServer(t)
	client, session := ls26Connect(t, srv, hs.URL)
	store.finishError = true
	req := ls26Request(session, "ack-not-durable", "ls.set_volume")
	done := make(chan map[string]any, 1)
	go func() {
		_, body := ls26HTTP(t, hs.URL, "POST", ls26Base+"/operations", req, ls26TestToken)
		done <- body
	}()
	frame := client.readJSON(t)["data"].(map[string]any)
	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"tools/call","result":{"tool":"ls.set_volume","content":[{"type":"text","text":"已设置音量为30%%"}]}}`, frame["id"]))
	if op := (<-done)["operation"].(map[string]any); op["status"] != "unknown" || op["device_received"] != nil {
		t.Fatal(op)
	}
	if status, body := ls26HTTP(t, hs.URL, "POST", ls26Base+"/operations", req, ls26TestToken); status != 200 || body["operation"].(map[string]any)["status"] != "unknown" {
		t.Fatal(status, body)
	}
	assertNoDeviceWebSocketFrame(t, client)
}

func TestLS26ControlConcurrentSameActionHasOnePhysicalDispatch(t *testing.T) {
	srv, hs, _ := newLS26ControlServer(t)
	client, session := ls26Connect(t, srv, hs.URL)
	req := ls26Request(session, "concurrent-action", "ls.set_volume")
	done := make(chan map[string]any, 8)
	for range 8 {
		go func() {
			_, body := ls26HTTP(t, hs.URL, "POST", ls26Base+"/operations", req, ls26TestToken)
			done <- body
		}()
	}
	frame := client.readJSON(t)["data"].(map[string]any)
	if frame["id"] != req.ActionID {
		t.Fatal(frame)
	}
	client.writeText(t, fmt.Sprintf(`{"id":%q,"action":"mcp","method":"tools/call","result":{"tool":"ls.set_volume","content":[{"type":"text","text":"已设置音量为30%%"}]}}`, req.ActionID))
	for range 8 {
		if op := (<-done)["operation"].(map[string]any); op["status"] != "device_received" && op["status"] != "unknown" {
			t.Fatal(op)
		}
	}
	assertNoDeviceWebSocketFrame(t, client)
}
