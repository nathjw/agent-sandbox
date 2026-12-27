package main

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestBackendTarget(t *testing.T) {
	base := []string{"serve", "--mode", "backend", "--hostname", "lab", "--key-file", "/run/input"}
	for _, origin := range []string{"", "http://host:18189", "http://127.0.0.1:18189", "http://192.168.65.1:18189",
		"http://10.42.2.2:18189", "http://10.0.1.2:18190", "http://10.0.1.2:18189/path",
		"http://user:secret@10.0.1.2:18189", "ftp://10.0.1.2:18189", "https://10.0.1.2:18189?x",
		"http://[fd00::1]:18189", "https://192.0.2.1:18189"} {
		if _, err := parse(append(base, "--backend", origin)); err == nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("invalid origin accepted or reflected in error")
		}
	}
	for _, origin := range []string{"http://10.0.1.2:18189", "https://172.16.0.2:18189"} {
		c, err := parse(append(base, "--backend", origin))
		if err != nil || c.target.String() != origin {
			t.Fatal("valid origin rejected")
		}
		if _, err := parse([]string{"serve", "--backend", origin}); err == nil {
			t.Fatal("local mode accepts backend")
		}
	}
}

func TestPrivateAddressOutput(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "address")
	ip := netip.MustParseAddr("192.0.2.10")
	if err := writeAddress(path, ip); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	fi, statErr := os.Stat(path)
	if err != nil || statErr != nil || fi.Mode().Perm() != 0600 || string(b) != ip.String()+"\n" {
		t.Fatal("incorrect private address output")
	}
	if writeAddress(path, ip) == nil {
		t.Fatal("overwrote existing output")
	}
	if err := os.Chmod(dir, 0755); err != nil || writeAddress(path+"2", ip) == nil {
		t.Fatal("accepted shared directory")
	}
}

func fixtureRequest(h http.Handler, method, path string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	req.Host = "different.invalid:1234"
	for _, name := range []string{"Forwarded", "X-Forwarded-Host", "X-Forwarded-For", "X-Real-IP",
		"Tailscale-User-Login", "X-ASB-Request-ID", "X-Remote-User", "Cookie", "Authorization"} {
		req.Header.Set(name, "untrusted")
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func TestFixedBackend(t *testing.T) {
	var calls atomic.Int32
	requests := make(chan *http.Request, 4)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path {
		case "/readyz":
			if r.Method != "HEAD" {
				t.Error("incorrect readiness method")
			}
			w.WriteHeader(204)
		case "/marker":
			requests <- r
			io.WriteString(w, "marker")
		case "/stream":
			io.WriteString(w, "one")
			w.(http.Flusher).Flush()
			io.WriteString(w, "two")
		case "/redirect":
			http.Redirect(w, r, "/marker", 302)
		case "/auth":
			w.WriteHeader(401)
		default:
			t.Error("unexpected upstream path")
		}
	}))
	defer up.Close()
	target, _ := url.Parse(up.URL)
	s := &service{backend: newBackend(*target)}
	local, remote := s.handler(true, nil), s.handler(false, nil)
	if fixtureRequest(remote, "GET", "/marker").Code != 503 || calls.Load() != 0 {
		t.Fatal("contacted upstream before readiness")
	}
	s.ready.Store(true)
	for _, tc := range [][2]string{
		{"CONNECT", "other.invalid:443"}, {"POST", "/marker"}, {"GET", "http://other.invalid/marker"},
		{"GET", "/marker?url=http://other.invalid"}, {"GET", "/%6darker"}, {"GET", "/readyz"},
		{"GET", "/livez"}, {"GET", "/debug/pprof"},
		{"GET", "/auth/check"}, {"GET", "/auth/download"}, {"GET", "/auth/ticks"},
	} {
		if code := fixtureRequest(remote, tc[0], tc[1]).Code; code < 400 || calls.Load() != 0 {
			t.Fatalf("unexpected path or method passed through %v", tc)
		}
	}
	for _, tc := range []struct {
		handler http.Handler
		path    string
		code    int
	}{{local, "/readyz", 200}, {remote, "/marker", 200}, {remote, "/stream", 200},
		{remote, "/auth", 401}, {remote, "/redirect", 502}} {
		w := fixtureRequest(tc.handler, "GET", tc.path)
		if w.Code != tc.code || w.Header().Get("Location") != "" ||
			tc.path == "/stream" && (!w.Flushed || w.Body.String() != "onetwo") {
			t.Fatalf("%s response %d", tc.path, w.Code)
		}
	}
	if calls.Load() != 5 || len(requests) != 1 {
		t.Fatal("unexpected upstream call count")
	}
	r := <-requests
	if r.Host != target.Host || len(r.Header.Get("X-ASB-Request-ID")) != 26 {
		t.Fatal("upstream authority or request ID incorrect")
	}
	for _, vs := range r.Header {
		if strings.Contains(fmt.Sprint(vs), "untrusted") {
			t.Fatal("client-supplied identity forwarded")
		}
	}
	for range cap(s.backend.slots) {
		s.backend.slots <- struct{}{}
	}
	if fixtureRequest(remote, "GET", "/marker").Code != 503 || calls.Load() != 5 {
		t.Fatal("concurrency limit")
	}
	<-s.backend.slots
	up.Close()
	if fixtureRequest(local, "GET", "/readyz").Code != 503 || fixtureRequest(remote, "GET", "/marker").Code != 502 {
		t.Fatal("unexpected result with upstream offline")
	}
}

func TestTransferRoutesRequireTLS(t *testing.T) {
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "Basic fixture" || len(r.Header.Get("X-ASB-Request-ID")) != 26 {
			t.Error("expected fixture login and fresh request ID")
		}
		io.WriteString(w, r.URL.Path)
	}))
	defer up.Close()
	target, _ := url.Parse(up.URL)
	b := newBackend(*target)
	pub := httptest.NewTLSServer(b)
	defer pub.Close()
	for _, path := range []string{"/auth/check", "/auth/download", "/auth/ticks", "/auth/other"} {
		req, err := http.NewRequest("GET", pub.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Basic fixture")
		res, err := pub.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		if path == "/auth/other" {
			if res.StatusCode != 404 {
				t.Fatal("unexpected fixture route")
			}
		} else if err != nil || res.StatusCode != 200 || string(body) != path {
			t.Fatalf("%s returned %d", path, res.StatusCode)
		}
	}
	if calls.Load() != 3 {
		t.Fatal("unexpected transfer count")
	}
}

func TestBackendTLS(t *testing.T) {
	up := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(204)
	}))
	defer up.Close()
	target, _ := url.Parse(up.URL)
	b := newBackend(*target)
	if b.ready(t.Context()) {
		t.Fatal("untrusted TLS accepted")
	}
	pool := x509.NewCertPool()
	pool.AddCert(up.Certificate())
	b = newBackend(*target)
	b.transport.TLSClientConfig = &tls.Config{RootCAs: pool}
	if !b.ready(t.Context()) {
		t.Fatal("trusted TLS rejected")
	}
}
