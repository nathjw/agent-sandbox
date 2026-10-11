package app

import (
	"context"
	crand "crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"time"

	"asb/internal/create"
	"asb/internal/guest"
	"asb/internal/state"
)

// newSyncDeps wires the create.SyncDeps implementation (bundle-push via the
// guest channel; §12 implicit source).
func newSyncDeps(env *Env, st *state.State) create.SyncDeps {
	return &syncDepsImpl{env: env, st: st}
}

type syncDepsImpl struct {
	env *Env
	st  *state.State
}

// ProvisionWorkspaceRepo pushes the cwd repo state into inVmPath (§12:
// implicit source — cwd git repo bundle-push, else empty dir is already made).
func (s *syncDepsImpl) ProvisionWorkspaceRepo(ctx context.Context, inVmPath string, hostPath *string) error {
	if hostPath == nil || *hostPath == "" {
		return nil // empty workspace
	}
	return PushHostRepo(ctx, s.env, s.st, *hostPath, inVmPath, false, nil)
}

// syncProgress is the per-leg progress sink for PushHostRepo (nil = silent;
// the create pipeline passes a console, sync passes the verb console + debug
// flag via syncStep wrappers inside).
type syncProgress interface {
	Leg(what string)
}

// consoleProgress adapts ConsoleI to syncProgress.
type consoleProgress struct{ c ConsoleI }

func (p consoleProgress) Leg(what string) { p.c.Info("sync: %s", what) }

// PushHostRepo exports the host repo (host git) → SFTP → install in-guest
// (§12 export/install). existingRepo selects the destination mechanism: the
// fresh-clone+move path (create/provision) or the §12 reshape variant
// (checkout-host-state.sh; F-35: the old path cp -a MERGED into the existing
// workspace, so host-deleted files survived every re-push).
// prog (nullable) reports the three transfer legs: host export, SFTP push,
// guest install.
func PushHostRepo(ctx context.Context, env *Env, st *state.State, hostPath, inVmPath string, existingRepo bool, prog syncProgress) error {
	start := time.Now()
	logLeg := func(name string) func() { // per-leg timing helper
		t0 := time.Now()
		return func() { Logf("timing sync-leg=%s took=%s", name, time.Since(t0).Round(time.Millisecond)) }
	}
	if prog != nil {
		prog.Leg("exporting host bundle (WIP snapshot + refs)")
	}
	done := logLeg("export")
	bundle, meta, err := exportHostBundle(hostPath)
	done()
	if err != nil {
		return err
	}
	defer func() { _ = osRemove(bundle) }()
	sb := &GuestAdapter{VMName: st.VMS.Sandbox.Name, Key: loadGuestKey(env), ResolveIP: env.ResolveVMIP()}
	// unique per-invocation guest staging path: the FIXED /tmp/asb-sync.bundle
	// collided across concurrent syncs against one sandbox (F-25 covered the
	// host side only; §12). Generated host-side ONCE and threaded through the
	// SFTP push + every exec that names it; removed best-effort on
	// completion AND failure.
	guestBundle := guestSyncBundlePath()
	defer func() {
		_, _, _, _ = sb.execRoot(ctx, guest.RootBashScriptInvocation("cleanup",
			"sudo rm -f "+guestBundle), 15*time.Second)
	}()
	// SFTP push the bundle to the staging path
	if prog != nil {
		prog.Leg(fmt.Sprintf("SFTP push bundle (%d KB)", mustReadFile(bundle)/1024))
	}
	done = logLeg("sftp-push")
	err = sb.PushBundle(ctx, bundle, guestBundle)
	done()
	if err != nil {
		return err
	}
	if existingRepo {
		// §12 reshape variant for an EXISTING destination repo (mirror
		// semantics: deletions + full tree reshape, untracked agent-home/
		// untouched): fetch the bundle's refs into the guest repo, then run
		// checkout-host-state.sh (branch/head/snapshot arrive in the bundle).
		if prog != nil {
			prog.Leg("installing in-guest (bundle fetch + reshape to host state)")
		}
		done = logLeg("install")
		rerr := reshapeGuestRepo(ctx, sb, inVmPath, meta, guestBundle)
		done()
		if rerr != nil {
			return rerr
		}
		Logf("timing sync=push-transfer total took=%s", time.Since(start).Round(time.Millisecond))
		return nil
	}
	if prog != nil {
		prog.Leg("installing in-guest (staged clone + move into workspace)")
	}
	// install via the guest script (root argv; §12 install contract)
	// `git clone <bundle> <inVmPath>` cannot run in place (the workspace dir
	// already exists with .git/info/exclude etc.), so clone into a staging
	// dir and move the repo tree into the workspace. install-repo-bundle.sh
	// takes <workspaceRoot>/<clonePath> so root=/tmp and
	// clonePath=asb-clone-<hex> gives a clean staging dir.
	stage := "asb-clone-" + randHex6()
	args := []string{guestBundle, "/tmp", "/tmp/" + stage,
		meta["origin"], meta["branch"], meta["head"], meta["snapshot"]}
	done = logLeg("install")
	exit, stdout, stderr, err := sb.pushScriptAs(ctx, false, "scripts/guest/install-repo-bundle.sh", args...)
	if err != nil {
		return err
	}
	if exit != 0 {
		return fmt.Errorf("install-repo-bundle exit %d: %s%s", exit, stdout, stderr)
	}
	// move the staged repo into the workspace (the workspace dir becomes the
	// repo root; agent-home now lives OUTSIDE it at
	// /data/.config/workspace/<name>/agent-home, §01 - the cp -a merge can
	// no longer collide with agent state)
	move := fmt.Sprintf(
		"sudo sh -c 'cp -a /tmp/%s/. %s/ && rm -rf /tmp/%s' && sudo chown -R agent:agent %s",
		stage, guest.POSIXSingleQuote(inVmPath), stage, guest.POSIXSingleQuote(inVmPath))
	exit2, _, moveErr, err2 := sb.execRoot(ctx, guest.RootBashScriptInvocation("ws-repo-move", move), 120*time.Second)
	// the `rm -rf` chained inside the sh -c is dead text (quote alignment
	// swallows it into $0) — the staging dir survives every push. Remove it
	// best-effort OUTSIDE that quoting, regardless of the move outcome (§12:
	// cleanup is never chained).
	_, _, _, _ = sb.execRoot(ctx, guest.RootBashScriptInvocation("cleanup",
		"sudo rm -rf /tmp/"+stage), 15*time.Second)
	if err2 != nil || exit2 != 0 {
		return fmt.Errorf("workspace repo move: exit %d: %s (%v)", exit2, moveErr, err2)
	}
	Logf("timing sync=push-transfer total took=%s", time.Since(start).Round(time.Millisecond))
	return nil
}

