package httpapi

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"device-gateway/internal/config"
	"device-gateway/internal/observability"
)

func TestDevConsoleIToyViewerProxyPreservesPublicPath(t *testing.T) {
	type forwardedRequest struct {
		path           string
		query          string
		forwardedHost  string
		forwardedProto string
	}
	forwarded := make(chan forwardedRequest, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		forwarded <- forwardedRequest{
			path:           request.URL.Path,
			query:          request.URL.RawQuery,
			forwardedHost:  request.Header.Get("X-Forwarded-Host"),
			forwardedProto: request.Header.Get("X-Forwarded-Proto"),
		}
		writer.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = writer.Write([]byte("<main>Kitty 3D Viewer</main>"))
	}))
	t.Cleanup(upstream.Close)

	cfg := testConfig()
	cfg.Environment = config.EnvironmentDev
	cfg.DevConsoleEnabled = true
	cfg.IToyViewerURL = config.DefaultIToyViewerURL
	cfg.IToyViewerUpstreamURL = upstream.URL
	gateway := NewServer(cfg, observability.New(io.Discard))
	httpServer := httptest.NewServer(gateway.Routes())
	t.Cleanup(func() {
		httpServer.Close()
		_ = gateway.Close()
	})

	response, err := http.Get(httpServer.URL + "/itoy-viewer/itoy-embed?outfit=04-astronaut&color=cream")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK || string(body) != "<main>Kitty 3D Viewer</main>" {
		t.Fatalf("proxy response = status %d body %q", response.StatusCode, body)
	}

	got := <-forwarded
	if got.path != "/itoy-viewer/itoy-embed" || got.query != "outfit=04-astronaut&color=cream" {
		t.Fatalf("forwarded request = %+v", got)
	}
	gatewayURL, err := url.Parse(httpServer.URL)
	if err != nil {
		t.Fatal(err)
	}
	if got.forwardedHost != gatewayURL.Host || got.forwardedProto != "http" {
		t.Fatalf("forwarded origin = host %q proto %q", got.forwardedHost, got.forwardedProto)
	}
}

func TestParseDevConsoleIToyViewerUpstreamRejectsPathAndNonHTTPURL(t *testing.T) {
	for _, raw := range []string{
		"ftp://127.0.0.1:3000",
		"http://127.0.0.1:3000/itoy-viewer",
		"http://127.0.0.1:3000?debug=true",
		"not-a-url",
	} {
		if _, err := parseDevConsoleIToyViewerUpstream(raw); err == nil {
			t.Fatalf("parse %q error = nil, want validation error", raw)
		}
	}
}
