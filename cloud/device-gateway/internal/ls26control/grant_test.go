package ls26control

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestGrantAuthenticationRevocationExpiryAndPrivateFile(t *testing.T) {
	now := time.Now().UTC()
	token := "independent-test-token-not-a-device-credential"
	hash := sha256.Sum256([]byte(token))
	g := Grant{Scope: Scope{UserID: "user", TenantID: "tenant", ProductID: "product", DeviceID: "device", RobotDeviceID: "robot"}, GrantID: "grant", SourceNodeID: "node", TokenSHA256: hex.EncodeToString(hash[:]), VerifiedAt: now.Add(-time.Hour).Format(time.RFC3339Nano), ExpiresAt: now.Add(time.Hour).Format(time.RFC3339Nano)}
	path := filepath.Join(t.TempDir(), "grant.json")
	write := func(grants []Grant) {
		raw, _ := json.Marshal(map[string]any{"version": 1, "grants": grants})
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write([]Grant{g})
	if found, err := Authenticate(path, "Bearer "+token, now); err != nil || found.Scope != g.Scope {
		t.Fatal("valid grant rejected")
	}
	for _, header := range []string{"", "Bearer wrong-token", "Basic " + token, "Bearer " + token + "\n"} {
		if _, err := Authenticate(path, header, now); err == nil {
			t.Fatal("invalid credential accepted")
		}
	}
	if _, err := Authenticate(path, "Bearer "+token, now.Add(2*time.Hour)); err == nil {
		t.Fatal("expired grant accepted")
	}
	changed := g
	changed.TokenSHA256 = strings.Repeat("0", 64)
	write([]Grant{changed})
	if _, err := Authenticate(path, "Bearer "+token, now); err == nil {
		t.Fatal("revoked credential accepted")
	}
	// The same token cannot ambiguously map to two targets, including hex case.
	changed = g
	changed.GrantID = "other"
	changed.TokenSHA256 = strings.ToUpper(g.TokenSHA256)
	write([]Grant{g, changed})
	if _, err := Authenticate(path, "Bearer "+token, now); err == nil {
		t.Fatal("ambiguous token accepted")
	}
	write([]Grant{g})
	os.Chmod(path, 0644)
	if _, err := Authenticate(path, "Bearer "+token, now); err == nil {
		t.Fatal("public grant file accepted")
	}
}

func TestDigestBindsScopeParametersDeadlineAndSource(t *testing.T) {
	scope := Scope{UserID: "user", TenantID: "tenant", ProductID: "product", DeviceID: "device", RobotDeviceID: "robot"}
	req := Request{ActionID: "action", RequestID: "request", InvokeID: "invoke", SourceNodeID: "node", SessionID: "session", ConnectionEpoch: 1, CatalogVersion: "catalog", DeadlineAt: "2026-11-02T00:00:00Z", ToolName: "ls.set_volume", Arguments: map[string]any{"value": "30"}}
	base := Digest("grant", scope, req)
	for _, change := range []func(*Request){func(r *Request) { r.Arguments = map[string]any{"value": "31"} }, func(r *Request) { r.DeadlineAt = "2026-11-02T00:00:01Z" }, func(r *Request) { r.SourceNodeID = "other" }, func(r *Request) { r.ConnectionEpoch++ }} {
		different := req
		change(&different)
		if Digest("grant", scope, different) == base {
			t.Fatal("changed operation binding accepted")
		}
	}
	scope.UserID = "other"
	if Digest("grant", scope, req) == base {
		t.Fatal("changed caller scope accepted")
	}
}
