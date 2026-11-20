package httpapi

import (
	"errors"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
)

var errInvalidIToyViewerUpstream = errors.New("iToy Viewer upstream must be an origin-only http or https URL")

// devConsoleIToyViewerProxy makes a locally running iToy Viewer available to
// the HTTPS browser console through /itoy-viewer/. The browser never needs to
// embed the Viewer process's HTTP-only loopback address.
func (s *Server) devConsoleIToyViewerProxy() http.Handler {
	if s == nil {
		return nil
	}
	target, err := parseDevConsoleIToyViewerUpstream(s.config.IToyViewerUpstreamURL)
	if err != nil {
		if strings.TrimSpace(s.config.IToyViewerUpstreamURL) != "" {
			s.warn(nil, "device_gateway.dev_console.itoy_viewer_proxy_disabled", "", map[string]any{
				"error": err.Error(),
			})
		}
		return nil
	}
	if target == nil {
		return nil
	}

	proxy := httputil.NewSingleHostReverseProxy(target)
	originalDirector := proxy.Director
	proxy.Director = func(request *http.Request) {
		originHost := request.Host
		originalDirector(request)
		request.Host = target.Host
		request.Header.Set("X-Forwarded-Host", originHost)
		if request.TLS != nil {
			request.Header.Set("X-Forwarded-Proto", "https")
		} else {
			request.Header.Set("X-Forwarded-Proto", "http")
		}
	}
	proxy.ErrorHandler = func(writer http.ResponseWriter, request *http.Request, proxyErr error) {
		s.warn(request.Context(), "device_gateway.dev_console.itoy_viewer_proxy_failed", "", map[string]any{
			"error": proxyErr.Error(),
		})
		http.Error(writer, "iToy Viewer 暂不可用", http.StatusBadGateway)
	}
	return proxy
}

func parseDevConsoleIToyViewerUpstream(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	target, err := url.ParseRequestURI(raw)
	if err != nil || target.Scheme == "" || target.Host == "" {
		return nil, errInvalidIToyViewerUpstream
	}
	if target.Scheme != "http" && target.Scheme != "https" {
		return nil, errInvalidIToyViewerUpstream
	}
	if (target.Path != "" && target.Path != "/") || target.RawQuery != "" || target.Fragment != "" {
		return nil, errInvalidIToyViewerUpstream
	}
	return target, nil
}
