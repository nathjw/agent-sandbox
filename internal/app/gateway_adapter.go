package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"asb/internal/gateway"
	"asb/internal/guest"
	"asb/internal/state"
)

// GatewayAdapter implements create.GatewayDeps against the gateway VM
// (include deployment pattern: render → push candidate → `squid -k parse`
// validate → swap → reconfigure).
type GatewayAdapter struct {
	CurrentSecretInclude func() (string, error) // reload under the deployment lock to serialize logout
	HostStateRoot        string                 // host lock namespace for concurrent secret deployments
	Guest                *GuestAdapter          // gateway VM channel
	GatewayIP            string                 // privnet IP (proxy port target)
	SandboxIP            string                 // for source-scoped injection ACL
	// ParentProxyHost is the upstream proxy this gateway chains to (nested
	// sandboxes only; "" = direct egress). The readiness probe needs it: the
	// upstream-egress check differs by topology (a raw dial can never succeed
	// for a gateway whose only path is a parent proxy).
	ParentProxyHost string
}

// gwConst are the gateway paths.
const (
	squidAllowlistPath   = "/etc/squid/allowlist.conf"
	squidSecretPath      = "/etc/squid/secret.conf"
	squidParentPath      = "/etc/squid/parent.conf"
	dnsmasqDNSAllowlist  = "/etc/dnsmasq.d/asb-allowlist.conf"
	caPemPath            = "/etc/squid/ssl_cert/asb-ca.pem"
	proxyPort            = "3128"
	gatewayProbeTimeout  = 60 * time.Second
	gatewayProbeInterval = 1 * time.Second
)

// InstallCA pushes the combined PEM (cert + "\n" + key) 0440 root:proxy and
// restarts squid (first start).
func (g *GatewayAdapter) InstallCA(ctx context.Context) error {
	return g.InstallCAWith(ctx, "")
}

// InstallCAWith accepts pre-generated material ("" = use the adapter's).
func (g *GatewayAdapter) InstallCAWith(ctx context.Context, combinedPEM string) error {
	if combinedPEM == "" {
		return fmt.Errorf("gateway CA material not wired")
	}
	if err := g.Guest.pushText(ctx, []byte(combinedPEM), caPemPath, "0440", "root:proxy"); err != nil {
		return err
	}
	// Trust this gateway's OWN CA in its system store.
	//
	// Squid presents the minted leaf AND the issuing CA as a chain (verified
	// live: `openssl s_client` shows the leaf `CN=github.com` issued by
	// `CN=asb CA (nest1)` followed by that CA itself). Anything verifying
	// through the system store — curl without --cacert, Go, Node, a nested
	// gateway chaining upward — rejects a SELF-SIGNED cert in the chain unless
	// the CA is trusted. The create pipeline trusts it in the SANDBOX, but
	// nothing installed it in the GATEWAY, so the gateway could not verify its
	// own chain: readiness' `upstream-egress` probe (a plain curl through the
	// gateway) failed with "self-signed certificate in certificate chain" even
	// though the proxy was working.
	certOnly := combinedPEM
	if i := strings.Index(certOnly, "-----END CERTIFICATE-----"); i >= 0 {
		certOnly = certOnly[:i+len("-----END CERTIFICATE-----")] + "\n"
	}
	if err := g.Guest.pushText(ctx, []byte(certOnly), "/usr/local/share/ca-certificates/asb-gateway-ca.crt", "0644", "root:root"); err != nil {
		return fmt.Errorf("push gateway CA to trust store: %w", err)
	}
	if _, _, stderr, err := g.Guest.execRoot(ctx, guest.RootBashScriptInvocation("trust-gateway-ca",
		"sudo update-ca-certificates --fresh >/dev/null"), 120*time.Second); err != nil {
		return fmt.Errorf("trust gateway CA: %w: %s", err, stderr)
	}
	// RestartUnit squid.service (first start; the template drop-in runs
	// `squid -z` cache-init in ExecStartPre). Verify it came up:
	// a failed first start makes every later `squid -k` fail on the pid file.
	// The poll RESTARTS on each not-active iteration: a cache-init race
	// ("cache dir ... exists") makes squid EXIT once; the next start's -z
	// completes normally.
	deadline := time.Now().Add(60 * time.Second)
	restarted := false
	for {
		if !restarted {
			if _, _, stderr, err := g.Guest.execRoot(ctx, guest.RootBashScriptInvocation("restart-squid",
				"sudo systemctl restart squid.service"), 120*time.Second); err != nil {
				return fmt.Errorf("squid first start: %w: %s", err, stderr)
			}
			restarted = true
		}
		// is-active does NOT need root (and sudo can cost ~10 s on a guest
		// whose hostname does not resolve — more than this check's timeout):
		// probe as agent with a comfortable window.
		exit, stdout, _, err := g.Guest.execAgent(ctx,
			"systemctl is-active squid", 30*time.Second)
		if err == nil && exit == 0 && strings.TrimSpace(stdout) == "active" {
			return nil
		}
		if time.Now().After(deadline) {
			_, jout, jerr, _ := g.Guest.execRoot(ctx, guest.RootBashScriptInvocation("squid-journal",
				"sudo journalctl -u squid -n 30 --no-pager 2>&1 | tail -n 20; sudo systemctl status squid --no-pager 2>&1 | tail -n 10"), 120*time.Second)
			return fmt.Errorf("squid did not become active after CA install: %s%s", jout, jerr)
		}
		// retry the start (systemctl restart is idempotent on a dead unit)
		_, _, _, _ = g.Guest.execRoot(ctx, guest.RootBashScriptInvocation("restart-squid",
			"sudo systemctl restart squid.service"), 60*time.Second)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(3 * time.Second):
		}
	}
}