// mustReadFile returns the file size in bytes (0 on error — progress only).
func mustReadFile(p string) int {
	fi, err := os.Stat(p)
	if err != nil {
		return 0
	}
	return int(fi.Size())
}

// reshapeGuestRepo applies the host bundle to an EXISTING guest repo (§12
// reshape): bundle-fetch the branch + sync ref into the guest repo (local
// bundle path — NO proxy egress), then checkout-host-state.sh moves the
// workspace onto branch@head and replays the WIP (cherry-pick -n + reset —
// deletions land unstaged, mirror semantics §12 step 8).
func reshapeGuestRepo(ctx context.Context, sb *GuestAdapter, inVmPath string, meta map[string]string, guestBundle string) error {
	// fetch (never a clone-in-place; agent-home/ must survive). Branches
	// land under refs/asb-fx/* — fetching INTO refs/heads/* refuses for the
	// currently-checked-out branch; the reshape checkout moves the head from
	// the fetched SHAs directly (the objects are what the bundle carries).
	fetch := fmt.Sprintf(
		"cd %s && git fetch %s '+refs/heads/*:refs/asb-fx/*' '+refs/asb/sync:refs/asb/sync'",
		guest.POSIXSingleQuote(inVmPath), guest.POSIXSingleQuote(guestBundle))
	// agent-user exec (§12: the workspace is agent-owned; F-32)
	if exit, _, stderr, err := sb.execAgent(ctx, fetch, 120*time.Second); err != nil || exit != 0 {
		return fmt.Errorf("bundle fetch in guest: exit %d: %s (%v)", exit, stderr, err)
	}
	// reshape (positional contract: dir, branch?, head, snapshot?, force, origin?)
	force := "" // the §12 gates already guaranteed a clean destination
	reshape := []string{inVmPath, meta["branch"], meta["head"], meta["snapshot"], force, meta["origin"]}
	exit, stdout, stderr, err := sb.pushScriptAs(ctx, false, "scripts/guest/checkout-host-state.sh", reshape...)
	if err != nil {
		return err
	}
	if exit != 0 {
		return fmt.Errorf("checkout-host-state exit %d: %s%s", exit, stdout, stderr)
	}
	return nil
}

