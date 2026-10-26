package app

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"asb/internal/firstrun"
)

// hostSnapshotCommit must embed an identity (author+committer env) so a
// host without git config still produces the WIP snapshot commit — a
// silent "" snapshot would surface much later as a misleading install-repo-bundle
// exit and blocked push AND create-from-repo. Verified through
// exportHostBundle: a snapshot-less env now fails LOUDLY, and a
// no-git-config host still snapshots.
func TestExportHostBundleSnapshotsWithoutGitConfig(t *testing.T) {
	gitBin(t)
	host := t.TempDir()
	run(t, host, "init", "-q", "-b", "main")
	os.WriteFile(filepath.Join(host, "a.txt"), []byte("a\n"), 0o644)
	run(t, host, "add", "-A")
	run(t, host, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "init")
	// WIP: uncommitted change, and this process env carries NO identity
	// (the CI host case): the identity env must come from the sentinel.
	os.WriteFile(filepath.Join(host, "a.txt"), []byte("a\nwip\n"), 0o644)
	t.Setenv("GIT_AUTHOR_NAME", "")
	t.Setenv("GIT_AUTHOR_EMAIL", "")
	t.Setenv("GIT_COMMITTER_NAME", "")
	t.Setenv("GIT_COMMITTER_EMAIL", "")
	bundle, meta, err := exportHostBundle(host)
	if err != nil {
		t.Fatalf("exportHostBundle: %v", err)
	}
	defer os.Remove(bundle)
	if meta["snapshot"] == "" {
		t.Fatal("snapshot empty despite identity env injection")
	}
	if meta["head"] == "" {
		t.Fatal("head empty")
	}
}

// The bundle must carry every local branch + tag, not just the checked-out
// one: a fresh workspace can then switch to any branch without a `git pull`
// through the gateway first. Regression: the old ref-subset bundle
// (<branch> <head>) left the guest with only the host's current branch.
func TestExportHostBundleCarriesAllBranches(t *testing.T) {
	gitBin(t)
	host := t.TempDir()
	run(t, host, "init", "-q", "-b", "main")
	os.WriteFile(filepath.Join(host, "a.txt"), []byte("a\n"), 0o644)
	run(t, host, "add", "-A")
	run(t, host, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "init")
	run(t, host, "tag", "v1")
	run(t, host, "checkout", "-qb", "feature")
	os.WriteFile(filepath.Join(host, "b.txt"), []byte("b\n"), 0o644)
	run(t, host, "add", "-A")
	run(t, host, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "feature")

	bundle, _, err := exportHostBundle(host)
	if err != nil {
		t.Fatalf("exportHostBundle: %v", err)
	}
	defer os.Remove(bundle)
	clone := filepath.Join(t.TempDir(), "clone")
	run(t, filepath.Dir(clone), "clone", "-q", bundle, clone)
	// origin/main must resolve with NO network fetch
	if out, err := exec.Command("git", "-C", clone, "rev-parse", "--verify", "refs/remotes/origin/main").Output(); err != nil {
		t.Fatalf("origin/main missing from bundle clone: %v: %s", err, out)
	}
	// the switch itself must work offline
	if out, err := exec.Command("git", "-C", clone, "switch", "main").CombinedOutput(); err != nil {
		t.Fatalf("switch main: %v: %s", err, out)
	}
	if got := gitOutDir(clone, "rev-parse", "--abbrev-ref", "HEAD"); got != "main" {
		t.Errorf("HEAD = %q, want main", got)
	}
	if out, err := exec.Command("git", "-C", clone, "rev-parse", "--verify", "refs/tags/v1").Output(); err != nil {
		t.Errorf("tag v1 missing from bundle clone: %v: %s", err, out)
	}
}

// exportHostBundle must FAIL LOUDLY when the snapshot commit fails (a
// silent snapshot="" would surface later as a misleading
// guest install error). A repo with a broken HEAD (unborn branch) cannot
// snapshot against -p HEAD.
func TestExportHostBundleSnapshotFailureIsLoud(t *testing.T) {
	gitBin(t)
	host := t.TempDir()
	run(t, host, "init", "-q", "-b", "main") // unborn HEAD: no commits
	os.WriteFile(filepath.Join(host, "a.txt"), []byte("a\n"), 0o644)
	_, _, err := exportHostBundle(host)
	if err == nil {
		t.Fatal("expected loud failure on unborn-HEAD snapshot, got nil")
	}
	if !strings.Contains(err.Error(), "snapshot") {
		t.Errorf("error should name the snapshot failure: %v", err)
	}
}

