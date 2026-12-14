package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"time"
)

const maxImageBytes = 2 << 20

func publicImageURL(u *url.URL) bool {
	return u.Scheme == "https" && u.Hostname() != "" && u.User == nil && (u.Port() == "" || u.Port() == "443")
}

// Dial the validated public address directly. TLS still verifies the URL hostname.
func dialImage(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip4", host)
	if err != nil {
		return nil, errors.New("image DNS failed")
	}
	shared := netip.MustParsePrefix("100.64.0.0/10")
	var dialer = net.Dialer{Timeout: 5 * time.Second}
	for _, ip := range ips {
		ip = ip.Unmap()
		if !ip.Is4() || !ip.IsGlobalUnicast() || ip.IsPrivate() || shared.Contains(ip) || ip.As4()[0] == 0 {
			continue
		}
		conn, err := dialer.DialContext(ctx, "tcp4", net.JoinHostPort(ip.String(), port))
		if err == nil {
			return conn, nil
		}
	}
	return nil, errors.New("no reachable public image address")
}

func fetchMedia(raw string, out io.Writer, video bool) error {
	kind := "image"
	if video {
		kind = "video"
	}
	return fetchContent(raw, out, kind)
}

func fetchContent(raw string, out io.Writer, kind string) error {
	limit := int64(maxImageBytes)
	timeout := 25 * time.Second
	accept := "image/jpeg, image/png, image/webp"
	if kind == "video" || kind == "audio" {
		limit = 32 << 20
		timeout = 2 * time.Minute
		accept = "video/mp4, application/octet-stream"
		if kind == "audio" {
			accept = "audio/mpeg, audio/mp4, audio/aac, audio/wav, audio/ogg, application/octet-stream"
		}
	}
	u, err := url.Parse(raw)
	if err != nil || len(raw) > 4096 || !publicImageURL(u) {
		return errors.New("invalid image URL")
	}
	client := http.Client{Timeout: timeout, Transport: &http.Transport{DialContext: dialImage, DisableKeepAlives: true},
		CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if len(via) > 3 || !publicImageURL(r.URL) {
				return errors.New("unsupported redirect")
			}
			return nil
		}}
	req, err := http.NewRequest("GET", u.String(), nil)
	if err != nil {
		return errors.New("invalid image request")
	}
	req.Header.Set("Accept", accept)
	resp, err := client.Do(req)
	if err != nil {
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			return errors.New("download_timeout")
		}
		return errors.New("download_unreachable")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("image HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength > limit {
		return errors.New("image too large")
	}
	var written int64
	if kind == "video" {
		var header [12]byte
		if _, err := io.ReadFull(resp.Body, header[:]); err != nil || string(header[4:8]) != "ftyp" {
			return errors.New("invalid MP4")
		}
		if _, err := out.Write(header[:]); err != nil {
			return err
		}
		written = 12
	}
	n, err := io.Copy(out, io.LimitReader(resp.Body, limit-written+1))
	if err != nil || n == 0 || n+written > limit {
		return errors.New("invalid image size or transfer")
	}
	return nil
}
