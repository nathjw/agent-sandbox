package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeAgentDef writes a minimal agent definition with a config seed.
func writeAgentDef(t *testing.T, root, name, cliName string, files map[string]string) {
	t.Helper()
	dir := filepath.Join(root, "agents", name)
	if err := os.MkdirAll(filepath.Join(dir, "config"), 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := `{"name":"` + cliName + `","run":"` + cliName + ` {args}","health":"` + cliName + ` --version"}`
	if err := os.WriteFile(filepath.Join(dir, "agent.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	for rel, body := range files {
		p := filepath.Join(dir, "config", filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestGlobalAgentPlan(t *testing.T) {
	root := t.TempDir()
	writeAgentDef(t, root, "octopus", "claude", map[string]string{
		"settings.json":  `{"model":"opus"}`,
		"CLAUDE.md":      "rules",
		"status-line.py": "print()",
	})
	writeAgentDef(t, root, "opencode", "opencode", map[string]string{
		"opencode.json": `{"model":"litellm/glm"}`,
		"cli.json":      `{"theme":"carbonfox"}`,
		"plugins/a.tsx": "export {}",
	})
	targets, hash, err := globalAgentPlan(root, map[string]string{
		"opencode": "opencode",
		"claude":   "octopus",
	})
	if err != nil {
		t.Fatal(err)
	}
	if hash == "" {
		t.Fatal("empty hash")
	}
	if len(targets) != 2 {
		t.Fatalf("targets = %+v", targets)
	}
	// sorted by CLI: claude first, opencode second
	if targets[0].CLI != "claude" || targets[0].Agent != "octopus" || targets[0].Dest != "/home/agent/.claude" {
		t.Errorf("target[0] = %+v", targets[0])
	}
	if targets[1].CLI != "opencode" || targets[1].Agent != "opencode" || targets[1].Dest != "/home/agent/.config/opencode" {
		t.Errorf("target[1] = %+v", targets[1])
	}
	if len(targets[0].Files) != 3 || targets[0].Files["settings.json"] == nil {
		t.Errorf("claude files = %v", targets[0].Files)
	}
	if len(targets[1].Files) != 3 || targets[1].Files["plugins/a.tsx"] == nil {
		t.Errorf("opencode files = %v", targets[1].Files)
	}
}

func TestGlobalAgentPlanErrors(t *testing.T) {
	root := t.TempDir()
	writeAgentDef(t, root, "octopus", "claude", map[string]string{"settings.json": "{}"})
	writeAgentDef(t, root, "opencode", "opencode", map[string]string{"opencode.json": "{}"})
	cases := []struct {
		name    string
		mapping map[string]string
		want    string
	}{
		{"unknown-cli", map[string]string{"foo": "octopus"}, "unsupported CLI harness"},
		{"unknown-agent", map[string]string{"claude": "nope"}, "not found"},
		{"cli-mismatch", map[string]string{"claude": "opencode"}, "agent.json name is"},
	}
	for _, tc := range cases {
		if _, _, err := globalAgentPlan(root, tc.mapping); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want error containing %q", tc.name, err, tc.want)
		}
	}
	targets, hash, err := globalAgentPlan(root, nil)
	if err != nil || targets != nil || hash != "" {
		t.Errorf("empty mapping = (%v, %q, %v), want (nil, empty, nil)", targets, hash, err)
	}
}

func TestGlobalAgentPlanHashChanges(t *testing.T) {
	root := t.TempDir()
	writeAgentDef(t, root, "octopus", "claude", map[string]string{"settings.json": "v1"})
	_, h1, err := globalAgentPlan(root, map[string]string{"claude": "octopus"})
	if err != nil {
		t.Fatal(err)
	}
	// mapping change
	_, h2, err := globalAgentPlan(root, map[string]string{"claude": "octopus"})
	if err != nil || h2 != h1 {
		t.Errorf("same mapping/config hash drifted: %q vs %q (%v)", h2, h1, err)
	}
	// agent config change
	if err := os.WriteFile(filepath.Join(root, "agents", "octopus", "config", "settings.json"), []byte("v2"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, h3, err := globalAgentPlan(root, map[string]string{"claude": "octopus"})
	if err != nil {
		t.Fatal(err)
	}
	if h3 == h1 {
		t.Error("agent config change did not change the gate hash")
	}
}