// exitCode runs a host command and returns just its exit status. A hung git
// gets a 5-minute budget (§09 default is unbounded for CAPTURED guest exec;
// host-side git is budgeted so a wedged repo cannot block the verb forever).
func exitCode(name string, args ...string) (int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	err := cmd.Run()
	if err == nil {
		return 0, nil
	}
	if ctx.Err() == context.DeadlineExceeded {
		return -1, fmt.Errorf("%s timed out after 5m", name)
	}
	ee, ok := err.(*exec.ExitError)
	if !ok {
		return -1, err
	}
	return ee.ExitCode(), nil
}

// SyncRun implements vm sync push|pull (§12): resolve workspace hostPath →
// inspect both sides → gates → transfer.
//
// Progress + timing surface (§23): every phase is announced to the console
// and timed; under --debug each phase also prints "[sync.<phase>] done in
// <d>" / "[sync.<phase>] FAILED in <d>". All durations land in the
// invocation file log regardless ("timing sync=<phase> took=…").
func SyncRun(ctx context.Context, env *Env, id, wsName, direction string, force, full bool, c ConsoleI) error {
	start := time.Now()
	st, err := state.NewStore(env.SandboxDir(id)).Load()
	if err != nil {
		return err
	}
	ws := st.WorkspaceByName(wsName)
	if ws == nil {
		return fmt.Errorf("workspace '%s' does not exist; run 'asb workspace new %s -w %s --agent <agent>' first",
			wsName, id, wsName)
	}
	hostPath, err := HostPathForWorkspace(ws)
	if err != nil {
		return err
	}
	c.Info("sync %s: workspace '%s' (%s ⇄ %s)", direction, ws.Name, hostPath, ws.InVmPath)
	// ONE Hyper-V snapshot for the verb (§15 hot path): the reachability
	// probe + every in-guest exec dial the snapshot's IP (zero spawns on a
	// hit) instead of a fresh Get-VMNetworkAdapter pwsh spawn per resolve.
	snap := snapshotFor(ctx, env, st)
	sb := &GuestAdapter{VMName: st.VMS.Sandbox.Name, Key: loadGuestKey(env), ResolveIP: snap.ResolveIP()}
	// reachability probe before any transfer (§12 step 1)
	if err := syncStep(env.Debug, c, "reach", "SSH reachability probe", func() error {
		return sb.Reach(ctx)
	}); err != nil {
		return fmt.Errorf("sandbox unreachable: %w", err)
	}
	switch direction {
	case "push":
		err = syncPush(ctx, env, st, ws, hostPath, force, full, sb, c)
	case "pull":
		err = syncPull(ctx, env, st, ws, hostPath, force, full, sb, c)
	default:
		err = fmt.Errorf("unknown direction %q", direction)
	}
	Logf("timing sync=%s total took=%s", direction, time.Since(start).Round(time.Millisecond))
	return err
}

