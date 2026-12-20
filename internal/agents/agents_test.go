package agents

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeAgent(t *testing.T, root, name, manifest string) {
	t.Helper()
	dir := filepath.Join(root, "agents", name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "agent.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
}

const validClaude = `{"name":"claude","install":"noop","run":"claude --settings {agentHome}/settings.json {args}","health":"claude --version"}`

func TestLoadAndValidate(t *testing.T) {
	root := t.TempDir()
	writeAgent(t, root, "claude", validClaude)
	m, dir, err := Load(root, "claude")
	if err != nil {
		t.Fatal(err)
	}
	if m.Name != "claude" || m.Health != "claude --version" {
		t.Errorf("manifest: %+v", m)
	}
	if !strings.HasSuffix(dir, "claude") {
		t.Errorf("dir = %s", dir)
	}
}

func TestLoadPreservesCLIIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, manifest, declared, cli string
	}{
		{"octopus", validClaude, "claude", "claude"},
		{"claude", `{"run":"claude {args}","health":"claude --version"}`, "", "claude"},
		{"claude", `{"name":"opencode","run":"opencode {args}","health":"opencode --version"}`, "opencode", "opencode"},
	} {
		t.Run(tc.name+"-"+tc.declared, func(t *testing.T) {
			root := t.TempDir()
			writeAgent(t, root, tc.name, tc.manifest)
			m, _, err := Load(root, tc.name)
			if err != nil {
				t.Fatal(err)
			}
			if m.Name != tc.name || m.CLIName != tc.declared || !m.UsesCLI(tc.cli) || m.UsesCLI("other") {
				t.Fatalf("agent identity=%q declared CLI=%q expected CLI=%q", m.Name, m.CLIName, tc.cli)
			}
			if tc.name != tc.cli && m.UsesCLI(tc.name) {
				t.Fatal("directory name overrides the declared CLI")
			}
		})
	}
}

func TestValidateFailures(t *testing.T) {
	cases := []struct{ name, manifest, want string }{
		{"no-run", `{"name":"x","health":"h"}`, "run is required"},
		{"no-health", `{"name":"x","run":"r {agentHome} {workspace}"}`, "health is required"},
	}
	root := t.TempDir()
	for _, c := range cases {
		writeAgent(t, root, c.name, c.manifest)
		if _, _, err := Load(root, c.name); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

func TestLoadMissingListsAvailable(t *testing.T) {
	root := t.TempDir()
	writeAgent(t, root, "claude", validClaude)
	_, _, err := Load(root, "codex")
	if err == nil || !strings.Contains(err.Error(), "available: claude") {
		t.Errorf("missing agent error: %v", err)
	}
}

func TestRenderRunTokens(t *testing.T) {
	m := &Manifest{Run: "claude --settings {agentHome}/settings.json {args}"}
	q := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
	// with args (POSIX-quoted)
	got := m.RenderRun("/data/ws/agent-home", "/data/ws", []string{"-c", "it's"}, q)
	want := "claude --settings /data/ws/agent-home/settings.json '-c' 'it'\\''s'"
	if got != want {
		t.Errorf("got %q want %q", got, want)
	}
	// args omitted when empty
	got = m.RenderRun("/h", "/w", nil, q)
	if got != "claude --settings /h/settings.json " && got != strings.TrimRight(got, " ") {
		t.Errorf("empty args: %q", got)
	}
}
