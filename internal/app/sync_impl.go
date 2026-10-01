package app

import (
	"context"
	"fmt"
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
	args := []string{"/tmp/asb-sync.bundle", "/data/workspace", inVmPath,
		orEmpty(meta["origin"]), orEmpty(meta["branch"]), meta["head"], orEmpty(meta["snapshot"])}
	exit, _, stderr, err := sb.pushScript(ctx, "scripts/guest/install-repo-bundle.sh", args...)
	if err != nil {
		return err
	}
	if exit != 0 {
		return fmt.Errorf("install-repo-bundle exit %d: %s", exit, stderr)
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
	allow, inSync, reason := SyncGates(hostMeta, guestMeta, force, full)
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
	allow, inSync, reason := SyncGates(guestMeta, hostMeta, force, full)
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