// PushAllowlistInclude: render → candidate → validate → swap → reconfigure.
func (g *GatewayAdapter) PushAllowlistInclude(ctx context.Context, body string) error {
	return g.pushInclude(ctx, body, squidAllowlistPath, "0644", "root:root", false)
}

// PushSecretInclude: mode 0600 root:proxy (secret bytes inline).
func (g *GatewayAdapter) PushSecretInclude(ctx context.Context, body string) error {
	return g.withCurrentSecretInclude(body, func(current string) error {
		return g.swapSecretInclude(ctx, current)
	})
}

// Keep the final read, secret swap and any accompanying policy changes
// under the same lock as gateway renewal.
func (g *GatewayAdapter) withCurrentSecretInclude(body string, deploy func(string) error) error {
	if g.HostStateRoot != "" {
		release, err := state.AcquireFileLock(filepath.Join(g.HostStateRoot, "oauth", "deploy-"+g.Guest.VMName+".lock"))
		if err != nil {
			return err
		}
		defer release()
	}
	if g.CurrentSecretInclude != nil {
		var err error
		body, err = g.CurrentSecretInclude()
		if err != nil {
			return err
		}
	}
	return deploy(body)
}

func (g *GatewayAdapter) swapSecretInclude(ctx context.Context, body string) error {
	return g.pushInclude(ctx, body, squidSecretPath, "0600", "root:proxy", true)
}

// PushParentInclude deploys the nested-egress parent-proxy include. Same
// staged-swap discipline as the other includes: the candidate is parsed by a
// temp-config `squid -k parse` before it can become live, so a malformed
// cache_peer line never lands on a running gateway.
func (g *GatewayAdapter) PushParentInclude(ctx context.Context, body string) error {
	return g.pushInclude(ctx, body, squidParentPath, "0644", "root:root", false)
}

// TrustUpstreamCA installs the outer gateway's CA into this VM's system trust
// store. Nested only: the inner squid is a TLS CLIENT of the outer proxy, and
// that proxy mints each origin's certificate from its own CA. Without this the
// inner squid's cache_peer fetch fails at certificate verification for every
// origin (a confusing "all allowlisted sites suddenly broken" symptom).
func (g *GatewayAdapter) TrustUpstreamCA(ctx context.Context, pem []byte) error {
	if len(pem) == 0 {
		return nil
	}
	const dst = "/usr/local/share/ca-certificates/asb-upstream-ca.crt"
	if err := g.Guest.pushText(ctx, pem, dst, "0644", "root:root"); err != nil {
		return fmt.Errorf("push upstream CA: %w", err)
	}
	script := "update-ca-certificates >/dev/null && systemctl restart squid.service && sleep 1 && systemctl is-active --quiet squid.service"
	exit, _, stderr, err := g.Guest.execRoot(ctx, guest.RootBashScriptInvocation("trust-upstream-ca", script), 120*time.Second)
	if err != nil {
		return err
	}
	if exit != 0 {
		return fmt.Errorf("trust upstream CA (exit %d): %s", exit, stderr)
	}
	return nil
}

