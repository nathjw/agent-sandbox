package guest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/pkg/sftp"
	gossh "golang.org/x/crypto/ssh"
)

// Client is one SSH/SFTP connection to a guest VM (the guest transports):
// captured
// execs, file push/pull, streaming tails. Dedicated publishers carry an Ed25519 pin in the VM record.
type Client struct {
	addr   string // host:port
	user   string
	signer gossh.Signer
	conn   *gossh.Client
}

// Dial connects (TCP + SSH handshake) as user with the private key bytes.
func Dial(ctx context.Context, host string, port int, user string, privKey []byte) (*Client, error) {
	return dial(ctx, host, port, user, privKey, nil)
}

// PublisherKey accepts exactly one public host key without SSH options.
func PublisherKey(pin string) (gossh.PublicKey, error) {
	host, _, opts, rest, err := gossh.ParseAuthorizedKey([]byte(pin))
	if err != nil || host.Type() != gossh.KeyAlgoED25519 || len(opts) != 0 || len(bytes.TrimSpace(rest)) != 0 {
		return nil, errors.New("expected a single Ed25519 publisher host key from ASB provisioning")
	}
	return host, nil
}

func DialPublisher(ctx context.Context, host string, port int, privKey []byte, pin string) (*Client, error) {
	key, err := PublisherKey(pin)
	if err != nil {
		return nil, err
	}
	return dial(ctx, host, port, "agent", privKey, key)
}

// SSH exposes the authenticated transport for loopback reverse forwarding.
func (c *Client) SSH() *gossh.Client { return c.conn }

func dial(ctx context.Context, host string, port int, user string, privKey []byte, key gossh.PublicKey) (*Client, error) {
	signer, err := gossh.ParsePrivateKey(privKey)
	if err != nil {
		return nil, fmt.Errorf("parse host SSH key: %w", err)
	}
	cfg := &gossh.ClientConfig{
		User:            user,
		Auth:            []gossh.AuthMethod{gossh.PublicKeys(signer)},
		HostKeyCallback: gossh.InsecureIgnoreHostKey(), //nolint:gosec // CLI-managed; name reused across recreates
		Timeout:         15 * time.Second,
	}
	if key != nil {
		cfg.HostKeyCallback = gossh.FixedHostKey(key)
		cfg.HostKeyAlgorithms = []string{gossh.KeyAlgoED25519}
	}
	d := net.Dialer{Timeout: cfg.Timeout}
	conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(host, fmt.Sprintf("%d", port)))
	if err != nil {
		return nil, fmt.Errorf("connect %s: %w", host, err)
	}
	tcpConn := conn.(*net.TCPConn)
	_ = tcpConn.SetKeepAlive(true)
	// 30s TCP keepalive: refreshes the stateful ACL flow entry (idle-session
	// timeout 3600) even when the session is idle (gateway logs
	// tail), so long-lived in-process sessions never idle out of the mgmt path.
	_ = tcpConn.SetKeepAlivePeriod(30 * time.Second)
	// A forwarded port may accept TCP before sshd starts. NewClientConn
	// does not apply ClientConfig.Timeout to an existing connection.
	deadline := time.Now().Add(cfg.Timeout)
	if end, ok := ctx.Deadline(); ok && end.Before(deadline) {
		deadline = end
	}
	_ = conn.SetDeadline(deadline)
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	c, chans, reqs, err := gossh.NewClientConn(conn, net.JoinHostPort(host, fmt.Sprintf("%d", port)), cfg)
	if !stop() {
		return nil, ctx.Err()
	}
	if err == nil {
		err = conn.SetDeadline(time.Time{})
	}
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("ssh handshake %s: %w", host, err)
	}
	return &Client{addr: host, user: user, signer: signer, conn: gossh.NewClient(c, chans, reqs)}, nil
}

// Close terminates the connection.
func (c *Client) Close() error {
	if c.conn != nil {
		return c.conn.Close()
	}
	return nil
}

// RunResult is the captured exec contract:
// RunCaptured(vm, argv|commandString, timeout?) → (exitCode, stdout, stderr).
type RunResult struct {
	ExitCode int
	Stdout   string
	Stderr   string
}

