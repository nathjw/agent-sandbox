package app

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"asb/internal/artifacts"
	"asb/internal/guest"
)

// GuestAdapter implements create.GuestDeps + the runtime channel surface for
// one VM (sandbox or gateway) over the in-process SSH client.
type GuestAdapter struct {
	PublisherHostKey string
	VMName           string
	Key              []byte // host private key PEM
	Warnf            func(format string, args ...any)
	// TemplateLogDir enables live provisioning output and full host log copies.
	TemplateLogDir string
	// TemplateProgress receives concise activity updates during provisioning.
	TemplateProgress func(string)

	// ResolveIP returns the VM's management IPv4 from the provider
	// (after any detached netplan apply the management address must be
	// re-resolved before every SSH attempt — seedless clones keep the
	// template hostname, so the provider's management DNS-suffix name is NOT
	// reliable for the CLI transport).
	ResolveIP func(vm string) (string, error)

	// resolveWarned keeps the "no provider IP" log to ONE line per adapter
	// (the wait loops call dialTarget every 2 s; an unthrottled line would
	// bury the log in ~60 identical entries).
	resolveWarned bool
}

// dialTarget resolves the SSH dial target for vmName: the reported
// mgmt IP when a resolver is wired, else the DNS name under the provider's
// management DNS suffix (the provider is the single source of truth for
// the suffix; template builds, where the hostname IS the VM name). Seedless
// clones never register that name — dialing it on a clone spins to timeout
// or (worse) handshakes the WRONG VM (a clone shares the template's baked
// host key, so auth succeeds against it). Returns (host, host:port).
func (g *GuestAdapter) dialTarget(vmName string) (string, string) {
	host := vmName + dnsSuffix()
	if g.ResolveIP != nil {
		ip, err := g.ResolveIP(vmName)
		if err == nil && ip != "" {
			host = ip
		} else if !g.resolveWarned {
			// The name fallback is only meaningful where the provider has a
			// management DNS domain (Hyper-V); on an IP-only backend the dial
			// below fails with a resolver error, and THIS line is the reason.
			g.resolveWarned = true
			Logf("dial %s: no provider IP (ip=%q err=%v) — falling back to the DNS name", vmName, ip, err)
		}
	}
	h, p := guest.SSHHostPort(host)
	return host, net.JoinHostPort(h, fmt.Sprint(p))
}

// Connect dials the VM's management address (agent user +
// re-resolution): the provider-reported IPv4 when a resolver is wired, else
// the DNS name under the provider's management DNS suffix (template builds,
// where the hostname IS the VM name).
func (g *GuestAdapter) connect(ctx context.Context) (*guest.Client, error) {
	// The mgmt DHCP lease renews after netplan applies; KVP may lag the
	// change — retry the resolve+dial a few times before giving up. When the
	// provider has NO management DNS suffix (libvirt: IP-only) the
	// resolver is the ONLY dial target — a bare VM name cannot resolve — so
	// poll the resolver for the lease to appear instead (~45 s: a fresh
	// clone's first DHCP and a post-netplan-apply lease renew both fit).
	attempts := 3
	if dnsSuffix() == "" {
		attempts = 15
	}
	var lastErr error
	for attempt := 0; attempt < attempts; attempt++ {
		host, _ := g.dialTarget(g.VMName)
		host, port := guest.SSHHostPort(host)
		var c *guest.Client
		var err error
		if g.PublisherHostKey != "" {
			c, err = guest.DialPublisher(ctx, host, port, g.Key, g.PublisherHostKey)
			if err != nil {
				return nil, err
			}
		} else {
			c, err = guest.Dial(ctx, host, port, "agent", g.Key)
		}
		if err == nil {
			return c, nil
		}
		lastErr = err
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(3 * time.Second):
		}
	}
	return nil, lastErr
}