// syncStep times ONE sync phase (the §23 debug mirror for the §12 verb):
// console Info always ("sync: <what>"), "[sync.<phase>] done in <d>" under
// --debug, file-log timing line always. Mirrors RunFlow.SubStep for a verb
// that has no step windows of its own.
func syncStep(debug bool, c ConsoleI, phase, what string, fn func() error) error {
	start := time.Now()
	c.Info("sync: %s", what)
	err := fn()
	d := time.Since(start).Round(time.Millisecond)
	if err != nil {
		Logf("timing sync=%s took=%s err=%v", phase, d, err)
		if debug {
			c.Info("[sync.%s] FAILED in %s: %v", phase, d, err)
		}
		return err
	}
	Logf("timing sync=%s took=%s", phase, d)
	if debug {
		c.Info("[sync.%s] done in %s", phase, d)
	}
	return nil
}
func syncPush(ctx context.Context, env *Env, st *state.State, ws *state.Workspace, hostPath string, force, full bool, sb *GuestAdapter, c ConsoleI) error {
	debug := env.Debug
	// inspect BOTH sides (§12 step 2)
	var guestMeta *syncMetadata
	var hostMeta *hostRepoMeta
	if err := syncStep(debug, c, "inspect", "inspecting guest + host repos (branch/head/dirty/origin)", func() error {
		var err error
		guestMeta, err = sb.InspectRepo(ctx, ws.InVmPath)
		if err != nil {
			return err
		}
		hostMeta = inspectHostRepo(hostPath)
		return nil
	}); err != nil {
		return err
	}
	if os.Getenv("ASB_DEBUG") != "" || os.Getenv("ASB_SYNC_DEBUG") != "" {
		fmt.Fprintf(os.Stderr, "[syncdebug] host: repo=%v dirty=%v branch=%q head=%q origin=%q | guest: repo=%v dirty=%v branch=%q head=%q origin=%q\n",
			hostMeta.IsGitRepo(), hostMeta.IsDirty(), hostMeta.Branch(), hostMeta.Head(), hostMeta.Origin(),
			guestMeta.IsGitRepo(), guestMeta.IsDirty(), guestMeta.Branch(), guestMeta.Head(), guestMeta.Origin())
	}
	// §12 step 3 divergence probe: does the destination (guest) hold commits
	// the source (host) lacks? `git merge-base --is-ancestor` IN-GUEST (the
	// guest owns its objects). The body distinguishes failure modes: the dst
	// object must resolve (cat-file -e, else exit 3 = fail closed); exit ≥2
	// otherwise = the SRC head is unknown to the guest = the normal forward
	// case (the host has commits the guest lacks) → allow. Exit mapping in
	// mergeBaseAncestor; transport errors fail closed via dstAheadOf.
	var dstAhead bool
	if err := syncStep(debug, c, "divergence", "divergence probe (merge-base in-guest)", func() error {
		dstAhead = dstAheadOf(func(dst, src string) (bool, error) {
			exit, _, _, err := sb.execRoot(ctx, guest.RootBashScriptInvocation("divergence",
				fmt.Sprintf("cd %s && git cat-file -e '%s' 2>/dev/null || exit 3; git merge-base --is-ancestor '%s' '%s'",
					ws.InVmPath, dst, dst, src)), 30*time.Second)
			if err != nil {
				return false, err
			}
			return mergeBaseAncestor(exit)
		}, guestMeta.Head(), hostMeta.Head())
		return nil
	}); err != nil {
		return err
	}
	allow, inSync, reason := SyncGates(hostMeta, guestMeta, force, full, dstAhead)
	if !allow {
		return fmt.Errorf("sync push refused: %s (use --force to stash the destination, or --full)", reason)
	}
	if inSync {
		c.Info("already in sync")
		return nil
	}
	// --force: stash the destination first (recoverable, §12 step 5)
	if force && guestMeta.IsGitRepo() {
		if err := syncStep(debug, c, "stash", "stashing guest destination (--force; recoverable)", func() error {
			return sb.GuestStash(ctx, ws.InVmPath)
		}); err != nil {
			c.Warn("guest stash failed (continuing): %v", err)
		}
	}
	// transfer: export → SFTP → install (§12 export/install)
	if err := syncStep(debug, c, "transfer", "export bundle → SFTP push → install in-guest", func() error {
		return PushHostRepo(ctx, env, st, hostPath, ws.InVmPath, guestMeta.IsGitRepo(), consoleProgress{c: c})
	}); err != nil {
		return err
	}
	c.Success("pushed %s → %s (branch %s @ %s)", hostPath, ws.InVmPath, hostMeta.Branch(), shortHead(hostMeta.Head()))
	return nil
}

