// tmux-tabs launch: session-name mapping and the remote script's argv shape
// (fresh create, reattach, missing-window repair, tmux-less fallback).
package app

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"asb/internal/guest"
	"asb/internal/state"
)

func TestTmuxSessionName(t *testing.T) {
	cases := map[string]string{
		"default": "asb2-default",
		"x_y-z":   "asb2-x_5fy_2dz",
	}
	for in, want := range cases {
		if got := tmuxSessionName(in, ""); got != want {
			t.Errorf("tmuxSessionName(%q, \"\") = %q, want %q", in, got, want)
		}
	}
	// Escaped names ('.' and ':' are tmux target syntax) stay stable and do
	// not collide with literal names.
	for _, in := range []string{"feature.x", "a:b"} {
		got := tmuxSessionName(in, "")
		if strings.ContainsAny(got, ":. ") {
			t.Errorf("tmuxSessionName(%q) = %q carries a reserved character", in, got)
		}
		if got != tmuxSessionName(in, "") {
			t.Errorf("tmuxSessionName(%q) is not stable", in)
		}
	}
	if tmuxSessionName("feature.x", "") == tmuxSessionName("feature-x", "") {
		t.Error("escaped and literal names collide")
	}

	// An EXTRA session id rides the workspace name: distinct ids are distinct
	// sessions.
	if got := tmuxSessionName("default", "review"); got != "asb2-default-review" {
		t.Errorf("named session = %q, want asb2-default-review", got)
	}
	if tmuxSessionName("default", "") == tmuxSessionName("default", "review") {
		t.Error("named session must differ from the shared default")
	}
	if tmuxSessionName("default", "a") == tmuxSessionName("default", "b") {
		t.Error("distinct session ids must not collide")
	}
	if got := tmuxSessionName("default", "two"); got != tmuxSessionName("default", "two") {
		t.Errorf("named session not stable: %q", got)
	}
	// a session id with tmux-reserved characters is escaped, not passed through
	if got := tmuxSessionName("default", "a:b.c"); strings.ContainsAny(got, ":.") {
		t.Errorf("session id carried reserved characters: %q", got)
	}

	// An agent scopes the session so different agents never share a tmux
	// session, and the extra session id still rides after it.
	if got := tmuxSessionName("default", "", "claude"); got != "asb2-default-claude" {
		t.Errorf("agent session = %q, want asb2-default-claude", got)
	}
	if got := tmuxSessionName("default", "review", "codex"); got != "asb2-default-codex-review" {
		t.Errorf("named agent session = %q, want asb2-default-codex-review", got)
	}
	if tmuxSessionName("default", "", "claude") == tmuxSessionName("default", "", "codex") {
		t.Error("distinct agents must not share a tmux session")
	}
	if got := tmuxSessionName("default", "a:b.c", "codex"); strings.ContainsAny(got, ":. ") {
		t.Errorf("agent session carried reserved characters: %q", got)
	}
}

// Hyphens inside components are escaped, so splitting the same joined name
// differently cannot collide across workspace, agent and session id.
func TestTmuxSessionNameDistinguishesComponents(t *testing.T) {
	first := tmuxSessionName("alpha-codex", "review", "claude")
	second := tmuxSessionName("alpha", "claude-review", "codex")
	if first == second {
		t.Fatalf("component collision: both %q", first)
	}
	if first != "asb2-alpha_2dcodex-claude-review" {
		t.Errorf("first = %q, want asb2-alpha_2dcodex-claude-review", first)
	}
	if second != "asb2-alpha-codex-claude_2dreview" {
		t.Errorf("second = %q, want asb2-alpha-codex-claude_2dreview", second)
	}
}

