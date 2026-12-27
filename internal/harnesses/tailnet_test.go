package harnesses

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTailnetManifest(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "harnesses", "tailnet")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	load := func(s string) (*Manifest, error) {
		if err := os.WriteFile(filepath.Join(dir, "harness.json"), []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
		m, _, err := Load(root, "tailnet")
		return m, err
	}
	const valid = `{"tailnet":{"profile":"restricted","hostname":"mobile-one","ssh":"workstation","port":3011,"hostId":"node-123"}}`
	m, err := load(valid)
	if err != nil {
		t.Fatal(err)
	}
	if m.Tailnet.SandboxID() != "ao-mobile-one" || m.Tailnet.SSH != "workstation" || m.Tailnet.Port != 3011 || m.Bundle == nil {
		t.Fatalf("target %+v", m)
	}
	unit := m.RenderUnit("asb-harness-tailnet.service")
	for _, expected := range []string{"--mode ao --https --hostname mobile-one", "127.0.0.1:13881", "TS_FORCE_NOISE_443=true", "/dev/shm/asb-ao/input.auth"} {
		if !strings.Contains(unit, expected) {
			t.Fatalf("missing %s in %s", expected, unit)
		}
	}
	if strings.Contains(unit, "workstation") || strings.Contains(unit, "node-123") {
		t.Fatal("host-only target embedded in guest")
	}
	for _, bad := range []string{
		`{"tailnet":[{},{}]}`, `{"tailnet":{}}`, `{"serve":"echo override",` + valid[1:],
		strings.Replace(valid, "mobile-one", "node.example", 1), strings.Replace(valid, "mobile-one", "x;touch /tmp/foo", 1),
		strings.Replace(valid, "restricted", "../agent", 1), strings.Replace(valid, "3011", "65536", 1),
		strings.Replace(valid, "workstation", "-oProxyCommand=foo", 1), strings.Replace(valid, "workstation", "user@host", 1),
		strings.Replace(valid, "node-123", "local", 1), strings.Replace(valid, "hostId", "authKey", 1),
	} {
		if _, err := load(bad); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}
