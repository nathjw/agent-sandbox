// Verb-layer tests for the F-23 delete guard and the §15 resize contract
// (2026-10-10: disks grow-only; cpus/memory free).
package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"asb/internal/cli"
)

// F-23: DeleteSandbox with an EMPTY id must refuse BEFORE any filesystem
// action — SandboxDir("")/CADir("")/secrets<"" collapse to the shared state
// root trees, and --forget --force would RemoveAll every sandbox's state +
// VHDXs, all CAs and every DPAPI secret.
func TestDeleteSandboxEmptyIDGuard(t *testing.T) {
	root := t.TempDir()
	preexisting := []string{
		filepath.Join(root, "sandboxes", "keep", "state.json"),
		filepath.Join(root, "sandboxes", "keep", "sandbox.vhdx"),
		filepath.Join(root, "ca", "keep", "ca.pem"),
		filepath.Join(root, "secrets", "keep", "v.bin"),
		filepath.Join(root, "secrets", "_global", "v.bin"),
	}
	for _, p := range preexisting {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	env := &Env{StateRoot: root, Console: cli.NewConsole()}
	err := DeleteSandbox(context.Background(), env, "", DeleteOptions{Force: true, Forget: true})
	if err == nil {
		t.Fatal("empty id accepted — the state root was exposed to RemoveAll")
	}
	if !strings.Contains(err.Error(), "empty sandbox id") {
		t.Errorf("err = %v, want an empty-sandbox-id refusal", err)
	}
	for _, p := range preexisting {
		if _, statErr := os.Stat(p); statErr != nil {
			t.Errorf("pre-existing %s vanished: %v", p, statErr)
		}
	}
}

// §15 resize contract (2026-10-10), matrix-tested on the pure decision:
// DISKS (root + workspace) are grow-only. cpus/memory are deliberately
// ABSENT from resizeGrowOnly's inputs — they may move up OR DOWN (the old
// memory-shrink hard-stop was the bug), and the signature is the proof:
// no caller can re-introduce a cpus/memory gate without changing it.
func TestResizeGrowOnlyMatrix(t *testing.T) {
	gib := int64(1) << 30
	curDisk, curWs := int64(50)*gib, int64(40)*gib
	cases := []struct {
		name         string
		disk, wsDisk int64
		wantErr      string // "" = allowed
	}{
		{"disk shrink refused", 40 * gib, curWs, "disk resize is grow-only"},
		{"workspace-disk shrink refused", curDisk, 20 * gib, "workspace disk resize is grow-only"},
		{"disk grow ok", 80 * gib, curWs, ""},
		{"workspace-disk grow ok", curDisk, 60 * gib, ""},
		{"no change ok", curDisk, curWs, ""},
	}
	for _, tc := range cases {
		err := resizeGrowOnly(curDisk, tc.disk, curWs, tc.wsDisk)
		if tc.wantErr == "" {
			if err != nil {
				t.Errorf("%s: resizeGrowOnly = %v, want allowed", tc.name, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
			t.Errorf("%s: resizeGrowOnly = %v, want %q", tc.name, err, tc.wantErr)
		}
	}
}
