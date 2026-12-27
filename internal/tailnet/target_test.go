package tailnet

import (
	"context"
	"crypto/ed25519"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"asb/internal/aobridge"
	"asb/internal/guest"
	"asb/internal/harnesses"

	server "github.com/gliderlabs/ssh"
	"golang.org/x/crypto/ssh"
)

func TestTailnetEndpoint(t *testing.T) {
	if u, err := endpoint("machine", "machine.tailnet.ts.net\n"); err != nil || u != "https://machine.tailnet.ts.net" {
		t.Fatalf("endpoint %s %v", u, err)
	}
	for _, value := range []string{"other.tailnet.ts.net", "machine.tailnet.ts.net.invalid", "machine.tailnet.ts.net\nextra", "machine.tailnet.ts.net/path", "machine.tailnet.ts.net:443"} {
		if _, err := endpoint("machine", value); err == nil {
			t.Errorf("accepted %q", value)
		}
	}
}

func sshIdentity(t *testing.T) (ssh.Signer, []byte) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.MarshalPrivateKey(priv, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	return signer, pem.EncodeToMemory(key)
}

// Two sibling servers accept the same management identity. Check that
// only the one with the provisioned host key receives the bootstrap.
func TestPublisherPinnedTransport(t *testing.T) {
	client, priv := sshIdentity(t)
	host, _ := sshIdentity(t)
	sibling, _ := sshIdentity(t)
	pin := string(ssh.MarshalAuthorizedKey(host.PublicKey()))
	path := filepath.Join(t.TempDir(), "bootstrap")
	const input = "tskey-auth-synthetic"
	if err := os.WriteFile(path, []byte(input), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		status                string
		signer                ssh.Signer
		installed, ok, staged bool
	}{
		{"new", sibling, false, false, false},
		{"new", host, false, true, true},
		{"new", host, true, false, false},
		{"retained", host, true, true, false},
		{"pending", host, false, true, false},
		{"invalid", host, false, false, false},
	} {
		t.Run(tc.status, func(t *testing.T) {
			ln, err := net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			var staged = make(chan bool, 1)
			srv := &server.Server{HostSigners: []server.Signer{tc.signer},
				PublicKeyHandler: func(ctx server.Context, k server.PublicKey) bool { return server.KeysEqual(k, client.PublicKey()) },
				Handler: func(s server.Session) {
					if s.RawCommand() == stageKey {
						b, err := io.ReadAll(s)
						staged <- string(b) == input && err == nil
						return
					}
					fmt.Fprintln(s, tc.status)
				},
			}
			go srv.Serve(ln)
			defer srv.Close()
			c, err := guest.DialPublisher(t.Context(), "127.0.0.1", ln.Addr().(*net.TCPAddr).Port, priv, pin)
			if err == nil {
				defer c.Close()
				if tc.signer == sibling {
					t.Fatal("sibling accepted the pin")
				}
				err = Prepare(t.Context(), c, path, tc.installed)
			}
			if (err == nil) != tc.ok {
				t.Fatalf("preparation err=%v", err)
			}
			if (len(staged) > 0) != tc.staged || tc.staged && !<-staged {
				t.Fatal("unexpected key transfer")
			}
		})
	}
}

func TestTailnetTarget(t *testing.T) {
	ao := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/identity":
			io.WriteString(w, `{"hostId":"fixture","apiVersion":1}`)
		case "/healthz":
			w.WriteHeader(401)
			io.WriteString(w, `{"code":"BAD_PASSWORD"}`)
		default:
			w.WriteHeader(404)
		}
	}))
	defer ao.Close()
	port := ao.Listener.Addr().(*net.TCPAddr).Port
	for _, alias := range []string{"", "worker"} {
		t.Run("alias="+alias, func(t *testing.T) {
			if alias != "" {
				serveSSH(t, port)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
			defer cancel()
			var actual int
			err := WithTarget(ctx, harnesses.Tailnet{SSH: alias, Port: port}, func(ctx context.Context, p int, id string) error {
				actual = p
				if id != "fixture" || (p == port) != (alias == "") {
					t.Fatal("wrong verified target")
				}
				c, _, err := aobridge.Secondary(ctx, p, id)
				if err != nil {
					return err
				}
				return c.Close()
			})
			if err != nil || actual == 0 {
				t.Fatalf("connection failed: %v", err)
			}
			if alias != "" {
				c, err := net.DialTimeout("tcp4", fmt.Sprintf("127.0.0.1:%d", actual), time.Second)
				if err == nil {
					c.Close()
					t.Fatal("SSH tunnel survived foreground session")
				}
			}
		})
	}
}

func serveSSH(t *testing.T, aoPort int) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX ssh wrapper")
	}
	sshPath, err := exec.LookPath("ssh")
	if err != nil {
		t.Skip("OpenSSH unavailable")
	}
	host, _ := sshIdentity(t)
	client, key := sshIdentity(t)
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &server.Server{HostSigners: []server.Signer{host},
		PublicKeyHandler:            func(ctx server.Context, k server.PublicKey) bool { return server.KeysEqual(k, client.PublicKey()) },
		LocalPortForwardingCallback: func(ctx server.Context, h string, p uint32) bool { return h == "127.0.0.1" && p == uint32(aoPort) },
		ChannelHandlers:             map[string]server.ChannelHandler{"direct-tcpip": server.DirectTCPIPHandler},
	}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	dir := t.TempDir()
	write := func(name, s string, mode os.FileMode) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(s), mode); err != nil {
			t.Fatal(err)
		}
	}
	port := ln.Addr().(*net.TCPAddr).Port
	write("identity", string(key), 0600)
	write("known", fmt.Sprintf("[127.0.0.1]:%d %s", port, ssh.MarshalAuthorizedKey(host.PublicKey())), 0600)
	write("config", fmt.Sprintf("Host worker\n HostName 127.0.0.1\n Port %d\n IdentityFile \"%s/identity\"\n UserKnownHostsFile \"%s/known\"\n IdentitiesOnly yes\n IdentityAgent none\n", port, dir, dir), 0600)
	write("ssh", "#!/bin/sh\nexec \"$TEST_SSH\" -F \"$TEST_DIR/config\" \"$@\"\n", 0700)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TEST_SSH", sshPath)
	t.Setenv("TEST_DIR", dir)
}
