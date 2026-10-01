package firstrun

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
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
	if strings.TrimSpace(string(ports)) != `{ "hostServices": [], "networkAllow": {} }` {
		t.Errorf("ports.json: %s", ports)
	}
	profile, _ := os.ReadFile(filepath.Join(root, "profiles", "default", "profile.json"))
	if strings.TrimSpace(string(profile)) != `{ "injectGitCredentials": true }` {
		t.Errorf("profile.json: %s", profile)
	}
	agent, _ := os.ReadFile(filepath.Join(root, "agents", "claude", "agent.json"))
	if !strings.Contains(string(agent), `"name": "claude"`) {
		t.Errorf("agent.json: %s", agent)
	}
	// config/ dir materialized (go:embed empty-dir note, §23)
	if st, err := os.Stat(filepath.Join(root, "agents", "claude", "config")); err != nil || !st.IsDir() {
		t.Errorf("config/ dir: %v", err)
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