// WaitSSH polls until SSH answers (template build + reconnects). The
// TCP probe AND the SSH handshake dial the SAME target — the resolved host
// (the mgmt address is re-resolved before every attempt; a handshake on
// the bare DNS name would, on seedless clones, spin to full timeout or
// handshake the wrong VM — the template has the same
// baked key, so auth succeeds against it).
func (g *GuestAdapter) WaitSSH(ctx context.Context, vmName string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	var lastErr error
	for time.Now().Before(deadline) {
		host, addr := g.dialTarget(vmName)
		conn, err := net.DialTimeout("tcp", addr, 3*time.Second)
		if err == nil {
			_ = conn.Close()
			// TCP up: try a real SSH handshake with the CLI key
			host, port := guest.SSHHostPort(host)
			c, err := guest.Dial(ctx, host, port, "agent", g.Key)
			if err == nil {
				_ = c.Close()
				return nil
			}
			lastErr = err
		} else {
			lastErr = err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
	return fmt.Errorf("ssh wait %s timed out after %s: %v", vmName, timeout, lastErr)
}

// WaitCloudInit waits cloud-init terminal state: exit 0 =
// clean; exit 2 = degraded-done → warn + continue; else failure + diagnostics.
func (g *GuestAdapter) WaitCloudInit(ctx context.Context, vmName string, timeout time.Duration) (bool, bool, string, error) {
	if err := g.WaitSSH(ctx, vmName, timeout); err != nil {
		return false, false, "", err
	}
	c, err := g.connect(ctx)
	if err != nil {
		return false, false, "", err
	}
	defer c.Close()
	return g.waitCloudInit(ctx, c, vmName, timeout)
}

type cloudInitClient interface {
	RunCaptured(context.Context, []string, time.Duration) (guest.RunResult, error)
	RunStreaming(context.Context, string, func(string)) (int, error)
}

func (g *GuestAdapter) waitCloudInit(ctx context.Context, c cloudInitClient, vmName string, timeout time.Duration) (bool, bool, string, error) {
	ctx, cancelWait := context.WithTimeout(ctx, timeout)
	defer cancelWait()
	deadline := time.Now().Add(timeout)
	if g.TemplateLogDir != "" {
		streamCtx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		progressDone := make(chan struct{})
		var mu sync.Mutex
		latest := "waiting for guest output"
		go func() {
			defer close(progressDone)
			if g.TemplateProgress == nil {
				return
			}
			start := time.Now()
			ticker := time.NewTicker(15 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-streamCtx.Done():
					return
				case <-ticker.C:
					mu.Lock()
					activity := latest
					mu.Unlock()
					g.TemplateProgress(fmt.Sprintf("%s: provisioning (%s): %s", vmName, time.Since(start).Round(time.Second), activity))
				}
			}
		}()
		go func() {
			defer close(done)
			_, err := c.RunStreaming(streamCtx, "sudo tail -n +1 -F /var/log/cloud-init-output.log 2>&1", func(line string) {
				Logf("guest=%s cloud-init> %s", vmName, line)
				debugConsolef("[%s cloud-init] %s", vmName, line)
				if activity := cloudInitActivity(line); activity != "" {
					mu.Lock()
					latest = activity
					mu.Unlock()
				}
			})
			if err != nil && streamCtx.Err() == nil {
				Logf("guest=%s cloud-init stream: %v", vmName, err)
			}
		}()
		defer func() {
			cancel()
			<-done
			<-progressDone
			g.saveCloudInitLogs(c)
		}()
	}
	// cloud-init status --wait can race the status file (exit 1 while a run
	// is mid-flight); poll for a TERMINAL status (done|degraded|error) before
	// trusting the exit code (exit 0 clean; exit 2 degraded →
	// warn + continue; anything else = failure).
	for {
		res, err := c.RunCaptured(ctx, guest.DirectAgentArgs(
			"sudo cloud-init status --wait 2>&1; echo STATUS_MARKER_$?; sudo cloud-init status 2>&1 | head -2"), timeout)
		if err == nil {
			exitCode := parseStatusMarker(res.Stdout)
			status := statusState(res.Stdout)
			switch {
			case status == "done" && exitCode == 0:
				return true, false, "", nil
			case (status == "done" || status == "degraded") && exitCode == 2:
				long, _ := c.RunCaptured(ctx, guest.DirectAgentArgs("sudo cloud-init status --long"), 30*time.Second)
				return true, true, long.Stdout, nil
			case status == "error":
				diag := captureDiagnostics(c)
				Logf("guest=%s cloud-init failure:\n%s", vmName, diag)
				return false, false, diag, fmt.Errorf("cloud-init finished with errors (exit %d)", exitCode)
			}
			// still running → keep polling
		}
		if time.Now().After(deadline) {
			diag := ""
			if c != nil {
				diag = captureDiagnostics(c)
			}
			return false, false, diag, fmt.Errorf("cloud-init wait timed out after %s", timeout)
		}
		select {
		case <-ctx.Done():
			return false, false, "", ctx.Err()
		case <-time.After(3 * time.Second):
		}
	}
}

func cloudInitActivity(line string) string {
	// Keep terminal control characters and long installer lines out of status UI.
	line = strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return ' '
		}
		return r
	}, line)
	line = strings.Join(strings.Fields(line), " ")
	runes := []rune(line)
	if len(runes) > 160 {
		line = string(runes[:160]) + "…"
	}
	return line
}

