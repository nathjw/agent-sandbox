// Package configrepo tests: real local git repos exercising the pull contract.
package configrepo

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// initRepo creates a local git repo with the given files (path → content),
// commits on main, returns the repo dir.
func initRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	if _, err := exec.Command("git", "--version").Output(); err != nil {
		t.Skip("git not available")
	}
	dir := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	git(dir, "init", "-b", "main")
	git(dir, "config", "user.email", "t@t")
	git(dir, "config", "user.name", "t")
	for name, body := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	git(dir, "add", "-A")
	git(dir, "commit", "-m", "init")
	return dir
}

// commitAll commits a follow-up change; returns the new sha.
func commitAll(t *testing.T, dir string) string {
	t.Helper()
	git(dir, "add", "-A")
	git(dir, "commit", "-m", "change")
	return headOf(t, dir)
}

func headOf(t *testing.T, dir string) string {
	t.Helper()
	return git(dir, "rev-parse", "HEAD")
}

func git(dir string, args ...string) string {
	argv := append([]string{"-C", dir}, args...)
	out, err := exec.Command("git", argv...).CombinedOutput()
	if err != nil {
		panic(string(out) + ": " + err.Error())
	}
	return strings.TrimSpace(string(out))
}

// localRemote creates a BARE clone of src used as the remote stand-in
// (ls-remote/clone/fetch all work against it; updates push into it).
func localRemote(t *testing.T, src string) string {
	t.Helper()
	remote := filepath.Join(t.TempDir(), "remote")
	git("", "clone", "--bare", src, remote)
	return remote
}

// pushRemote pushes the working repo's main into the bare remote stand-in.
func pushRemote(t *testing.T, repo, remote string) {
	t.Helper()
	git(repo, "push", remote, "main")
}

