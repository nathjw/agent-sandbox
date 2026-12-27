package main

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tailscale.com/ipn/ipnstate"
	"tailscale.com/types/key"
)

func TestPeerTransport(t *testing.T) {
	ip := netip.MustParseAddr("192.0.2.1")
	peer := &ipnstate.PeerStatus{TailscaleIPs: []netip.Addr{ip}, Relay: "lab"}
	st := &ipnstate.Status{Peer: map[key.NodePublic]*ipnstate.PeerStatus{{}: peer}}
	if peerTransport(st, ip) != "unknown" {
		t.Fatal("idle peer counts as a transfer")
	}
	peer.RxBytes = 1
	if peerTransport(st, ip) != "derp" || peerTransport(st, netip.MustParseAddr("192.0.2.2")) != "unknown" {
		t.Fatal("expected relay activity for just the matching peer")
	}
	peer.PeerRelay = "some-relay"
	if peerTransport(st, ip) != "peer-relay" {
		t.Fatal("peer relay counts as DERP")
	}
	peer.PeerRelay, peer.CurAddr = "", "192.0.2.1:1234"
	if peerTransport(st, ip) != "direct" {
		t.Fatal("direct connection counts as DERP")
	}
}

func TestParse(t *testing.T) {
	cfg, err := parse([]string{"serve"})
	if err != nil || cfg.mode != "local" || cfg.health != "127.0.0.1:13881" {
		t.Fatalf("unexpected default settings %+v %v", cfg, err)
	}
	for _, args := range [][]string{
		nil, {"serve", "--health", ":8080"}, {"serve", "--health", "0.0.0.0:80"},
		{"serve", "--health", "[::]:80"}, {"serve", "--health", "localhost:99"},
		{"serve", "--health", "127.0.0.1:0"}, {"serve", "--mode", "other"},
		{"serve", "--key-file", "secret"}, {"serve", "--mode", "marker"},
		{"serve", "--mode", "marker", "--hostname", "bad.name", "--key-file", "/secret"},
		{"serve", "--auth-key", "secret"}, {"serve", "secret"},
	} {
		if _, err := parse(args); err == nil || strings.Contains(err.Error(), "secret") {
			t.Error("invalid input accepted or reflected in error")
		}
	}
	if _, err := parse([]string{"serve", "--mode", "marker", "--hostname", "lab-1", "--key-file", "/run/key"}); err != nil {
		t.Fatal(err)
	}
}

func TestEndpoints(t *testing.T) {
	s := &service{marker: "random-marker"}
	for _, tc := range []struct {
		local, ready bool
		path         string
		code         int
	}{
		{true, false, "/livez", 200}, {true, false, "/readyz", 503}, {true, false, "/marker", 503},
		{true, true, "/livez", 200}, {true, true, "/readyz", 200}, {true, true, "/marker", 200},
		{false, true, "/livez", 404}, {false, true, "/readyz", 404}, {false, true, "/marker", 200},
		{false, false, "/marker", 503}, {true, true, "/debug/pprof", 404},
	} {
		s.ready.Store(tc.ready)
		w := httptest.NewRecorder()
		observed := false
		s.handler(tc.local, func(*http.Request) { observed = true }).ServeHTTP(w, httptest.NewRequest("GET", tc.path, nil))
		if observed != (!tc.local && tc.path == "/marker" && tc.code == 200) {
			t.Errorf("%+v unexpected transport observation %t", tc, observed)
		}
		if w.Code != tc.code || strings.Contains(w.Body.String(), s.marker) != (tc.ready && tc.path == "/marker") {
			t.Errorf("%+v got %d %q", tc, w.Code, w.Body)
		}
	}
}

func TestConsumeKey(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "secret")
	const fake = "tskey-auth-test-only"
	for _, tc := range []struct {
		input string
		mode  os.FileMode
	}{
		{"unrelated file", 0600}, {"", 0600}, {fake, 0644},
		{fake + " other", 0600}, {fake + strings.Repeat("a", 4096), 0600},
	} {
		if err := os.WriteFile(path, []byte(tc.input), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, tc.mode); err != nil {
			t.Fatal(err)
		}
		if _, err := consumeKey(path); err == nil || strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), fake) {
			t.Error("invalid file accepted or details disclosed")
		}
		if _, err := os.Stat(path); err != nil {
			t.Error("removed unrelated file")
		}
	}
	if err := os.WriteFile(path, []byte(fake+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if _, err := consumeKey(link); err == nil {
		t.Fatal("symlink accepted")
	}
	if key, err := consumeKey(path); err != nil || key != fake {
		t.Fatal("protected file rejected")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Error("key remains on disk")
	}
}

func TestShutdown(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- serve(ctx, ln, new(service).handler(true, nil)) }()
	client := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{Proxy: nil}}
	defer client.CloseIdleConnections()
	resp, err := client.Get("http://" + ln.Addr().String() + "/livez")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	cancel()
	if err := <-result; err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d, shutdown %v", resp.StatusCode, err)
	}
}

func TestAOReadinessDistinguishesFailedStartup(t *testing.T) {
	s := &service{ao: "127.0.0.1:13882"}
	h := s.handler(true, nil)
	check := func(path string, want int) {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != want {
			t.Fatalf("%s got %d, want %d", path, w.Code, want)
		}
	}
	check("/readyz", 503)
	s.failed.Store(true)
	check("/readyz", 500)
	check("/livez", 200)
}