// saveCloudInitLogs preserves complete guest logs before template cleanup.
// A fresh context also permits diagnostics after the build is canceled.
func (g *GuestAdapter) saveCloudInitLogs(c cloudInitClient) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := os.MkdirAll(g.TemplateLogDir, 0o700); err != nil {
		Logf("guest=%s save cloud-init logs: %v", g.VMName, err)
		return
	}
	for _, name := range []string{"cloud-init-output.log", "cloud-init.log"} {
		res, err := c.RunCaptured(ctx, guest.DirectAgentArgs("sudo cat /var/log/"+name), 15*time.Second)
		if err == nil && res.ExitCode != 0 {
			err = fmt.Errorf("cat %s: exit %d: %s", name, res.ExitCode, res.Stderr)
		}
		path := filepath.Join(g.TemplateLogDir, g.VMName+"-"+name)
		if err == nil {
			err = os.WriteFile(path, []byte(res.Stdout), 0o600)
		}
		if err != nil {
			Logf("guest=%s save %s: %v", g.VMName, name, err)
			debugConsolef("[%s] save %s: %v", g.VMName, name, err)
		} else {
			Logf("guest=%s log=%s bytes=%d", g.VMName, path, len(res.Stdout))
			debugConsolef("[%s] log saved: %s", g.VMName, path)
		}
	}
}

// parseStatusMarker extracts the `STATUS_MARKER_<n>` sentinel from combined
// output (the --wait exit code, protected from interleaving).
func parseStatusMarker(out string) int {
	idx := strings.Index(out, "STATUS_MARKER_")
	if idx < 0 {
		return -1
	}
	rest := out[idx+len("STATUS_MARKER_"):]
	end := 0
	for end < len(rest) && rest[end] >= '0' && rest[end] <= '9' {
		end++
	}
	if end == 0 {
		return -1 // marker without a number = no code
	}
	n := 0
	for i := 0; i < end; i++ {
		n = n*10 + int(rest[i]-'0')
	}
	return n
}

// statusState maps the status output to done|degraded|error|running.
func statusState(out string) string {
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "status:") {
			v := strings.TrimSpace(strings.TrimPrefix(line, "status:"))
			switch v {
			case "done":
				return "done"
			case "error":
				return "error"
			case "degraded":
				return "degraded"
			}
			return v
		}
		if strings.HasPrefix(line, "extended_status:") {
			v := strings.TrimSpace(strings.TrimPrefix(line, "extended_status:"))
			switch v {
			case "done":
				return "done"
			case "error":
				return "error"
			case "degraded done":
				return "degraded"
			}
		}
	}
	return "running"
}