func TestExpandURL(t *testing.T) {
	cases := map[string]string{
		"owner/repo":                  "https://github.com/owner/repo",
		"owner/repo.git":              "https://github.com/owner/repo",
		"  owner/repo  ":              "https://github.com/owner/repo",
		"https://github.com/a/b":      "https://github.com/a/b",
		"git@github.com:a/b.git":      "git@github.com:a/b",
		"C:\\repos\\cfg":              "C:\\repos\\cfg",
		"/srv/cfg":                    "/srv/cfg",
		"justastring":                 "justastring",
		"https://gitlab.corp/x/y.git": "https://gitlab.corp/x/y",
	}
	for in, want := range cases {
		if got := ExpandURL(in); got != want {
			t.Errorf("ExpandURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestStateRoundTrip(t *testing.T) {
	root := t.TempDir()
	if cfg, err := Load(root); err != nil || cfg != nil {
		t.Fatalf("unconfigured Load = %v, %v; want nil, nil", cfg, err)
	}
	if err := Save(root, &Config{URL: "https://github.com/a/b", LastCommit: "abc"}); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(root)
	if err != nil || cfg.URL != "https://github.com/a/b" || cfg.LastCommit != "abc" {
		t.Fatalf("round-trip = %+v, %v", cfg, err)
	}
	if err := Remove(root); err != nil {
		t.Fatal(err)
	}
	if cfg, err := Load(root); err != nil || cfg != nil {
		t.Fatalf("post-remove Load = %v, %v; want nil, nil", cfg, err)
	}
	if err := Remove(root); err != nil {
		t.Errorf("Remove idempotence: %v", err)
	}
}

// The pull contract: replace + add, never delete untracked.
func TestSyncPullMirrorsWithoutDeletes(t *testing.T) {
	repo := initRepo(t, map[string]string{
		"agents/claude/agent.json":    `{"run":"claude"}`,
		"agents/claude/config/k.json": `{"x":1}`,
		"profiles/default/ports.json": `{"networkAllow":{"g":["h.test"]}}`,
		"harnesses/dsh/harness.json":  `{"serve":"dsh"}`,
	})
	remote := localRemote(t, repo)
	root := t.TempDir()

	// pre-existing local files: one shadowed by the repo, one not tracked
	local := filepath.Join(root, "agents", "claude", "agent.json")
	if err := os.MkdirAll(filepath.Dir(local), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(local, []byte(`{"run":"LOCAL"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	untracked := filepath.Join(root, "agents", "local-only", "agent.json")
	if err := os.MkdirAll(filepath.Dir(untracked), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(untracked, []byte(`{"run":"KEEP"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	head := headOf(t, remote)
	pulled, commit, files, err := Sync(root, remote, "", true)
	if err != nil || !pulled {
		t.Fatalf("Sync force = %v, %v (files %d)", pulled, err, files)
	}
	if commit != head {
		t.Errorf("commit = %s, want %s", commit, head)
	}
	if files != 4 {
		t.Errorf("files = %d, want 4", files)
	}
	got, _ := os.ReadFile(local)
	if string(got) != `{"run":"claude"}` {
		t.Errorf("existing file not replaced: %q", got)
	}
	keep, err := os.ReadFile(untracked)
	if err != nil || string(keep) != `{"run":"KEEP"}` {
		t.Errorf("untracked local file deleted/changed: %q, %v", keep, err)
	}
	if _, err := os.Stat(filepath.Join(root, "profiles", "default", "ports.json")); err != nil {
		t.Errorf("profiles mirrored: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "harnesses", "dsh", "harness.json")); err != nil {
		t.Errorf("harnesses mirrored: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "agents", "claude", "config", "k.json")); err != nil {
		t.Errorf("nested repo file missed: %v", err)
	}
	// recorded state
	cfg, err := Load(root)
	if err != nil || cfg.URL != remote || cfg.LastCommit != head {
		t.Fatalf("state = %+v, %v", cfg, err)
	}

	// no-change check: unchanged head → no-op
	pulled, _, files, err = Sync(root, remote, head, false)
	if err != nil || pulled || files != 0 {
		t.Fatalf("no-op Sync = %v, %v, files %d; want false/0", pulled, err, files)
	}

	// change + pull: new agent appears; the local-only file STILL survives
	codexDir := filepath.Join(repo, "agents", "codex")
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(codexDir, "agent.json"), []byte(`{"run":"codex"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	git(repo, "add", "-A")
	git(repo, "commit", "-m", "add codex")
	pushRemote(t, repo, remote)
	newHead := headOf(t, remote)

	pulled, commit, files, err = Sync(root, remote, head, false)
	if err != nil || !pulled || commit != newHead || files != 5 {
		t.Fatalf("changed Sync = %v, commit %s (want %s), files %d, err %v", pulled, commit, newHead, files, err)
	}
	if _, err := os.Stat(filepath.Join(root, "agents", "codex", "agent.json")); err != nil {
		t.Errorf("new agent not pulled: %v", err)
	}
	if _, err := os.Stat(untracked); err != nil {
		t.Errorf("untracked file deleted on 2nd pull: %v", err)
	}
}

// A missing synced folder at the repo root is a hard error — every
// syncedDirs entry is required, agents/ and profiles/ alike. The error
// names EVERY missing dir (one push repairs, no fix-retry whack-a-mole)
// plus the empty-dir repair hint, so a repo predating a synced dir can
// self-serve from the message alone.
func TestSyncRejectsMissingFolders(t *testing.T) {
	cases := []struct {
		wantMissing []string
		files       map[string]string
	}{
		{[]string{"agents/"}, map[string]string{
			"profiles/default/ports.json": "{}",
			"harnesses/dsh/harness.json":  "{}",
		}},
		{[]string{"profiles/"}, map[string]string{
			"agents/claude/agent.json":   "{}",
			"harnesses/dsh/harness.json": "{}",
		}},
		{[]string{"harnesses/"}, map[string]string{
			"agents/claude/agent.json":    "{}",
			"profiles/default/ports.json": "{}",
		}},
		{[]string{"agents/", "harnesses/"}, map[string]string{
			"profiles/default/ports.json": "{}",
		}},
	}
	for _, tc := range cases {
		repo := initRepo(t, tc.files)
		remote := localRemote(t, repo)
		_, _, _, err := Sync(t.TempDir(), remote, "", true)
		if err == nil {
			t.Fatalf("missing %v: Sync succeeded; want a shape error", tc.wantMissing)
		}
		for _, want := range tc.wantMissing {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("missing %v err = %v; want %s named", tc.wantMissing, err, want)
			}
		}
		if !strings.Contains(err.Error(), ".gitkeep") {
			t.Fatalf("missing %v err not actionable: %v; want the empty-dir repair hint", tc.wantMissing, err)
		}
	}
}

// Unreachable repo on the change check → ErrUnreachable (warn + continue).
func TestSyncUnreachable(t *testing.T) {
	_, _, _, err := Sync(t.TempDir(), "https://invalid.invalid/nope", "abc", false)
	if err == nil || !errors.Is(err, ErrUnreachable) {
		t.Fatalf("err = %v; want ErrUnreachable", err)
	}
}

// Force re-pull re-copies even when the commit is unchanged (repairs local
// edits).
func TestSyncForceRepairs(t *testing.T) {
	repo := initRepo(t, map[string]string{
		"agents/claude/agent.json":    `{"run":"v1"}`,
		"profiles/default/ports.json": `{}`,
		"harnesses/dsh/harness.json":  `{"serve":"dsh"}`,
	})
	remote := localRemote(t, repo)
	root := t.TempDir()
	head := headOf(t, remote)
	if _, _, _, err := Sync(root, remote, "", true); err != nil {
		t.Fatal(err)
	}
	// hand-edit the local copy
	p := filepath.Join(root, "agents", "claude", "agent.json")
	if err := os.WriteFile(p, []byte(`{"run":"HACKED"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	pulled, _, _, err := Sync(root, remote, head, true)
	if err != nil || !pulled {
		t.Fatalf("force Sync = %v, %v", pulled, err)
	}
	got, _ := os.ReadFile(p)
	if string(got) != `{"run":"v1"}` {
		t.Errorf("force did not repair: %q", got)
	}
}
