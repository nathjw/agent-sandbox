package app

// LoadHarness: the global-harness load flow. A global harness is a
// sandbox-wide service (not workspace-bound): install once and stamp, seed
// its portable config with a first-boot dance, run it under a systemd
// unit, and hand back the tokenized launch URL.

import (
	"context"
	"errors"
	"fmt"
	"hash/crc32"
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
	tailnetHostID, tailnetAuth string
	tailnetDigest              string
	Desktop                    bool
	resume                     bool
	offer                      *harnesses.Offer
	BundlePath                 string
	Rollback                   bool
	ForceInstall               bool // re-run install even when stamped
	Reseed                     bool // re-push the config seed and dance again
}

// LoadResult carries the launched harness's connection details.
type LoadResult struct {
	Harness string
	URL     string // tokenized launch URL, host:port rewritten for the tunnel
	// Credential is the connection credential captured by the manifest's
	// credentialPattern (pairing code/password). It rides stdout only — the
	// same discipline as URL's token; never log it.
	Credential string
	HostPort   int // host-side forward port
	GuestPort  int // guest loopback port the service listens on
}

// extractLastMatch returns the LAST match's captured value in the text
// (restarts append; the newest line is the live one): group 1 when the
// pattern carries a capture group, else the whole match; "" when absent.
func extractLastMatch(text string, re *regexp.Regexp) string {
	matches := re.FindAllStringSubmatch(text, -1)
	if len(matches) == 0 {
		return ""
	}
	last := matches[len(matches)-1]
	if len(last) > 1 {
		return last[1]
	}
	return last[0]
}

// extractHarnessURL returns the LAST launch-URL match in the captured text.
func extractHarnessURL(text string, re *regexp.Regexp) string {
	return extractLastMatch(text, re)
}

// extractHarnessCredential returns the LAST credential match in the
// captured text (pairing code/password). Same last-wins rule as the URL.
func extractHarnessCredential(text string, re *regexp.Regexp) string {
	return extractLastMatch(text, re)
}

// redactURLs blanks every match's URL/credential span — group 1 when the
// pattern captures, else the whole match — preserving the surrounding label
// text (diagnostic excerpts of the log/journal ride user-visible errors;
// the token/code must not).
func redactURLs(s string, re *regexp.Regexp) string {
	idx := re.FindAllStringSubmatchIndex(s, -1)
	if len(idx) == 0 {
		return s
	}
	var b strings.Builder
	last := 0
	for _, m := range idx {
		gs, ge := 0, 1
		if len(m) > 2 && m[2] >= 0 { // the pattern's capture group
			gs, ge = 2, 3
		}
		b.WriteString(s[last:m[gs]])
		b.WriteString("[redacted]")
		last = m[ge]
	}
	b.WriteString(s[last:])
	return b.String()
}

// execQuiet runs one captured exec WITHOUT the shared exec path's
// stdout/stderr Logf lines (the redaction invariant: log and journal
// excerpts carry the tokenized launch URL). Metadata-only logging — argv
// bodies here are paths/pipelines, never values.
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

// Desktop saves each Orchestrator daemon as a distinct remote host. Prefer
// the same loopback port per sandbox regardless of the order tunnels open.
func preferredHarnessPort(id, harness string, guestPort int, desktop bool) int {
	if desktop && harness == orchestrator {
		return 16000 + int(crc32.ChecksumIEEE([]byte(id))%16000)
	}
	return guestPort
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
	unlock, err := r.lockHarness(ctx, id)
	if err != nil {
		return LoadResult{}, err
	}
	defer unlock()
	manifest, _, err := harnesses.Load(r.Env.StateRoot, harnessName)
	if err != nil {
		return LoadResult{}, err
	}
	if harnessName == orchestrator {
		if err := r.retireDaemonSchedule(ctx, id); err != nil {
			return LoadResult{}, err
		}
	}
	return r.loadHarnessLocked(ctx, id, manifest, opts)
}

// Commit the successful receipt, VM stamp and removal of the pending plan
// together, after verifying the service and its running executable.
func (r *RunFlow) recordHealthyHarness(st *state.State, harnessName string, bundle *harnessBundleTransaction) error {
	if bundle != nil {
		if st.HarnessBundles == nil {
			st.HarnessBundles = map[string]state.HarnessBundle{}
		}
		st.HarnessBundles[harnessName] = bundle.Receipt
		delete(st.HarnessPending, harnessName)
	}
	if st.Harnesses == nil {
		st.Harnesses = map[string]string{}
	}
	st.Harnesses[harnessName] = st.VMS.Sandbox.Name
	return state.NewStore(r.Env.SandboxDir(st.ID)).SaveHarness(st)
}

