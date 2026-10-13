// Verb-layer tests for the delete guard, the delete --forget x --delete-disk
// matrix, and the resize contract (disks grow-only; cpus/memory free).
package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"asb/internal/cli"
	"asb/internal/state"
)

// DeleteSandbox with an EMPTY id must refuse BEFORE any filesystem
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

// seedDeleteFixture creates the state.json (with VMS optional and the
// workspace-disk record at wsPath) plus CA + sandbox-secrets files, and
// returns nothing — the caller holds every path it needs. The two-root
// layout (DiskRoot != StateRoot) mirrors the linux pool; on the windows
// layout the roots coincide and the assertions hold unchanged.
func seedDeleteFixture(t *testing.T, root, diskRoot, id string, vms *state.VMS, wsPath string) {
	t.Helper()
	st := &state.State{
		SchemaVersion: state.SchemaVersion,
		ID:            id,
		Status:        state.StatusReady,
		CreatedAt:     time.Now().UTC(),
		UpdatedAt:     time.Now().UTC(),
		VMS:           vms,
		Config: state.Config{
			ProfileName:     "default",
			Sizing:          state.Sizing{CPUs: 4, MemoryBytes: 8 << 30, DiskBytes: 50 << 30, WorkspaceDiskBytes: 50 << 30},
			ConsolePassword: "pw",
		},
		WorkspaceDisk: &state.WorkspaceDisk{Path: wsPath, SizeBytes: 50 << 30},
	}
	if err := state.NewStore(filepath.Join(root, "sandboxes", id)).Save(st); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{wsPath, filepath.Join(root, "ca", id, "ca.pem"), filepath.Join(root, "secrets", id, "v.bin")} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// --forget --delete-disk with state present: the RECORDED workspace-disk
// path is removed (authoritative, as on the default path) and the state
// trees are forgotten. A decoy file at the DERIVED location must survive —
// with state present the record, not the name derivation, decides.
func TestDeleteForgetHonorsDeleteDiskStatePresent(t *testing.T) {
	root, diskRoot := t.TempDir(), t.TempDir()
	id := "dsk1"
	ws := filepath.Join(diskRoot, "workspaces", "migrated.vhdx") // recorded != derived
	decoy := filepath.Join(diskRoot, "workspaces", id+".vhdx")   // the derived path
	seedDeleteFixture(t, root, diskRoot, id, nil, ws)
	if err := os.MkdirAll(filepath.Dir(decoy), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(decoy, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := &Env{StateRoot: root, DiskRoot: diskRoot, Console: cli.NewConsole()}
	if err := DeleteSandbox(context.Background(), env, id, DeleteOptions{Forget: true, DeleteDisk: true}); err != nil {
		t.Fatalf("delete --forget --delete-disk: %v", err)
	}
	if _, err := os.Stat(ws); !os.IsNotExist(err) {
		t.Errorf("recorded workspace disk survived --forget --delete-disk: %v", err)
	}
	for _, dir := range []string{
		filepath.Join(root, "sandboxes", id),
		filepath.Join(root, "ca", id),
		filepath.Join(root, "secrets", id),
	} {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Errorf("state tree %s survived --forget: %v", dir, err)
		}
	}
	if _, err := os.Stat(decoy); err != nil {
		t.Errorf("the derived-named decoy must survive while state records the real path: %v", err)
	}
}

// --forget --delete-disk with the state ALREADY GONE (the orphan case): the
// disk is cleaned via the DERIVED path DiskRoot/workspaces/<id>.vhdx — the
// exact location create writes and records — so an explicit --delete-disk
// still reaches a known-location disk without state. A second call on the
// already-cleaned tree stays nil (IsNotExist-tolerant).
func TestDeleteForgetDeleteDiskOrphanDerivedPath(t *testing.T) {
	root, diskRoot := t.TempDir(), t.TempDir()
	id := "orphan1"
	ws := filepath.Join(diskRoot, "workspaces", id+".vhdx")
	if err := os.MkdirAll(filepath.Dir(ws), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ws, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := &Env{StateRoot: root, DiskRoot: diskRoot, Console: cli.NewConsole()}
	if err := DeleteSandbox(context.Background(), env, id, DeleteOptions{Forget: true, DeleteDisk: true}); err != nil {
		t.Fatalf("orphan delete --forget --delete-disk: %v", err)
	}
	if _, err := os.Stat(ws); !os.IsNotExist(err) {
		t.Errorf("orphaned workspace disk survived --forget --delete-disk: %v", err)
	}
	if err := DeleteSandbox(context.Background(), env, id, DeleteOptions{Forget: true, DeleteDisk: true}); err != nil {
		t.Fatalf("repeat orphan delete must stay nil (nothing left to remove): %v", err)
	}
}

// --force orphan cleanup with SPLIT roots (the linux pool layout): clone
// disks discovered under SandboxDiskDir must be handed to the provider
// joined against the DISK root. Joining the STATE root (the old bug) makes
// the cleanup a silent no-op on linux, where DeleteCloneDisk tolerates the
// nonexistent state-side path - a decoy at the state-side path pins it.
type orphanCapture struct {
	failingProvider
	mu    sync.Mutex
	paths []string
}

func (o *orphanCapture) ListVMs(context.Context, string) ([]string, error) { return nil, nil }

func (o *orphanCapture) DeleteCloneDisk(_ context.Context, clonePath, _ string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.paths = append(o.paths, clonePath)
	return nil
}

func TestDeleteForceOrphanClonesUseDiskRoot(t *testing.T) {
	root, diskRoot := t.TempDir(), t.TempDir()
	id := "orphan2"
	clone := filepath.Join(diskRoot, "sandboxes", id, "sandbox.vhdx")
	decoy := filepath.Join(root, "sandboxes", id, "sandbox.vhdx")
	for _, p := range []string{clone, decoy} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	env := &Env{StateRoot: root, DiskRoot: diskRoot, Console: cli.NewConsole(), testProvider: &orphanCapture{}}
	if err := DeleteSandbox(context.Background(), env, id, DeleteOptions{Force: true}); err != nil {
		t.Fatalf("force orphan delete: %v", err)
	}
	fake := env.testProvider.(*orphanCapture)
	if len(fake.paths) != 1 || fake.paths[0] != clone {
		t.Errorf("DeleteCloneDisk got %v, want exactly the disk-root clone %s", fake.paths, clone)
	}
	if _, err := os.Stat(decoy); err != nil {
		t.Errorf("the state-side decoy must never reach the provider: %v", err)
	}
}

// --forget WITHOUT --delete-disk pins the non-flag expectation: the
// workspace disk SURVIVES the forget (only state.json, CA and sandbox
// secrets go).
func TestDeleteForgetPreservesDiskWithoutFlag(t *testing.T) {
	root, diskRoot := t.TempDir(), t.TempDir()
	id := "keep1"
	ws := filepath.Join(diskRoot, "workspaces", id+".vhdx")
	seedDeleteFixture(t, root, diskRoot, id, nil, ws)
	env := &Env{StateRoot: root, DiskRoot: diskRoot, Console: cli.NewConsole()}
	if err := DeleteSandbox(context.Background(), env, id, DeleteOptions{Forget: true}); err != nil {
		t.Fatalf("delete --forget: %v", err)
	}
	if _, err := os.Stat(ws); err != nil {
		t.Errorf("workspace disk must survive --forget without --delete-disk: %v", err)
	}
	for _, dir := range []string{
		filepath.Join(root, "sandboxes", id),
		filepath.Join(root, "ca", id),
		filepath.Join(root, "secrets", id),
	} {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Errorf("state tree %s survived --forget: %v", dir, err)
		}
	}
}

// The resize contract, matrix-tested on the pure decision:
// DISKS (root + workspace) are grow-only. cpus/memory are deliberately
// ABSENT from resizeGrowOnly's inputs — they may move up OR DOWN (a
// memory-shrink hard-stop would be wrong), and the signature is the proof:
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
