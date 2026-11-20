package ls26control

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"regexp"
	"strings"
	"time"
)

var idPattern = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,128}$`)

func ValidID(s string) bool { return s != "." && s != ".." && idPattern.MatchString(s) }

// Grant is an operator-verified account/device authorization, never caller JSON.
// Provision only after verifying the account ownership in the current platform.
type Grant struct {
	Scope
	GrantID         string `json:"grant_id"`
	SourceNodeID    string `json:"source_node_id"`
	TokenSHA256     string `json:"token_sha256"`
	VerifiedAt      string `json:"verified_at"`
	ExpiresAt       string `json:"expires_at"`
	AllowVolumeSet  bool   `json:"allow_volume_set"`
	AllowSpeechSay  bool   `json:"allow_speech_say"`
	AllowChatUplink bool   `json:"allow_chat_uplink"`
}

func Authenticate(path, authorization string, now time.Time) (Grant, error) {
	var empty Grant
	if !strings.HasPrefix(authorization, "Bearer ") {
		return empty, errors.New("unauthorized")
	}
	token := strings.TrimPrefix(authorization, "Bearer ")
	if len(token) < 32 || len(token) > 512 || strings.ContainsAny(token, " \r\n\t") {
		return empty, errors.New("unauthorized")
	}
	grants, err := loadGrants(path, now)
	if err != nil {
		return empty, err
	}
	hash := sha256.Sum256([]byte(token))
	for _, g := range grants {
		decoded, _ := hex.DecodeString(g.TokenSHA256)
		expires, _ := time.Parse(time.RFC3339Nano, g.ExpiresAt)
		if subtle.ConstantTimeCompare(hash[:], decoded) == 1 && now.Before(expires) {
			return g, nil
		}
	}
	return empty, errors.New("unauthorized")
}

// Select is for an operator-configured exact grant ID inside the Gateway.
// It does not authenticate incoming HTTP callers, who must use Authenticate.
func Select(path, grantID string, now time.Time) (Grant, error) {
	grants, err := loadGrants(path, now)
	if err != nil {
		return Grant{}, err
	}
	for _, g := range grants {
		expires, _ := time.Parse(time.RFC3339Nano, g.ExpiresAt)
		if g.GrantID == grantID && now.Before(expires) {
			return g, nil
		}
	}
	return Grant{}, errors.New("unauthorized")
}

// ConfiguredDeviceID preserves routing isolation after a grant expires. It
// confers no authorization and never returns its token hash or capabilities.
func ConfiguredDeviceID(path, grantID, robotID string, now time.Time) (string, error) {
	identity, err := ConfiguredIdentity(path, grantID, robotID, now)
	return identity.DeviceID, err
}

// ConfiguredIdentity returns only the immutable routing identity, including
// expired grants. It does not confer authorization or expose a token/capability.
func ConfiguredIdentity(path, grantID, robotID string, now time.Time) (Grant, error) {
	grants, err := loadGrants(path, now)
	if err != nil {
		return Grant{}, err
	}
	for _, g := range grants {
		if g.GrantID == grantID && g.RobotDeviceID == robotID {
			return Grant{Scope: g.Scope, SourceNodeID: g.SourceNodeID}, nil
		}
	}
	return Grant{}, errors.New("grant identity unavailable")
}

func loadGrants(path string, now time.Time) ([]Grant, error) {
	var empty []Grant
	f, err := os.Open(path)
	if err != nil {
		return empty, errors.New("grant configuration unavailable")
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 64<<10 {
		return empty, errors.New("grant configuration unavailable")
	}
	raw, err := io.ReadAll(io.LimitReader(f, (64<<10)+1))
	if err != nil || len(raw) > 64<<10 {
		return empty, errors.New("grant configuration unavailable")
	}
	var document struct {
		Version int     `json:"version"`
		Grants  []Grant `json:"grants"`
	}
	if DecodeStrict(raw, &document) != nil || document.Version != 1 || len(document.Grants) == 0 || len(document.Grants) > 16 {
		return empty, errors.New("grant configuration unavailable")
	}
	seenID, seenHash := map[string]bool{}, map[string]bool{}
	for _, g := range document.Grants {
		verified, e1 := time.Parse(time.RFC3339Nano, g.VerifiedAt)
		expires, e2 := time.Parse(time.RFC3339Nano, g.ExpiresAt)
		decoded, e3 := hex.DecodeString(g.TokenSHA256)
		canonicalHash := hex.EncodeToString(decoded)
		if !ValidID(g.GrantID) || !ValidID(g.UserID) || !ValidID(g.TenantID) || !ValidID(g.ProductID) || !ValidID(g.DeviceID) || !ValidID(g.RobotDeviceID) || !ValidID(g.SourceNodeID) || e1 != nil || e2 != nil || e3 != nil || len(decoded) != 32 || verified.After(now) || !expires.After(verified) || expires.Sub(verified) > 24*time.Hour || seenID[g.GrantID] || seenHash[canonicalHash] {
			return empty, errors.New("grant configuration unavailable")
		}
		seenID[g.GrantID], seenHash[canonicalHash] = true, true
	}
	return document.Grants, nil
}
