//go:build ts_omit_udptransport

package main

import (
	"bytes"
	"context"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"tailscale.com/ipn/store/mem"
	"tailscale.com/tsnet"
	"tailscale.com/tstest/integration"
	"tailscale.com/tstest/integration/testcontrol"
	"tailscale.com/types/logger"
)

// Both peers and the coordination and relay servers run locally. This tests
// the release transport and handler, independently of Squid and live grants.
func TestLocalRelay(t *testing.T) {
	for _, k := range []string{"TS_AUTHKEY", "TS_AUTH_KEY", "TS_CLIENT_SECRET", "TS_CLIENT_ID", "TS_ID_TOKEN", "TS_AUDIENCE"} {
		t.Setenv(k, "")
	}
	control := &testcontrol.Server{
		DERPMap: integration.RunDERPAndSTUN(t, logger.Discard, "127.0.0.1"),
		Logf:    logger.Discard,
	}
	control.HTTPTestServer = httptest.NewUnstartedServer(control)
	control.HTTPTestServer.Start()
	defer control.HTTPTestServer.Close()
	newNode := func(name string) *tsnet.Server {
		return &tsnet.Server{
			Hostname: name, Dir: t.TempDir(), Ephemeral: true, Store: new(mem.Store),
			ControlURL: control.HTTPTestServer.URL, UserLogf: logger.Discard, Logf: logger.Discard,
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	var journal bytes.Buffer
	writer, flags := log.Writer(), log.Flags()
	log.SetOutput(&journal)
	log.SetFlags(0)
	defer func() {
		log.SetOutput(writer)
		log.SetFlags(flags)
		if !t.Failed() && strings.TrimSpace(journal.String()) != "marker peer transport=derp" {
			t.Error("expected only a redacted DERP observation for the remote marker")
		}
	}()
	s := &service{marker: "relay-fixture"}
	pub := newNode("publisher")
	result := make(chan error, 1)
	go func() { result <- s.publish(ctx, pub) }()
	defer func() {
		cancel()
		if err := <-result; err != nil {
			t.Error(err)
		}
		if s.ready.Load() {
			t.Error("still ready after shutdown")
		}
	}()
	for !s.ready.Load() {
		select {
		case <-ctx.Done():
			t.Fatal("publisher startup timed out")
		case <-time.After(20 * time.Millisecond):
		}
	}
	peer := newNode("client")
	defer peer.Close()
	if _, err := peer.Up(ctx); err != nil {
		t.Fatal(err)
	}
	ip, _ := pub.TailscaleIPs()
	client := &http.Client{Transport: &http.Transport{DialContext: peer.Dial}}
	defer client.CloseIdleConnections()
	for _, path := range []string{"/marker", "/livez", "/readyz"} {
		req, err := http.NewRequestWithContext(ctx, "GET", "http://"+ip.String()+":8443"+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if path == "/marker" {
			if resp.StatusCode != http.StatusOK || string(body) != s.marker+"\n" {
				t.Fatalf("unexpected marker response %d %q", resp.StatusCode, body)
			}
		} else if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s reachable over tailnet", path)
		}
	}
	ao, err := pub.Listen("tcp", ":443")
	if err != nil {
		t.Fatal(err)
	}
	testAO(t, ao, func(ctx context.Context, network, _ string) (net.Conn, error) {
		return peer.Dial(ctx, network, ip.String()+":443")
	})
	lc, err := peer.LocalClient()
	if err != nil {
		t.Fatal(err)
	}
	st, err := lc.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Peer) != 1 {
		t.Fatal("expected one peer")
	}
	for _, p := range st.Peer {
		if p.CurAddr != "" || p.Relay != "test" || p.RxBytes == 0 {
			t.Errorf("expected traffic via the local relay, got relay=%q direct=%t rx=%d", p.Relay, p.CurAddr != "", p.RxBytes)
		}
	}
}