// captureDiagnostics grabs the failure module + the last 100 lines of the
// cloud-init output log (failure handling).
func captureDiagnostics(c cloudInitClient) string {
	var b strings.Builder
	if res, err := c.RunCaptured(context.Background(),
		guest.DirectAgentArgs("sudo cloud-init status --long 2>&1 || true"), 30*time.Second); err == nil {
		b.WriteString(res.Stdout)
	}
	b.WriteString("\n--- cloud-init-output.log (tail 100) ---\n")
	if res, err := c.RunCaptured(context.Background(),
		guest.DirectAgentArgs("sudo tail -n 100 /var/log/cloud-init-output.log 2>/dev/null || true"), 30*time.Second); err == nil {
		b.WriteString(res.Stdout)
	}
	return b.String()
}

// finalizeInvocation builds the staged-script root exec body: heredoc the
// script, then run it under sudo with agentPackage as argv[1] (the
// guest-agent assertion is provider-specific — "" forwards an explicit empty
// arg, which the script treats as "skip the assertion").
func finalizeInvocation(body, agentPackage string) string {
	return "cat > /tmp/asb-finalize.sh <<'ASB_EOF'\n" + body + "\nASB_EOF\n" +
		"sudo bash /tmp/asb-finalize.sh " + guest.POSIXSingleQuote(agentPackage) +
		" && rm -f /tmp/asb-finalize.sh"
}

// FinalizeTemplate uploads+runs finalize-template.sh as root.
// agentPackage is the provider's guest-agent package (the builder passes
// virt.Provider.GuestAgentPackage()): forwarded as the script's argv[1]; ""
// forwards an explicit empty arg — the script then SKIPS the guest-agent
// assertion (it is provider-specific).
func (g *GuestAdapter) FinalizeTemplate(ctx context.Context, vmName, agentPackage string) error {
	c, err := g.connect(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	body, err := artifacts.Script("scripts/guest/finalize-template.sh")
	if err != nil {
		return err
	}
	// root argv exec (shape 1): stage the script then run it under sudo
	// (the client connects as agent; the finalizer asserts root)
	argv := guest.RootBashScriptInvocation("finalize-template.sh", finalizeInvocation(body, agentPackage))
	res, err := c.RunCaptured(ctx, argv, 120*time.Second)
	Logf("guest=%s finalize exit=%d err=%v\nstdout:\n%s\nstderr:\n%s", vmName, res.ExitCode, err, res.Stdout, res.Stderr)
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("finalize-template exit %d: %s", res.ExitCode, res.Stderr)
	}
	return nil
}

// execRoot runs a root argv exec on this VM.
func (g *GuestAdapter) execRoot(ctx context.Context, argv []string, timeout time.Duration) (int, string, string, error) {
	return g.execDirect(ctx, argv, timeout)
}

// execAgent runs a captured exec AS AGENT (direct-agent; the
// in-process client connects as agent — no sudo). The inner string rides
// raw; the SSH join layer owns quoting.
func (g *GuestAdapter) execAgent(ctx context.Context, inner string, timeout time.Duration) (int, string, string, error) {
	return g.execDirect(ctx, guest.DirectAgentArgs(inner), timeout)
}

// execLabel is the one-line argv label for the log (first 2 argv elements;
// values after that are caller bodies — never logged verbatim beyond 80 chars).
func execLabel(argv []string) string {
	parts := make([]string, 0, len(argv))
	n := 0
	for _, a := range argv {
		if n >= 2 {
			break
		}
		if len(a) > 80 {
			a = a[:80] + "…"
		}
		parts = append(parts, a)
		n++
	}
	return strings.Join(parts, " ")
}

