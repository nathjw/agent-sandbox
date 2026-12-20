package app

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"asb/internal/gateway"
	"asb/internal/guest"
	"asb/internal/state"
	"asb/internal/virt"
)

// Host-side git + sync plumbing. Cross-platform:
// plain `exec git` + provider-based RunFlow (virt.Provider) —
// no windows-only imports or syscalls, so no build tag.

// probeGit reads user.name/email from the repo dir's git config.
func probeGit(dir string) (name, email string) {
	name = gitOut(dir, "user.name")
	email = gitOut(dir, "user.email")
	return name, email
}

// gitLogFail surfaces a swallowed host-git failure on the invocation log
// (Logf is always on; the console mirror rides --debug). The ""-fallback
// semantics are unchanged — the line only makes the failure visible where
// it happens instead of three suites away. The line carries ARGV only,
// never command output (the redaction invariant); wrapped errors (the
// snapshot's do()) already carry git's stderr, so there is no second
// extraction here.
func gitLogFail(dir string, args []string, err error) {
	if err == nil {
		return
	}
	Logf("hostgit: git -C %s %s failed: %v", dir, strings.Join(args, " "), err)
}

func gitOut(dir, key string) string {
	out, err := exec.Command("git", "-C", dir, "config", "--get", key).Output()
	if err != nil {
		gitLogFail(dir, []string{"config", "--get", key}, err)
		return ""
	}
	return strings.TrimSpace(string(out))
}

// inspectHostRepo runs the host-side inspect (mirrors inspect-repo.sh).
func inspectHostRepo(dir string) *hostRepoMeta {
	m := &hostRepoMeta{}
	if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
		return m
	}
	m.isGitRepo = true
	// NOTE: bare `git branch` LISTS branches — the real read is the
	// rev-parse below (a branch list would poison Branch() and break the
	// in-sync/dirty gate comparisons)
	_ = m
	if b := gitOutDir(dir, "rev-parse", "--abbrev-ref", "HEAD"); b != "" {
		m.branch = b
	}
	m.head = gitOutDir(dir, "rev-parse", "HEAD")
	m.origin = gitOutDir(dir, "config", "--get", "remote.origin.url")
	if out := gitOutDir(dir, "status", "--porcelain"); out != "" {
		m.dirty = true
	}
	return m
}

type hostRepoMeta struct {
	isGitRepo bool
	dirty     bool
	branch    string
	head      string
	origin    string
}

func (m *hostRepoMeta) IsGitRepo() bool { return m.isGitRepo }
func (m *hostRepoMeta) IsDirty() bool   { return m.dirty }
func (m *hostRepoMeta) Branch() string  { return m.branch }
func (m *hostRepoMeta) Head() string    { return m.head }
func (m *hostRepoMeta) Origin() string  { return m.origin }

func gitOutDir(dir string, args ...string) string {
	full := append([]string{"-C", dir}, args...)
	out, err := exec.Command("git", full...).Output()
	if err != nil {
		gitLogFail(dir, args, err)
		return ""
	}
	return strings.TrimSpace(string(out))
}

