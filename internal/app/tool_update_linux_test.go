package app

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"asb/internal/software"
)

func TestToolUpdateTransaction(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("guest transaction fixtures require python3")
	}
	cmd := exec.Command(python, "-I", "-B", "tool_update_test.py")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
}

func TestFreshInstallOwnership(t *testing.T) {
	home := t.TempDir()
	cmd := exec.Command("bash", "-c", recordFreshInstall(`mkdir -p "$HOME/.local/bin"
ln -s /bin/true "$HOME/.local/bin/codex"`, &software.Spec{Executable: "codex"}))
	cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	path := filepath.Join(home, ".local/share/asb-tools/codex/original")
	raw, err := os.ReadFile(path)
	_, digest, found := strings.Cut(strings.TrimSpace(string(raw)), ":")
	if err != nil || !found || len(digest) != 64 {
		t.Fatal(string(raw), err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	cmd = exec.Command("bash", "-c", recordFreshInstall("true", &software.Spec{Executable: "codex"}))
	cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("claimed pre-existing tool")
	}
}
