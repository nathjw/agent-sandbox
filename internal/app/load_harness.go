package app

// LoadHarness: the global-harness load flow. A global harness is a
// sandbox-wide service (not workspace-bound): install once and stamp, seed
// its portable config with a first-boot dance, run it under a systemd
// unit, and hand back the tokenized launch URL.

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"asb/internal/config"
	"asb/internal/guest"
	"asb/internal/harnesses"
	"asb/internal/state"
)

// LoadOptions tunes the global-harness load flow.
type LoadOptions struct {
	ForceInstall bool // re-run install even when stamped
	Reseed       bool // re-push the config seed and dance again
}

// LoadResult carries the launched harness's connection details.
type LoadResult struct {
	Harness   string
	URL       string // tokenized launch URL, host:port rewritten for the tunnel
	HostPort  int    // host-side forward port
	GuestPort int    // guest loopback port the service listens on
}

// dshWebURLRe captures the URL token of a `dsh web:` log line (pure \S+ —
// no trimming; whatever the process printed after the label IS the URL).
var dshWebURLRe = regexp.MustCompile(`dsh web:\s*(\S+)`)

// extractDSHWebURL returns the LAST `dsh web: <url>` match in the captured
// text (restarts append; the newest line is the live one), "" when absent.
func extractDSHWebURL(log string) string {
	matches := dshWebURLRe.FindAllStringSubmatch(log, -1)
	if len(matches) == 0 {
		return ""
	}
	return matches[len(matches)-1][1]
}

// redactDSHWebURLs blanks every `dsh web: <url>` occurrence (diagnostic
// excerpts of web.log/journald ride user-visible errors; the token must not).
func redactDSHWebURLs(s string) string {
	return dshWebURLRe.ReplaceAllString(s, "dsh web: [redacted]")
}

// execQuiet runs one captured exec WITHOUT the shared exec path's
// stdout/stderr Logf lines (the redaction invariant: web.log and journal
// excerpts carry the tokenized launch URL). Metadata-only logging — argv
// bodies here are paths/greps, never values.
func execQuiet(ctx context.Context, sb *GuestAdapter, argv []string, timeout time.Duration) (int, string, string, error) {
	start := time.Now()
	c, err := sb.connect(ctx)
	if err != nil {
		Logf("guest=%s quiet-exec connect-failed argv=%q err=%v took=%s", sb.VMName, logArgv(argv), err, time.Since(start).Round(time.Millisecond))
		return 0, "", "", err
	}
	defer c.Close()
	res, err := c.RunCaptured(ctx, argv, timeout)
	if err != nil {
		Logf("guest=%s quiet-exec argv=%q err=%v took=%s", sb.VMName, logArgv(argv), err, time.Since(start).Round(time.Millisecond))
		return 0, "", "", err
	}
	Logf("guest=%s quiet-exec argv=%q exit=%d took=%s (output withheld: URL/token-bearing surface)", sb.VMName, logArgv(argv), res.ExitCode, time.Since(start).Round(time.Millisecond))
	return res.ExitCode, res.Stdout, res.Stderr, nil
}

// pickHostPort finds a free host loopback port: the preferred port first,
// then the next 19 upward — first bind wins (closed immediately; the
// tunnel binds later, the race window is the usual TOCTOU and accepted).
func pickHostPort(preferred int) (int, error) {
	for p := preferred; p < preferred+20; p++ {
		l, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(p)))
		if err == nil {
			_ = l.Close()
			return p, nil
		}
	}
	return 0, fmt.Errorf("no free host port in %d..%d", preferred, preferred+19)
}

// rewriteURLHostPort rewrites the captured launch URL's host:port to the
// host-side tunnel endpoint: same port → byte-identical raw; otherwise the
// URL becomes http://127.0.0.1:<hostPort> with Path + RawQuery kept (the
// token rides in the query untouched).
func rewriteURLHostPort(raw string, hostPort, guestPort int) (string, error) {
	if hostPort == guestPort {
		return raw, nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("rewrite harness URL %q: %w", raw, err)
	}
	u.Scheme = "http"
	u.Host = net.JoinHostPort("127.0.0.1", strconv.Itoa(hostPort))
	return u.String(), nil
}

