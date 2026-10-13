package agents

import (
	"encoding/json"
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

func TestSeededManifestExact(t *testing.T) {
	// Pins the EXACT content — every seeded agent's manifest must parse as an
	// agent.json and carry the pinned shapes.
	names := SeedAgentNames()
	if len(names) != 3 {
		t.Fatalf("seed set: %v", names)
	}
	for _, n := range names {
		m, ok := SeedAgent(n)
		if !ok {
			t.Fatalf("SeedAgent(%s): not seeded", n)
		}
		var parsed Manifest
		if err := json.Unmarshal([]byte(m), &parsed); err != nil {
			t.Errorf("seed %s: unparseable: %v", n, err)
			continue
		}
		if parsed.Name != n {
			t.Errorf("seed %s: name field = %q", n, parsed.Name)
		}
		if parsed.Run == "" || parsed.Health == "" || parsed.Install == "" {
			t.Errorf("seed %s: missing required shapes: %+v", n, parsed)
		}
	}
	// claude's pinned exact lines
	if !strings.Contains(SeededManifest, `"install": "claude --version >/dev/null 2>&1 || curl -fsSL https://claude.ai/install.sh | bash"`) {
		t.Errorf("install line: %s", SeededManifest)
	}
	if !strings.Contains(SeededManifest, `"run": "claude --settings {agentHome}/settings.json {args}"`) {
		t.Errorf("run line: %s", SeededManifest)
	}
	if !strings.Contains(SeededManifest, `"health": "claude --version"`) {
		t.Errorf("health line: %s", SeededManifest)
	}
	// TUI agents ride npm --prefix ~/.local (user-writable bin on PATH)
	for _, n := range []string{"codex", "opencode"} {
		m, _ := SeedAgent(n)
		if !strings.Contains(m, "npm install -g --prefix ~/.local") {
			t.Errorf("seed %s: install must be user-local npm: %s", n, m)
		}
	}
}