// PushDNSAllowlist pushes the dnsmasq include (the DNS gate): the same
// staged-swap pattern as the squid includes with a dnsmasq --test validation.
// dnsmasq --test takes NO file argument (a positional arg is "junk found in
// command line" — PoC-verified on the e2e gateway); it validates the default
// config set, which on Ubuntu INCLUDES /etc/dnsmasq.d via the systemd unit's
// `-7 /etc/dnsmasq.d,...` argument (the stock dnsmasq.conf's conf-dir is
// commented out; the unit supplies it). So validation is: back up the live
// file → swap the candidate in → dnsmasq --test → on failure ROLL BACK (the
// running daemon is untouched either way — HUP happens only on success — but
// a rollback keeps the on-disk state consistent for a later unit restart).
func (g *GatewayAdapter) PushDNSAllowlist(ctx context.Context, body string) error {
	if err := g.Guest.pushText(ctx, []byte(body), dnsmasqDNSAllowlist+".candidate", "0644", "root:root"); err != nil {
		return fmt.Errorf("push %s.candidate: %w", dnsmasqDNSAllowlist, err)
	}
	script := fmt.Sprintf(
		// backup → swap-in → validate the FULL live set → rollback on failure.
		// --test exits nonzero on a config error and prints the offending line.
		// The backup is conditional: on the FIRST push there is no live file
		// yet, and `cp -a live backup 2>/dev/null` would silently produce NO
		// backup — the failure path's `mv backup → live` would then no-op and
		// leave the UNVALIDATED candidate as the on-disk live file (the
		// running daemon is untouched, but the next unit restart loads it).
		// Fail-safe: no backup → REMOVE the candidate file instead, so the
		// on-disk state never holds an unvalidated config.
		"if sudo test -f %s; then sudo cp -a %s /tmp/asb-dns-live-backup; else sudo rm -f /tmp/asb-dns-live-backup; fi; "+
			"sudo mv /etc/dnsmasq.d/asb-allowlist.conf.candidate %s; "+
			"if ! sudo dnsmasq --test >/tmp/dns-test.out 2>&1; then sudo tail -n 5 /tmp/dns-test.out; "+
			"if sudo test -f /tmp/asb-dns-live-backup; then sudo mv /tmp/asb-dns-live-backup %s; else sudo rm -f %s; fi; "+
			"sudo rm -f /tmp/dns-test.out; echo VALIDATE_FAILED; exit 3; fi; "+
			"sudo rm -f /tmp/dns-test.out /tmp/asb-dns-live-backup; "+
			// RESTART (not HUP): the PoC found SIGHUP re-reads hosts/resolv but
			// does NOT reliably re-scan the conf-dir FILE SET — the very first
			// push (placeholder → rendered include, same path new content) left
			// dnsmasq serving the OLD config after HUP (e2e-verified: readiness
			// NXDOMAIN'd github.com until a restart). dnsmasq is a stateless
			// resolver; a restart is ~100ms and the swap is already validated.
			"sudo systemctl restart dnsmasq; sleep 1; systemctl is-active --quiet dnsmasq",
		shellPath(dnsmasqDNSAllowlist), shellPath(dnsmasqDNSAllowlist), shellPath(dnsmasqDNSAllowlist),
		shellPath(dnsmasqDNSAllowlist), shellPath(dnsmasqDNSAllowlist))
	exit, _, stderr, err := g.Guest.execRoot(ctx, guest.RootBashScriptInvocation("dns-swap", script), 120*time.Second)
	if err != nil {
		Logf("dns-swap exec error: %v", err)
		return err
	}
	if exit != 0 {
		Logf("dns-swap FAILED exit=%d stderr=%q", exit, stderr)
		return fmt.Errorf("dns include swap failed (exit %d): %s", exit, stderr)
	}
	Logf("dns-swap OK (validated via dnsmasq --test, unit restarted)")
	return nil
}

