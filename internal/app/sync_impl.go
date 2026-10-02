package app

import (
	"context"
	crand "crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"time"

	"asb/internal/cli"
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
	return PushHostRepo(ctx, s.env, s.st, *hostPath, inVmPath)
}

// PushHostRepo exports the host repo (host git) → SFTP → install in-guest
// (§12 export/install).
func PushHostRepo(ctx context.Context, env *Env, st *state.State, hostPath, inVmPath string) error {
	bundle, meta, err := exportHostBundle(hostPath)
	if err != nil {
		return err
	}
	defer func() { _ = osRemove(bundle) }()
	sb := &GuestAdapter{VMName: st.VMS.Sandbox.Name, Key: loadGuestKey(env), ResolveIP: env.ResolveVMIP()}
	// SFTP push the bundle to /tmp/asb-sync.bundle
	if err := sb.PushBundle(ctx, bundle, "/tmp/asb-sync.bundle"); err != nil {
		return err
	}
	// install via the guest script (root argv; §12 install contract)
	// The workspace dir already holds agent-home/ (§12 provision order), so
	// `git clone <bundle> <inVmPath>` cannot run in place — clone into a
	// staging dir, then move the repo tree into the workspace (agent-home
	// preserved). install-repo-bundle.sh takes <workspaceRoot>/<clonePath>
	// so root=/tmp and clonePath=asb-clone-<hex> gives a clean staging dir.
	stage := "asb-clone-" + randHex6()
	args := []string{"/tmp/asb-sync.bundle", "/tmp", "/tmp/" + stage,
		orEmpty(meta["origin"]), orEmpty(meta["branch"]), meta["head"], orEmpty(meta["snapshot"])}
	exit, stdout, stderr, err := sb.pushScript(ctx, "scripts/guest/install-repo-bundle.sh", args...)
	if err != nil {
		return err
	}
	if exit != 0 {
		return fmt.Errorf("install-repo-bundle exit %d: %s%s", exit, stdout, stderr)
	}
	if exit != 0 {
		return fmt.Errorf("install-repo-bundle exit %d: %s%s", exit, stdout, stderr)
	}
	// move the staged repo into the workspace (agent-home preserved; the
	// workspace dir becomes the repo root)
	move := fmt.Sprintf(
		"sudo sh -c 'cp -a /tmp/%s/. %s/ && rm -rf /tmp/%s' && sudo chown -R agent:agent %s",
		stage, guest.POSIXSingleQuote(inVmPath), stage, guest.POSIXSingleQuote(inVmPath))
	if exit2, _, moveErr, err2 := sb.execRoot(ctx, guest.RootBashScriptInvocation("ws-repo-move", move), 120*time.Second); err2 != nil || exit2 != 0 {
		return fmt.Errorf("workspace repo move: exit %d: %s (%v)", exit2, moveErr, err2)
	}
	// agent-home/ is an asb-provisioned artifact INSIDE the repo dir — exclude
	// it workspace-locally (.git/info/exclude, never committed) so the §12
	// sync gates see a clean tree and the in-sync no-op can fire.
	exclude := fmt.Sprintf(
		"grep -qxF 'agent-home/' %s/.git/info/exclude 2>/dev/null || echo 'agent-home/' >> %s/.git/info/exclude",
		guest.POSIXSingleQuote(inVmPath), guest.POSIXSingleQuote(inVmPath))
	if exit3, _, exErr, err3 := sb.execRoot(ctx, guest.RootBashScriptInvocation("ws-agent-exclude", exclude), 60*time.Second); err3 != nil || exit3 != 0 {
		return fmt.Errorf("agent-home exclude: exit %d: %s (%v)", exit3, exErr, err3)
	}
	// staged bundle removed by a SEPARATE rm (never chained, §12)
	_, _, _, _ = sb.execRoot(ctx, guest.RootBashScriptInvocation("cleanup",
		"sudo rm -f /tmp/asb-sync.bundle"), 15*time.Second)
	return nil
}

func orEmpty(s string) string {
	if s == "" {
		return "''"
	}
	return s
}

// exitCode runs a host command and returns just its exit status.
func exitCode(name string, args ...string) (int, error) {
	err := exec.Command(name, args...).Run()
	if err == nil {
		return 0, nil
	}
	ee, ok := err.(*exec.ExitError)
	if !ok {
		return -1, err
	}
	return ee.ExitCode(), nil
}