// exportHostBundle exports the host repo state (host export:
// temp index (GIT_INDEX_FILE) + add -A + write-tree + commit-tree on
// refs/asb/sync + bundle create.
func exportHostBundle(hostPath string) (bundlePath string, meta map[string]string, err error) {
	tmp := uniqueTempPath("asb-sync-host.bundle")
	meta = map[string]string{}
	meta["branch"] = gitOutDir(hostPath, "rev-parse", "--abbrev-ref", "HEAD")
	meta["head"] = gitOutDir(hostPath, "rev-parse", "HEAD")
	meta["origin"] = gitOutDir(hostPath, "config", "--get", "remote.origin.url")

	// WIP snapshot on a temp index (skips gitignored via add -A semantics).
	// A silent "" snapshot here would surface much later as a misleading
	// install-repo-bundle exit (the guest installer's `cherry-pick -n ""`
	// fails), long after the real cause. Fail HERE with the git-level
	// context instead.
	idx := uniqueTempPath("asb-sync-index")
	defer func() { _ = os.Remove(idx) }()
	snap := hostSnapshotCommit(hostPath, idx)
	if snap == "" {
		return "", meta, fmt.Errorf("host WIP snapshot commit failed (git identity/HEAD broken in %s?) — cannot sync", hostPath)
	}
	meta["snapshot"] = snap

	// The bundle must carry a CLONEABLE ref set: EVERY local branch (so the
	// guest can switch to any of them without a network fetch), tags, the WIP
	// snapshot ref, and HEAD (a detached HEAD has no branch). A bare
	// `<branch> <head>` ref list made a ref-subset clone: only the host's
	// current branch landed in the guest, so switching to another branch
	// required a `git pull` through the gateway first.
	args := []string{"-C", hostPath, "bundle", "create", tmp, "--branches", "--tags"}
	if meta["head"] != "" {
		args = append(args, meta["head"])
	}
	args = append(args, "refs/asb/sync")
	cmd := exec.Command("git", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		// no WIP: bundle every branch + the head
		args = []string{"-C", hostPath, "bundle", "create", tmp, "--branches", "--tags", meta["head"]}
		cmd2 := exec.Command("git", args...)
		cmd2.Stderr = &stderr
		if err2 := cmd2.Run(); err2 != nil {
			return "", meta, fmt.Errorf("git bundle create: %v: %s", err2, strings.TrimSpace(stderr.String()))
		}
	}
	meta["repo"] = filepath.Base(hostPath)
	return tmp, meta, nil
}

// hostSnapshotCommit creates the WIP snapshot commit on refs/asb/sync.
func hostSnapshotCommit(hostPath, indexFile string) string {
	// copy index; add -A into it; write-tree; commit-tree
	if b, err := os.ReadFile(filepath.Join(hostPath, ".git", "index")); err == nil {
		_ = os.WriteFile(indexFile, b, 0o600)
	} else {
		_ = os.Remove(indexFile)
	}
	// identity env: commit-tree requires author + committer; a host
	// without git config would otherwise fail SILENTLY here ("" snapshot), and
	// the failure would surface much later as a misleading install-repo-bundle
	// exit N — blocking push AND create-from-repo. Resolve like the guest
	// script's sentinel: repo config → asb sentinel.
	name, email := hostGitIdentity(hostPath)
	env := append(os.Environ(),
		"GIT_INDEX_FILE="+indexFile,
		"GIT_AUTHOR_NAME="+name, "GIT_AUTHOR_EMAIL="+email,
		"GIT_COMMITTER_NAME="+name, "GIT_COMMITTER_EMAIL="+email)
	do := func(args ...string) (string, error) {
		cmd := exec.Command("git", append([]string{"-C", hostPath}, args...)...)
		cmd.Env = env
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			// do NOT swallow the failure into "" ("" is also a legitimate
			// success output for plumbing like add — the fallback needs
			// the distinction)
			return "", fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
		}
		return strings.TrimSpace(string(out)), nil
	}
	// read-tree/add failures are expected on broken trees and fall through
	// to the best-effort path — logged, never fatal (the snapshot must still
	// land; write-tree/commit-tree failures DO surface via exportHostBundle).
	if _, err := do("read-tree", "HEAD"); err != nil {
		gitLogFail(hostPath, []string{"read-tree", "HEAD"}, err)
	}
	// add -A can fail on unreadable entries (Windows device-name files such
	// as NUL, ACL walls); fall back to tracked-only so the WIP still carries
	// modifications of known files.
	if _, err := do("add", "-A"); err != nil {
		gitLogFail(hostPath, []string{"add", "-A"}, err)
		_, _ = do("add", "-u")
	}
	tree, err := do("write-tree")
	if err != nil || tree == "" {
		return ""
	}
	commit, err := do("commit-tree", tree, "-p", "HEAD",
		"-m", "asb provisioning snapshot")
	if err != nil || commit == "" {
		return ""
	}
	if _, err := do("update-ref", "refs/asb/sync", commit); err != nil {
		gitLogFail(hostPath, []string{"update-ref", "refs/asb/sync", commit}, err)
	}
	return commit
}