// The host pull replay must land the WIP UNSTAGED (mirroring the guest
// cherry-pick -n + reset) — mods, deletions and untracked files all replay
// with the working-tree/index parity the guest path produces.
func TestInstallHostBundleReplayUnstaged(t *testing.T) {
	gitBin(t)
	// host destination repo at the same commit the bundle carries
	host := t.TempDir()
	run(t, host, "init", "-q", "-b", "main")
	os.WriteFile(filepath.Join(host, "a.txt"), []byte("a\n"), 0o644)
	os.WriteFile(filepath.Join(host, "b.txt"), []byte("b\n"), 0o644)
	run(t, host, "add", "-A")
	run(t, host, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "init")
	head := strings.TrimSpace(gitOutDir(host, "rev-parse", "HEAD"))

	// "guest" source repo with a WIP snapshot: mod a.txt, DELETE b.txt,
	// untracked u.txt — snapshotted exactly like exportHostBundle does
	src := t.TempDir()
	run(t, src, "init", "-q", "-b", "main")
	os.WriteFile(filepath.Join(src, "a.txt"), []byte("a\n"), 0o644)
	os.WriteFile(filepath.Join(src, "b.txt"), []byte("b\n"), 0o644)
	run(t, src, "add", "-A")
	run(t, src, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "init")
	os.WriteFile(filepath.Join(src, "a.txt"), []byte("a\nmod\n"), 0o644)
	os.Remove(filepath.Join(src, "b.txt"))
	os.WriteFile(filepath.Join(src, "u.txt"), []byte("u\n"), 0o644)
	idx := filepath.Join(t.TempDir(), "idx")
	snap := hostSnapshotCommit(src, idx)
	if snap == "" {
		t.Fatal("snapshot failed")
	}

	// bundle the snapshot ref (like the guest export does) and pull it
	bundle := filepath.Join(t.TempDir(), "b.bundle")
	run(t, src, "update-ref", "refs/asb/sync", snap)
	run(t, src, "bundle", "create", bundle, "refs/asb/sync")
	if err := installHostBundle(bundle, host, map[string]string{
		"branch": "main", "head": head, "snapshot": snap,
	}); err != nil {
		t.Fatalf("installHostBundle: %v", err)
	}
	// raw exec: the leading space IS the unstaged marker (gitOutDir trims it)
	raw, err := exec.Command("git", "-C", host, "status", "--porcelain").Output()
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	status := string(raw)
	// unstaged forms: ' M', ' D', '??' — STAGED forms ('M ', 'D ', 'A ') are
	// the regression the reset guards against
	for _, want := range []string{" M a.txt", " D b.txt", "?? u.txt"} {
		if !strings.Contains(status, want) {
			t.Errorf("status missing %q: %q", want, status)
		}
	}
	for _, line := range strings.Split(strings.TrimRight(status, "\n"), "\n") {
		if strings.HasPrefix(line, "??") {
			continue
		}
		if line != "" && line[0] != ' ' {
			t.Errorf("staged entry present (reset missing): %q in %q", line, status)
		}
	}
	if _, err := os.Stat(filepath.Join(host, "b.txt")); !os.IsNotExist(err) {
		t.Errorf("deleted file still present in the worktree")
	}
}