// SyncRun implements vm sync push|pull (§12): resolve workspace hostPath →
// inspect both sides → gates → transfer.
func SyncRun(ctx context.Context, env *Env, id, wsName, direction string, force, full bool, c ConsoleI) error {
	st, err := state.NewStore(env.SandboxDir(id)).Load()
	if err != nil {
		return err
	}
	ws := st.WorkspaceByName(wsName)
	if ws == nil {
		return fmt.Errorf("workspace '%s' does not exist; run 'asb vm workspace new %s -w %s --agent <agent>' first",
			wsName, id, wsName)
	}
	hostPath, err := HostPathForWorkspace(ws)
	if err != nil {
		return err
	}
	sb := &GuestAdapter{VMName: st.VMS.Sandbox.Name, Key: loadGuestKey(env), ResolveIP: env.ResolveVMIP()}
	// reachability probe before any transfer (§12 step 1)
	if err := sb.Reach(ctx); err != nil {
		return fmt.Errorf("sandbox unreachable: %w", err)
	}
	switch direction {
	case "push":
		return syncPush(ctx, env, st, ws, hostPath, force, full, sb, c)
	case "pull":
		return syncPull(ctx, env, st, ws, hostPath, force, full, sb, c)
	}
	return fmt.Errorf("unknown direction %q", direction)
}

func syncPush(ctx context.Context, env *Env, st *state.State, ws *state.Workspace, hostPath string, force, full bool, sb *GuestAdapter, c ConsoleI) error {
	// inspect BOTH sides (§12 step 2)
	guestMeta, err := sb.InspectRepo(ctx, ws.InVmPath)
	if err != nil {
		return err
	}
	hostMeta := inspectHostRepo(hostPath)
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
	dstAhead := dstAheadOf(func(dst, src string) (bool, error) {
		exit, _, _, err := sb.execRoot(ctx, guest.RootBashScriptInvocation("divergence",
			fmt.Sprintf("cd %s && git cat-file -e '%s' 2>/dev/null || exit 3; git merge-base --is-ancestor '%s' '%s'",
				ws.InVmPath, dst, dst, src)), 30*time.Second)
		if err != nil {
			return false, err
		}
		return mergeBaseAncestor(exit)
	}, guestMeta.Head(), hostMeta.Head())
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
		if err := sb.GuestStash(ctx, ws.InVmPath); err != nil {
			c.Warn("guest stash failed (continuing): %v", err)
		}
	}
	return PushHostRepo(ctx, env, st, hostPath, ws.InVmPath)
}

func syncPull(ctx context.Context, env *Env, st *state.State, ws *state.Workspace, hostPath string, force, full bool, sb *GuestAdapter, c ConsoleI) error {
	hostMeta := inspectHostRepo(hostPath)
	guestMeta, err := sb.InspectRepo(ctx, ws.InVmPath)
	if err != nil {
		return err
	}
	// §12 step 3 divergence probe for pull: does the HOST hold commits the
	// guest lacks? Probed host-side (the host owns its objects; dst = host
	// head). cat-file -e gates the dst object (exit 3 = fail closed); ≥2 =
	// the guest head is unknown to the host = the guest is ahead (forward
	// case for a pull) → allow.
	dstAhead := dstAheadOf(func(dst, src string) (bool, error) {
		if ec, _ := exitCode("git", "-C", hostPath, "cat-file", "-e", dst); ec != 0 {
			return false, fmt.Errorf("host cannot resolve its own head %s", dst)
		}
		exit, err := exitCode("git", "-C", hostPath, "merge-base", "--is-ancestor", dst, src)
		if err != nil {
			return false, err
		}
		return mergeBaseAncestor(exit)
	}, hostMeta.Head(), guestMeta.Head())
	allow, inSync, reason := SyncGates(guestMeta, hostMeta, force, full, dstAhead)
	if !allow {
		return fmt.Errorf("sync pull refused: %s (use --force to stash the destination, or --full)", reason)
	}
	if inSync {
		c.Info("already in sync")
		return nil
	}
	if force && hostMeta.IsGitRepo() {
		if err := hostStash(hostPath); err != nil {
			c.Warn("host stash failed (continuing): %v", err)
		}
	}
	// export in-guest → pull bundle → install host-side (§12 host pull path)
	bundlePath, meta, err := sb.ExportBundle(ctx, ws.InVmPath)
	if err != nil {
		return err
	}
	defer func() { _ = osRemove(bundlePath) }()
	local := bundleHostPath()
	if err := sb.Pull(ctx, "/tmp/asb-sync.bundle", local); err != nil {
		return err
	}
	return installHostBundle(local, hostPath, meta)
}

func bundleHostPath() string {
	return tempPath("asb-sync.bundle")
}

// ResolveID re-export for app-level callers.
func cliResolveID(explicit string) (string, error) { return cli.ResolveID(explicit) }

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