func syncPull(ctx context.Context, env *Env, st *state.State, ws *state.Workspace, hostPath string, force, full bool, sb *GuestAdapter, c ConsoleI) error {
	debug := env.Debug
	var guestMeta *syncMetadata
	var hostMeta *hostRepoMeta
	if err := syncStep(debug, c, "inspect", "inspecting host + guest repos (branch/head/dirty/origin)", func() error {
		var err error
		hostMeta = inspectHostRepo(hostPath)
		guestMeta, err = sb.InspectRepo(ctx, ws.InVmPath)
		return err
	}); err != nil {
		return err
	}
	// §12 step 3 divergence probe for pull: does the HOST hold commits the
	// guest lacks? Probed host-side (the host owns its objects; dst = host
	// head). cat-file -e gates the dst object (exit 3 = fail closed); ≥2 =
	// the guest head is unknown to the host = the guest is ahead (forward
	// case for a pull) → allow.
	var dstAhead bool
	if err := syncStep(debug, c, "divergence", "divergence probe (merge-base host-side)", func() error {
		dstAhead = dstAheadOf(func(dst, src string) (bool, error) {
			if ec, _ := exitCode("git", "-C", hostPath, "cat-file", "-e", dst); ec != 0 {
				return false, fmt.Errorf("host cannot resolve its own head %s", dst)
			}
			exit, err := exitCode("git", "-C", hostPath, "merge-base", "--is-ancestor", dst, src)
			if err != nil {
				return false, err
			}
			return mergeBaseAncestor(exit)
		}, hostMeta.Head(), guestMeta.Head())
		return nil
	}); err != nil {
		return err
	}
	allow, inSync, reason := SyncGates(guestMeta, hostMeta, force, full, dstAhead)
	if !allow {
		return fmt.Errorf("sync pull refused: %s (use --force to stash the destination, or --full)", reason)
	}
	if inSync {
		c.Info("already in sync")
		return nil
	}
	if force && hostMeta.IsGitRepo() {
		if err := syncStep(debug, c, "stash", "stashing host destination (--force; recoverable)", func() error {
			return hostStash(hostPath)
		}); err != nil {
			c.Warn("host stash failed (continuing): %v", err)
		}
	}
	// export in-guest → pull bundle → install host-side (§12 host pull path).
	// Thin bundle when the destination HEAD is resolvable guest-side (§12:24):
	// the export bounds the delta at the host's HEAD. An unresolvable HEAD →
	// complete bundle (the export script's merge-base fallback).
	var meta map[string]string
	guestBundle := guestSyncBundlePath()
	defer func() {
		// best-effort guest staging cleanup on completion AND failure
		// (§12; the export writes a unique per-invocation path)
		_, _, _, _ = sb.execRoot(ctx, guest.RootBashScriptInvocation("cleanup",
			"sudo rm -f "+guestBundle), 15*time.Second)
	}()
	if err := syncStep(debug, c, "export", "exporting guest bundle (WIP snapshot + refs; thin vs peer HEAD)", func() error {
		var err error
		meta, err = sb.ExportBundle(ctx, ws.InVmPath, guestBundle, hostMeta.Head())
		return err
	}); err != nil {
		return err
	}
	local := bundleHostPath()
	defer func() { _ = osRemove(local) }()
	if err := syncStep(debug, c, "transfer", "SFTP pull bundle → install host-side (fetch + checkout + WIP replay unstaged)", func() error {
		if err := sb.Pull(ctx, guestBundle, local); err != nil {
			return err
		}
		return installHostBundle(local, hostPath, meta)
	}); err != nil {
		return err
	}
	c.Success("pulled %s → %s (branch %s @ %s)", ws.InVmPath, hostPath, meta["branch"], shortHead(meta["head"]))
	return nil
}

// shortHead renders a 12-hex HEAD for progress lines (full hash stays in the
// invocation log; the console line is for humans).
func shortHead(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	return h
}

func bundleHostPath() string {
	return uniqueTempPath("asb-sync.bundle")
}

// NewCreateSyncDeps builds the create.SyncDeps bound to a specific sandbox
// (called from the orchestrator once the state record exists).
func NewCreateSyncDeps(env *Env, st *state.State) create.SyncDeps {
	return &syncDepsImpl{env: env, st: st}
}

// randHex6 returns 6 hex chars for staging names (§constants staging shape).
func randHex6() string {
	b := make([]byte, 3)
	if _, err := crand.Read(b); err != nil {
		return "000000"
	}
	return hex.EncodeToString(b)
}

// randHex8 returns 8 hex chars (unique per-invocation guest staging paths).
func randHex8() string {
	b := make([]byte, 4)
	if _, err := crand.Read(b); err != nil {
		return "00000000"
	}
	return hex.EncodeToString(b)
}

// guestSyncBundlePath is a unique per-invocation guest staging bundle path
// (§12): the FIXED /tmp/asb-sync.bundle collided across concurrent syncs
// against one sandbox — F-25 covered the host side only. Hex-only charset
// (safe unquoted in shell bodies).
func guestSyncBundlePath() string {
	return "/tmp/asb-sync-" + randHex8() + ".bundle"
}
