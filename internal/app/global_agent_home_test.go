package app

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func runHomeBinding(t *testing.T, home, persistent string) (string, error) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("migration runs in the Linux guest; host planner tests remain platform-independent")
	}
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is unavailable; guest Python migration checks require it")
	}
	cmd := exec.Command(python, "-", home, persistent, "dsh")
	cmd.Stdin = strings.NewReader(globalAgentHomeScript)
	output, err := cmd.CombinedOutput()
	return string(output), err
}

func TestGlobalAgentHomeMigratesWithoutOverwriting(t *testing.T) {
	root := t.TempDir()
	home, persistent := filepath.Join(root, "default 'home"), filepath.Join(root, "persistent")
	for _, dir := range []string{home, persistent} {
		if err := os.MkdirAll(filepath.Join(dir, "sessions"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	write := func(path, value string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(home, "sessions", "old.jsonl"), "old session")
	write(filepath.Join(home, ".credentials.yaml"), "original credentials")
	write(filepath.Join(persistent, ".credentials.yaml"), "persistent credentials")
	out, err := runHomeBinding(t, home, persistent)
	if err != nil {
		t.Fatalf("migration: %v: %s", err, out)
	}
	if resolved, err := filepath.EvalSymlinks(home); err != nil || resolved != persistent {
		t.Fatalf("home link = %q (%v)", resolved, err)
	}
	if b, err := os.ReadFile(filepath.Join(persistent, "sessions", "old.jsonl")); err != nil || string(b) != "old session" {
		t.Fatalf("session lost: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(persistent, ".credentials.yaml")); string(b) != "persistent credentials" {
		t.Fatal("existing credentials overwritten")
	}
	backups, _ := filepath.Glob(filepath.Join(persistent, ".asb-home-backups", "home-*"))
	if len(backups) != 1 {
		t.Fatalf("backup count = %d", len(backups))
	}
	if b, _ := os.ReadFile(filepath.Join(backups[0], ".credentials.yaml")); string(b) != "original credentials" {
		t.Fatal("original credentials lost")
	}
	if out, err = runHomeBinding(t, home, persistent); err != nil {
		t.Fatalf("idempotent retry: %v: %s", err, out)
	}
	again, _ := filepath.Glob(filepath.Join(persistent, ".asb-home-backups", "home-*"))
	if len(again) != 1 {
		t.Fatal("no-op refresh creates another backup")
	}
}

func TestGlobalAgentHomeCreatesAndRepairsLink(t *testing.T) {
	root := t.TempDir()
	home, persistent := filepath.Join(root, "home"), filepath.Join(root, "data")
	out, err := runHomeBinding(t, home, persistent)
	if err != nil || !strings.Contains(out, `"created": true`) {
		t.Fatalf("new home: %v: %s", err, out)
	}
	if err := os.Remove(home); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(persistent, "custom"), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	out, err = runHomeBinding(t, home, persistent)
	if err != nil || !strings.Contains(out, `"created": false`) {
		t.Fatalf("repair: %v: %s", err, out)
	}
	if b, _ := os.ReadFile(filepath.Join(home, "custom")); string(b) != "keep" {
		t.Fatal("custom data lost on link repair")
	}
}

func TestGlobalAgentHomeRefusesForeignLinkAndNestedHomes(t *testing.T) {
	root := t.TempDir()
	home, persistent, other := filepath.Join(root, "home"), filepath.Join(root, "data"), filepath.Join(root, "other")
	if err := os.MkdirAll(other, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, home); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if out, err := runHomeBinding(t, home, persistent); err == nil || !strings.Contains(out, "points elsewhere") {
		t.Fatalf("foreign link: %v: %s", err, out)
	}
	if resolved, _ := filepath.EvalSymlinks(home); resolved != other {
		t.Fatal("foreign link replaced")
	}
	if out, err := runHomeBinding(t, persistent, filepath.Join(persistent, "nested")); err == nil || !strings.Contains(out, "non-nested") {
		t.Fatalf("nested homes: %v: %s", err, out)
	}
}

func TestGlobalAgentHomeRefusesActiveDSH(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("guest process check uses Linux /proc")
	}
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 unavailable")
	}
	root := t.TempDir()
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(home, 0700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(python, "-c", "import time; time.sleep(30)")
	cmd.Args[0] = "dsh"
	cmd.Env = append(os.Environ(), "DSH_HOME="+home)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	if out, err := runHomeBinding(t, home, filepath.Join(root, "data")); err == nil || !strings.Contains(out, "stop dsh processes") {
		t.Fatalf("active home: %v: %s", err, out)
	}
	if info, err := os.Lstat(home); err != nil || !info.IsDir() {
		t.Fatal("active home changed")
	}
}

func TestGlobalAgentPlanHarnessSource(t *testing.T) {
	root := t.TempDir()
	writeAgentDef(t, root, "dsh", "dsh", nil)
	agent := filepath.Join(root, "agents", "dsh", "agent.json")
	if err := os.WriteFile(agent, []byte(`{"name":"dsh","run":"dsh {args}","health":"dsh --version","globalConfigHarness":"dsh"}`), 0600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "harnesses", "dsh")
	if err := os.MkdirAll(filepath.Join(dir, "config"), 0700); err != nil {
		t.Fatal(err)
	}
	manifest := map[string]any{"name": "dsh", "serve": "dsh", "health": "true", "port": 3080, "home": "/data/.config/harness/dsh", "urlPattern": "url"}
	writeManifest := func() {
		t.Helper()
		raw, _ := json.Marshal(manifest)
		if err := os.WriteFile(filepath.Join(dir, "harness.json"), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeManifest()
	seed := filepath.Join(dir, "config", "cordis.patch.yml")
	if err := os.WriteFile(seed, []byte("shared v1"), 0600); err != nil {
		t.Fatal(err)
	}
	targets, hash, err := globalAgentPlan(root, map[string]string{"dsh": "dsh"})
	if err != nil {
		t.Fatal(err)
	}
	if len(targets) != 1 || targets[0].Dest != "/home/agent/.dsh" || targets[0].PersistentHome != manifest["home"] || string(targets[0].Files["cordis.patch.yml"]) != "shared v1" {
		t.Fatal("harness seed or home not used")
	}
	if err := os.WriteFile(seed, []byte("shared v2"), 0600); err != nil {
		t.Fatal(err)
	}
	_, changed, _ := globalAgentPlan(root, map[string]string{"dsh": "dsh"})
	if changed == hash {
		t.Fatal("harness seed does not invalidate refresh gate")
	}
	manifest["home"] = "/data/.config/harness/dsh-other"
	writeManifest()
	_, moved, _ := globalAgentPlan(root, map[string]string{"dsh": "dsh"})
	if moved == changed {
		t.Fatal("home change does not invalidate gate")
	}
	manifest["home"] = "/data/.config/harness/../other"
	writeManifest()
	if _, _, err := globalAgentPlan(root, map[string]string{"dsh": "dsh"}); err == nil {
		t.Fatal("noncanonical home accepted")
	}
	manifest["home"] = "/data/.config/harness/dsh"
	writeManifest()
	if err := os.WriteFile(filepath.Join(root, "agents", "dsh", "config", "duplicate"), []byte("no"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := globalAgentPlan(root, map[string]string{"dsh": "dsh"}); err == nil || !strings.Contains(err.Error(), "mutually exclusive") {
		t.Fatalf("dual config source: %v", err)
	}
}