func (r *RunFlow) loadHarnessLocked(ctx context.Context, id string, manifest *harnesses.Manifest, opts LoadOptions) (result LoadResult, resultErr error) {
	harnessName := manifest.Name
	r.stepTimed("preflight", "Loading sandbox state")
	defer r.endStep()
	st, err := r.loadState(id)
	if err != nil {
		return LoadResult{}, err
	}
	if manifest.Tailnet != nil || st.Config.Tailnet != nil {
		if err := CheckTailnetBinding(st, manifest, opts.tailnetHostID); err != nil {
			return LoadResult{}, err
		}
		if opts.tailnetAuth == "" || opts.BundlePath == "" {
			return LoadResult{}, fmt.Errorf("use asb harness %s without a sandbox id", harnessName)
		}
		if err := checkPublisherUpgrade(st, manifest, opts.tailnetDigest); err != nil {
			return LoadResult{}, err
		}
		if err := ValidateTailnet(r.Env.StateRoot, manifest); err != nil {
			return LoadResult{}, err
		}
	}
	if pending, ok := st.HarnessPending[harnessName]; ok && !opts.resume && manifest.Tailnet == nil {
		return LoadResult{}, fmt.Errorf("interrupted deployment; run asb update %s --harness %s --resume (backup %s)", id, harnessName, pending.Backup)
	}
	if st.VMS == nil {
		return LoadResult{}, fmt.Errorf("sandbox '%s' has no VM record — recreate with 'asb new %s'", id, id)
	}
	var profile *config.Profile
	if !opts.resume {
		profile, err = config.Load(r.Env.StateRoot, st.Config.ProfileName)
		if err != nil {
			return LoadResult{}, err
		}
	}
	if err := r.checkStartPolicy(ctx, st, profile); err != nil {
		return LoadResult{}, err
	}
	// ONE provider snapshot for the whole invocation (the run flow's hot
	// path: every dialer resolves its IP from this cache instead of paying
	// a per-dial provider spawn).
	r.Snap = snapshotFor(ctx, r.Env, st)
	if _, err := r.startVMs(ctx, st); err != nil {
		return LoadResult{}, err
	}
	if profile != nil {
		// Warm refresh ensures renewal after registering this gateway.
		if err := r.WarmRefresh(ctx, st, profile); err != nil {
			return LoadResult{}, err
		}
	} else if _, err := EnsureGatewayRenewal(ctx, r.Env); err != nil {
		// Resume skips refresh. Keep recovery available if renewal fails.
		r.cons().warn("gateway renewal unavailable: %v", err)
	}
	// The launch-URL capture pattern is manifest data — compile it once for
	// the first-boot poll, the post-start capture, and the inactive diag.
	var urlRe *regexp.Regexp
	if manifest.URLPattern != "" {
		urlRe, err = regexp.Compile(manifest.URLPattern)
		if err != nil {
			return LoadResult{}, fmt.Errorf("harness %q urlPattern: %w", harnessName, err)
		}
	}
	var credRe *regexp.Regexp
	if manifest.CredentialPattern != "" {
		credRe, err = regexp.Compile(manifest.CredentialPattern)
		if err != nil {
			return LoadResult{}, fmt.Errorf("harness %q credentialPattern: %w", harnessName, err)
		}
	}
	sb := &GuestAdapter{VMName: st.VMS.Sandbox.Name, Key: r.guestKey(), ResolveIP: r.resolveVMIP, PublisherHostKey: st.VMS.PublisherHostKey}
	unitName := "asb-harness-" + harnessName + ".service"

	// home: the manifest's persistent state dir is agent-owned. A
	// manifest-only harness has no config seed to create it, and
	// /data/.config itself is root-owned, so create/chown it before install
	// (the install may write into the home; the service's log append and
	// state writes need it too). Idempotent on every load.
	if err := r.ensureHarnessHome(ctx, sb, manifest.Home); err != nil {
		return LoadResult{}, err
	}
	freshSeeded := false
	var seedFiles []string
	if manifest.SeedBeforeInstall && !opts.resume && harnesses.HasConfig(r.Env.StateRoot, harnessName) {
		cfgDir := harnesses.ConfigDir(r.Env.StateRoot, harnessName)
		seedFiles, err = walkHostFiles(cfgDir)
		if err != nil {
			return LoadResult{}, fmt.Errorf("walk harness %q seed tree: %w", harnessName, err)
		}
		if len(seedFiles) == 0 {
			return LoadResult{}, fmt.Errorf("harness %q seed dir %s holds no files", harnessName, cfgDir)
		}
		_, out, _, err := sb.execAgent(ctx, harnessSeedCheck(manifest.Home, seedFiles), 30*time.Second)
		if err != nil {
			return LoadResult{}, fmt.Errorf("harness seed marker check: %w", err)
		}
		if strings.TrimSpace(out) != "present" || opts.Reseed {
			if err := r.pushHarnessSeed(ctx, sb, manifest.Home, cfgDir, seedFiles, !manifest.SkipFirstBoot); err != nil {
				return LoadResult{}, err
			}
			freshSeeded = true
		}
	}
	preferred := preferredHarnessPort(id, harnessName, manifest.Port, opts.Desktop)
	if manifest.GuestService {
		old := st.HarnessBundles[harnessName]
		if useGuestService(old, opts) {
			if old.Release != nil && old.UpdateMode == "pinned" {
				return LoadResult{}, fmt.Errorf("exact release pinned; retain its exact manifest or explicitly migrate the installation")
			}
			return r.openGuestService(ctx, sb, st, manifest, urlRe, credRe, preferred)
		}
		// Never start a second service against a guest-owned database.
		if code, _, _, err := sb.execAgent(ctx, "test ! -e "+guest.POSIXSingleQuote(homeService(manifest)), 15*time.Second); err != nil || code != 0 {
			return LoadResult{}, fmt.Errorf("cannot deploy a local pin over the guest-managed installation")
		}
	}
	bundle, err := r.prepareHarnessBundle(ctx, sb, st, manifest, opts)
	if err != nil {
		return LoadResult{}, err
	}
	activated := false
	if bundle != nil {
		if harnessName == orchestrator {
			bundle.Receipt.UpdateMode = "pinned"
			if manifest.Env == nil {
				manifest.Env = map[string]string{}
			}
			manifest.Env["AO_DAEMON_UPDATE_MODE"] = "pinned"
		}
		defer func() {
			if !activated {
				resultErr = errors.Join(resultErr, r.restoreHarnessBundle(sb, st, manifest, unitName, bundle))
			}
		}()
		if err := r.activateHarnessBundle(ctx, sb, st, manifest, unitName, bundle, opts); err != nil {
			return LoadResult{}, err
		}
	}

	// install, stamp-gated: the stamp names the sandbox VM the pass
	// succeeded on (delete→new recreates keep the state record but mint a
	// new VM name → mismatch → fresh install). Health is NOT checked here —
	// see harnessInstall.
	if bundle != nil || (st.Harnesses[harnessName] == st.VMS.Sandbox.Name && !opts.ForceInstall) {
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
	// (a manifest-only harness's own defaults are fine).
	home := manifest.Home
	cfgDir := harnesses.ConfigDir(r.Env.StateRoot, harnessName)
	hasCfg := harnesses.HasConfig(r.Env.StateRoot, harnessName)
	if !opts.resume && home != "" && hasCfg && !manifest.SeedBeforeInstall {
		seedFiles, err = walkHostFiles(cfgDir)
		if err != nil {
			return LoadResult{}, fmt.Errorf("walk harness %q seed tree: %w", harnessName, err)
		}
		if len(seedFiles) == 0 {
			return LoadResult{}, fmt.Errorf("harness %q seed dir %s holds no files", harnessName, cfgDir)
		}
		_, mOut, _, err := sb.execAgent(ctx, harnessSeedCheck(home, seedFiles[:1]), 30*time.Second)
		if err != nil {
			return LoadResult{}, fmt.Errorf("harness seed marker check: %w", err)
		}
		if strings.TrimSpace(mOut) != "present" || opts.Reseed {
			r.stepTimed("harness", fmt.Sprintf("seeding config (%d files)", len(seedFiles)))
			if err := r.SubStep("harness", "seed", "config seed push (staged pushes + one root chown/chmod pass)", func() error {
				return r.pushHarnessSeed(ctx, sb, home, cfgDir, seedFiles, !manifest.SkipFirstBoot)
			}); err != nil {
				return LoadResult{}, err
			}
			freshSeeded = true
		}
	}

	// unit: push the rendered systemd unit + daemon-reload (quoted heredoc —
	// the unit text lands literally).
	r.stepTimed("harness", "pushing systemd unit")
	if err := r.SubStep("harness", "unit", "systemd unit push + daemon-reload", func() error {
		return pushHarnessUnit(ctx, sb, manifest, unitName)
	}); err != nil {
		return LoadResult{}, err
	}

	// first-boot dance: one boot against the just-pushed seed (the service
	// may generate/normalize config under its home on first run), then
	// stop + re-push the pristine seed. URL detection during the dance is
	// best-effort — the authoritative capture happens after the real start.
	if freshSeeded && home != "" && !manifest.SkipFirstBoot {
		r.stepTimed("harness", "first-boot dance (boot → stop → re-seed)")
		if err := r.SubStep("harness", "first-boot", "first-boot dance (boot → stop → re-seed)", func() error {
			return r.harnessFirstBoot(ctx, sb, manifest, unitName, cfgDir, seedFiles, urlRe)
		}); err != nil {
			return LoadResult{}, err
		}
	}

	if manifest.Tailnet != nil {
		if err := prepareTailnet(ctx, sb, opts.tailnetAuth, st.Harnesses[harnessName] != ""); err != nil {
			return LoadResult{}, err
		}
	}
	// start for real (a fresh log file so the URL capture reads THIS boot).
	startupSeconds := manifest.StartupTimeoutSeconds
	if startupSeconds == 0 {
		startupSeconds = 60
	}
	startupDeadline := time.Now().Add(time.Duration(startupSeconds) * time.Second)
	startupCtx, cancelStartup := context.WithDeadline(ctx, startupDeadline)
	defer cancelStartup()
	r.stepTimed("harness", fmt.Sprintf("starting %s (health poll ≤%d s)", unitName, startupSeconds))
	startBody := "systemctl restart " + unitName
	if lp := manifest.LogPath(); lp != "" {
		startBody = "rm -f " + guest.POSIXSingleQuote(lp) + "\n" + startBody
	}
	if exit, _, stderr, err := sb.execRoot(startupCtx, guest.RootBashScriptInvocation("harness-start", startBody), time.Until(startupDeadline)); err != nil || exit != 0 {
		return LoadResult{}, fmt.Errorf("harness start failed (exit %d): %v %s", exit, err, stderr)
	}
	// Probe unit liveness before health. Each guest call receives only the
	// remaining startup budget, including SSH and the health command itself.
	err = pollHarnessUntil(startupCtx, startupDeadline, func(probeCtx context.Context, remaining time.Duration) (bool, error) {
		exit, out, _, err := sb.execAgent(probeCtx, "systemctl is-active "+unitName, min(remaining, 15*time.Second))
		if err != nil {
			return false, err
		}
		if exit != 0 || strings.TrimSpace(out) != "active" {
			return false, errHarnessInactive
		}
		remaining = time.Until(startupDeadline)
		if remaining <= 0 {
			return false, context.DeadlineExceeded
		}
		exit, _, _, err = sb.execAgent(probeCtx, manifest.RenderHealth(manifest.Port), min(remaining, 30*time.Second))
		if err != nil {
			return false, err
		}
		if exit != 0 {
			return false, fmt.Errorf("health exit %d", exit)
		}
		return true, nil
	})
	if errors.Is(err, errHarnessInactive) {
		return LoadResult{}, r.harnessInactiveDiag(ctx, sb, manifest.LogPath(), unitName, manifest.URL, urlRe, credRe)
	}
	if err != nil {
		return LoadResult{}, fmt.Errorf("harness '%s' did not become healthy within %ds: %w", harnessName, startupSeconds, err)
	}
	if bundle != nil {
		if err := r.verifyRunningHarnessBundle(ctx, sb, manifest, unitName, bundle); err != nil {
			return LoadResult{}, err
		}
	}
	r.cons().info("harness %s healthy", harnessName)
	if err := r.recordHealthyHarness(st, harnessName, bundle); err != nil {
		return LoadResult{}, err
	}
	activated = true
	if opts.resume || manifest.Tailnet != nil {
		return LoadResult{Harness: harnessName}, nil
	}

	// URL capture: the manifest's log file when the harness declares one,
	// journald otherwise (quiet exec — the captured text carries the
	// tokenized URL and, when declared, the connection credential).
	urlSrc := "journalctl"
	var captured string
	if lp := manifest.LogPath(); lp != "" {
		urlSrc = lp
		_, uOut, _, err := execQuiet(ctx, sb, guest.DirectAgentArgs(
			"cat "+guest.POSIXSingleQuote(lp)+" 2>/dev/null"), 30*time.Second)
		if err != nil {
			return LoadResult{}, fmt.Errorf("harness URL capture: %w", err)
		}
		captured = uOut
	} else {
		_, jOut, _, err := execQuiet(ctx, sb, guest.RootBashScriptInvocation("harness-url",
			"journalctl -u "+unitName+" --no-pager -o cat | tail -200"), 30*time.Second)
		if err != nil {
			return LoadResult{}, fmt.Errorf("harness URL capture: %w", err)
		}
		captured = jOut
	}
	return r.harnessConnection(manifest, captured, urlSrc, urlRe, credRe, preferred)
}

func (r *RunFlow) harnessConnection(manifest *harnesses.Manifest, captured, urlSrc string, urlRe, credRe *regexp.Regexp, preferred int) (LoadResult, error) {
	harnessName := manifest.Name
	raw := manifest.URL
	if urlRe != nil {
		raw = extractHarnessURL(captured, urlRe)
	}
	if raw == "" {
		return LoadResult{}, fmt.Errorf("harness '%s' URL not found: no urlPattern match in %s", harnessName, urlSrc)
	}
	credential := ""
	if credRe != nil {
		credential = extractHarnessCredential(captured, credRe)
	}

	hostPort, err := pickHostPort(preferred)
	if err != nil {
		return LoadResult{}, err
	}
	launchURL, err := rewriteURLHostPort(raw, hostPort, manifest.Port)
	if err != nil {
		return LoadResult{}, err
	}
	// NO URL/token/credential here (or anywhere on the console/log) —
	// LoadResult only.
	r.endStep()
	r.cons().info("harness %s ready (guest port %d forwarded to host port %d)", harnessName, manifest.Port, hostPort)
	return LoadResult{Harness: harnessName, URL: launchURL, Credential: credential, HostPort: hostPort, GuestPort: manifest.Port}, nil
}

// harnessInstall runs the manifest's install as ONE agent exec (the
// provisionAgentForRun install shape): proxy-aware for download hosts,
// sentinel exit 41 on failure. There is deliberately NO pre-start health
// check here: a service
// harness's health probes the guest port its systemd unit opens only at
// start, and the unit is pushed/started LATER in the load flow — on a fresh
// sandbox nothing listens yet, so a pre-start poll is a guaranteed failure.
// The post-start health poll after `systemctl restart` is the authoritative
// gate: a broken install surfaces there with the log/journal diag, and the
// stamp is written only once that poll passes.
func (r *RunFlow) harnessInstall(ctx context.Context, sb *GuestAdapter, st *state.State, manifest *harnesses.Manifest) error {
	if manifest.Install == "" {
		return nil
	}
	pfx := guest.ProxyAwarePrefix(st.VMS.Gateway.IP)
	// Brace group, not a subshell: `({ cmd; } || exit 41)` lets `exit` terminate
	// only the subshell, so the sentinel never reaches the caller's status
	// (harmless while this is the only line, but the wrong shape to spread).
	installScript := "{ " + pfx + " " + manifest.Install + "; } || exit 41"
	installScript = recordFreshInstall(installScript, manifest.Software)
	installTimeout := 10 * time.Minute
	if manifest.InstallTimeoutSeconds > 0 {
		installTimeout = time.Duration(manifest.InstallTimeoutSeconds) * time.Second
	}
	res, _, hErrOut, err := sb.execRoot(ctx, guest.DirectAgentArgs(installScript), installTimeout)
	if err != nil {
		return fmt.Errorf("harness install: %w", err)
	}
	if res != 0 {
		return fmt.Errorf("harness '%s' install failed (exit %d): %s. If it was installed from a download host, that host may not be in the profile's networkAllow.",
			manifest.Name, res, hErrOut)
	}
	return nil
}

// ensureHarnessHome creates the manifest's persistent home and hands it to
// the agent user. The home is the harness contract's state dir;
// manifest-only harnesses (no config seed) have no other creator, and
// /data/.config itself is root-owned. Idempotent.
func (r *RunFlow) ensureHarnessHome(ctx context.Context, sb *GuestAdapter, home string) error {
	if home == "" {
		return nil
	}
	exit, _, stderr, err := sb.execRoot(ctx, guest.RootBashScriptInvocation("harness-home", harnessHomeScript(home, "agent")), 30*time.Second)
	if err != nil {
		return fmt.Errorf("harness home mkdir: %w", err)
	}
	if exit != 0 {
		return fmt.Errorf("harness home mkdir failed (exit %d): %s", exit, stderr)
	}
	return nil
}

func harnessFirstBootMarker(home string) string {
	return home + "/.asb-first-boot-pending"
}

// Pre-install seeds pass every file. Established post-install seeds pass
// their first file so ordinary launches preserve user edits to the rest.
// An unfinished first boot always requires another seed and boot dance.
func harnessSeedCheck(home string, files []string) string {
	checks := make([]string, 0, len(files))
	for _, file := range files {
		checks = append(checks, "[ -f "+guest.POSIXSingleQuote(home+"/"+file)+" ]")
	}
	return "if [ -f " + guest.POSIXSingleQuote(harnessFirstBootMarker(home)) + " ]; then echo absent; elif " + strings.Join(checks, " && ") + "; then echo present; else echo absent; fi"
}

var errHarnessInactive = errors.New("harness unit inactive")

func pollHarnessUntil(ctx context.Context, deadline time.Time, probe func(context.Context, time.Duration) (bool, error)) error {
	probeCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	var lastErr error
	for {
		if err := probeCtx.Err(); err != nil {
			return fmt.Errorf("%w (last: %v)", err, lastErr)
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return fmt.Errorf("%w (last: %v)", context.DeadlineExceeded, lastErr)
		}
		ready, err := probe(probeCtx, remaining)
		if time.Until(deadline) <= 0 {
			return fmt.Errorf("%w (last: %v)", context.DeadlineExceeded, err)
		}
		if errors.Is(err, errHarnessInactive) {
			return err
		}
		if err == nil && ready {
			return nil
		}
		lastErr = err
		wait := min(2*time.Second, time.Until(deadline))
		timer := time.NewTimer(wait)
		select {
		case <-probeCtx.Done():
			timer.Stop()
			return probeCtx.Err()
		case <-timer.C:
		}
	}
}

// Cleanup runs after a successful first restart even when health fails or
// the desktop disconnects. Keep the pending marker until health and cleanup
// both succeed so the next ordinary launch repeats the first-boot dance.
func finishHarnessFirstBoot(ctx context.Context, bootErr error, stop, restore, clearMarker func(context.Context) error) error {
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	if err := stop(cleanupCtx); err != nil {
		return errors.Join(bootErr, err)
	}
	if err := restore(cleanupCtx); err != nil {
		return errors.Join(bootErr, err)
	}
	if bootErr != nil {
		return bootErr
	}
	return clearMarker(cleanupCtx)
}

// harnessHomeScript creates home's missing directories as user when the
// nearest existing ancestor belongs to user, so a home such as
// /home/agent/.ao/host leaves no root-owned parent (/home/agent/.ao) that the
// harness cannot write. Under a root-owned ancestor such as /data/.config the
// directories are created as root. The home itself always ends up user-owned.
func harnessHomeScript(home, user string) string {
	h, u := guest.POSIXSingleQuote(home), guest.POSIXSingleQuote(user)
	return "set -eu\nparent=" + h + "\n" +
		"while [ ! -e \"$parent\" ]; do parent=$(dirname -- \"$parent\"); done\n" +
		"if [ \"$(stat -c %U -- \"$parent\")\" = " + u + " ]; then runuser -u " + u + " -- mkdir -p -- " + h + "; else mkdir -p -- " + h + "; fi\n" +
		"chown " + u + ":" + u + " -- " + h
}

// pushHarnessSeed pushes every host seed file into the guest harness home,
// then fixes ownership/modes in ONE root pass (pushText stages as root and
// its staged finalize mkdir -p's the parent dirs, so the recursive chown
// makes the WHOLE harness home agent-owned — dirs AND files — and the agent
// user can create files anywhere under it; .env rides 600 — credentials ride
// there).
func (r *RunFlow) pushHarnessSeed(ctx context.Context, sb *GuestAdapter, home, cfgDir string, files []string, firstBootPending bool) error {
	if err := r.ensureHarnessHome(ctx, sb, home); err != nil {
		return err
	}
	if firstBootPending {
		if exit, _, stderr, err := sb.execAgent(ctx, "touch "+guest.POSIXSingleQuote(harnessFirstBootMarker(home)), 30*time.Second); err != nil || exit != 0 {
			return fmt.Errorf("harness first-boot marker failed (exit %d): %v %s", exit, err, stderr)
		}
	}
	var envPaths, restPaths []string
	for _, rel := range files {
		content, err := os.ReadFile(filepath.Join(cfgDir, filepath.FromSlash(rel)))
		if err != nil {
			return err
		}
		guestPath := home + "/" + rel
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
	// agent user can create files anywhere in the tree (harness tooling
	// writes lockfiles under its profile dirs). chown does not touch modes —
	// the per-file chmods below still pin .env 600 / the rest 644.
	fmt.Fprintf(&b, "chown -R agent:agent %s\n", guest.POSIXSingleQuote(home))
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

// harnessFirstBoot boots the unit once against the fresh seed, stops it,
// and re-pushes the pristine seed. A fixed-URL harness reaches health
// before the stop. A URL-pattern harness waits for its launch line as a
// best-effort signal, reading its log file or journald.
func (r *RunFlow) harnessFirstBoot(ctx context.Context, sb *GuestAdapter, manifest *harnesses.Manifest, unitName, cfgDir string, files []string, urlRe *regexp.Regexp) (resultErr error) {
	logPath := manifest.LogPath()
	bootBudget := 60 * time.Second
	if urlRe == nil && manifest.StartupTimeoutSeconds > 0 {
		bootBudget = time.Duration(manifest.StartupTimeoutSeconds) * time.Second
	}
	bootDeadline := time.Now().Add(bootBudget)
	bootCtx, cancelBoot := context.WithDeadline(ctx, bootDeadline)
	defer cancelBoot()
	bootBody := "systemctl restart " + unitName
	if logPath != "" {
		bootBody = "rm -f " + guest.POSIXSingleQuote(logPath) + "\n" + bootBody
	}
	if exit, _, stderr, err := sb.execRoot(bootCtx, guest.RootBashScriptInvocation("harness-first-boot", bootBody), time.Until(bootDeadline)); err != nil || exit != 0 {
		return fmt.Errorf("harness first-boot restart failed (exit %d): %v %s", exit, err, stderr)
	}
	defer func() {
		resultErr = finishHarnessFirstBoot(ctx, resultErr,
			func(cleanupCtx context.Context) error {
				exit, _, stderr, err := sb.execRoot(cleanupCtx, guest.RootBashScriptInvocation("harness-first-stop", "systemctl stop "+unitName), 60*time.Second)
				if err != nil || exit != 0 {
					return fmt.Errorf("harness first-boot stop failed (exit %d): %v %s", exit, err, stderr)
				}
				return nil
			},
			func(cleanupCtx context.Context) error {
				return r.pushHarnessSeed(cleanupCtx, sb, manifest.Home, cfgDir, files, false)
			},
			func(cleanupCtx context.Context) error {
				exit, _, stderr, err := sb.execAgent(cleanupCtx, "rm -f "+guest.POSIXSingleQuote(harnessFirstBootMarker(manifest.Home)), 30*time.Second)
				if err != nil || exit != 0 {
					return fmt.Errorf("harness first-boot marker cleanup failed (exit %d): %v %s", exit, err, stderr)
				}
				return nil
			})
	}()
	if urlRe == nil {
		err := pollHarnessUntil(bootCtx, bootDeadline, func(probeCtx context.Context, remaining time.Duration) (bool, error) {
			exit, _, _, err := sb.execAgent(probeCtx, manifest.RenderHealth(manifest.Port), min(remaining, 30*time.Second))
			if err != nil {
				return false, err
			}
			if exit != 0 {
				return false, fmt.Errorf("health exit %d", exit)
			}
			return true, nil
		})
		if err != nil {
			return fmt.Errorf("harness first boot did not become healthy: %w", err)
		}
	} else {
		deadline := time.Now().Add(60 * time.Second)
		for {
			var out string
			if logPath != "" {
				_, cOut, _, err := execQuiet(ctx, sb, guest.DirectAgentArgs(
					"cat "+guest.POSIXSingleQuote(logPath)+" 2>/dev/null"), 15*time.Second)
				if err == nil {
					out = cOut
				}
			} else {
				_, jOut, _, err := execQuiet(ctx, sb, guest.RootBashScriptInvocation("harness-first-url",
					"journalctl -u "+unitName+" --no-pager -o cat | tail -200"), 15*time.Second)
				if err == nil {
					out = jOut
				}
			}
			if extractHarnessURL(out, urlRe) != "" {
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
	}
	return nil
}

// harnessInactiveDiag captures the unit's log tail + journal tail and
// returns the failure error carrying both (quiet exec + URL/credential
// redaction: the excerpt may contain the tokenized launch line or the
// pairing credential). logPath is "" when the harness declares no log file
// — the journal excerpt then rides alone; credRe is nil when the manifest
// declares no credentialPattern.
func (r *RunFlow) harnessInactiveDiag(ctx context.Context, sb *GuestAdapter, logPath, unitName, fixedURL string, urlRe, credRe *regexp.Regexp) error {
	var b strings.Builder
	if logPath != "" {
		fmt.Fprintf(&b, "tail -40 %s 2>/dev/null || true\n", guest.POSIXSingleQuote(logPath))
	}
	fmt.Fprintf(&b, "journalctl -u %s --no-pager -n 40 -o cat 2>&1 || true", unitName)
	_, diag, _, err := execQuiet(ctx, sb, guest.RootBashScriptInvocation("harness-diag", b.String()), 30*time.Second)
	if err != nil {
		return fmt.Errorf("harness unit %s is inactive (diagnostics unavailable: %v)", unitName, err)
	}
	diag = redactHarnessDiagnostic(diag, fixedURL, urlRe, credRe)
	return fmt.Errorf("harness unit %s is inactive:\n%s", unitName, diag)
}

func redactHarnessDiagnostic(diag, fixedURL string, urlRe, credRe *regexp.Regexp) string {
	type span struct{ start, end int }
	var spans []span
	for _, re := range []*regexp.Regexp{urlRe, credRe} {
		if re == nil {
			continue
		}
		for _, match := range re.FindAllStringSubmatchIndex(diag, -1) {
			start, end := match[0], match[1]
			if len(match) > 2 && match[2] >= 0 {
				start, end = match[2], match[3]
			}
			spans = append(spans, span{start, end})
		}
	}
	if fixedURL != "" {
		for offset := 0; offset < len(diag); {
			index := strings.Index(diag[offset:], fixedURL)
			if index < 0 {
				break
			}
			start := offset + index
			end := start + len(fixedURL)
			spans = append(spans, span{start, end})
			offset = end
		}
	}
	if len(spans) == 0 {
		return diag
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].start < spans[j].start })
	var out strings.Builder
	position := 0
	for _, part := range spans {
		if part.end <= position {
			continue
		}
		if part.start > position {
			out.WriteString(diag[position:part.start])
			out.WriteString("[redacted]")
		} else if position == 0 {
			out.WriteString("[redacted]")
		}
		position = part.end
	}
	out.WriteString(diag[position:])
	return out.String()
}

func pushHarnessUnit(ctx context.Context, sb *GuestAdapter, manifest *harnesses.Manifest, unitName string) error {
	unitText := manifest.RenderUnit(unitName)
	unitBody := "cat > /etc/systemd/system/" + unitName + " <<'ASB_UNIT_EOF'\n" + unitText + "\nASB_UNIT_EOF\n" +
		"chmod 644 /etc/systemd/system/" + unitName + "\nsystemctl daemon-reload"
	exit, _, stderr, err := sb.execRoot(ctx, guest.RootBashScriptInvocation("harness-unit", unitBody), 60*time.Second)
	if err != nil {
		return fmt.Errorf("harness unit push: %w: %s", err, stderr)
	}
	if exit != 0 {
		return fmt.Errorf("harness unit push failed (exit %d): %s", exit, stderr)
	}
	return nil
}