// New agent-scoped names live in a namespace that cannot overlap legacy
// workspace-only session names.
func TestTmuxSessionNamePreservesLegacySessions(t *testing.T) {
	legacy := "asb-default-codex" // old workspace default + --tmux codex, or old workspace default-codex
	if got := tmuxSessionName("default", "", "codex"); got == legacy {
		t.Errorf("new session name %q collides with legacy session", got)
	}
	if got := tmuxSessionName("default-codex", "", "claude"); got == legacy {
		t.Errorf("new workspace session name %q collides with legacy session", got)
	}
}

// The shell tab carries the EFFECTIVE agent's home (a run-level --agent
// override), matching the agent tab, and lands in the workspace with a login
// shell.
func TestShellInnerCommand(t *testing.T) {
	ws := &state.Workspace{Name: "default", InVmPath: "/data/workspace/default", Agent: "claude"}
	home := ws.AgentHomePath("codex")
	want := "export CLAUDE_USER_DIR='" + home + "' ASB_AGENT_HOME='" + home + "'" +
		" ASB_AGENT_NAME='codex' && cd '/data/workspace/default' && exec bash -l"
	if got := ShellInnerCommand(ws, "codex"); got != want {
		t.Errorf("ShellInnerCommand:\n got %s\nwant %s", got, want)
	}
}

func TestAgentNameFromInner(t *testing.T) {
	inner := "export CLAUDE_USER_DIR='/h' ASB_AGENT_HOME='/h' ASB_AGENT_NAME='codex' && cd '/w' && codex"
	if got := agentNameFromInner(inner); got != "codex" {
		t.Errorf("agentNameFromInner = %q, want codex", got)
	}
	if got := agentNameFromInner("agent-cmd"); got != "" {
		t.Errorf("agentNameFromInner without ASB_AGENT_NAME = %q, want empty", got)
	}
}

// fakeTmux installs a `tmux` that records its argv (one CALL|arg|arg line per
// invocation) and answers has-session/list-windows from env. FAKE_SESSIONS,
// when set, lists the existing session names; otherwise FAKE_HAS_SESSION
// answers every has-session. Returns the log path. Linux-only (a /bin/sh
// script).
func fakeTmux(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(dir, "tmux.log")
	script := `#!/bin/sh
{
  printf 'CALL'
  for a in "$@"; do printf '|%s' "$a"; done
  printf '\n'
} >> "$FAKE_TMUX_LOG"
case "$1" in
  has-session)
    if [ -n "${FAKE_SESSIONS:-}" ]; then
      for s in $FAKE_SESSIONS; do
        [ "$s" = "$3" ] && exit 0
      done
      exit 1
    fi
    exit "${FAKE_HAS_SESSION:-1}" ;;
  list-windows) printf '%s\n' "${FAKE_WINDOWS:-}" ;;
  show-options) printf '%s\n' "${FAKE_AGENT:-}" ;;
esac
exit 0
`
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_TMUX_LOG", logPath)
	return logPath
}

func runTabsScript(t *testing.T, script string) string {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not on PATH")
	}
	out, err := exec.Command(bash, "-c", script).CombinedOutput()
	if err != nil {
		t.Fatalf("script failed: %v\n%s", err, out)
	}
	return string(out)
}

func readLog(t *testing.T, path string) []string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
}

// tmuxSetupCalls is the asb_tmux() block in call order.
func tmuxSetupCalls() []string {
	return []string{
		"CALL|set-option|-g|mouse|on",
		"CALL|show-options|-gv|terminal-features",
		"CALL|set-option|-as|terminal-features|,*:RGB",
		"CALL|set-option|-g|default-terminal|tmux-256color",
		"CALL|set-environment|-g|COLORTERM|truecolor",
		"CALL|set-option|-g|status-style|bg=#2B2B2B,fg=#D0D0D0",
		"CALL|set-option|-g|status-left|#[bg=#1E1E1E,fg=#FFFFFF,bold] 🤖 Agent Sandbox #[bg=#2B2B2B,fg=#D0D0D0] ",
		"CALL|set-option|-g|status-left-length|40",
		"CALL|set-option|-g|status-right|#[fg=#A0A0A0]C-b n next | C-b d detach | C-b X exit",
		"CALL|set-option|-g|window-status-style|bg=#2B2B2B,fg=#A0A0A0",
		"CALL|set-option|-g|window-status-current-style|bg=#4D4D4D,fg=#FFFFFF,bold",
		"CALL|bind-key|X|confirm-before|-p|exit asb workspace? (y/n)|kill-session",
	}
}

