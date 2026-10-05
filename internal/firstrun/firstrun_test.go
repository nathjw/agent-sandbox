package firstrun

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"asb/internal/config"
)

func TestSeedsOnceNeverOverwrites(t *testing.T) {
	root := t.TempDir()
	if err := Ensure(root, nil); err != nil {
		t.Fatal(err)
	}
	ports, err := os.ReadFile(filepath.Join(root, "profiles", "default", "ports.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(ports)) != strings.TrimSpace(SeededPortsJSON()) {
		t.Errorf("ports.json: %s", ports)
	}
	profile, _ := os.ReadFile(filepath.Join(root, "profiles", "default", "profile.json"))
	if strings.TrimSpace(string(profile)) != `{ "injectGitCredentials": true }` {
		t.Errorf("profile.json: %s", profile)
	}
	// every seeded agent dir: agent.json + config/ (§23 seed set)
	for _, name := range []string{"claude", "codex", "opencode"} {
		agent, err := os.ReadFile(filepath.Join(root, "agents", name, "agent.json"))
		if err != nil {
			t.Fatalf("agent %s: %v", name, err)
		}
		if !strings.Contains(string(agent), `"name": "`+name+`"`) {
			t.Errorf("agent %s agent.json: %s", name, agent)
		}
		if st, err := os.Stat(filepath.Join(root, "agents", name, "config")); err != nil || !st.IsDir() {
			t.Errorf("agent %s config/ dir: %v", name, err)
		}
	}
	// user edit is never clobbered
	if err := os.WriteFile(filepath.Join(root, "profiles", "default", "ports.json"),
		[]byte(`{"hostServices":[{"name":"x","port":1}],"networkAllow":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Ensure(root, nil); err != nil {
		t.Fatal(err)
	}
	ports2, _ := os.ReadFile(filepath.Join(root, "profiles", "default", "ports.json"))
	if !strings.Contains(string(ports2), `"port":1`) {
		t.Errorf("user edit clobbered: %s", ports2)
	}
	// eager dirs
	for _, d := range []string{"logs", "agents", "profiles"} {
		if st, err := os.Stat(filepath.Join(root, d)); err != nil || !st.IsDir() {
			t.Errorf("%s missing: %v", d, err)
		}
	}
}

// The seeded ports.json must parse through the real config loader and every
// networkAllow entry must pass the allow-entry grammar (§13).
func TestSeededProfileLoadsAndValidates(t *testing.T) {
	root := t.TempDir()
	if err := Ensure(root, nil); err != nil {
		t.Fatal(err)
	}
	p, err := config.Load(root, "default")
	if err != nil {
		t.Fatalf("seeded profile does not load: %v", err)
	}
	entries, err := config.EffectiveAllowlist(p, "host.agent-sbx.internal")
	if err != nil {
		t.Fatalf("seeded entries fail grammar: %v", err)
	}
	if len(entries) < 40 {
		t.Errorf("seed too small (%d entries)", len(entries))
	}
	// determinism: same groups → byte-identical seed
	if SeededPortsJSON() != SeededPortsJSON() {
		t.Error("seed render not deterministic")
	}
}
