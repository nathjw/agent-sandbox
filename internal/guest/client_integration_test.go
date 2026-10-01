//go:build integration

package guest

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gliderlabs/ssh"
	gossh "golang.org/x/crypto/ssh"
)

func pemEncode(typ string, der []byte) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: der})
}

func pemDecode(raw []byte) (*pem.Block, []byte) {
	b, rest := pem.Decode(raw)
	return b, rest
}

func x509MarshalPKCS8(k interface{}) ([]byte, error) { return x509.MarshalPKCS8PrivateKey(k) }

func x509ParsePKCS8(der []byte) (interface{}, error) { return x509.ParsePKCS8PrivateKey(der) }

// §22 tier 2a: drive the REAL guest client against an in-process SSH server
// (gliderlabs/ssh) with an in-memory authorized key.
func startTestServer(t *testing.T, pubKey gossh.PublicKey, handler ssh.Handler) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &ssh.Server{
		Handler: handler,
	}
	if pubKey != nil {
		srv.PublicKeyHandler = func(ctx ssh.Context, key ssh.PublicKey) bool {
			return key.Type() == pubKey.Type() && string(key.Marshal()) == string(pubKey.Marshal())
		}
	}
	go srv.Serve(ln)
	t.Cleanup(func() { _ = srv.Close() })
	return ln.Addr().String()
}

func testClient(t *testing.T, addr string, priv ed25519.PrivateKey) *Client {
	t.Helper()
	signer, err := gossh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &gossh.ClientConfig{
		User:            "agent",
		Auth:            []gossh.AuthMethod{gossh.PublicKeys(signer)},
		HostKeyCallback: gossh.InsecureIgnoreHostKey(), //nolint:gosec // test
		Timeout:         5 * time.Second,
	}
	host, portStr, _ := net.SplitHostPort(addr)
	var port int
	fmt.Sscanf(portStr, "%d", &port)
	_ = cfg
	c, err := Dial(context.Background(), host, port, "agent", pemBytesOf(t, signer))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func pemBytesOf(t *testing.T, signer gossh.Signer) []byte {
	t.Helper()
	_ = signer // the client parses the PEM directly
	return testPrivPEM
}

var testPrivPEM []byte
var testPub gossh.PublicKey

func TestMain(m *testing.M) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	// PKCS#8 PEM for the client
	der, err := x509MarshalPKCS8(priv)
	if err != nil {
		panic(err)
	}
	testPrivPEM = pemEncode("PRIVATE KEY", der)
	// wire pubkey for the server
	pubWire, err := openSSHPubkey(pub)
	if err != nil {
		panic(err)
	}
	parsed, _, _, _, err := gossh.ParseAuthorizedKey([]byte(pubWire + " x\n"))
	if err != nil {
		panic(err)
	}
	testPub = parsed
	os.Exit(m.Run())
}

