package deviceregistry

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"device-gateway/internal/config"
	"device-gateway/internal/ls26control"
)

const consumerOwnershipAuthority = "consumer_active_binding_v1"

// HTTPConsumerBindingVerifier asks the Consumer authority on every use. It
// never queries Consumer tables through the platform registry or caches a
// successful ownership result. Credentials and remote errors are not exposed.
type HTTPConsumerBindingVerifier struct {
	baseURL string
	token   string
	client  *http.Client
}

var consumerServiceLabel = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
var consumerOwnershipID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,63}$`)

func NewHTTPConsumerBindingVerifier(baseURL, token string) (*HTTPConsumerBindingVerifier, error) {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	u, err := url.Parse(baseURL)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || len(token) < 1 || len(token) > 4096 || strings.ContainsAny(token, "\r\n\t ") {
		return nil, ErrOwnershipVerificationUnavailable
	}
	host := strings.ToLower(u.Hostname())
	privateHTTP := host == "localhost" || consumerServiceLabel.MatchString(host) || strings.HasSuffix(host, ".svc") || strings.HasSuffix(host, ".svc.cluster.local")
	if ip := net.ParseIP(host); ip != nil {
		privateHTTP = ip.IsLoopback() || ip.IsPrivate()
	}
	if u.Scheme != "https" && (u.Scheme != "http" || !privateHTTP) {
		return nil, ErrOwnershipVerificationUnavailable
	}
	// An internal bearer must not follow ambient outbound proxy settings.
	transport := &http.Transport{
		DialContext:       (&net.Dialer{Timeout: 2 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		ForceAttemptHTTP2: true, MaxIdleConns: 4, MaxIdleConnsPerHost: 2,
		IdleConnTimeout: 30 * time.Second, ResponseHeaderTimeout: 2 * time.Second,
		TLSHandshakeTimeout: 2 * time.Second, ExpectContinueTimeout: time.Second,
	}
	return &HTTPConsumerBindingVerifier{baseURL: baseURL, token: token, client: &http.Client{
		Transport: transport, Timeout: 3 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

func (v *HTTPConsumerBindingVerifier) VerifyAccountBinding(ctx context.Context, binding config.Binding, userID string) error {
	if v == nil || v.client == nil || ctx == nil || !consumerOwnershipID.MatchString(userID) || !consumerOwnershipID.MatchString(binding.TenantID) || !consumerOwnershipID.MatchString(binding.ProductID) || !consumerOwnershipID.MatchString(binding.DeviceID) {
		return ErrOwnershipVerificationUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	raw, _ := json.Marshal(struct {
		UserID    string `json:"user_id"`
		TenantID  string `json:"tenant_id"`
		ProductID string `json:"product_id"`
	}{userID, binding.TenantID, binding.ProductID})
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, v.baseURL+"/internal/gateway/v1/devices/"+url.PathEscape(binding.DeviceID)+"/ownership/verify", bytes.NewReader(raw))
	if err != nil {
		return ErrOwnershipVerificationUnavailable
	}
	request.Header.Set("X-Internal-Token", v.token)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Cache-Control", "no-store")
	started := time.Now().UTC()
	response, err := v.client.Do(request)
	if err != nil {
		return ErrOwnershipVerificationUnavailable
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusForbidden || response.StatusCode == http.StatusNotFound {
		return ErrAccountBindingMismatch
	}
	if response.StatusCode != http.StatusOK {
		return ErrOwnershipVerificationUnavailable
	}
	contentType, _, err := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if err != nil || contentType != "application/json" {
		return ErrOwnershipVerificationUnavailable
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, (8<<10)+1))
	if err != nil || len(body) > 8<<10 {
		return ErrOwnershipVerificationUnavailable
	}
	var result struct {
		Authority     string `json:"authority"`
		UserID        string `json:"user_id"`
		TenantID      string `json:"tenant_id"`
		ProductID     string `json:"product_id"`
		DeviceID      string `json:"device_id"`
		Active        bool   `json:"active"`
		UniqueBinding bool   `json:"unique_binding"`
		VerifiedAt    string `json:"verified_at"`
	}
	if ls26control.DecodeStrict(body, &result) != nil || result.Authority != consumerOwnershipAuthority || !result.Active || !result.UniqueBinding {
		return ErrOwnershipVerificationUnavailable
	}
	if result.UserID != userID || result.TenantID != binding.TenantID || result.ProductID != binding.ProductID || result.DeviceID != binding.DeviceID {
		return ErrAccountBindingMismatch
	}
	verified, err := time.Parse(time.RFC3339Nano, result.VerifiedAt)
	now := time.Now().UTC()
	// Permit only one second of clock skew; a historical/cached grant cannot
	// be relabelled as this request's current binding verification.
	if err != nil || verified.Before(started.Add(-time.Second)) || verified.After(now.Add(time.Second)) || now.Sub(verified) > 5*time.Second || ctx.Err() != nil {
		return ErrOwnershipVerificationUnavailable
	}
	return nil
}

func (v *HTTPConsumerBindingVerifier) CloseIdleConnections() {
	if v != nil && v.client != nil {
		v.client.CloseIdleConnections()
	}
}