// RunCaptured executes argv on the guest, capturing stdout/stderr. timeout
// elapses → typed GuestCommandTimeout (named VM + duration). Default
// unbounded (per-call opt-in).
func (c *Client) RunCaptured(ctx context.Context, argv []string, timeout time.Duration) (RunResult, error) {
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	sess, err := c.conn.NewSession()
	if err != nil {
		return RunResult{}, fmt.Errorf("open session on %s: %w", c.addr, err)
	}
	defer sess.Close()

	type outcome struct {
		res RunResult
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		var stdout, stderr stringsB
		sess.Stdout = &stdout
		sess.Stderr = &stderr
		code := 0
		err := sess.Start(joinSSHCommand(argv)) // ssh exec: ONE string for the guest shell
		if err != nil {
			done <- outcome{err: fmt.Errorf("start %v on %s: %w", argv, c.addr, err)}
			return
		}
		err = sess.Wait()
		if err == nil {
			done <- outcome{res: RunResult{ExitCode: 0, Stdout: stdout.String(), Stderr: stderr.String()}}
			return
		}
		var ee *gossh.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitStatus()
			done <- outcome{res: RunResult{ExitCode: code, Stdout: stdout.String(), Stderr: stderr.String()}}
			return
		}
		done <- outcome{err: fmt.Errorf("wait %v on %s: %w", argv, c.addr, err)}
	}()
	select {
	case o := <-done:
		return o.res, o.err
	case <-ctx.Done():
		_ = sess.Close()
		if ctxErr := ctx.Err(); errors.Is(ctxErr, context.DeadlineExceeded) {
			return RunResult{}, &GuestCommandTimeoutError{VM: c.addr, Duration: timeout.String()}
		}
		return RunResult{}, ctx.Err()
	}
}

// RunStreaming executes cmd, invoking onLine per stdout line (in-process log
// tails). Returns when the command exits.
func (c *Client) RunStreaming(ctx context.Context, command string, onLine func(line string)) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	sess, err := c.conn.NewSession()
	if err != nil {
		return 0, fmt.Errorf("open session on %s: %w", c.addr, err)
	}
	defer sess.Close()
	stopCancel := context.AfterFunc(ctx, func() { _ = sess.Close() })
	defer stopCancel()
	pipe, err := sess.StdoutPipe()
	if err != nil {
		return 0, err
	}
	if err := sess.Start(command); err != nil {
		return 0, fmt.Errorf("start %q on %s: %w", command, c.addr, err)
	}
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		var pending []byte
		tmp := make([]byte, 4096)
		for {
			n, err := pipe.Read(tmp)
			if n > 0 {
				pending = append(pending, tmp[:n]...)
				for {
					idx := indexByte(pending, '\n')
					if idx < 0 {
						break
					}
					line := string(pending[:idx])
					pending = pending[idx+1:]
					if onLine != nil {
						onLine(line)
					}
				}
			}
			if err != nil {
				if len(pending) > 0 && onLine != nil {
					onLine(string(pending))
				}
				return
			}
		}
	}()
	waitErr := sess.Wait()
	<-readerDone
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if waitErr == nil {
		return 0, nil
	}
	var ee *gossh.ExitError
	if errors.As(waitErr, &ee) {
		return ee.ExitStatus(), nil
	}
	return 0, fmt.Errorf("streaming %q on %s: %w", command, c.addr, waitErr)
}

func indexByte(b []byte, c byte) int {
	for i := range b {
		if b[i] == c {
			return i
		}
	}
	return -1
}

// stringsB is a tiny bytes→string accumulator (avoids importing bytes+strings).
type stringsB struct{ b []byte }

func (w *stringsB) Write(p []byte) (int, error) { w.b = append(w.b, p...); return len(p), nil }
func (w *stringsB) String() string              { return string(w.b) }

// ---- Staged push/pull (staged-finalize contract) ----

// PushOpt tunes PushFile/PushText.
type PushOpt struct {
	Mode              string // e.g. "0644"; empty = no chmod
	Owner             string // e.g. "root:proxy"; empty = no chown
	RestrictedHostTmp bool   // 0600 host temp (secret bytes inline)
}

// PushText pushes content bytes → guest finalPath via staged finalize:
// host temp `asb-push-<hex>` (0600 when restricted) → SFTP upload to
// /tmp/asb-push-<hex> → sudo mv → chmod → chown (when given).
func (c *Client) PushText(ctx context.Context, content []byte, finalPath string, opt PushOpt) error {
	return c.PushFile(ctx, content, finalPath, opt)
}