func (g *GuestAdapter) execDirect(ctx context.Context, argv []string, timeout time.Duration) (int, string, string, error) {
	start := time.Now()
	c, err := g.connect(ctx)
	if err != nil {
		Logf("guest=%s exec connect-failed argv=%q err=%v took=%s", g.VMName, logArgv(argv), err, time.Since(start).Round(time.Millisecond))
		debugConsolef("[ssh] %s connect-failed took=%s: %v", g.VMName, time.Since(start).Round(time.Millisecond), err)
		return 0, "", "", err
	}
	defer c.Close()
	res, err := c.RunCaptured(ctx, argv, timeout)
	took := time.Since(start).Round(time.Millisecond)
	if err != nil {
		Logf("guest=%s exec argv=%q err=%v took=%s", g.VMName, logArgv(argv), err, took)
		debugConsolef("[ssh] %s exec FAILED took=%s: %v", g.VMName, took, err)
		return 0, "", "", err
	}
	// debug timing: every guest exec is timed + mirrored to the console
	// under --debug (the SSH round-trip dominates guest-side steps).
	debugConsolef("[ssh] %s exec took=%s exit=%d", g.VMName, took, res.ExitCode)
	// FULL content in the invocation log (never the console): byte counts
	// alone made failures opaque (e.g. a readiness script's 151B stdout held
	// the per-check verdicts). Capped: 2KB per stream, tails kept (errors
	// live at the end). argv values after the first two are caller bodies —
	// each capped at 200 chars, secret-bearing bodies are sha-stamped by the
	// caller (the log surface redaction contract).
	Logf("guest=%s exec argv=%q exit=%d took=%s\n  out> %s\n  err> %s",
		g.VMName, logArgv(argv), res.ExitCode, took,
		logStream(res.Stdout), logStream(res.Stderr))
	return res.ExitCode, res.Stdout, res.Stderr, nil
}

// logArgv renders the argv for the log: first two elements verbatim (capped
// 200), the rest (bodies) capped 200 each, whitespace squashed to keep the
// line-count stable.
func logArgv(argv []string) string {
	parts := make([]string, 0, len(argv))
	for _, a := range argv {
		a = strings.Join(strings.Fields(a), " ")
		if len(a) > 200 {
			a = a[:200] + "…"
		}
		parts = append(parts, a)
	}
	return strings.Join(parts, " | ")
}

// logStream caps a captured stream for the log: up to 2KB from the tail
// (errors live at the end), newlines indented for grep-ability.
func logStream(s string) string {
	if s == "" {
		return "-"
	}
	s = strings.TrimRight(s, "\n")
	const max = 2048
	if len(s) > max {
		s = "…(" + fmt.Sprintf("%d", len(s)-max) + "B) " + s[len(s)-max:]
	}
	return strings.ReplaceAll(s, "\n", "\n      ")
}

// restrictedPushPath reports whether a push target carries secret bytes
// (credential-staging files, .env dotenv credentials, CA private keys,
// secret-store includes, and git-bundle transfer blobs). ONE predicate
// drives both the 0600 host-staging PushOpt and the log redaction (a bare
// "secret" filename grep would miss /root/.asb-smbpasswd and log the SMB
// password verbatim).
func restrictedPushPath(finalPath string) bool {
	if strings.Contains(finalPath, "secret") ||
		strings.Contains(finalPath, ".env") ||
		strings.HasPrefix(finalPath, "/root/.asb-smbpasswd") ||
		strings.HasPrefix(finalPath, "/root/.asb-chpasswd") {
		return true
	}
	// Global CLI config seeds carry provider credentials (Claude settings,
	// OpenCode provider keys). Metadata-only logging for the whole tree.
	if strings.HasPrefix(finalPath, "/home/agent/.claude/") ||
		strings.HasPrefix(finalPath, "/home/agent/.config/opencode/") ||
		strings.HasPrefix(finalPath, "/home/agent/.codex/") {
		return true
	}
	// private-key material by extension (.pem/.key under squid paths), and
	// transfer blobs (binary git bundles are log noise, not content)
	ext := strings.ToLower(finalPath)
	return strings.Contains(ext, "/ssl_cert/") && (strings.HasSuffix(ext, ".pem") || strings.HasSuffix(ext, ".key")) ||
		strings.HasSuffix(ext, ".bundle")
}