// Captured exec: echo payload, exit code, stderr (§22).
func TestIntegrationRunCaptured(t *testing.T) {
	addr := startTestServer(t, testPub, func(s ssh.Session) {
		cmd := s.Command()
		if len(cmd) >= 3 && cmd[0] == "bash" && cmd[1] == "-lc" {
			inner := cmd[2]
			// direct-agent form wraps in POSIX quotes; strip them
			inner = strings.TrimPrefix(inner, "'")
			inner = strings.TrimSuffix(inner, "'")
			inner = strings.ReplaceAll(inner, `'\'`, `'`)
			switch {
			case strings.Contains(inner, "echo-ok"):
				fmt.Fprintln(s, "payload-ok")
			case strings.Contains(inner, "exit-7"):
				fmt.Fprintln(s.Stderr(), "boom")
				s.Exit(7)
			default:
				fmt.Fprintln(s, "echo:"+inner)
			}
			return
		}
		fmt.Fprintln(s, "argv:"+strings.Join(cmd, "|"))
	})
	c := testClient(t, addr, mustPriv(t))
	res, err := c.RunCaptured(context.Background(), DirectAgentArgs("echo-ok"), 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 0 || !strings.Contains(res.Stdout, "payload-ok") {
		t.Errorf("res = %+v", res)
	}
	// exit code + stderr propagate
	res, err = c.RunCaptured(context.Background(), DirectAgentArgs("exit-7"), 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 7 || !strings.Contains(res.Stderr, "boom") {
		t.Errorf("res = %+v", res)
	}
}

func mustPriv(t *testing.T) ed25519.PrivateKey {
	t.Helper()
	block, _ := pemDecode(testPrivPEM)
	k, err := x509ParsePKCS8(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	return k.(ed25519.PrivateKey)
}

// Timeout → typed GuestCommandTimeout (§09).
func TestIntegrationGuestCommandTimeout(t *testing.T) {
	addr := startTestServer(t, testPub, func(s ssh.Session) {
		time.Sleep(2 * time.Second)
		fmt.Fprintln(s, "late")
	})
	c := testClient(t, addr, mustPriv(t))
	_, err := c.RunCaptured(context.Background(), DirectAgentArgs("sleepy"), 300*time.Millisecond)
	var te *GuestCommandTimeoutError
	if err == nil {
		t.Fatal("expected timeout error")
	}
	if !strings.Contains(err.Error(), "timed out") {
		t.Errorf("err = %v", err)
	}
	ok := asType(err, &te)
	if !ok {
		t.Errorf("typed error expected, got %T", err)
	}
}

func asType(err error, target **GuestCommandTimeoutError) bool {
	if e, ok := err.(*GuestCommandTimeoutError); ok {
		*target = e
		return true
	}
	return false
}

// Streaming onLine callback (§22).
func TestIntegrationStreaming(t *testing.T) {
	addr := startTestServer(t, testPub, func(s ssh.Session) {
		for i := 1; i <= 3; i++ {
			fmt.Fprintf(s, "line-%d\n", i)
		}
	})
	c := testClient(t, addr, mustPriv(t))
	var lines []string
	code, err := c.RunStreaming(context.Background(), "tail", func(l string) { lines = append(lines, l) })
	if err != nil || code != 0 {
		t.Fatalf("stream: %v code=%d", err, code)
	}
	if len(lines) != 3 || lines[0] != "line-1" || lines[2] != "line-3" {
		t.Errorf("lines = %v", lines)
	}
}

// Invocation shapes arrive at the far side (assert the exact argv/commands).
func TestIntegrationShapesArrive(t *testing.T) {
	addr := startTestServer(t, testPub, func(s ssh.Session) {
		fmt.Fprintln(s, "ARGV:"+strings.Join(s.Command(), "\x1f"))
	})
	c := testClient(t, addr, mustPriv(t))
	// shape 1
	res, err := c.RunCaptured(context.Background(),
		RootBashScriptInvocation("script.sh", "body", "a1", "a2"), 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Join([]string{"sudo", "bash", "-c", "body", "script.sh", "a1", "a2"}, "\x1f")
	if !strings.Contains(res.Stdout, want) {
		t.Errorf("shape1 far side: %q want %q", res.Stdout, want)
	}
	// shape 2
	res, err = c.RunCaptured(context.Background(), AgentExecArgs("inner"), 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	want = strings.Join([]string{"sudo", "-iu", "agent", "bash", "-lc", "inner"}, "\x1f")
	if !strings.Contains(res.Stdout, want) {
		t.Errorf("shape2 far side: %q want %q", res.Stdout, want)
	}
}

// base64 shield payload round-trips through the server (§09 shape 3).
func TestIntegrationBase64Shield(t *testing.T) {
	addr := startTestServer(t, testPub, func(s ssh.Session) {
		cmd := s.Command()
		// the far side sees ONE bash -lc command containing echo <b64> | ...
		if len(cmd) == 3 && cmd[0] == "bash" {
			inner := strings.Trim(cmd[2], "'")
			var b64 string
			fields := strings.Fields(inner)
			for i, part := range fields {
				if part == "echo" && i+1 < len(fields) {
					b64 = fields[i+1]
				}
			}
			raw, err := base64.StdEncoding.DecodeString(b64)
			if err != nil {
				fmt.Fprintf(s, "B64ERR:%v", err)
				return
			}
			fmt.Fprintf(s, "DECODED:%s", raw)
			return
		}
		fmt.Fprintln(s, "unexpected")
	})
	c := testClient(t, addr, mustPriv(t))
	body := "line one\nline two"
	res, err := c.RunCaptured(context.Background(),
		DirectAgentArgs(Base64Shielded(body, "a1")), 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Stdout, "DECODED:line one\nline two") {
		t.Errorf("shield payload: %q", res.Stdout)
	}
}