// A fresh session creates the agent window first, the shell window second,
// selects the agent, then attaches. The window commands must each be ONE
// argv element (`bash -lc '<inner>'`) with the inner quoting intact.
func TestTmuxTabsScriptCreatesTwoWindows(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake tmux is a /bin/sh script")
	}
	logPath := fakeTmux(t)
	agentInner := `export A='x y' && cd '/data/workspace/default' && agent --flag 'v'`
	shellInner := `export A='x y' && cd '/data/workspace/default' && exec bash -l`
	runTabsScript(t, tmuxTabsScript("asb-default", "/data/workspace/default", agentInner, shellInner))

	agentArg := "export COLORTERM=truecolor; " + "bash -lc " + guest.POSIXSingleQuote(agentInner) +
		"; tmux kill-session -t 'asb-default' 2>/dev/null || true"
	shellArg := "export COLORTERM=truecolor; " + "bash -lc " + guest.POSIXSingleQuote(shellInner)
	want := []string{
		"CALL|has-session|-t|asb-default",
		"CALL|new-session|-d|-s|asb-default|-n|agent|-c|/data/workspace/default|" + agentArg,
	}
	want = append(want, tmuxSetupCalls()...)
	want = append(want,
		"CALL|new-window|-t|asb-default|-n|shell|-c|/data/workspace/default|"+shellArg,
		"CALL|select-window|-t|asb-default:agent",
		"CALL|attach-session|-t|asb-default",
	)
	got := readLog(t, logPath)
	if len(got) != len(want) {
		t.Fatalf("tmux calls = %d, want %d:\n%s", len(got), len(want), strings.Join(got, "\n"))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("call %d:\n got %q\nwant %q", i, got[i], want[i])
		}
	}
}

// An existing session is reattached without recreating live windows.
func TestTmuxTabsScriptReattaches(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake tmux is a /bin/sh script")
	}
	logPath := fakeTmux(t)
	t.Setenv("FAKE_HAS_SESSION", "0")
	t.Setenv("FAKE_WINDOWS", "agent\nshell")
	runTabsScript(t, tmuxTabsScript("asb-default", "/data/workspace/default", "agent-cmd", "shell-cmd"))
	got := readLog(t, logPath)
	want := []string{"CALL|has-session|-t|asb-default"}
	want = append(want, tmuxSetupCalls()...)
	want = append(want,
		"CALL|list-windows|-t|asb-default|-F|#{window_name}",
		"CALL|list-windows|-t|asb-default|-F|#{window_name}",
		"CALL|select-window|-t|asb-default:agent",
		"CALL|attach-session|-t|asb-default",
	)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("tmux calls:\n got %s\nwant %s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A session left shell-only (the agent exited) gets its agent window back.
func TestTmuxTabsScriptRepairsMissingAgentWindow(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake tmux is a /bin/sh script")
	}
	logPath := fakeTmux(t)
	t.Setenv("FAKE_HAS_SESSION", "0")
	t.Setenv("FAKE_WINDOWS", "shell")
	runTabsScript(t, tmuxTabsScript("asb-default", "/data/workspace/default", "agent-cmd", "shell-cmd"))
	log := strings.Join(readLog(t, logPath), "\n")
	if !strings.Contains(log, "new-window|-t|asb-default|-n|agent") {
		t.Errorf("missing agent-window repair:\n%s", log)
	}
	if strings.Contains(log, "new-window|-t|asb-default|-n|shell") {
		t.Errorf("recreated a live shell window:\n%s", log)
	}
}

