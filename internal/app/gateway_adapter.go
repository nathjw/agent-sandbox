package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"asb/internal/gateway"
	"asb/internal/guest"
)

// GatewayAdapter implements create.GatewayDeps against the gateway VM
// (§07 include deployment pattern: render → push candidate → `squid -k parse`
// validate → swap → reconfigure).
type GatewayAdapter struct {
	Guest     *GuestAdapter // gateway VM channel
	GatewayIP string        // privnet IP (proxy port target)
	SandboxIP string        // for source-scoped injection ACL
}

// gwConst are the §constants gateway paths.
const (
	squidAllowlistPath   = "/etc/squid/allowlist.conf"
	squidSecretPath      = "/etc/squid/secret.conf"
	caPemPath            = "/etc/squid/ssl_cert/asb-ca.pem"
	proxyPort            = "3128"
	gatewayProbeTimeout  = 60 * time.Second
	gatewayProbeInterval = 1 * time.Second
)

// InstallCA pushes the combined PEM (cert + "\n" + key) 0440 root:proxy and
// restarts squid (first start, §gateway).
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
	// RestartUnit squid.service (first start; the template drop-in runs
	// `squid -z` cache-init in ExecStartPre, §06/§07). Verify it came up:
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
		exit, stdout, _, err := g.Guest.execRoot(ctx, guest.RootBashScriptInvocation("squid-active",
			"sudo systemctl is-active squid"), 15*time.Second)
		if err == nil && exit == 0 && strings.TrimSpace(stdout) == "active" {
			return nil
		}
		if time.Now().After(deadline) {
			_, jout, jerr, _ := g.Guest.execRoot(ctx, guest.RootBashScriptInvocation("squid-journal",
				"sudo journalctl -u squid -n 30 --no-pager 2>&1 | tail -n 20; sudo systemctl status squid --no-pager 2>&1 | tail -n 10"), 20*time.Second)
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

// PushSecretInclude: mode 0600 root:proxy (secret bytes inline; §gateway).
func (g *GatewayAdapter) PushSecretInclude(ctx context.Context, body string) error {
	return g.pushInclude(ctx, body, squidSecretPath, "0600", "root:proxy", true)
}

// pushInclude is the include deployment pattern (§07): push <final>.candidate
// (staged push), `sudo squid -k parse` validate, `sudo mv`, `sudo squid -k
// reconfigure`. Failure leaves the LIVE file untouched and surfaces stderr.
func (g *GatewayAdapter) pushInclude(ctx context.Context, body, finalPath, mode, owner string, restricted bool) error {
	if err := g.Guest.pushText(ctx, []byte(body), finalPath+".candidate", mode, owner); err != nil {
		return fmt.Errorf("push %s.candidate: %w", finalPath, err)
	}
	script := fmt.Sprintf(
		"sudo squid -k parse 2>&1 | tail -n 5; if ! sudo squid -k parse >/dev/null 2>&1; then echo VALIDATE_FAILED; exit 3; fi; sudo mv %s.candidate %s; sudo squid -k reconfigure",
		shellPath(finalPath), shellPath(finalPath))
	exit, _, stderr, err := g.Guest.execRoot(ctx, guest.RootBashScriptInvocation("include-swap", script), 120*time.Second)
	if err != nil {
		return err
	}
	if exit != 0 {
		return fmt.Errorf("include swap for %s failed (exit %d): %s", finalPath, exit, stderr)
	}
	return nil
}

func shellPath(p string) string { return "\"" + p + "\"" }

// ReadinessProbe runs the four checks with poll/short-circuit (§gateway).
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

// probeOnce runs the ordered checks with first-failure short-circuit.
func (g *GatewayAdapter) probeOnce(ctx context.Context) error {
	checks := gateway.ReadinessChecklist(g.GatewayIP)
	for _, check := range checks {
		exit, stdout, _, err := g.Guest.execRoot(ctx,
			guest.RootBashScriptInvocation("readiness", check.Cmd), 30*time.Second)
		if err != nil {
			return fmt.Errorf("%s: %w", check.Name, err)
		}
		if !check.Pass(exit, stdout) {
			return fmt.Errorf("%s: %s", check.Name, check.Desc)
		}
	}
	return nil
}

// DiskHealth reports gateway rootfs health (§gateway).
func (g *GatewayAdapter) DiskHealth(ctx context.Context) (ok bool, warning string) {
	_, stdout, _, err := g.Guest.execRoot(ctx,
		guest.RootBashScriptInvocation("df", "df -BM /"), 15*time.Second)
	if err != nil {
		return true, "" // probe failure is not a health warning
	}
	return gateway.DiskHealth(stdout)
}

// Fingerprint8 re-exports the log-safe fingerprint (§host-layout).
func Fingerprint8(v string) string {
	sum := sha256.Sum256([]byte(v))
	return hex.EncodeToString(sum[:8])
}
