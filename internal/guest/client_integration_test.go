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
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gliderlabs/ssh"
	"github.com/pkg/sftp"
	gossh "golang.org/x/crypto/ssh"
)

func testPEMEncode(typ string, der []byte) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: der})
}

func pemDecode(raw []byte) (*pem.Block, []byte) {
	b, rest := pem.Decode(raw)
	return b, rest
}

func x509MarshalPKCS8(k interface{}) ([]byte, error) { return x509.MarshalPKCS8PrivateKey(k) }

func x509ParsePKCS8(der []byte) (interface{}, error) { return x509.ParsePKCS8PrivateKey(der) }

// Tier 2a: drive the REAL guest client against an in-process SSH server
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
	testPrivPEM = testPEMEncode("PRIVATE KEY", der)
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

// Captured exec: echo payload, exit code, stderr.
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

// Timeout → typed GuestCommandTimeout.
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

// Streaming onLine callback.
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

// base64 shield payload round-trips through the server (shape 3).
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

// Restricted staging: with RestrictedHostTmp the staging file must be
// chmod'd 0600 BEFORE the bytes land (otherwise secret
// include bytes sit world-readable in /tmp during the whole upload). The
// real client runs against an in-process SFTP server built on the
// request-server API: the handlers RECORD the operation sequence, and the
// assert is (a) a Setstat(0600) on the staging path arrives, (b) BEFORE the
// first Write to it. Windows cannot represent POSIX modes on its FS, so the
// wire contract (not a Stat round-trip) is the portable assertion.
func TestIntegrationPushRestrictedStagingSetattr(t *testing.T) {
	var mu sync.Mutex
	var events []string // "setstat:<path>:<mode>" / "write:<path>:<n>" / "mkdir" etc.
	rec := func(f string, args ...any) {
		mu.Lock()
		events = append(events, fmt.Sprintf(f, args...))
		mu.Unlock()
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &ssh.Server{
		Handler: func(s ssh.Session) {
			argv := s.Command()
			if len(argv) < 3 || argv[0] != "bash" || argv[1] != "-c" {
				fmt.Fprintln(s.Stderr(), "file maintenance must not run login profiles")
				_ = s.Exit(1)
				return
			}
			fmt.Fprintln(s, "done")
		},
		SubsystemHandlers: map[string]ssh.SubsystemHandler{
			"sftp": func(s ssh.Session) {
				handlers := sftp.Handlers{
					FileGet:  &recFileGet{rec: rec},
					FilePut:  &recFilePut{rec: rec},
					FileCmd:  &recFileCmd{rec: rec},
					FileList: &recFileList{rec: rec},
				}
				rs := sftp.NewRequestServer(s, handlers)
				_ = rs.Serve()
			},
		},
		PublicKeyHandler: func(ctx ssh.Context, key ssh.PublicKey) bool {
			return key.Type() == testPub.Type() && string(key.Marshal()) == string(testPub.Marshal())
		},
	}
	go srv.Serve(ln)
	t.Cleanup(func() { _ = srv.Close() })

	c := testClient(t, ln.Addr().String(), mustPriv(t))
	if err := c.PushText(context.Background(), []byte("SECRETBYTES"), "/data/secret.conf",
		PushOpt{Mode: "0600", RestrictedHostTmp: true}); err != nil {
		t.Fatalf("PushText restricted: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	var setattrIdx, writeIdx = -1, -1
	for i, ev := range events {
		if setattrIdx < 0 && strings.HasPrefix(ev, "setstat:") {
			setattrIdx = i
		}
		if writeIdx < 0 && strings.HasPrefix(ev, "write:") {
			writeIdx = i
		}
	}
	if setattrIdx < 0 {
		t.Fatalf("no Setstat recorded (RestrictedHostTmp still dead); events: %v", events)
	}
	if !strings.Contains(events[setattrIdx], "mode=600") {
		t.Errorf("Setstat mode = %q, want mode=600 (0600)", events[setattrIdx])
	}
	if writeIdx >= 0 && writeIdx < setattrIdx {
		t.Errorf("write preceded the 0600 chmod (bytes exposed before restriction): %v", events)
	}
}

// ---- recording sftp handlers (request-server API) ----

type recFileCmd struct{ rec func(string, ...any) }

func (f *recFileCmd) Filecmd(r *sftp.Request) error {
	switch r.Method {
	case "Setstat":
		f.rec("setstat:%s:mode=%o", r.Filepath, r.Attributes().Mode)
	}
	return nil
}

type recFilePut struct {
	rec func(string, ...any)
}

func (f *recFilePut) Filewrite(r *sftp.Request) (io.WriterAt, error) {
	// "open-for-write" ≠ bytes: the actual data arrivals are recorded by the
	// WriterAt below (the staging file exists but is EMPTY until the chmod).
	f.rec("openw:%s", r.Filepath)
	return &recWriterAt{path: r.Filepath, rec: f.rec}, nil
}

type recWriterAt struct {
	path string
	rec  func(string, ...any)
}

func (w *recWriterAt) WriteAt(p []byte, off int64) (int, error) {
	w.rec("write:%s:%d", w.path, len(p))
	return len(p), nil
}

type recFileGet struct{ rec func(string, ...any) }

func (f *recFileGet) Fileread(r *sftp.Request) (io.ReaderAt, error) {
	return strings.NewReader(""), nil
}

type recFileList struct{ rec func(string, ...any) }

func (f *recFileList) Filelist(r *sftp.Request) (sftp.ListerAt, error) {
	return listerAt{}, nil
}

type listerAt struct{}

func (listerAt) ListAt([]os.FileInfo, int64) (int, error) { return 0, io.EOF }

func TestIntegrationStreamingCancellation(t *testing.T) {
	started := make(chan struct{})
	addr := startTestServer(t, testPub, func(s ssh.Session) {
		fmt.Fprintln(s, "stream ready")
		<-s.Context().Done()
	})
	c := testClient(t, addr, mustPriv(t))
	defer c.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := c.RunStreaming(ctx, "tail", func(string) { close(started) })
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("stream never starts")
	}
	cancel()
	select {
	case err := <-done:
		if err != context.Canceled {
			t.Fatalf("stream error=%v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("canceled stream hangs")
	}
}