// PushFile is the same staged contract (content or hostPath bytes). The
// staging file /tmp/asb-push-<hex> may hold SECRET bytes (restricted pushes)
// — every failure path best-effort `rm -f`s it, so it is never left behind in
// the guest (staged-finalize + redaction).
func (c *Client) PushFile(ctx context.Context, content []byte, finalPath string, opt PushOpt) error {
	staging := "/tmp/asb-push-" + randHex(8)
	// best-effort cleanup on a FRESH context: the failure may be the caller's
	// deadline/cancel, which would otherwise cancel the rm too.
	cleanupCtx, cancelCleanup := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancelCleanup()
	cleanup := func() {
		_, _ = c.RunCaptured(cleanupCtx, PlainAgentArgs("rm -f "+shellQuote(staging)), 15*time.Second)
	}
	sftpC, err := sftp.NewClient(c.conn)
	if err != nil {
		return fmt.Errorf("sftp on %s: %w", c.addr, err)
	}
	defer sftpC.Close()
	// Restricted staging: the staging FILE mode is set BEFORE bytes
	// land (the flag ensures secret include bytes never sit
	// world-readable in /tmp during the upload). 0600 via sftp Chmod on
	// the fresh handle; umask cannot shrink it, only widen.
	remote, err := sftpC.Create(staging)
	if err != nil {
		// Create may have left a fresh (empty) file behind — still remove it
		cleanup()
		return fmt.Errorf("create staging %s on %s: %w", staging, c.addr, err)
	}
	if opt.RestrictedHostTmp {
		if err := remote.Chmod(0o600); err != nil {
			_ = remote.Close()
			cleanup()
			return fmt.Errorf("chmod staging %s on %s: %w", staging, c.addr, err)
		}
	}
	if _, err := remote.Write(content); err != nil {
		_ = remote.Close()
		cleanup() // partial SECRET bytes — never left in /tmp
		return fmt.Errorf("write staging: %w", err)
	}
	if err := remote.Close(); err != nil {
		cleanup()
		return err
	}
	// finalize: mkdir parent → mv → chmod → chown (single root shell; staging
	// makes it atomic). The parent mkdir is required for nested seeds (e.g.
	// agent-home/plugins/x.tsx) — flat agent-home files already had their dir.
	finalize := fmt.Sprintf("sudo mkdir -p %s && sudo mv %s %s",
		shellQuote(guestDirOf(finalPath)), shellQuote(staging), shellQuote(finalPath))
	if opt.Mode != "" {
		finalize += fmt.Sprintf(" && sudo chmod %s %s", opt.Mode, shellQuote(finalPath))
	}
	if opt.Owner != "" {
		finalize += fmt.Sprintf(" && sudo chown %s %s", opt.Owner, shellQuote(finalPath))
	}
	res, err := c.RunCaptured(ctx, PlainAgentArgs(finalize), 60*time.Second)
	if err != nil {
		cleanup() // mv never ran — the staging file is still in /tmp
		return err
	}
	if res.ExitCode != 0 {
		cleanup() // mv failed — the staging file is still in /tmp
		return fmt.Errorf("finalize push to %s: exit %d: %s", finalPath, res.ExitCode, res.Stderr)
	}
	return nil
}

// guestDirOf is the parent directory of a guest path (POSIX; used by the
// push finalize's parent mkdir).
func guestDirOf(p string) string {
	i := strings.LastIndexByte(p, '/')
	if i < 0 {
		return "."
	}
	if i == 0 {
		return "/"
	}
	return p[:i]
}

// Pull downloads guestPath → hostPath with size-verify (the check is
// bytes, not exit code — stat guest size before, compare after).
func (c *Client) Pull(ctx context.Context, guestPath, hostPath string) error {
	sftpC, err := sftp.NewClient(c.conn)
	if err != nil {
		return fmt.Errorf("sftp on %s: %w", c.addr, err)
	}
	defer sftpC.Close()
	info, err := sftpC.Stat(guestPath)
	if err != nil {
		return fmt.Errorf("stat %s on %s: %w", guestPath, c.addr, err)
	}
	want := info.Size()
	remote, err := sftpC.Open(guestPath)
	if err != nil {
		return fmt.Errorf("open %s: %w", guestPath, err)
	}
	defer remote.Close()
	if err := os.MkdirAll(filepath.Dir(hostPath), 0o755); err != nil {
		return err
	}
	out, err := os.Create(hostPath)
	if err != nil {
		return err
	}
	defer out.Close()
	n, err := io.Copy(out, remote)
	if err != nil {
		return fmt.Errorf("download %s: %w", guestPath, err)
	}
	if n != want {
		return fmt.Errorf("size verify %s: got %d bytes, want %d", guestPath, n, want)
	}
	return nil
}

// Reachable reports whether the TCP+SSH channel is live (probe).
func (c *Client) Reachable(ctx context.Context) error {
	res, err := c.RunCaptured(ctx, DirectAgentArgs("true"), 10*time.Second)
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("probe exit %d", res.ExitCode)
	}
	return nil
}

// RunProbe reads a small response on a dedicated connection. Closing the
// connection on cancellation also interrupts a blocked SSH channel open.
func (c *Client) RunProbe(ctx context.Context, argv []string) ([]byte, error) {
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	defer stop()
	sess, err := c.conn.NewSession()
	if err != nil {
		return nil, err
	}
	defer sess.Close()
	out, err := sess.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := sess.Start(joinSSHCommand(argv)); err != nil {
		return nil, err
	}
	const limit = 8192
	data, err := io.ReadAll(io.LimitReader(out, limit+1))
	if err != nil {
		return nil, err
	}
	if len(data) > limit {
		return nil, errors.New("guest probe response exceeds limit")
	}
	return data, sess.Wait()
}
