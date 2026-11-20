package deviceregistry

import (
	"context"
	"device-gateway/internal/config"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// HTTPPartnerDirectory keeps Platform-owned service grants in the Platform DB.
// Gateway does not need cross-database privileges or a copy of partner records.
type HTTPPartnerDirectory struct {
	URL, Token string
	Client     *http.Client
}
type partnerGrant struct {
	DeviceID        string  `json:"device_id"`
	TenantID        string  `json:"tenant_id"`
	ProductID       string  `json:"product_id"`
	Allowed         bool    `json:"allowed"`
	ExpiresAt       *string `json:"expires_at"`
	SupportRequired bool    `json:"support_required"`
}

var partnerID = regexp.MustCompile(`^dbpi_[a-f0-9]{32}$`)

func NewHTTPPartnerDirectory(url, token string) *HTTPPartnerDirectory {
	return &HTTPPartnerDirectory{URL: strings.TrimRight(url, "/"), Token: token, Client: &http.Client{Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}
func (d *HTTPPartnerDirectory) read(ctx context.Context, id string) (partnerGrant, error) {
	var grant partnerGrant
	if d == nil || d.URL == "" || d.Token == "" || !partnerID.MatchString(id) {
		return grant, ErrServiceUnauthorized
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.URL+"/internal/partner/v1/devices/"+id+"/authorization", nil)
	if err != nil {
		return grant, ErrServiceUnauthorized
	}
	req.Header.Set("X-Internal-Token", d.Token)
	response, err := d.Client.Do(req)
	if err != nil {
		return grant, ErrServiceUnauthorized
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		return grant, ErrServiceUnauthorized
	}
	if json.NewDecoder(io.LimitReader(response.Body, 65536)).Decode(&grant) != nil || grant.DeviceID != id || grant.TenantID == "" || grant.ProductID == "" {
		return partnerGrant{}, ErrServiceUnauthorized
	}
	return grant, nil
}
func (d *HTTPPartnerDirectory) Resolve(ctx context.Context, id string) (config.Binding, error) {
	grant, err := d.read(ctx, id)
	if err != nil {
		return config.Binding{}, err
	}
	return config.Binding{TenantID: grant.TenantID, ProductID: grant.ProductID, DeviceID: grant.DeviceID, RobotDeviceID: grant.DeviceID, SupportRequired: grant.SupportRequired}, nil
}

// ResolvePhysical combines explicitly provisioned physical authentication with
// the current Platform-owned canonical membership. It never changes the chip ID
// or treats possession of an external partner registration ID as authentication.
func (d *HTTPPartnerDirectory) ResolvePhysical(ctx context.Context, identity config.Binding) (config.Binding, error) {
	if !partnerID.MatchString(identity.DeviceID) || identity.RobotDeviceID == "" || len(identity.Secrets) == 0 {
		return config.Binding{}, ErrServiceUnauthorized
	}
	grant, err := d.read(ctx, identity.DeviceID)
	if err != nil || !grant.Allowed || grant.TenantID != identity.TenantID || grant.ProductID != identity.ProductID {
		return config.Binding{}, ErrServiceUnauthorized
	}
	identity.SupportRequired = grant.SupportRequired
	identity.Secrets = append([]string(nil), identity.Secrets...)
	return identity, nil
}
func (d *HTTPPartnerDirectory) ServiceAuthorization(ctx context.Context, binding config.Binding) (time.Time, error) {
	grant, err := d.read(ctx, binding.DeviceID)
	if err != nil || !grant.Allowed || grant.TenantID != binding.TenantID || grant.ProductID != binding.ProductID {
		return time.Time{}, ErrServiceUnauthorized
	}
	if grant.ExpiresAt == nil {
		return time.Time{}, nil
	}
	deadline, err := time.Parse(time.RFC3339Nano, *grant.ExpiresAt)
	if err != nil || !time.Now().UTC().Before(deadline) {
		return time.Time{}, ErrServiceUnauthorized
	}
	return deadline, nil
}
