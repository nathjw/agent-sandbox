// Config-repo verb tests: local git repos as the remote stand-in.
package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"asb/internal/app"
	"asb/internal/cli"
	"asb/internal/configrepo"
	"asb/internal/state"
	"asb/internal/vmfactory"

	"github.com/spf13/cobra"
)

// initCfgRepo builds a local git repo with agents/ + profiles/ + harnesses/
// at the root, clones it BARE as the remote stand-in, pushes, and returns
// (remote, repo).
func initCfgRepo(t *testing.T, files map[string]string) (remote, repo string) {
	t.Helper()
	if _, err := exec.Command("git", "--version").Output(); err != nil {
		t.Skip("git not available")
	}
	repo = filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	g := func(dir string, args ...string) string {
		argv := append([]string{"-C", dir}, args...)
		out, err := exec.Command("git", argv...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
		return strings.TrimSpace(string(out))
	}
	g(repo, "init", "-b", "main")
	g(repo, "config", "user.email", "t@t")
	g(repo, "config", "user.name", "t")
	for name, body := range files {
		p := filepath.Join(repo, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	g(repo, "add", "-A")
	g(repo, "commit", "-m", "init")
	remote = filepath.Join(t.TempDir(), "remote")
	g("", "clone", "--bare", repo, remote)
	return remote, repo
}

func pushCfg(t *testing.T, repo, remote string) {
	t.Helper()
	out, err := exec.Command("git", "-C", repo, "push", remote, "main").CombinedOutput()
	if err != nil {
		t.Fatalf("push: %s", out)
	}
}

// The full verb surface against a local repo: set → mirrored; show → url +
// commit; no-op auto-check on other verbs; pull repairs; remove forgets.
func TestConfigVerbFlowLocalRepo(t *testing.T) {
	remote, _ := initCfgRepo(t, map[string]string{
		"agents/claude/agent.json":    `{"run":"claude --settings {agentHome}/settings.json","health":"claude --version"}`,
		"profiles/default/ports.json": `{"networkAllow":{"test":["h.test"]}}`,
		"harnesses/dsh/harness.json":  `{"serve":"dsh"}`,
	})
	root := t.TempDir()
	withEnv(t, &app.Env{StateRoot: root, Console: cli.NewConsole()})

	configCmd := newConfigCmd()
	set := findChild(t, configCmd, "set")
	show := findChild(t, configCmd, "show")
	pull := findChild(t, configCmd, "pull")
	rm := findChild(t, configCmd, "remove")

	// set (owner/repo shorthand must NOT apply to a path; ride verbatim)
	if code := mapExit(runLeaf(t, set, remote)); code != 0 {
		t.Fatalf("config set exit = %d", code)
	}
	mirrored := filepath.Join(root, "agents", "claude", "agent.json")
	if _, err := os.Stat(mirrored); err != nil {
		t.Fatalf("set did not mirror agents: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "profiles", "default", "ports.json")); err != nil {
		t.Fatalf("set did not mirror profiles: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "harnesses", "dsh", "harness.json")); err != nil {
		t.Fatalf("set did not mirror harnesses: %v", err)
	}
	cfg, err := configrepo.Load(root)
	if err != nil || cfg.URL != remote || cfg.LastCommit == "" {
		t.Fatalf("state = %+v, %v", cfg, err)
	}
	head := cfg.LastCommit

	// show
	if code := mapExit(runLeaf(t, show)); code != 0 {
		t.Fatalf("config show exit = %d", code)
	}

	// auto-check no-op (same head): another verb's PreRun calls this.
	if err := autoSyncConfig(root, cfg, env.Console); err != nil {
		t.Fatalf("autoSyncConfig unchanged: %v", err)
	}

	// untracked local file survives an auto-sync pull
	localOnly := filepath.Join(root, "agents", "local-only", "agent.json")
	if err := os.MkdirAll(filepath.Dir(localOnly), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(localOnly, []byte(`{"run":"KEEP"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// repo change → auto-check pulls (drive the change through a fresh
	// worktree cloned from the bare remote, commit, push)
	wt := filepath.Join(t.TempDir(), "wt")
	if out, err := exec.Command("git", "clone", remote, wt).CombinedOutput(); err != nil {
		t.Fatalf("clone wt: %s", out)
	}
	newAgent := filepath.Join(wt, "agents", "codex")
	if err := os.MkdirAll(newAgent, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(newAgent, "agent.json"), []byte(`{"run":"codex"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	g := func(args ...string) string {
		out, err := exec.Command("git", append([]string{"-C", wt}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
		return strings.TrimSpace(string(out))
	}
	g("config", "user.email", "t@t")
	g("config", "user.name", "t")
	g("add", "-A")
	g("commit", "-m", "codex")
	pushCfg(t, wt, remote)

	if err := autoSyncConfig(root, cfg, env.Console); err != nil {
		t.Fatalf("autoSyncConfig after change: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "agents", "codex", "agent.json")); err != nil {
		t.Fatalf("auto-pull missed the new agent: %v", err)
	}
	if _, err := os.Stat(localOnly); err != nil {
		t.Fatalf("untracked file deleted by auto-pull: %v", err)
	}
	cfg2, _ := configrepo.Load(root)
	if cfg2.LastCommit == head {
		t.Fatalf("lastCommit not advanced: %s", cfg2.LastCommit)
	}

	// pull (force) repairs a hand edit
	if err := os.WriteFile(mirrored, []byte(`{"run":"HACKED"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := mapExit(runLeaf(t, pull)); code != 0 {
		t.Fatalf("config pull exit = %d", code)
	}
	got, _ := os.ReadFile(mirrored)
	if !strings.Contains(string(got), "claude") {
		t.Errorf("pull did not repair: %q", got)
	}

	// remove: state gone, files stay
	if code := mapExit(runLeaf(t, rm)); code != 0 {
		t.Fatalf("config remove exit = %d", code)
	}
	if cfg3, err := configrepo.Load(root); err != nil || cfg3 != nil {
		t.Fatalf("post-remove state = %v, %v", cfg3, err)
	}
	if _, err := os.Stat(mirrored); err != nil {
		t.Errorf("remove deleted local files: %v", err)
	}
}

// config set with an unreachable repo fails with a git error (exit 1).
func TestConfigSetUnreachable(t *testing.T) {
	withEnv(t, &app.Env{StateRoot: t.TempDir(), Console: cli.NewConsole()})
	set := findChild(t, newConfigCmd(), "set")
	code := mapExit(runLeaf(t, set, "https://invalid.invalid/nope"))
	if code != cli.ExitFailure {
		t.Errorf("set unreachable exit = %d, want %d", code, cli.ExitFailure)
	}
}

// Unconfigured verbs: show/pull/remove behave (no repo → usage/ok paths).
func TestConfigUnconfigured(t *testing.T) {
	withEnv(t, &app.Env{StateRoot: t.TempDir(), Console: cli.NewConsole()})
	c := newConfigCmd()
	if code := mapExit(runLeaf(t, findChild(t, c, "show"))); code != 0 {
		t.Errorf("show unconfigured exit = %d, want 0", code)
	}
	if code := mapExit(runLeaf(t, findChild(t, c, "pull"))); code != cli.ExitUsage {
		t.Errorf("pull unconfigured exit = %d, want 2", code)
	}
	if code := mapExit(runLeaf(t, findChild(t, c, "remove"))); code != 0 {
		t.Errorf("remove unconfigured exit = %d, want 0", code)
	}
}

// The config subtree is gate-free (works without the Hyper-V probe).
func TestConfigGateFree(t *testing.T) {
	c := newConfigCmd()
	for _, sub := range append([]*cobra.Command{c}, c.Commands()...) {
		if !isGateFree(sub) {
			t.Errorf("%s not gate-free", sub.Name())
		}
	}
}

// Exercise the real root pre-run, including the commands that bypass VM
// probing or automatic sync. Each invocation owns its signals and log.
func TestConfigRequired(t *testing.T) {
	if os.Getenv("ASB_TEST_CONFIG_CLI") == "1" {
		os.Args = append([]string{"asb"}, os.Args[3:]...)
		main()
		return
	}
	root := t.TempDir()
	run := func(want int, args ...string) string {
		t.Helper()
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestConfigRequired$", "--"}, args...)...)
		cmd.Env = append(os.Environ(), "ASB_TEST_CONFIG_CLI=1", "ASB_STATE_ROOT="+root, "ASB_NO_UPDATE_CHECK=1", "ASB_PROVIDER=invalid")
		out, err := cmd.CombinedOutput()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != want {
			t.Fatalf("asb %v: want exit %d, got %v: %s", args, want, err, out)
		}
		return string(out)
	}
	blocked := func(args ...string) {
		t.Helper()
		out := run(cli.ExitUsage, args...)
		for _, hint := range []string{"asb config set nathjw/agent-sandbox-config-example", "git clone", "commit"} {
			if !strings.Contains(out, hint) {
				t.Fatalf("asb %v missing %q: %s", args, hint, out)
			}
		}
	}
	run(0, "--help")
	run(0, "version")
	run(0, "completion", "bash")
	blocked("new")
	blocked("list")
	if out := run(0, "auth", "ensure-renewal"); !strings.Contains(out, "no OAuth login configured") {
		t.Fatalf("unexpected first-run renewal result: %s", out)
	}
	run(cli.ExitUsage, "auth", "ensure-renewal", "claude")
	blocked("auth", "status")
	blocked("update")
	run(0, "config", "show")
	blocked("config", "pull")
	remote, _ := initCfgRepo(t, map[string]string{
		"agents/custom/agent.json":    `{"run":"custom","health":"true"}`,
		"profiles/local/profile.json": `{"distro":"ubuntu"}`,
		"harnesses/.gitkeep":          "",
	})
	run(0, "config", "set", remote)
	run(0, "list")
	for dir, want := range map[string]string{"agents": "custom", "profiles": "local", "harnesses": ".gitkeep"} {
		entries, err := os.ReadDir(filepath.Join(root, dir))
		if err != nil || len(entries) != 1 || entries[0].Name() != want {
			t.Fatalf("%s: %v, %v", dir, entries, err)
		}
	}
	// A configured repo remains usable offline.
	if err := os.Rename(remote, remote+"-offline"); err != nil {
		t.Fatal(err)
	}
	if out := run(0, "auth", "ensure-renewal"); strings.Contains(out, "unreachable") {
		t.Fatalf("renewal attempts a config pull: %s", out)
	}
	if out := run(0, "list"); !strings.Contains(out, "unreachable") {
		t.Fatalf("missing offline warning: %s", out)
	}
	run(0, "config", "remove")
	blocked("list")
}

func TestConfigShowJSON(t *testing.T) {
	root := t.TempDir()
	var buf bytes.Buffer
	console := cli.NewConsole()
	console.Out = &buf
	withEnv(t, &app.Env{StateRoot: root, Console: console})
	show := findChild(t, newConfigCmd(), "show")
	if err := show.Flags().Set("json", "true"); err != nil {
		t.Fatal(err)
	}
	read := func() map[string]any {
		t.Helper()
		buf.Reset()
		if err := runLeaf(t, show); err != nil {
			t.Fatal(err)
		}
		var v map[string]any
		if err := json.Unmarshal(buf.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	empty := read()
	if images, ok := empty["baseImages"].([]any); !ok || len(images) == 0 {
		t.Fatal("missing supported templates on a fresh host", empty)
	}
	defaults := vmfactory.DefaultSizing()
	sizing := empty["defaultSizing"].(map[string]any)
	if sizing["cpus"] != float64(defaults.CPUs) || sizing["memoryBytes"] != float64(defaults.MemoryBytes) ||
		sizing["diskBytes"] != float64(defaults.DiskBytes) || sizing["workspaceDiskBytes"] != float64(defaults.WorkspaceDiskBytes) {
		t.Fatalf("desktop defaults do not match creation: %v", sizing)
	}
	if repo, ok := empty["repository"]; !ok || repo != nil {
		t.Fatal(empty)
	}
	for _, kind := range []string{"profiles", "agents", "harnesses"} {
		if names, ok := empty[kind].([]any); !ok || len(names) != 0 {
			t.Fatal(empty)
		}
		if err := os.MkdirAll(filepath.Join(root, kind, "demo"), 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := configrepo.Save(root, &configrepo.Config{URL: "local", LastCommit: "abc"}); err != nil {
		t.Fatal(err)
	}
	if len(read()["profileDistros"].(map[string]any)) != 0 {
		t.Fatal("incomplete profile offered for setup")
	}
	for file, data := range map[string]string{"profile.json": `{"distro":"kali"}`, "ports.json": "{}"} {
		if err := os.WriteFile(filepath.Join(root, "profiles", "demo", file), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	store := state.NewBuildInfoStore(root)
	info := &state.BuildInfo{}
	info.Set("sandbox-kali", &state.TemplateBuildInfo{TemplateVmName: "sandbox", ContentHash: "a"})
	if err := store.Save(info); err != nil {
		t.Fatal(err)
	}
	if len(read()["builtDistros"].([]any)) != 0 {
		t.Fatal("sandbox without gateway is incomplete")
	}
	builtAt := time.Date(2026, 1, 1, 12, 30, 0, 0, time.UTC)
	info.Set("gateway", &state.TemplateBuildInfo{
		TemplateVmName: "gateway", ContentHash: "b", BaseImageHash: "old",
		BuiltAt: builtAt, AsbVersion: "0.3.1",
	})
	info.Remote = map[string]*state.RemoteImageInfo{
		"ubuntu": {SHA256: "new", CheckedAt: builtAt.Add(time.Hour)},
	}
	if err := store.Save(info); err != nil {
		t.Fatal(err)
	}
	got := read()
	images := got["baseImages"].([]any)
	sandbox, gateway := images[0].(map[string]any), images[1].(map[string]any)
	if sandbox["build"] != nil || sandbox["role"] != "sandbox" || gateway["role"] != "gateway" || gateway["distro"] != "ubuntu" {
		t.Fatal(images)
	}
	build := gateway["build"].(map[string]any)
	upstream := gateway["upstream"].(map[string]any)
	if build["templateVmName"] != "gateway" || build["contentHash"] != "b" || build["baseImageHash"] != "old" ||
		build["asbVersion"] != "0.3.1" || build["builtAt"] != "2026-01-01T12:30:00Z" ||
		upstream["sha256"] != "new" || upstream["checkedAt"] != "2026-01-01T13:30:00Z" {
		t.Fatal(gateway)
	}
	if got["profileDistros"].(map[string]any)["demo"] != "kali" {
		t.Fatal(got)
	}
	if built := got["builtDistros"].([]any); len(built) != 1 || built[0] != "kali" {
		t.Fatal(got)
	}
	if got["repository"].(map[string]any)["lastCommit"] != "abc" {
		t.Fatal(got)
	}
	for _, kind := range []string{"profiles", "agents", "harnesses"} {
		if names := got[kind].([]any); len(names) != 1 || names[0] != "demo" {
			t.Fatal(got)
		}
	}
	if err := os.WriteFile(filepath.Join(root, ".build-info.json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if view := read(); view["baseImages"] != nil || len(view["builtDistros"].([]any)) != 0 {
		t.Fatal("unreadable build history", view)
	}
}

func TestBaseImagesByArchitecture(t *testing.T) {
	info := &state.BuildInfo{Remote: map[string]*state.RemoteImageInfo{
		"ubuntu": {SHA256: "ubuntu"}, "kali": {SHA256: "kali"},
	}}
	info.Set("sandbox", &state.TemplateBuildInfo{TemplateVmName: "incomplete"})
	info.Set("sandbox-kali", &state.TemplateBuildInfo{TemplateVmName: "kali", ContentHash: "a"})
	images := baseImages(info, "amd64")
	if len(images) != 3 || images[0].Build != nil || images[0].Upstream != images[1].Upstream ||
		images[2].Distro != "kali" || images[2].Build != info.Get("sandbox-kali") || images[2].Upstream.SHA256 != "kali" {
		t.Fatal(images)
	}
	if arm := baseImages(info, "arm64"); len(arm) != 2 || arm[0].Distro != "ubuntu" || arm[1].Distro != "ubuntu" {
		t.Fatal(arm)
	}
}

func TestConfigRefreshRequiresExplicitScope(t *testing.T) {
	withEnv(t, testEnv(t))
	var out bytes.Buffer
	env.Console.Out, env.Console.Err = &out, &out
	refresh := findChild(t, newConfigCmd(), "refresh")
	for _, args := range [][]string{nil, {""}, {".."}, {"missing"}, {"a", "b"}} {
		if code := mapExit(runLeaf(t, refresh, args...)); code != cli.ExitUsage {
			t.Fatalf("refresh %v exit = %d", args, code)
		}
	}
	if err := refresh.Flags().Set("all", "true"); err != nil {
		t.Fatal(err)
	}
	if code := mapExit(runLeaf(t, refresh, "demo")); code != cli.ExitUsage {
		t.Fatalf("refresh --all demo exit = %d", code)
	}
	out.Reset()
	if code := mapExit(runLeaf(t, refresh)); code != cli.ExitOK || !strings.Contains(out.String(), "No sandboxes") {
		t.Fatalf("empty refresh exit = %d, output %q", code, out.String())
	}
}

func TestConfigRefreshTargetsOneOrContinuesAfterFailure(t *testing.T) {
	withEnv(t, testEnv(t))
	var out bytes.Buffer
	env.Console.Out, env.Console.Err = &out, &out
	for _, id := range []string{"broken", "offline"} {
		st := &state.State{ID: id, SchemaVersion: state.SchemaVersion}
		if id == "broken" {
			st.ID = "wrong"
			st.VMS = &state.VMS{}
		}
		if err := state.NewStore(env.SandboxDir(id)).Save(st); err != nil {
			t.Fatal(err)
		}
	}
	refresh := findChild(t, newConfigCmd(), "refresh")
	if code := mapExit(runLeaf(t, refresh, "offline")); code != cli.ExitFailure || !strings.Contains(out.String(), "Skipped offline") || strings.Contains(out.String(), "broken") {
		t.Fatalf("single refresh exit = %d, output %q", code, out.String())
	}
	out.Reset()
	if err := refresh.Flags().Set("all", "true"); err != nil {
		t.Fatal(err)
	}
	if code := mapExit(runLeaf(t, refresh)); code != cli.ExitFailure || !strings.Contains(out.String(), "Refresh failed for broken") || !strings.Contains(out.String(), "Skipped offline") {
		t.Fatalf("global refresh exit = %d, output %q", code, out.String())
	}
}
