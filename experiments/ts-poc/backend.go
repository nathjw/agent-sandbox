package main

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

// The fixture has one authority and a small read-only API. The host and
// gateway independently enforce the same single TCP destination.
type backend struct {
	target    url.URL
	transport *http.Transport
	proxy     *httputil.ReverseProxy
	slots     chan struct{}
}

func backendTarget(raw string) (url.URL, error) {
	bad := errors.New("backend requires an HTTP or HTTPS private lab IPv4 address on port 18189")
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return url.URL{}, bad
	}
	addr, err := netip.ParseAddrPort(u.Host)
	if err != nil || addr.Port() != 18189 || !addr.Addr().Is4() || !addr.Addr().IsPrivate() ||
		netip.MustParsePrefix("10.42.0.0/16").Contains(addr.Addr()) ||
		netip.MustParsePrefix("192.168.64.0/23").Contains(addr.Addr()) ||
		raw != u.Scheme+"://"+addr.String() {
		return url.URL{}, bad
	}
	return *u, nil
}

func newBackend(target url.URL) *backend {
	dialer := &net.Dialer{Timeout: 2 * time.Second}
	b := &backend{target: target, slots: make(chan struct{}, 8)}
	b.transport = &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
			if addr != target.Host {
				return nil, errors.New("unexpected fixture address")
			}
			return dialer.DialContext(ctx, "tcp4", target.Host)
		},
		DisableKeepAlives: true, DisableCompression: true, MaxConnsPerHost: cap(b.slots),
		TLSHandshakeTimeout: 3 * time.Second, ResponseHeaderTimeout: 3 * time.Second,
		MaxResponseHeaderBytes: 16384,
	}
	b.proxy = &httputil.ReverseProxy{
		Transport: b.transport, FlushInterval: -1, ErrorLog: log.New(io.Discard, "", 0),
		Rewrite: func(r *httputil.ProxyRequest) {
			out := target
			out.Path = r.In.URL.Path
			r.Out.URL, r.Out.Host = &out, target.Host
			r.Out.Trailer = nil
			r.Out.Header = make(http.Header)
			r.Out.Header.Set("X-ASB-Request-ID", rand.Text())
			if out.Path == "/auth" || strings.HasPrefix(out.Path, "/auth/") {
				r.Out.Header.Set("Authorization", r.In.Header.Get("Authorization"))
			}
		},
		ModifyResponse: func(r *http.Response) error {
			if r.StatusCode < 200 || r.StatusCode >= 300 && r.StatusCode < 400 {
				return errors.New("unexpected fixture response")
			}
			r.Header.Set("Cache-Control", "no-store")
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			http.Error(w, "upstream unavailable", http.StatusBadGateway)
		},
	}
	return b
}

// Check the backend on demand so idle readiness monitoring cannot account for
// any of the marker requests in the independent fixture log.
func (b *backend) ready(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, b.target.String()+"/readyz", nil)
	if err != nil {
		return false
	}
	res, err := b.transport.RoundTrip(req)
	if err != nil {
		return false
	}
	res.Body.Close()
	return res.StatusCode == http.StatusNoContent
}

func (b *backend) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet || r.ContentLength != 0 || len(r.TransferEncoding) != 0 ||
		r.URL.IsAbs() || r.URL.Host != "" || r.RequestURI != r.URL.Path || r.Header.Get("Upgrade") != "" {
		http.Error(w, "invalid fixture request", http.StatusBadRequest)
		return
	}
	limit := 12 * time.Second
	switch r.URL.Path {
	case "/marker", "/auth", "/redirect", "/stream":
	case "/auth/check", "/auth/download", "/auth/ticks":
		if r.TLS == nil {
			http.NotFound(w, r)
			return
		}
		if r.URL.Path == "/auth/download" {
			limit = 90 * time.Second
		} else if r.URL.Path == "/auth/ticks" {
			limit = 135 * time.Second
		}
	default:
		http.NotFound(w, r)
		return
	}
	select {
	case b.slots <- struct{}{}:
		defer func() { <-b.slots }()
	default:
		http.Error(w, "busy", http.StatusServiceUnavailable)
		return
	}
	// Extend the write deadline only for the two fixed transfer fixtures.
	if limit > 12*time.Second {
		if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(limit + 3*time.Second)); err != nil {
			http.Error(w, "transfer deadline unavailable", http.StatusServiceUnavailable)
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), limit)
	defer cancel()
	b.proxy.ServeHTTP(w, r.WithContext(ctx))
}
