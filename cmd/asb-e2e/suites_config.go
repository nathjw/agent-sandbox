// runConfig covers the config verbs: set/show/pull/remove + the implicit per-command
// auto-sync, against a LOCAL bare git repo (no network needed).
package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"asb/internal/e2e"
)

func runConfig(h *e2e.Harness) {
	// --- local config repo: agents/ + profiles/ + harnesses/ at the root, on main ---
	tmp, err := os.MkdirTemp("", "asb-e2e-cfg-*")
	if err != nil {
		h.Failf("temp dir: %v", err)
		return
	}
	defer os.RemoveAll(tmp)
	// Removing the repo must not disable deletion of the shared VM fixture.
	originalRoot := h.Root
	h.Root = filepath.Join(tmp, "state")
	defer func() { h.Root = originalRoot }()
	repo := filepath.Join(tmp, "repo")
	remote := filepath.Join(tmp, "remote")

	g := func(dir string, args ...string) (string, bool) {
		argv := append([]string{"-C", dir}, args...)
		out, err := exec.Command("git", argv...).CombinedOutput()
		if err != nil {
			return string(out), false
		}
		return strings.TrimSpace(string(out)), true
	}
	if _, ok := g("", "--version"); !ok {
		h.Failf("git not available on PATH")
		return
	}
	for _, d := range []string{"agents/claude/config", "profiles/default", "harnesses/dsh"} {
		if err := os.MkdirAll(filepath.Join(repo, d), 0o755); err != nil {
			h.Failf("mkdir: %v", err)
			return
		}
	}
	write := func(p, body string) {
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			h.Failf("write %s: %v", p, err)
		}
	}
	write(filepath.Join(repo, "agents", "claude", "agent.json"),
		`{"run":"claude --settings {agentHome}/settings.json {args}","health":"claude --version"}`)
	write(filepath.Join(repo, "agents", "claude", "config", "settings.json"), `{"ok":true}`)
	write(filepath.Join(repo, "profiles", "default", "ports.json"), `{"networkAllow":{"e2e":["cfg-e2e.test"]}}`)
	write(filepath.Join(repo, "harnesses", "dsh", "harness.json"), `{"serve":"dsh web --port {port}","health":"true","port":3080,"urlPattern":"u"}`)
	g(repo, "init", "-b", "main")
	g(repo, "config", "user.email", "e2e@asb")
	g(repo, "config", "user.name", "e2e")
	g(repo, "add", "-A")
	g(repo, "commit", "-m", "init")
	if _, ok := g("", "clone", "--bare", repo, remote); !ok {
		h.Failf("bare clone failed")
		return
	}

	// --- set: verifies access + mirrors immediately ---
	set := h.Run("cfg-set", "", "config", "set", remote)
	h.ExpectExit(set, 0, "config set (local bare remote)")
	if _, err := os.Stat(filepath.Join(h.Root, "agents", "claude", "config", "settings.json")); err != nil {
		h.Failf("config set did not mirror nested agent file: %v", err)
	}
	if _, err := os.Stat(filepath.Join(h.Root, "profiles", "default", "ports.json")); err != nil {
		h.Failf("config set did not mirror profile: %v", err)
	}
	if _, err := os.Stat(filepath.Join(h.Root, "harnesses", "dsh", "harness.json")); err != nil {
		h.Failf("config set did not mirror harness: %v", err)
	}
	// recorded state carries the pulled commit
	var state struct {
		URL        string `json:"url"`
		LastCommit string `json:"lastCommit"`
	}
	if raw := readFileOrEmpty(filepath.Join(h.Root, "config-repo.json")); raw == "" {
		h.Failf("config-repo.json not written")
	} else if err := json.Unmarshal([]byte(raw), &state); err != nil || state.URL != remote || state.LastCommit == "" {
		h.Failf("config-repo.json = %q (%v)", raw, err)
	}

	// --- show ---
	show := h.Run("cfg-show", "", "config", "show")
	h.ExpectExit(show, 0, "config show")
	h.ExpectOut(show, remote, "config show names the url")

	// --- no-op check: same head → second command pulls nothing (mtime pins) ---
	portsPath := filepath.Join(h.Root, "profiles", "default", "ports.json")
	before := mtimeOf(portsPath)
	if _, ok := g(repo, "commit", "-q", "--allow-empty", "-m", "no-op-marker"); !ok {
		h.Failf("empty commit failed")
	}
	// remote NOT advanced: the recorded commit still matches remote main →
	// the auto-check on the next command must be a no-op.
	noop := h.Run("cfg-noop", "", "list")
	h.ExpectExit(noop, 0, "list (auto-check no-op path)")
	if got := mtimeOf(portsPath); got != before {
		h.Failf("no-op auto-check re-mirrored files (mtime changed)")
	}

	// --- repo change → auto-sync pulls on the NEXT command ---
	if err := os.MkdirAll(filepath.Join(repo, "agents", "codex"), 0o755); err != nil {
		h.Failf("mkdir codex: %v", err)
	}
	write(filepath.Join(repo, "agents", "codex", "agent.json"), `{"run":"codex"}`)
	g(repo, "add", "-A")
	g(repo, "commit", "-m", "codex")
	pushOut, ok := g(repo, "push", remote, "main")
	if !ok {
		h.Failf("push: %s", pushOut)
	}
	changed := h.Run("cfg-autosync", "", "list")
	h.ExpectExit(changed, 0, "list (auto-sync pull)")
	if _, err := os.Stat(filepath.Join(h.Root, "agents", "codex", "agent.json")); err != nil {
		h.Failf("auto-sync did not pull the new agent: %v", err)
	}
	state2 := struct {
		LastCommit string `json:"lastCommit"`
	}{}
	if err := json.Unmarshal([]byte(readFileOrEmpty(filepath.Join(h.Root, "config-repo.json"))), &state2); err != nil || state2.LastCommit == state.LastCommit {
		h.Failf("lastCommit not advanced after auto-pull")
	}

	// --- untracked local file survives the pull ---
	localOnly := filepath.Join(h.Root, "agents", "local-only", "agent.json")
	if err := os.MkdirAll(filepath.Dir(localOnly), 0o755); err != nil {
		h.Failf("mkdir local-only: %v", err)
	}
	write(localOnly, `{"run":"KEEP"}`)
	pull := h.Run("cfg-pull", "", "config", "pull")
	h.ExpectExit(pull, 0, "config pull (force)")
	if _, err := os.Stat(localOnly); err != nil {
		h.Failf("untracked file deleted by pull: %v", err)
	}
	// force pull repairs a hand edit
	hand := filepath.Join(h.Root, "agents", "claude", "agent.json")
	write(hand, `{"run":"HACKED"}`)
	repair := h.Run("cfg-pull-repair", "", "config", "pull")
	h.ExpectExit(repair, 0, "config pull (repair)")
	if got := readFileOrEmpty(hand); !strings.Contains(got, "claude") {
		h.Failf("pull did not repair the hand edit: %q", got)
	}

	// The mirrored profile contains the repository's allowlist.
	if got := readFileOrEmpty(portsPath); !strings.Contains(got, "cfg-e2e.test") {
		h.Failf("profile not replaced from the repo: %q", got)
	}

	// --- remove: state forgotten, files stay ---
	rm := h.Run("cfg-remove", "", "config", "remove")
	h.ExpectExit(rm, 0, "config remove")
	if _, err := os.Stat(filepath.Join(h.Root, "config-repo.json")); !os.IsNotExist(err) {
		h.Failf("config remove did not forget the state")
	}
	if _, err := os.Stat(hand); err != nil {
		h.Failf("config remove deleted local files")
	}
	blocked := h.Run("cfg-required", "", "list")
	h.ExpectExit(blocked, 2, "list after config remove")
	h.ExpectErr(blocked, "asb config set nathjw/agent-sandbox-config-example", "setup hint")
}

// mtimeOf returns the file's ModTime zero-time when missing.
func mtimeOf(p string) string {
	info, err := os.Stat(p)
	if err != nil {
		return "missing"
	}
	return info.ModTime().String()
}

func readFileOrEmpty(p string) string {
	raw, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return string(raw)
}
