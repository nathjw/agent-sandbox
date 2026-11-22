package app

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestGlobalAgentHomeAcrossFilesystems(t *testing.T) {
	home := filepath.Join(t.TempDir(), "home")
	if err := os.MkdirAll(home, 0700); err != nil {
		t.Fatal(err)
	}
	persistent, err := os.MkdirTemp("/dev/shm", "asb-home-test-")
	if err != nil {
		t.Skipf("second filesystem unavailable: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(persistent) })
	a, _ := os.Stat(home)
	b, _ := os.Stat(persistent)
	if a.Sys().(*syscall.Stat_t).Dev == b.Sys().(*syscall.Stat_t).Dev {
		t.Skip("temp and /dev/shm share a filesystem")
	}
	if err := os.WriteFile(filepath.Join(home, "session.jsonl"), []byte("keep session"), 0600); err != nil {
		t.Fatal(err)
	}
	out, err := runHomeBinding(t, home, persistent)
	if err != nil {
		t.Fatalf("cross-filesystem migration: %v: %s", err, out)
	}
	if data, err := os.ReadFile(filepath.Join(home, "session.jsonl")); err != nil || string(data) != "keep session" {
		t.Fatalf("session not retained: %v", err)
	}
	backups, _ := filepath.Glob(filepath.Join(persistent, ".asb-home-backups", "home-*", "session.jsonl"))
	if len(backups) != 1 {
		t.Fatalf("persistent backup count = %d", len(backups))
	}
	if data, _ := os.ReadFile(backups[0]); string(data) != "keep session" {
		t.Fatal("backup lost session")
	}
}
