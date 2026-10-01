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

func TestValidateFailures(t *testing.T) {
	cases := []struct{ name, manifest, want string }{
		{"no-run", `{"name":"x","health":"h"}`, "run is required"},
		{"no-health", `{"name":"x","run":"r {agentHome} {workspace}"}`, "health is required"},
		{"no-tokens", `{"name":"x","run":"claude","health":"h"}`, "run shape missing"},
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
	// §23 EXACT content
	if !strings.Contains(SeededManifest, `"install": "claude --version >/dev/null 2>&1 || curl -fsSL https://claude.ai/install.sh | bash"`) {
		t.Errorf("install line: %s", SeededManifest)
	}
	if !strings.Contains(SeededManifest, `"run": "claude --settings {agentHome}/settings.json {args}"`) {
		t.Errorf("run line: %s", SeededManifest)
	}
	if !strings.Contains(SeededManifest, `"health": "claude --version"`) {
		t.Errorf("health line: %s", SeededManifest)
	}
	name, manifest := SeedAgent()
	if name != "claude" || manifest != SeededManifest {
		t.Errorf("seed agent: %s", name)
	}
}
