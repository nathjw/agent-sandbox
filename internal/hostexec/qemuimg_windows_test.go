package hostexec

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestQEMUImgDiscovery(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	t.Setenv("PATHEXT", ".exe")
	t.Setenv("ProgramFiles", "relative")
	t.Setenv("ProgramW6432", "")
	t.Setenv("ProgramFiles(x86)", "")
	install := func(folder string) string {
		t.Helper()
		if err := os.MkdirAll(folder, 0755); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(folder, "qemu-img.exe")
		if err := os.WriteFile(path, nil, 0755); err != nil {
			t.Fatal(err)
		}
		return path
	}
	install(filepath.Join(root, "relative", "qemu"))
	install(filepath.Join(root, "qemu"))
	if got, err := QEMUImg(); got != "" || err == nil || !strings.Contains(err.Error(), "PATH") {
		t.Fatalf("missing installation should ignore relative paths and explain setup, got %q, %v", got, err)
	}
	programs := filepath.Join(root, "Program Files")
	exe := install(filepath.Join(programs, "qemu"))
	for _, key := range []string{"ProgramFiles", "ProgramW6432", "ProgramFiles(x86)"} {
		t.Setenv(key, programs)
		if got, err := QEMUImg(); err != nil || got != exe {
			t.Fatalf("%s: got %q, %v, want %q", key, got, err, exe)
		}
		t.Setenv(key, "")
	}
	t.Setenv("ProgramFiles", programs)
	custom := install(bin)
	if got, err := QEMUImg(); err != nil || got != custom {
		t.Fatalf("PATH should win, got %q, %v, want %q", got, err, custom)
	}
}