// A fresh agent session records the agent in the @asb_agent session option so
// a later run can tell which agent the session belongs to.
func TestTmuxTabsScriptRecordsAgentOnCreate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake tmux is a /bin/sh script")
	}
	logPath := fakeTmux(t)
	agentInner := `export ASB_AGENT_NAME='codex' && cd '/data/workspace/default' && codex`
	shellInner := `export ASB_AGENT_NAME='codex' && cd '/data/workspace/default' && exec bash -l`
	runTabsScript(t, tmuxTabsScript("asb-default-codex", "/data/workspace/default", agentInner, shellInner, "codex"))

	agentArg := "export COLORTERM=truecolor; " + "bash -lc " + guest.POSIXSingleQuote(agentInner) +
		"; tmux kill-session -t 'asb-default-codex' 2>/dev/null || true"
	shellArg := "export COLORTERM=truecolor; " + "bash -lc " + guest.POSIXSingleQuote(shellInner)
	want := []string{
		"CALL|has-session|-t|asb-default-codex",
		"CALL|new-session|-d|-s|asb-default-codex|-n|agent|-c|/data/workspace/default|" + agentArg,
		"CALL|set-option|-t|asb-default-codex|@asb_agent|codex",
	}
	want = append(want, tmuxSetupCalls()...)
	want = append(want,
		"CALL|new-window|-t|asb-default-codex|-n|shell|-c|/data/workspace/default|"+shellArg,
		"CALL|select-window|-t|asb-default-codex:agent",
		"CALL|attach-session|-t|asb-default-codex",
	)
	got := readLog(t, logPath)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("tmux calls:\n got %s\nwant %s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// An existing session for the same agent is reattached without recreating
// live windows.
func TestTmuxTabsScriptReattachesSameAgent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake tmux is a /bin/sh script")
	}
	logPath := fakeTmux(t)
	t.Setenv("FAKE_HAS_SESSION", "0")
	t.Setenv("FAKE_WINDOWS", "agent\nshell")
	t.Setenv("FAKE_AGENT", "codex")
	runTabsScript(t, tmuxTabsScript("asb-default-codex", "/data/workspace/default", "agent-cmd", "shell-cmd", "codex"))
	got := readLog(t, logPath)
	want := []string{
		"CALL|has-session|-t|asb-default-codex",
		"CALL|show-options|-t|asb-default-codex|-qv|@asb_agent",
	}
	want = append(want, tmuxSetupCalls()...)
	want = append(want,
		"CALL|list-windows|-t|asb-default-codex|-F|#{window_name}",
		"CALL|list-windows|-t|asb-default-codex|-F|#{window_name}",
		"CALL|select-window|-t|asb-default-codex:agent",
		"CALL|attach-session|-t|asb-default-codex",
	)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("tmux calls:\n got %s\nwant %s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// An existing session recorded for a different agent (or with no recorded
// agent) is killed and recreated instead of attaching to the old agent.
func TestTmuxTabsScriptReplacesSessionForDifferentAgent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake tmux is a /bin/sh script")
	}
	for _, tc := range []struct {
		name    string
		current string
	}{
		{"different agent", "claude"},
		{"missing agent option", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logPath := fakeTmux(t)
			t.Setenv("FAKE_HAS_SESSION", "0")
			t.Setenv("FAKE_WINDOWS", "agent\nshell")
			t.Setenv("FAKE_AGENT", tc.current)
			agentInner := `export ASB_AGENT_NAME='codex' && cd '/data/workspace/default' && codex`
			shellInner := `export ASB_AGENT_NAME='codex' && cd '/data/workspace/default' && exec bash -l`
			runTabsScript(t, tmuxTabsScript("asb-default-codex", "/data/workspace/default", agentInner, shellInner, "codex"))

			agentArg := "export COLORTERM=truecolor; " + "bash -lc " + guest.POSIXSingleQuote(agentInner) +
				"; tmux kill-session -t 'asb-default-codex' 2>/dev/null || true"
			shellArg := "export COLORTERM=truecolor; " + "bash -lc " + guest.POSIXSingleQuote(shellInner)
			want := []string{
				"CALL|has-session|-t|asb-default-codex",
				"CALL|show-options|-t|asb-default-codex|-qv|@asb_agent",
				"CALL|kill-session|-t|asb-default-codex",
				"CALL|new-session|-d|-s|asb-default-codex|-n|agent|-c|/data/workspace/default|" + agentArg,
				"CALL|set-option|-t|asb-default-codex|@asb_agent|codex",
			}
			want = append(want, tmuxSetupCalls()...)
			want = append(want,
				"CALL|new-window|-t|asb-default-codex|-n|shell|-c|/data/workspace/default|"+shellArg,
				"CALL|select-window|-t|asb-default-codex:agent",
				"CALL|attach-session|-t|asb-default-codex",
			)
			got := readLog(t, logPath)
			if strings.Join(got, "\n") != strings.Join(want, "\n") {
				t.Errorf("tmux calls:\n got %s\nwant %s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
		})
	}
}

