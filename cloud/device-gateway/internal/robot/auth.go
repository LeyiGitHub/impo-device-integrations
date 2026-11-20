package robot

import (
	"crypto/hmac"
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

var ErrTokenExpired = errors.New("token is expired")

type TokenRequest struct {
	ProductID string      `json:"productId"`
	DeviceID  string      `json:"deviceId"`
	Curtime   json.Number `json:"curtime"`
	Checksum  string      `json:"checksum"`
}

type TokenPayload struct {
	// SupportRequired is signed registry authority, not a device preference.
	SupportRequired bool   `json:"support_required,omitempty"`
	TenantID        string `json:"tenant_id"`
	ProductID       string `json:"product_id"`
	DeviceID        string `json:"device_id"`
	RobotDeviceID   string `json:"robot_device_id"`
	AgentID         string `json:"agent_id,omitempty"`
	VoiceID         string `json:"voice_id,omitempty"`
	SessionKind     string `json:"session_kind"`
	// DisableVoiceprint is issued only for a browser developer-console session.
	// It is signed with the rest of the binding and cannot change after the
	// WebSocket connection is established.
	DisableVoiceprint bool   `json:"disable_voiceprint,omitempty"`
	IssuedAt          int64  `json:"issued_at"`
	ExpiresAt         int64  `json:"expires_at"`
	TokenID           string `json:"token_id"`
}

func DecodeTokenRequest(r *http.Request) (TokenRequest, error) {
	defer r.Body.Close()
	decoder := json.NewDecoder(io.LimitReader(r.Body, 8*1024))
	decoder.UseNumber()
	var req TokenRequest
	if err := decoder.Decode(&req); err != nil {
		return TokenRequest{}, err
	}
	if strings.TrimSpace(req.DeviceID) == "" ||
		strings.TrimSpace(req.Curtime.String()) == "" {
		return TokenRequest{}, errors.New("token request missing required field")
	}
	return req, nil
}

func ExpectedChecksum(secret, deviceID string, curtime int64) string {
	sum := md5.Sum([]byte(fmt.Sprintf("%s%s%d", secret, deviceID, curtime)))
	return hex.EncodeToString(sum[:])
}

func ValidateChecksum(secret, deviceID string, curtime int64, checksum string) bool {
	expected := ExpectedChecksum(secret, deviceID, curtime)
	return hmac.Equal([]byte(expected), []byte(strings.ToLower(strings.TrimSpace(checksum))))
}

func CurtimeWithinWindow(curtime int64, now time.Time, skew time.Duration) bool {
	if curtime <= 0 {
		return false
	}
	if skew <= 0 {
		skew = 10 * time.Minute
	}
	diff := now.Sub(time.Unix(curtime, 0))
	if diff < 0 {
		diff = -diff
	}
	return diff <= skew
}

func IssueToken(signingKey string, payload TokenPayload) (string, error) {
	if signingKey == "" {
		return "", errors.New("token signing key is required")
	}
	rawPayload, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	encodedPayload := base64.RawURLEncoding.EncodeToString(rawPayload)
	signature := signToken(signingKey, encodedPayload)
	return encodedPayload + "." + signature, nil
}

func VerifyToken(signingKey string, token string, now time.Time) (TokenPayload, error) {
	return verifyToken(signingKey, token, now, true)
}

func VerifyTokenAllowExpired(signingKey string, token string, now time.Time) (TokenPayload, error) {
	return verifyToken(signingKey, token, now, false)
}

func verifyToken(signingKey string, token string, now time.Time, rejectExpired bool) (TokenPayload, error) {
	if signingKey == "" {
		return TokenPayload{}, errors.New("token signing key is required")
	}
	parts := strings.Split(token, ".")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return TokenPayload{}, errors.New("token format is invalid")
	}
	expected := signToken(signingKey, parts[0])
	if !hmac.Equal([]byte(expected), []byte(parts[1])) {
		return TokenPayload{}, errors.New("token signature is invalid")
	}
	rawPayload, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return TokenPayload{}, err
	}
	var payload TokenPayload
	if err := json.Unmarshal(rawPayload, &payload); err != nil {
		return TokenPayload{}, err
	}
	if payload.TenantID == "" || payload.ProductID == "" || payload.DeviceID == "" || payload.RobotDeviceID == "" {
		return TokenPayload{}, errors.New("token payload identity is incomplete")
	}
	if payload.ExpiresAt <= 0 {
		return TokenPayload{}, errors.New("token expiration is invalid")
	}
	if rejectExpired && now.Unix() > payload.ExpiresAt {
		return TokenPayload{}, ErrTokenExpired
	}
	return payload, nil
}

func BearerToken(header string) string {
	const prefix = "Bearer "
	if !strings.HasPrefix(header, prefix) {
		return ""
	}
	return strings.TrimSpace(strings.TrimPrefix(header, prefix))
}

func signToken(signingKey string, encodedPayload string) string {
	mac := hmac.New(sha256.New, []byte(signingKey))
	_, _ = mac.Write([]byte(encodedPayload))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}
