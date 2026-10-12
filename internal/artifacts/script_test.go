package artifacts

import (
	"strings"
	"testing"
	"testing/fstest"
)

// Missing name → loud error (§cli), never silently empty. The contract that
// lived at hyperv.TestLoadScriptMissing before the P0 loader move.
func TestScriptMissingIsLoud(t *testing.T) {
	SetFS(fstest.MapFS{"scripts/guest/present.sh": &fstest.MapFile{Data: []byte("echo hi")}})
	_, err := Script("scripts/guest/no-such-script.sh")
	if err == nil {
		t.Fatal("expected loud error for missing script")
	}
	if !strings.Contains(err.Error(), "not found") {
		t.Errorf("unexpected error: %v", err)
	}
}

// Unwired FS → loud error naming the wiring call (the pre-wire state app
// test binaries run in until NewService sets the FS).
func TestScriptNoFSWired(t *testing.T) {
	SetFS(nil)
	_, err := Script("scripts/hyperv/unwired.ps1")
	if err == nil {
		t.Fatal("expected loud error with no FS wired")
	}
	if !strings.Contains(err.Error(), "no artifact loader wired") {
		t.Errorf("unexpected error: %v", err)
	}
}

// Content round-trips; the per-name cache serves repeats — provably: unwire
// the FS and the cached name must STILL resolve with the same bytes.
func TestScriptContentAndCache(t *testing.T) {
	SetFS(fstest.MapFS{"scripts/guest/cached.sh": &fstest.MapFile{Data: []byte("echo cached")}})
	got, err := Script("scripts/guest/cached.sh")
	if err != nil {
		t.Fatalf("Script: %v", err)
	}
	if got != "echo cached" {
		t.Errorf("Script content = %q, want %q", got, "echo cached")
	}
	SetFS(nil)
	again, err := Script("scripts/guest/cached.sh")
	if err != nil {
		t.Fatalf("cached Script after unwire: %v", err)
	}
	if again != "echo cached" {
		t.Errorf("cached content = %q, want %q", again, "echo cached")
	}
}