// hostGitIdentity resolves the host-side snapshot identity: the repo's
// own git config, else the same generic sentinel the guest install uses.
// Never empty: commit-tree with no identity fails.
func hostGitIdentity(hostPath string) (string, string) {
	if n, e := gitOut(hostPath, "user.name"), gitOut(hostPath, "user.email"); n != "" && e != "" {
		return n, e
	}
	return "asb sync", "sync@agent-sbx.local"
}

// ---- guest-reported metadata validation (host pull path) ----

// guestSHARe bounds guest-reported commit ids: 4-64 lowercase hex. The guest
// controls export-bundle stdout and the values land in HOST git argv
// (checkout -B, restore --source, …) — implausible values are rejected
// before any exec. Empty is allowed (installHostBundle gates on it).
var guestSHARe = regexp.MustCompile(`^[0-9a-f]{4,64}$`)

// guestRefNameRe is a plausible git ref name: alphanumeric lead (no leading
// "-" → no option injection), then a conservative word charset.
var guestRefNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]*$`)

// validateGuestMeta rejects guest-controlled metadata before it reaches host
// git argv (the export metadata is UNTRUSTED INPUT — parsed via
// strings.Cut from guest stdout).
func validateGuestMeta(meta map[string]string) error {
	for _, k := range []string{"head", "snapshot"} {
		if v := meta[k]; v != "" && !guestSHARe.MatchString(v) {
			return fmt.Errorf("guest reported implausible %s %q", k, v)
		}
	}
	if v := meta["branch"]; v != "" && v != "HEAD" {
		if strings.Contains(v, "..") || !guestRefNameRe.MatchString(v) {
			return fmt.Errorf("guest reported implausible branch %q", v)
		}
	}
	return nil
}

// installHostBundle applies a pulled bundle into the host dir (host pull
// path: clone bundle → re-point origin → checkout -B → replay WIP → swap).
func installHostBundle(bundlePath, hostPath string, meta map[string]string) error {
	// the guest owns the metadata; validate BEFORE any argv use
	if err := validateGuestMeta(meta); err != nil {
		return err
	}
	if err := os.MkdirAll(hostPath, 0o755); err != nil {
		return err
	}
	run := func(args ...string) (string, error) {
		cmd := exec.Command("git", append([]string{"-C", hostPath}, args...)...)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		return strings.TrimSpace(string(out)), orErr(err, stderr)
	}
	// '+' forces the sync-ref update (a prior stale snapshot must not reject)
	if _, err := run("fetch", bundlePath, "+refs/asb/sync:refs/asb/sync", "+refs/heads/*:refs/heads/asb-pull-*"); err != nil {
		return fmt.Errorf("bundle fetch: %w", err)
	}
	// The checkout/replay/reset/update-ref family is best-effort (the
	// bundle content is already landed via fetch; a failed replay step must
	// not roll the whole pull back) - but a silent failure means the host
	// tree diverges from the snapshot without a word, so every failure
	// surfaces at --debug.
	logGitFail := func(args []string, out string, err error) {
		if err != nil {
			Logf("hostgit replay failed (best-effort, host tree may lag the snapshot): git -C %s %s: %v %s",
				hostPath, strings.Join(args, " "), err, out)
		}
	}
	if meta["branch"] != "" && meta["branch"] != "HEAD" {
		out, err := run("checkout", "-B", meta["branch"], meta["head"])
		logGitFail([]string{"checkout", "-B", meta["branch"], meta["head"]}, out, err)
	} else if meta["head"] != "" {
		out, err := run("checkout", "--force", meta["head"])
		logGitFail([]string{"checkout", "--force", meta["head"]}, out, err)
	}
	// replay the WIP snapshot as uncommitted changes (checkout the snapshot
	// tree over the worktree, then `reset -q` to UNSTAGE - the guest install
	// path lands the replay unstaged (cherry-pick -n + reset); the reset here
	// mirrors that exactly — deletions/mods must land UNSTAGED).
	// Deletions DO apply under restore --worktree --staged (verified: a file
	// deleted in the snapshot is removed from the destination worktree).
	if snap := meta["snapshot"]; snap != "" {
		out, err := run("restore", "--source", snap, "--worktree", "--staged", "--", ".")
		logGitFail([]string{"restore", snap}, out, err)
		out, err = run("reset", "-q")
		logGitFail([]string{"reset", "-q"}, out, err)
	}
	out, err := run("update-ref", "-d", "refs/asb/sync")
	logGitFail([]string{"update-ref", "-d", "refs/asb/sync"}, out, err)
	out, err = run("branch", "-D", "asb-pull-main", "asb-pull-master")
	logGitFail([]string{"branch", "-D"}, out, err)
	// post-mirror best-effort fetch (non-throwing; offline-safe)
	out, err = run("fetch", "origin")
	logGitFail([]string{"fetch", "origin"}, out, err)
	return nil
}

// hostStash stashes the destination prior state (recoverable via stash list).
func hostStash(dir string) error {
	cmd := exec.Command("git", "-C", dir, "stash", "push", "--include-untracked", "-m", "asb sync pre-push")
	return cmd.Run()
}

func orErr(err error, stderr bytes.Buffer) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%v: %s", err, strings.TrimSpace(stderr.String()))
}

func tempPath(name string) string {
	dir := os.TempDir()
	return filepath.Join(dir, name)
}

// uniqueTempPath appends a 6-hex suffix to the fixed name (concurrent
// invocations would otherwise collide on asb-sync-host.bundle / asb-sync-index
// / the host bundle copy in %TEMP%).
func uniqueTempPath(name string) string {
	return tempPath(name) + "." + randHex6()
}

func osRemove(p string) error {
	err := os.Remove(p)
	if err != nil && os.IsNotExist(err) {
		return nil
	}
	return err
}

// ---- guest-side counterparts on the adapter ----

// Reach probes SSH reachability.
func (g *GuestAdapter) Reach(ctx context.Context) error {
	c, err := g.connect(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	return c.Reachable(ctx)
}

// PushBundle SFTPs a host bundle to the guest (staged).
func (g *GuestAdapter) PushBundle(ctx context.Context, hostPath, guestPath string) error {
	raw, err := os.ReadFile(hostPath)
	if err != nil {
		return err
	}
	return g.pushText(ctx, raw, guestPath, "0644", "agent:agent")
}

// InspectRepo runs inspect-repo.sh in-guest (shape 2, agent user).
func (g *GuestAdapter) InspectRepo(ctx context.Context, inVmPath string) (*syncMetadata, error) {
	exit, stdout, stderr, err := g.pushScriptAs(ctx, false, "scripts/guest/inspect-repo.sh", inVmPath, "ASB_SYNC_METADATA")
	if err != nil {
		return nil, err
	}
	if exit != 0 {
		return nil, fmt.Errorf("inspect-repo exit %d: %s", exit, stderr)
	}
	return parseSyncMetadata(stdout), nil
}

// ExportBundle runs export-repo-bundle.sh in-guest (11-positional contract:
// workspace_dir, bundle_path, temp_index, sync_ref, commit_message,
// metadata_marker, author name/email, committer name/email, peer_head) and
// returns the metadata. guestBundlePath is caller-generated (unique per
// invocation — a fixed /tmp/asb-sync.bundle would collide across concurrent
// syncs against one sandbox); the temp index derives from it. The
// bundle stays at guestBundlePath in the guest — the caller SFTPs it out
// (Pull) and cleans it up.
func (g *GuestAdapter) ExportBundle(ctx context.Context, inVmPath, guestBundlePath, peerHead string) (map[string]string, error) {
	args := []string{
		inVmPath,                   // $1 workspace_dir
		guestBundlePath,            // $2 bundle_path
		guestBundlePath + "-index", // $3 temp_index_path
		"refs/asb/sync",            // $4 sync_ref
		"asb sync snapshot",        // $5 commit_message
		"ASB_SYNC_METADATA",        // $6 metadata_marker
		"asb sync",                 // $7 author_name
		"sync@agent-sbx.local",     // $8 author_email
		"asb sync",                 // $9 committer_name
		"sync@agent-sbx.local",     // ${10} committer_email
		peerHead,                   // ${11} peer_head (empty = complete bundle)
	}
	exit, stdout, stderr, err := g.pushScriptAs(ctx, false, "scripts/guest/export-repo-bundle.sh", args...)
	if err != nil {
		return nil, err
	}
	if exit != 0 {
		return nil, fmt.Errorf("export-repo-bundle exit %d: %s", exit, stderr)
	}
	meta := map[string]string{}
	for _, line := range strings.Split(stdout, "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok && k != "" && !strings.Contains(k, " ") {
			meta[k] = v
		}
	}
	return meta, nil
}

// GuestStash stashes the guest destination.
func (g *GuestAdapter) GuestStash(ctx context.Context, inVmPath string) error {
	inner := fmt.Sprintf("cd %s && git stash push --include-untracked -m 'asb sync pre-push' || true",
		guest.POSIXSingleQuote(inVmPath))
	_, _, _, err := g.execRoot(ctx, guest.DirectAgentArgs(inner), 60*time.Second)
	return err
}

// ExecCaptured exposes the captured exec to verbs (0 = unbounded).
func (g *GuestAdapter) ExecCaptured(ctx context.Context, argv []string, timeoutSecs int64) (int, string, string, error) {
	var d time.Duration
	if timeoutSecs > 0 {
		d = time.Duration(timeoutSecs) * time.Second
	}
	return g.execRoot(ctx, argv, d)
}

// Stream tails a log in-process (vm gateway logs).
func (g *GuestAdapter) Stream(ctx context.Context, command string, onLine func(string)) (int, error) {
	return g.RunStreaming(ctx, command, onLine)
}

// RunCheck exposes one readiness check execution to the status verb.
// RunReadinessScript executes the COMBINED readiness script (status verb:
// one dial instead of seven per-check dials; verdicts parse from CHECK
// lines, gateway.ReadinessVerdictFromScript).
func (g *GatewayAdapter) RunReadinessScript(ctx context.Context, gatewayIP string) (int, string, string, error) {
	return g.Guest.execRoot(ctx, guest.RootBashScriptInvocation("readiness", gateway.ReadinessScript(gatewayIP)), 60*time.Second)
}
func (g *GatewayAdapter) RunCheck(ctx context.Context, check readinessCheckAlias) (int, string, string, error) {
	return g.Guest.execRoot(ctx, guest.RootBashScriptInvocation("readiness", check.Cmd), 15*time.Second)
}

// ---- sizing application (vm resize) ----

// StopAll stops sandbox then gateway (vm stop order). BothOff reports
// the --all skip semantics: when BOTH VMs are confirmed stopped the
// sandbox is skipped without a StopVM round-trip (resolve-once).
// A state probe error does NOT skip — the stop is
// attempted anyway (the failure fallback).
func (f *RunFlow) StopAll(ctx context.Context, st *state.State) (bool, error) {
	if st.VMS == nil {
		return false, fmt.Errorf("sandbox '%s' has no VM record", st.ID)
	}
	releaseMounts, mountErr := detachWorkspaceMounts(ctx, f.Env, st.ID, "")
	if mountErr != nil {
		return false, mountErr
	}
	defer releaseMounts()
	sbx, errSbx := f.Hyperv.GetVMState(ctx, st.VMS.Sandbox.Name)
	gw, errGw := f.Hyperv.GetVMState(ctx, st.VMS.Gateway.Name)
	if errSbx == nil && errGw == nil && sbx == virt.StateStopped && gw == virt.StateStopped {
		return true, nil // both confirmed Off → skip
	}
	if err := f.Hyperv.StopVM(ctx, st.VMS.Sandbox.Name); err != nil {
		return false, err
	}
	return false, f.Hyperv.StopVM(ctx, st.VMS.Gateway.Name)
}

// LoadState re-exports state loading for the verbs.
func (f *RunFlow) LoadState(id string) (*state.State, error) { return f.loadState(id) }

// MountSandbox / UnmountSandbox wire the SMB mount — implemented over
// internal/smbmount.
func MountSandbox(ctx context.Context, env *Env, st *state.State, drive string) error {
	return mountSandbox(ctx, env, st, drive)
}

func UnmountSandbox(ctx context.Context, env *Env, st *state.State, drive string) error {
	return unmountSandbox(ctx, env, st, drive)
}