// A legacy workspace-only session that shares the new name's suffix is left
// alone: the asb2- namespace cannot overlap it.
func TestTmuxTabsScriptPreservesLegacySessionOnUpgrade(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake tmux is a /bin/sh script")
	}
	logPath := fakeTmux(t)
	t.Setenv("FAKE_SESSIONS", "asb-default-codex")
	agentInner := `export ASB_AGENT_NAME='codex' && cd '/data/workspace/default' && codex`
	shellInner := `export ASB_AGENT_NAME='codex' && cd '/data/workspace/default' && exec bash -l`
	session := tmuxSessionName("default", "", "codex")
	if session == "asb-default-codex" {
		t.Fatalf("new session name collides with legacy session: %q", session)
	}
	runTabsScript(t, tmuxTabsScript(session, "/data/workspace/default", agentInner, shellInner, "codex"))

	agentArg := "export COLORTERM=truecolor; " + "bash -lc " + guest.POSIXSingleQuote(agentInner) +
		"; tmux kill-session -t '" + session + "' 2>/dev/null || true"
	shellArg := "export COLORTERM=truecolor; " + "bash -lc " + guest.POSIXSingleQuote(shellInner)
	want := []string{
		"CALL|has-session|-t|" + session,
		"CALL|new-session|-d|-s|" + session + "|-n|agent|-c|/data/workspace/default|" + agentArg,
		"CALL|set-option|-t|" + session + "|@asb_agent|codex",
	}
	want = append(want, tmuxSetupCalls()...)
	want = append(want,
		"CALL|new-window|-t|"+session+"|-n|shell|-c|/data/workspace/default|"+shellArg,
		"CALL|select-window|-t|"+session+":agent",
		"CALL|attach-session|-t|"+session,
	)
	got := readLog(t, logPath)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("tmux calls:\n got %s\nwant %s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if strings.Contains(strings.Join(got, "\n"), "asb-default-codex") {
		t.Errorf("legacy session was touched:\n%s", strings.Join(got, "\n"))
	}
}

// A template without tmux degrades to the plain single-session launch (with a
// warning on stderr) instead of failing the run.
func TestTmuxTabsScriptFallsBackWithoutTmux(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fallback test needs a POSIX shell")
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not on PATH")
	}
	bin := t.TempDir()
	if err := os.Symlink(bash, filepath.Join(bin, "bash")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin) // no tmux anywhere
	out := runTabsScript(t, tmuxTabsScript("asb-default", "/data/workspace/default", "echo FALLBACK_OK", "exec bash -l"))
	if !strings.Contains(out, "FALLBACK_OK") {
		t.Errorf("fallback did not launch the agent: %q", out)
	}
	if !strings.Contains(out, "tmux is not installed") {
		t.Errorf("fallback warning missing: %q", out)
	}
}
