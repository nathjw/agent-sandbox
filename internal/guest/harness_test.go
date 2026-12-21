package guest

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/gliderlabs/ssh"
)

func TestDesktopTunnel(t *testing.T) {
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ready") }))
	defer web.Close()
	guestPort := web.Listener.Addr().(*net.TCPAddr).Port
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &ssh.Server{
		ChannelHandlers: map[string]ssh.ChannelHandler{"direct-tcpip": ssh.DirectTCPIPHandler},
		LocalPortForwardingCallback: func(_ ssh.Context, host string, port uint32) bool {
			return host == "127.0.0.1" && int(port) == guestPort
		},
	}
	go srv.Serve(ln)
	defer srv.Close()
	keys, err := EnsureHostKey(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	key, err := os.ReadFile(keys.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	dial := func() *Client {
		client, err := Dial(t.Context(), "127.0.0.1", ln.Addr().(*net.TCPAddr).Port, "agent", key)
		if err != nil {
			t.Fatal(err)
		}
		return client
	}
	announced := false
	if err := dial().ServeHarness(t.Context(), 0, guestPort+1, func(net.Addr) error { announced = true; return errors.New("unexpected ready") }); err == nil || announced {
		t.Fatal("announced an unreachable service")
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	ready := make(chan net.Addr, 1)
	done := make(chan error, 1)
	client := dial()
	go func() {
		done <- client.ServeHarness(ctx, 0, guestPort, func(a net.Addr) error { ready <- a; return nil })
	}()
	var addr net.Addr
	select {
	case addr = <-ready:
	case err := <-done:
		t.Fatal(err)
	case <-time.After(5 * time.Second):
		t.Fatal("no ready signal")
	}
	httpClient := http.Client{Timeout: 3 * time.Second}
	resp, err := httpClient.Get("http://" + addr.String())
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil || string(data) != "ready" {
		t.Fatal(string(data), err)
	}
	stop()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("tunnel did not close")
	}
	if c, err := net.DialTimeout("tcp", addr.String(), time.Second); err == nil {
		c.Close()
		t.Fatal("port still listening")
	}
}
