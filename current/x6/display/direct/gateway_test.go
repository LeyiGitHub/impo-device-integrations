package main

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"testing"
)

func TestGatewayAPIHostAndPairingPreserved(t *testing.T) {
	for _, path := range []string{"/device-api/v1/devices", "/device-api/v1/refresh"} {
		req, _ := http.NewRequest("POST", "https://gadgets.impo.ai"+path, nil)
		req.Header.Set("Authorization", "Bearer synthetic")
		transport := &http.Transport{DialTLSContext: func(_ context.Context, _, addr string) (net.Conn, error) {
			if addr != gatewayTLSName+":443" {
				t.Errorf("dial address %s", addr)
			}
			a, b := net.Pipe()
			go func() {
				defer b.Close()
				got, err := http.ReadRequest(bufio.NewReader(b))
				if err != nil {
					t.Error(err)
					return
				}
				if got.Host != gatewayTLSName || got.URL.Path != path || got.Header.Get("Authorization") != "Bearer synthetic" {
					t.Errorf("gateway request changed incorrectly")
				}
				io.WriteString(b, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\n{}")
			}()
			return a, nil
		}}
		resp, err := (gatewayTransport{transport}).RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if req.URL.Host != "gadgets.impo.ai" || req.Host != "gadgets.impo.ai" {
			t.Fatal("mutated original request")
		}
	}
}
func TestGatewayRejectsUntrustedAddress(t *testing.T) {
	for _, addr := range []string{"evil.example:443", "gadgets.impo.ai:80", "gadget.itoy.cn:9443"} {
		if c, err := dialGateway(context.Background(), "tcp", addr); err == nil {
			c.Close()
			t.Fatal("accepted", addr)
		}
	}
	req, _ := http.NewRequest("GET", "https://example.com/", nil)
	if _, err := (gatewayTransport{}).RoundTrip(req); err == nil {
		t.Fatal("accepted media host")
	}
}