// Pull path: the export metadata is parsed from GUEST stdout and lands
// in HOST git argv (checkout -B, restore --source) — implausible values are
// rejected before any exec.
func TestValidateGuestMeta(t *testing.T) {
	const sha = "0123456789abcdef0123456789abcdef01234567"
	cases := []struct {
		name string
		meta map[string]string
		ok   bool
	}{
		{"empty meta", map[string]string{}, true},
		{"realistic", map[string]string{"branch": "main", "head": sha, "snapshot": sha, "origin": "https://x/y.git"}, true},
		{"detached HEAD", map[string]string{"branch": "HEAD", "head": sha}, true},
		{"empty values ride (gated at use)", map[string]string{"head": "", "snapshot": ""}, true},
		{"feature slash branch", map[string]string{"branch": "feature/x-1.2"}, true},
		{"head not hex", map[string]string{"head": "$(rm -rf /)"}, false},
		{"head too short", map[string]string{"head": "abc"}, false},
		{"head uppercase", map[string]string{"head": "ABCDEF12"}, false},
		{"snapshot not hex", map[string]string{"snapshot": "main --upload-pack=evil"}, false},
		{"branch leading dash (option injection)", map[string]string{"branch": "-oProxyCommand=evil"}, false},
		{"branch dot-dot", map[string]string{"branch": "main/../refs/heads/x"}, false},
		{"branch space", map[string]string{"branch": "main evil"}, false},
		{"branch dot-lead", map[string]string{"branch": ".hidden"}, false},
	}
	for _, tc := range cases {
		err := validateGuestMeta(tc.meta)
		if tc.ok && err != nil {
			t.Errorf("%s: validateGuestMeta(%v) = %v, want nil", tc.name, tc.meta, err)
		}
		if !tc.ok && err == nil {
			t.Errorf("%s: validateGuestMeta(%v) = nil, want error", tc.name, tc.meta)
		}
	}
}

// A swallowed host-git failure must be visible on the invocation log at the
// point it happens (a silent "" from gitOut/gitOutDir used to surface three
// suites away, in the linux e2e). The ""-fallback semantics are unchanged —
// this pins the LOG LINE on a failing git call, hermetically (a missing dir
// makes `git -C` fail without touching any repo).
func TestGitOutLogsFailure(t *testing.T) {
	gitBin(t)
	root := t.TempDir()
	l := firstrun.OpenInvLog(root, "hostgit-test")
	SetInvLog(l)
	defer SetInvLog(nil)

	missing := filepath.Join(root, "no-such-dir")
	if got := gitOut(missing, "user.name"); got != "" {
		t.Fatalf("gitOut on a missing dir = %q, want the empty fallback", got)
	}
	l.Close(0)
	entries, err := os.ReadDir(filepath.Join(root, "logs"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("inv log dir: %v (%d entries)", err, len(entries))
	}
	raw, err := os.ReadFile(filepath.Join(root, "logs", entries[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	line := string(raw)
	for _, want := range []string{"hostgit:", "no-such-dir", "config --get user.name"} {
		if !strings.Contains(line, want) {
			t.Errorf("inv log missing %q:\n%s", want, line)
		}
	}
}

func gitBin(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
}

func run(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

// inspectHostRepo (the host-side inspect) — branch is the
// CURRENT branch (a bare `git branch` call would poison it
// with a branch list), head/origin/dirty reflect the worktree.
func TestInspectHostRepo(t *testing.T) {
	gitBin(t)
	host := t.TempDir()
	run(t, host, "init", "-q", "-b", "feature")
	os.WriteFile(filepath.Join(host, "a.txt"), []byte("a\n"), 0o644)
	run(t, host, "add", "-A")
	run(t, host, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "init")
	m := inspectHostRepo(host)
	if !m.IsGitRepo() || m.Branch() != "feature" || m.Origin() != "" {
		t.Errorf("meta = repo=%v branch=%q origin=%q", m.IsGitRepo(), m.Branch(), m.Origin())
	}
	if m.IsDirty() {
		t.Error("clean tree reported dirty")
	}
	if m.Head() == "" {
		t.Error("head empty")
	}
	// dirty WIP + origin
	run(t, host, "remote", "add", "origin", "https://github.com/x/y.git")
	os.WriteFile(filepath.Join(host, "a.txt"), []byte("a\nb\n"), 0o644)
	m = inspectHostRepo(host)
	if !m.IsDirty() || m.Origin() != "https://github.com/x/y.git" {
		t.Errorf("dirty/origin = %v/%q", m.IsDirty(), m.Origin())
	}
	// non-repo dir → not a repo
	m = inspectHostRepo(t.TempDir())
	if m.IsGitRepo() {
		t.Error("non-repo reported as repo")
	}
}