// pushText stages a file onto this VM (staged-finalize).
func (g *GuestAdapter) pushText(ctx context.Context, content []byte, finalPath, mode, owner string) error {
	start := time.Now()
	restricted := restrictedPushPath(finalPath)
	c, err := g.connect(ctx)
	if err != nil {
		Logf("guest=%s push connect-failed path=%s err=%v", g.VMName, finalPath, err)
		return err
	}
	defer c.Close()
	err = c.PushText(ctx, content, finalPath, guest.PushOpt{Mode: mode, Owner: owner, RestrictedHostTmp: restricted})
	Logf("guest=%s push path=%s bytes=%d err=%v took=%s", g.VMName, finalPath, len(content), err, time.Since(start).Round(time.Millisecond))
	if err == nil && !restricted {
		// pushed content head for diagnostics (2KB tail-safe cap); restricted
		// (secret-carrying) paths log metadata only - the redaction contract.
		Logf("guest=%s pushed-content path=%s %s", g.VMName, finalPath, logStream(string(content)))
	}
	return err
}

// pushScript uploads an embedded guest script to /tmp and runs it as ROOT
// with positional args (shape 1). The sync scripts use pushScriptAs
// (agent user) explicitly.
func (g *GuestAdapter) pushScript(ctx context.Context, scriptName string, args ...string) (int, string, string, error) {
	return g.pushScriptAs(ctx, true, scriptName, args...)
}

// pushScriptAs: root=false runs the script as the AGENT user (the sync
// scripts run agent-owned, never sudo/root). Shape 3 (base64 shield)
// carries the multi-statement body through the login shell; args ride
// POSIX single quotes as positionals.
func (g *GuestAdapter) pushScriptAs(ctx context.Context, asRoot bool, scriptName string, args ...string) (int, string, string, error) {
	raw, err := artifacts.Script(scriptName)
	if err != nil {
		return 0, "", "", err
	}
	name := scriptBase(scriptName)
	// args ride POSIX single-quotes inside the body (double quotes let
	// $(…)/backticks expand INSIDE the outer bash -c parse = root-scope
	// injection from operator-controlled values like origin URLs/branch refs;
	// single quotes are literal). An empty arg collapses to an empty
	// positional under the same parse (a literal `''` would arrive as the
	// two-char string "''", corrupting `git remote set-url origin "''"` and
	// breaking `cherry-pick -n "''"`).
	body := "cat > /tmp/asb-script.sh <<'ASB_SCRIPT_EOF'\n" + raw + "\nASB_SCRIPT_EOF\nbash /tmp/asb-script.sh " + strings.Join(quoteArgs(args), " ") + " && rm -f /tmp/asb-script.sh"
	inner := guest.Base64Shielded(body)
	argv := guest.RootBashScriptInvocation(name, inner)
	if !asRoot {
		// direct-agent: the client connects AS agent; no sudo
		argv = guest.DirectAgentArgs(inner)
	}
	c, err := g.connect(ctx)
	if err != nil {
		return 0, "", "", err
	}
	defer c.Close()
	res, err := c.RunCaptured(ctx, argv, 300*time.Second)
	if err != nil {
		return 0, "", "", err
	}
	return res.ExitCode, res.Stdout, res.Stderr, nil
}

func scriptBase(name string) string {
	if i := strings.LastIndexByte(name, '/'); i >= 0 {
		return name[i+1:]
	}
	return name
}

// quoteArgs POSIX-single-quotes every arg for the outer bash -c parse
// (literal values only; empty args stay empty positionals).
func quoteArgs(args []string) []string {
	out := make([]string, len(args))
	for i, a := range args {
		out[i] = guest.POSIXSingleQuote(a)
	}
	return out
}

// RunStreaming tails a log on this VM (vm gateway logs).
func (g *GuestAdapter) RunStreaming(ctx context.Context, command string, onLine func(string)) (int, error) {
	c, err := g.connect(ctx)
	if err != nil {
		return 0, err
	}
	defer c.Close()
	return c.RunStreaming(ctx, command, onLine)
}

// Pull downloads a guest file (sync bundle pull).
func (g *GuestAdapter) Pull(ctx context.Context, guestPath, hostPath string) error {
	c, err := g.connect(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	return c.Pull(ctx, guestPath, hostPath)
}
