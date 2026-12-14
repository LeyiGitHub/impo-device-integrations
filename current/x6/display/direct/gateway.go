package main

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"time"
)

const relayHost = "gadget.itoy.cn"
const gatewayTLSName = "gw.itoy.cn"

// Preserve pairing URLs; rewrite only the validated gateway transport, never media.
type gatewayTransport struct{ inner *http.Transport }

func (t gatewayTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Scheme != "https" || (req.URL.Host != "gadgets.impo.ai" && req.URL.Host != gatewayTLSName) {
		return nil, errors.New("unexpected gateway URL")
	}
	routed := req.Clone(req.Context())
	routed.URL.Host = gatewayTLSName
	routed.Host = gatewayTLSName
	return t.inner.RoundTrip(routed)
}
func newGatewayTransport() http.RoundTripper {
	return gatewayTransport{&http.Transport{DialTLSContext: dialGateway}}
}

// Forced domestic route: failures never silently fall back to the public gateway.
// Try the relay's IPv4 addresses with a short stagger. A stalled
// TLS handshake on one address must not consume the whole reconnect window.
func dialGateway(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || (host != "gadgets.impo.ai" && host != gatewayTLSName) || port != "443" {
		return nil, errors.New("unexpected gateway")
	}
	ctx, cancel := context.WithTimeout(ctx, 18*time.Second)
	defer cancel()
	ips, err := net.DefaultResolver.LookupIP(ctx, "ip4", relayHost)
	if err != nil {
		return nil, err
	}
	type attempt struct {
		conn net.Conn
		err  error
	}
	results := make(chan attempt)
	if len(ips) > 4 {
		ips = ips[:4]
	}
	for i, ip := range ips {
		go func() {
			timer := time.NewTimer(time.Duration(i) * 400 * time.Millisecond)
			defer timer.Stop()
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			}
			d := tls.Dialer{Config: &tls.Config{ServerName: gatewayTLSName, MinVersion: tls.VersionTLS12}}
			c, e := d.DialContext(ctx, "tcp4", net.JoinHostPort(ip.String(), "9443"))
			select {
			case results <- attempt{c, e}:
			case <-ctx.Done():
				if c != nil {
					c.Close()
				}
			}
		}()
	}
	err = errors.New("no gateway address")
	for range ips {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case r := <-results:
			if r.err == nil {
				return r.conn, nil
			}
			err = r.err
		}
	}
	return nil, err
}
