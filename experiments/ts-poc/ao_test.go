package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nathjw/agent-sandbox/internal/aobridge"
)

func TestAOOnlyManagedHTTPS(t *testing.T) {
	args := []string{"serve", "--mode", "ao", "--hostname", "demo", "--key-file", "/run/input"}
	if _, err := parse(args); err == nil {
		t.Fatal("accepted cleartext")
	}
	args = append(args, "--https", "--state-dir", "/data/node")
	if _, err := parse(args); err != nil {
		t.Fatal(err)
	}
	for _, flags := range [][]string{{"--health", aobridge.GuestAddress}, {"--backend", "http://127.0.0.1:9000"}, {"--address-file", "/run/output"}} {
		if _, err := parse(append(args, flags...)); err == nil {
			t.Fatalf("accepted %v", flags)
		}
	}
}

func TestAOStream(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	testAO(t, ln, (&net.Dialer{}).DialContext)
}

// Run over both ordinary TCP and the local test DERP. The bridge and the
// phone independently verify identity on the socket that carries pairing.
func testAO(t *testing.T, ln net.Listener, dial func(context.Context, string, string) (net.Conn, error)) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	const identity = `{"hostId":"alpha","apiVersion":1}`
	const challenge = `{"code":"BAD_PASSWORD"}`
	const register = `{"name":"AO Android","platform":"android"}`
	const token = "aod_" + "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	proceed := make(chan struct{})
	requests := make(chan string, 16)
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- r.RemoteAddr
		auth := r.Header.Get("Authorization")
		if auth != "" && (r.Header.Get("X-AO-Expected-Host-ID") != "alpha" || r.Header.Get("X-Request-ID") != "request-id") {
			t.Error("missing AO headers")
		}
		switch r.RequestURI {
		case "/api/v1/identity":
			if auth != "" {
				t.Error("identity carries credentials")
			}
			io.WriteString(w, identity)
		case "/healthz":
			if auth != "" {
				t.Error("challenge carries credentials")
			}
			w.WriteHeader(401)
			io.WriteString(w, challenge)
		case "/api/v1/remote-host/devices":
			b, _ := io.ReadAll(r.Body)
			if r.Method != "POST" || auth != "Bearer A1B2C3D4" || string(b) != register {
				t.Error("registration changed")
			}
			fmt.Fprintf(w, `{"hostId":"alpha","token":"%s"}`, token)
		case "/api/v1/upload":
			if r.Method != "PUT" || auth != "Bearer "+token {
				t.Error("upload changed")
			}
			b, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error("upload failed")
			}
			w.Write(b)
		case "/api/v1/events?after=latest":
			if r.Method != "GET" || auth != "Bearer "+token {
				t.Error("event request changed")
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: first\n\n")
			w.(http.Flusher).Flush()
			select {
			case <-ctx.Done():
			case <-proceed:
				fmt.Fprint(w, "data: next\n\n")
			}
		default:
			t.Errorf("unexpected path %s", r.RequestURI)
		}
	}))
	defer daemon.Close()
	port := daemon.Listener.Addr().(*net.TCPAddr).Port
	bridge, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &service{ao: bridge.Addr().String()}
	s.ready.Store(true)
	fixture := httptest.NewTLSServer(http.NotFoundHandler())
	defer fixture.Close()
	roots := x509.NewCertPool()
	roots.AddCert(fixture.Certificate())
	keyDER, err := x509.MarshalPKCS8PrivateKey(fixture.TLS.Certificates[0].PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	cert := managedCertificate{"example.com", &testCertificates{t: t, name: "example.com",
		cert: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: fixture.Certificate().Raw}),
		key:  pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}),
	}}
	done := make(chan error, 2)
	go func() { done <- aobridge.Serve(ctx, bridge, aobridge.Handler(port, "alpha")) }()
	go func() { done <- s.serveAO(ctx, cert.listener(ln), "example.com") }()
	defer func() {
		cancel()
		for range 2 {
			select {
			case err := <-done:
				if err != nil {
					t.Error(err)
				}
			case <-time.After(3 * time.Second):
				t.Error("forwarder fails to stop")
			}
		}
	}()
	check := func(path string, want int) {
		w := httptest.NewRecorder()
		s.handler(true, nil).ServeHTTP(w, httptest.NewRequestWithContext(ctx, "GET", path, nil))
		if w.Code != want {
			t.Fatalf("local %s: %d", path, w.Code)
		}
	}
	check("/livez", 200)
	check("/marker", 404)
	check("/api/v1/identity", 404)
	check("/readyz", 200)
	<-requests
	<-requests
	client := &http.Client{Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: roots, ServerName: "example.com"},
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return dial(ctx, "tcp", ln.Addr().String())
		},
	}}
	defer client.CloseIdleConnections()
	do := func(method, path, bearer, body string, status int) io.ReadCloser {
		req, err := http.NewRequestWithContext(ctx, method, "https://example.com"+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
			req.Header.Set("X-AO-Expected-Host-ID", "alpha")
			req.Header.Set("X-Request-ID", "request-id")
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != status {
			t.Fatalf("status %d on %s", resp.StatusCode, path)
		}
		return resp.Body
	}
	read := func(body io.ReadCloser, want string) {
		b, err := io.ReadAll(body)
		body.Close()
		if err != nil || !bytes.Equal(b, []byte(want)) {
			t.Fatalf("response bytes %d want %d, error %v", len(b), len(want), err)
		}
	}
	read(do("GET", "/api/v1/identity", "", "", 200), identity)
	read(do("GET", "/healthz", "", "", 401), challenge)
	read(do("POST", "/api/v1/remote-host/devices", "A1B2C3D4", register, 200), `{"hostId":"alpha","token":"`+token+`"}`)
	payload := strings.Repeat("\x00\xfftest", 32768)
	read(do("PUT", "/api/v1/upload", token, payload, 200), payload)
	stream := do("GET", "/api/v1/events?after=latest", token, "", 200)
	defer stream.Close()
	r := bufio.NewReader(stream)
	if line, err := r.ReadString('\n'); err != nil || line != "data: first\n" {
		t.Fatal("first event unavailable before EOF")
	}
	close(proceed)
	if rest, err := io.ReadAll(r); err != nil || string(rest) != "\ndata: next\n\n" {
		t.Fatal("incomplete stream")
	}
	if len(requests) != 7 {
		t.Fatalf("wanted two host probes and five mobile requests, got %d", len(requests))
	}
	addr := <-requests
	for len(requests) > 0 {
		if <-requests != addr {
			t.Fatal("daemon socket changed after verification")
		}
	}
	daemon.CloseClientConnections()
	daemon.Close()
	check("/readyz", 503)
	check("/livez", 200)
}
