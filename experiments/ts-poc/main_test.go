package main

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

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
		s.handler(tc.local).ServeHTTP(w, httptest.NewRequest("GET", tc.path, nil))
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
	go func() { result <- serve(ctx, ln, new(service).handler(true)) }()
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