// pushInclude is the include deployment pattern: push <final>.candidate
// (staged push), validate via a TEMP main config whose include points at the
// candidate, swap, `squid -k reconfigure`. Validating the LIVE config instead
// would deadlock: a bungled LIVE include (e.g. a config from before a renderer
// fix) fails every future parse, so the candidate that FIXES it could never be
// swapped in. The temp-config parse proves the candidate + surrounding config
// are coherent; failure leaves the LIVE file untouched and surfaces stderr.
func (g *GatewayAdapter) pushInclude(ctx context.Context, body, finalPath, mode, owner string, restricted bool) error {
	if err := g.Guest.pushText(ctx, []byte(body), finalPath+".candidate", mode, owner); err != nil {
		return fmt.Errorf("push %s.candidate: %w", finalPath, err)
	}
	// sed matches the UNQUOTED include line in squid.conf (shellPath quotes
	// would never match); only mv needs shell quoting.
	script := fmt.Sprintf(
		"tmp=$(mktemp /tmp/sq-validate.XXXXXX.conf); sudo cp /etc/squid/squid.conf \"$tmp\" && "+
			"sudo sed -i 's|include %s|include %s.candidate|' \"$tmp\"; "+
			"if ! sudo squid -f \"$tmp\" -k parse >/dev/null 2>&1; then sudo squid -f \"$tmp\" -k parse 2>&1 | tail -n 5; sudo rm -f \"$tmp\"; echo VALIDATE_FAILED; exit 3; fi; "+
			"sudo rm -f \"$tmp\"; sudo mv %s.candidate %s && sudo squid -k reconfigure",
		finalPath, finalPath, shellPath(finalPath), shellPath(finalPath))
	exit, _, stderr, err := g.Guest.execRoot(ctx, guest.RootBashScriptInvocation("include-swap", script), 120*time.Second)
	if err != nil {
		Logf("include-swap %s exec error: %v", finalPath, err)
		return err
	}
	if exit != 0 {
		Logf("include-swap %s FAILED exit=%d stderr=%q", finalPath, exit, stderr)
		return fmt.Errorf("include swap for %s failed (exit %d): %s", finalPath, exit, stderr)
	}
	Logf("include-swap %s OK (validated via candidate include)", finalPath)
	return nil
}

func shellPath(p string) string { return "\"" + p + "\"" }

// ReadinessProbe runs the seven checks with poll/short-circuit.
func (g *GatewayAdapter) ReadinessProbe(ctx context.Context) error {
	deadline := time.Now().Add(gatewayProbeTimeout)
	var lastErr error
	for {
		if err := g.probeOnce(ctx); err == nil {
			return nil
		} else {
			lastErr = err
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("gateway readiness: %w", lastErr)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(gatewayProbeInterval):
		}
	}
}

// probeOnce runs ALL checks in ONE exec (combined script;
// warm-run performance: one SSH round-trip instead of seven).
func (g *GatewayAdapter) probeOnce(ctx context.Context) error {
	exit, stdout, _, err := g.Guest.execRoot(ctx,
		guest.RootBashScriptInvocation("readiness", gateway.ReadinessScriptWithParent(g.GatewayIP, g.ParentProxyHost)), 30*time.Second)
	if err != nil {
		return fmt.Errorf("probe exec: %w", err)
	}
	if exit != 0 {
		return fmt.Errorf("probe exit %d", exit)
	}
	// the CHECK lines ARE the verdict — log them verbatim (a byte count
	// would hide which check failed and what
	// the derived probe domain/journal verdict were)
	Logf("gateway=%s readiness-checks out> %s", g.Guest.VMName, indentLog(stdout))
	verr := gateway.ReadinessVerdictFromScript(stdout)
	if verr != nil {
		// diagnostics FIRST-CLASS: capture the live state the failing check
		// depends on (include content, dnsmasq --test, journal tail, dig
		// probes) into the invocation log — the 151B CHECK stdout alone said
		// nothing about WHY the gate failed (cross-host debugging lesson).
		diagExit, diagOut, diagErr, diagExecErr := g.Guest.execRoot(ctx,
			guest.RootBashScriptInvocation("readiness-diag", gateway.ReadinessDiagScript()), 60*time.Second)
		Logf("gateway=%s readiness-diag exit=%d out> %s err> %s (exec err=%v)",
			g.Guest.VMName, diagExit, indentLog(diagOut), indentLog(diagErr), diagExecErr)
	}
	return verr
}

// indentLog keeps multi-line diagnostic blobs on indented lines.
func indentLog(s string) string {
	if s == "" {
		return "-"
	}
	s = strings.TrimRight(s, "\n")
	if len(s) > 4000 {
		s = s[len(s)-4000:]
	}
	return "\n      " + strings.ReplaceAll(s, "\n", "\n      ")
}

// DiskHealth reports gateway rootfs health.
func (g *GatewayAdapter) DiskHealth(ctx context.Context) (ok bool, warning string) {
	_, stdout, _, err := g.Guest.execRoot(ctx,
		guest.RootBashScriptInvocation("df", "df -BM /"), 15*time.Second)
	if err != nil {
		return true, "" // probe failure is not a health warning
	}
	return gateway.DiskHealth(stdout)
}

// Fingerprint8 re-exports the log-safe fingerprint.
func Fingerprint8(v string) string {
	sum := sha256.Sum256([]byte(v))
	return hex.EncodeToString(sum[:8])
}