// walkHostFiles lists the host seed tree's files as slash-separated paths
// relative to root (guest-side POSIX paths), sorted — the lexicographically
// first is the presence-check marker.
func walkHostFiles(root string) ([]string, error) {
	var files []string
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		files = append(files, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	return files, nil
}

// LoadHarness loads a global harness into the sandbox: the run-flow prelude
// (start + warm refresh), install with a VM-name stamp gate, the optional
// config seed with a first-boot dance, the systemd unit push, and a health
// poll; the tokenized launch URL rides ONLY in the returned
// LoadResult — it must never reach the console or the invocation log (the
// token grants unauthenticated access to the service).
func (r *RunFlow) LoadHarness(ctx context.Context, id, harnessName string, opts LoadOptions) (LoadResult, error) {
	// The RunInteractive prelude window: Start recognizes an open preflight
	// window and does not re-open it — any other open id would be closed by
	// Start's own stepTimed and the outer timing window lost.
	r.stepTimed("preflight", "Loading sandbox state")
	defer r.endStep()
	st, err := r.loadState(id)
	if err != nil {
		return LoadResult{}, err
	}
	if st.VMS == nil {
		return LoadResult{}, fmt.Errorf("sandbox '%s' has no VM record — recreate with 'asb new %s'", id, id)
	}
	profile, err := config.Load(r.Env.StateRoot, st.Config.ProfileName)
	if err != nil {
		return LoadResult{}, err
	}
	// ONE provider snapshot for the whole invocation (the run flow's hot
	// path: every dialer resolves its IP from this cache instead of paying
	// a per-dial provider spawn).
	r.Snap = snapshotFor(ctx, r.Env, st)
	if _, err := r.Start(ctx, id); err != nil {
		return LoadResult{}, err
	}
	if err := r.WarmRefresh(ctx, st, profile); err != nil {
		return LoadResult{}, err
	}

	manifest, _, err := harnesses.Load(r.Env.StateRoot, harnessName)
	if err != nil {
		return LoadResult{}, err
	}
	sb := &GuestAdapter{VMName: st.VMS.Sandbox.Name, Key: r.guestKey(), ResolveIP: r.resolveVMIP}
	unitName := "asb-harness-" + harnessName + ".service"

	// install, stamp-gated: the stamp names the sandbox VM the pass
	// succeeded on (delete→new recreates keep the state record but mint a
	// new VM name → mismatch → fresh install). Health is NOT checked here —
	// see harnessInstall.
	if st.Harnesses[harnessName] == st.VMS.Sandbox.Name && !opts.ForceInstall {
		Logf("harness=%s install SKIPPED (stamped vm=%s matches; --force-harness-install re-verifies)", harnessName, st.Harnesses[harnessName])
		r.cons().info("harness %s already installed (stamped) — skipping install", harnessName)
	} else {
		if opts.ForceInstall {
			Logf("harness=%s install FORCED (--force-harness-install)", harnessName)
		}
		r.stepTimed("harness", "installing "+harnessName)
		if err := r.SubStep("harness", "install", "harness install", func() error {
			return r.harnessInstall(ctx, sb, st, manifest)
		}); err != nil {
			return LoadResult{}, err
		}
	}

	// config seed: only harnesses that declare a home AND ship a seed tree
	// (the dsh seed is manifest-only — its own profile defaults are fine).
	dshHome := manifest.Env["DSH_HOME"]
	cfgDir := harnesses.ConfigDir(r.Env.StateRoot, harnessName)
	hasCfg := harnesses.HasConfig(r.Env.StateRoot, harnessName)
	freshSeeded := false
	var seedFiles []string
	if dshHome != "" && hasCfg {
		seedFiles, err = walkHostFiles(cfgDir)
		if err != nil {
			return LoadResult{}, fmt.Errorf("walk harness %q seed tree: %w", harnessName, err)
		}
		if len(seedFiles) == 0 {
			return LoadResult{}, fmt.Errorf("harness %q seed dir %s holds no files", harnessName, cfgDir)
		}
		// marker: the lexicographically-first seed file's presence decides
		// whether the seed was ever pushed (fresh VM / wiped home re-seeds;
		// --reseed forces the push + dance again).
		marker := dshHome + "/" + seedFiles[0]
		_, mOut, _, err := sb.execAgent(ctx,
			fmt.Sprintf("[ -f %s ] && echo present || echo absent", guest.POSIXSingleQuote(marker)), 30*time.Second)
		if err != nil {
			return LoadResult{}, fmt.Errorf("harness seed marker check: %w", err)
		}
		if strings.TrimSpace(mOut) != "present" || opts.Reseed {
			r.stepTimed("harness", fmt.Sprintf("seeding config (%d files)", len(seedFiles)))
			if err := r.SubStep("harness", "seed", "config seed push (staged pushes + one root chown/chmod pass)", func() error {
				return r.pushHarnessSeed(ctx, sb, dshHome, cfgDir, seedFiles)
			}); err != nil {
				return LoadResult{}, err
			}
			freshSeeded = true
		}
	}

	// unit: push the rendered systemd unit + daemon-reload (quoted heredoc —
	// the unit text lands literally).
	unitText := manifest.RenderUnit(unitName)
	unitBody := "cat > /etc/systemd/system/" + unitName + " <<'ASB_UNIT_EOF'\n" + unitText + "\nASB_UNIT_EOF\n" +
		"chmod 644 /etc/systemd/system/" + unitName + "\nsystemctl daemon-reload"
	r.stepTimed("harness", "pushing systemd unit")
	if err := r.SubStep("harness", "unit", "systemd unit push + daemon-reload", func() error {
		exit, _, stderr, err := sb.execRoot(ctx, guest.RootBashScriptInvocation("harness-unit", unitBody), 60*time.Second)
		if err != nil {
			return fmt.Errorf("harness unit push: %w: %s", err, stderr)
		}
		if exit != 0 {
			return fmt.Errorf("harness unit push failed (exit %d): %s", exit, stderr)
		}
		return nil
	}); err != nil {
		return LoadResult{}, err
	}

	// first-boot dance: one boot against the just-pushed seed (the service
	// may generate/normalize config under its home on first run), then
	// stop + re-push the pristine seed. URL detection during the dance is
	// best-effort — the authoritative capture happens after the real start.
	if freshSeeded && dshHome != "" {
		r.stepTimed("harness", "first-boot dance (boot → stop → re-seed)")
		if err := r.SubStep("harness", "first-boot", "first-boot dance (boot → stop → re-seed)", func() error {
			return r.harnessFirstBoot(ctx, sb, dshHome, unitName, cfgDir, seedFiles)
		}); err != nil {
			return LoadResult{}, err
		}
	}

	// start for real (fresh web.log so the URL capture reads THIS boot).
	r.stepTimed("harness", "starting "+unitName+" (health poll ≤60 s)")
	startBody := "systemctl restart " + unitName
	if dshHome != "" {
		startBody = "rm -f " + guest.POSIXSingleQuote(dshHome+"/web.log") + "\n" + startBody
	}
	if exit, _, stderr, err := sb.execRoot(ctx, guest.RootBashScriptInvocation("harness-start", startBody), 60*time.Second); err != nil || exit != 0 {
		return LoadResult{}, fmt.Errorf("harness start failed (exit %d): %v %s", exit, err, stderr)
	}

	// health poll: 30 × 2 s. Each round probes unit liveness first (an
	// inactive unit fails its health check anyway, and the early exit
	// carries the diagnostics); the health exec rides WITHOUT the proxy
	// prefix — loopback (no_proxy covers 127.0.0.1 regardless).
	healthy := false
	var lastHealthErr string
	for i := 0; i < 30; i++ {
		if exit, out, _, err := sb.execAgent(ctx, "systemctl is-active "+unitName, 15*time.Second); err == nil && (exit != 0 || strings.TrimSpace(out) != "active") {
			return LoadResult{}, r.harnessInactiveDiag(ctx, sb, dshHome, unitName)
		}
		exitCode, _, _, err := sb.execAgent(ctx, manifest.RenderHealth(manifest.Port), 30*time.Second)
		if err == nil && exitCode == 0 {
			healthy = true
			break
		}
		if err != nil {
			lastHealthErr = err.Error()
		} else {
			lastHealthErr = fmt.Sprintf("health exit %d", exitCode)
		}
		select {
		case <-ctx.Done():
			return LoadResult{}, ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
	if !healthy {
		return LoadResult{}, fmt.Errorf("harness '%s' did not become healthy within 60s (last: %s)", harnessName, lastHealthErr)
	}
	r.cons().info("harness %s healthy", harnessName)

	// stamp only now: the stamp means install verified AND the service came
	// up healthy — a failed poll must not silence the next run's
	// re-verification (on a fresh sandbox the pre-start install exec could
	// never prove health: the unit's port only listens after the start).
	if st.Harnesses == nil {
		st.Harnesses = map[string]string{}
	}
	st.Harnesses[harnessName] = st.VMS.Sandbox.Name
	if err := state.NewStore(r.Env.SandboxDir(st.ID)).Save(st); err != nil {
		return LoadResult{}, err
	}

	// URL capture: web.log for home-carrying harnesses, journald otherwise
	// (quiet exec — the captured text carries the tokenized URL).
	var raw string
	if dshHome != "" {
		_, uOut, _, err := execQuiet(ctx, sb, guest.DirectAgentArgs(
			"cat "+guest.POSIXSingleQuote(dshHome+"/web.log")+" 2>/dev/null"), 30*time.Second)
		if err != nil {
			return LoadResult{}, fmt.Errorf("harness URL capture: %w", err)
		}
		raw = extractDSHWebURL(uOut)
	} else {
		_, jOut, _, err := execQuiet(ctx, sb, guest.RootBashScriptInvocation("harness-url",
			"journalctl -u "+unitName+" --no-pager -o cat | grep -E 'dsh web:' | tail -1"), 30*time.Second)
		if err != nil {
			return LoadResult{}, fmt.Errorf("harness URL capture: %w", err)
		}
		raw = extractDSHWebURL(jOut)
	}
	if raw == "" {
		return LoadResult{}, fmt.Errorf("harness '%s' URL not found: no 'dsh web:' line in web.log or journalctl output", harnessName)
	}

	hostPort, err := pickHostPort(manifest.Port)
	if err != nil {
		return LoadResult{}, err
	}
	launchURL, err := rewriteURLHostPort(raw, hostPort, manifest.Port)
	if err != nil {
		return LoadResult{}, err
	}
	// NO URL/token here (or anywhere on the console/log) — LoadResult only.
	r.endStep()
	r.cons().info("harness %s ready (guest port %d forwarded to host port %d)", harnessName, manifest.Port, hostPort)
	return LoadResult{Harness: harnessName, URL: launchURL, HostPort: hostPort, GuestPort: manifest.Port}, nil
}

// harnessInstall runs the manifest's install as ONE agent exec (the
// launchAgent shape): proxy-aware for download hosts, sentinel exit 41 on
// failure. There is deliberately NO pre-start health check here: a service
// harness's health probes the guest port its systemd unit opens only at
// start, and the unit is pushed/started LATER in the load flow — on a fresh
// sandbox nothing listens yet, so a pre-start poll is a guaranteed failure.
// The post-start health poll after `systemctl restart` is the authoritative
// gate: a broken install surfaces there with the web.log/journalctl diag,
// and the stamp is written only once that poll passes.
func (r *RunFlow) harnessInstall(ctx context.Context, sb *GuestAdapter, st *state.State, manifest *harnesses.Manifest) error {
	if manifest.Install == "" {
		return nil
	}
	pfx := guest.ProxyAwarePrefix(st.VMS.Gateway.IP)
	res, _, hErrOut, err := sb.execRoot(ctx, guest.DirectAgentArgs("({ "+pfx+" "+manifest.Install+"; } || exit 41)"), 10*time.Minute)
	if err != nil {
		return fmt.Errorf("harness install: %w", err)
	}
	if res != 0 {
		return fmt.Errorf("harness '%s' install failed (exit %d): %s. If it was installed from a download host, that host may not be in the profile's networkAllow.",
			manifest.Name, res, hErrOut)
	}
	return nil
}

// pushHarnessSeed pushes every host seed file into the guest harness home,
// then fixes ownership/modes in ONE root pass (pushText stages as root and
// its staged finalize mkdir -p's the parent dirs, so the recursive chown
// makes the WHOLE harness home agent-owned — dirs AND files — and the agent
// user can create files anywhere under it; .env rides 600 — credentials ride
// there).
func (r *RunFlow) pushHarnessSeed(ctx context.Context, sb *GuestAdapter, dshHome, cfgDir string, files []string) error {
	homeBody := "mkdir -p " + guest.POSIXSingleQuote(dshHome) + " && chown agent:agent " + guest.POSIXSingleQuote(dshHome)
	if exit, _, stderr, err := sb.execRoot(ctx, guest.RootBashScriptInvocation("harness-seed-home", homeBody), 30*time.Second); err != nil || exit != 0 {
		return fmt.Errorf("harness home mkdir failed (exit %d): %v %s", exit, err, stderr)
	}
	var envPaths, restPaths []string
	for _, rel := range files {
		content, err := os.ReadFile(filepath.Join(cfgDir, filepath.FromSlash(rel)))
		if err != nil {
			return err
		}
		guestPath := dshHome + "/" + rel
		mode := "0644"
		if filepath.Base(rel) == ".env" {
			mode = "0600"
			envPaths = append(envPaths, guestPath)
		} else {
			restPaths = append(restPaths, guestPath)
		}
		if err := sb.pushText(ctx, content, guestPath, mode, "agent:agent"); err != nil {
			return fmt.Errorf("push %s: %w", guestPath, err)
		}
	}
	var b strings.Builder
	writeQuoted := func(cmd string, paths []string) {
		q := make([]string, len(paths))
		for i, p := range paths {
			q[i] = guest.POSIXSingleQuote(p)
		}
		fmt.Fprintf(&b, "%s %s\n", cmd, strings.Join(q, " "))
	}
	// Everything under the harness home is agent domain — sessions,
	// storages, logs, and every dir the staged push (root-owned) or the
	// first-boot dance created: one recursive pass owns it all, so the
	// agent user can create files anywhere in the tree (dsh's pnpm writes
	// package.json.lock under profiles/web/). chown does not touch modes —
	// the per-file chmods below still pin .env 600 / the rest 644.
	fmt.Fprintf(&b, "chown -R agent:agent %s\n", guest.POSIXSingleQuote(dshHome))
	if len(envPaths) > 0 {
		writeQuoted("chmod 600", envPaths)
	}
	if len(restPaths) > 0 {
		writeQuoted("chmod 644", restPaths)
	}
	if exit, _, stderr, err := sb.execRoot(ctx, guest.RootBashScriptInvocation("harness-seed-own", b.String()), 60*time.Second); err != nil || exit != 0 {
		return fmt.Errorf("harness seed ownership failed (exit %d): %v %s", exit, err, stderr)
	}
	return nil
}

// harnessFirstBoot boots the unit once against the fresh seed (its URL
// line is awaited best-effort), stops it, and re-pushes the pristine seed.
func (r *RunFlow) harnessFirstBoot(ctx context.Context, sb *GuestAdapter, dshHome, unitName, cfgDir string, files []string) error {
	bootBody := "rm -f " + guest.POSIXSingleQuote(dshHome+"/web.log") + "\nsystemctl restart " + unitName
	if exit, _, stderr, err := sb.execRoot(ctx, guest.RootBashScriptInvocation("harness-first-boot", bootBody), 60*time.Second); err != nil || exit != 0 {
		return fmt.Errorf("harness first-boot restart failed (exit %d): %v %s", exit, err, stderr)
	}
	deadline := time.Now().Add(60 * time.Second)
	for {
		_, out, _, err := execQuiet(ctx, sb, guest.DirectAgentArgs(
			"cat "+guest.POSIXSingleQuote(dshHome+"/web.log")+" 2>/dev/null"), 15*time.Second)
		if err == nil && extractDSHWebURL(out) != "" {
			break
		}
		if time.Now().After(deadline) {
			break // best effort: the URL line may never appear
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
	if exit, _, stderr, err := sb.execRoot(ctx, guest.RootBashScriptInvocation("harness-first-stop", "systemctl stop "+unitName), 60*time.Second); err != nil || exit != 0 {
		return fmt.Errorf("harness first-boot stop failed (exit %d): %v %s", exit, err, stderr)
	}
	return r.pushHarnessSeed(ctx, sb, dshHome, cfgDir, files)
}

// harnessInactiveDiag captures the unit's web.log tail + journal tail and
// returns the failure error carrying both (quiet exec + URL redaction: the
// excerpt may contain the tokenized launch line).
func (r *RunFlow) harnessInactiveDiag(ctx context.Context, sb *GuestAdapter, dshHome, unitName string) error {
	var b strings.Builder
	if dshHome != "" {
		fmt.Fprintf(&b, "tail -40 %s 2>/dev/null || true\n", guest.POSIXSingleQuote(dshHome+"/web.log"))
	}
	fmt.Fprintf(&b, "journalctl -u %s --no-pager -n 40 -o cat 2>&1 || true", unitName)
	_, diag, _, err := execQuiet(ctx, sb, guest.RootBashScriptInvocation("harness-diag", b.String()), 30*time.Second)
	if err != nil {
		return fmt.Errorf("harness unit %s is inactive (diagnostics unavailable: %v)", unitName, err)
	}
	return fmt.Errorf("harness unit %s is inactive:\n%s", unitName, redactDSHWebURLs(diag))
}
