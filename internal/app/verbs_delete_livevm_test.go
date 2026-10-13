//go:build windows

// Live-attached refusal for the workspace-disk deletion (--delete-disk,
// both with and without --forget), against the stub-pwsh seam
// (vmsnapshot_test.go pattern): VMExists's script carries "Get-VM -Name",
// so the stub serves the ASB_TEST_STATE file and the hyperv parser reads
// "yes" as exists. The st.VMS-bearing state forces the teardown block —
// --force swallows its stub-induced errors so the verb reaches the
// delete-disk path.
package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"asb/internal/cli"
	"asb/internal/hyperv"
	"asb/internal/state"
)

func newLiveVMFixture(t *testing.T, exists bool) (*Env, string, string, string) {
	t.Helper()
	reset := hyperv.SetRunnerBinaryForTests(stubBinary(t))
	t.Cleanup(reset)
	t.Setenv("ASB_PROVIDER", "hyperv") // pin the resolution regardless of ambient env
	// VMExists serves whatever the stub prints for "Get-VM -Name" scripts:
	// the ASB_TEST_STATE file carries "yes" (exists) or "no" (gone).
	stateFile := filepath.Join(t.TempDir(), "vmstate")
	body := "no\n"
	if exists {
		body = "yes\n"
	}
	if err := os.WriteFile(stateFile, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ASB_TEST_STATE", stateFile)
	// Keep the teardown block's PruneSSHBlock off the developer's real
	// config: redirect the home dir so SSHConfigPath misses (PruneSSHBlock
	// no-ops on a missing file).
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)

	root, diskRoot := t.TempDir(), t.TempDir()
	id := "live1"
	ws := filepath.Join(diskRoot, "workspaces", id+".vhdx")
	vms := &state.VMS{
		Sandbox:   state.VMRef{Name: "asb-sbx-" + id + "-aaaa"},
		Gateway:   state.VMRef{Name: "asb-gw-" + id + "-aaaa"},
		VSwitch:   "asb-vs-" + id,
		CIDROctet: 2,
	}
	seedDeleteFixture(t, root, diskRoot, id, vms, ws)
	env := &Env{StateRoot: root, DiskRoot: diskRoot, Console: cli.NewConsole()}
	return env, root, diskRoot, ws
}

// The refusal: delete --forget --delete-disk with the sandbox VM still live
// must fail the WHOLE verb with the default-path refusal text and delete
// NOTHING — no disk, no state.json, no CA, no secrets (a refusal that
// already nuked the state would half-forget the sandbox).
func TestDeleteForgetDeleteDiskRefusesLiveVM(t *testing.T) {
	env, root, _, ws := newLiveVMFixture(t, true)
	id := "live1"
	err := DeleteSandbox(context.Background(), env, id, DeleteOptions{Force: true, Forget: true, DeleteDisk: true})
	if err == nil {
		t.Fatal("live-attached delete --forget --delete-disk must refuse")
	}
	if !strings.Contains(err.Error(), "workspace disk is attached to a live VM") {
		t.Errorf("err = %v, want the live-attached refusal", err)
	}
	if _, statErr := os.Stat(ws); statErr != nil {
		t.Errorf("refused delete must not touch the workspace disk: %v", statErr)
	}
	for _, p := range []string{
		filepath.Join(root, "sandboxes", id, "state.json"),
		filepath.Join(root, "ca", id),
		filepath.Join(root, "secrets", id),
	} {
		if _, statErr := os.Stat(p); statErr != nil {
			t.Errorf("refused delete must not forget state (%s): %v", p, statErr)
		}
	}
}

// No false positive: once the VM is gone (post-teardown, the normal case)
// the same forget+delete-disk call proceeds — the recorded disk is removed
// and the state trees are forgotten.
func TestDeleteForgetDeleteDiskProceedsWhenVMGone(t *testing.T) {
	env, root, _, ws := newLiveVMFixture(t, false)
	id := "live1"
	if err := DeleteSandbox(context.Background(), env, id, DeleteOptions{Force: true, Forget: true, DeleteDisk: true}); err != nil {
		t.Fatalf("delete --forget --delete-disk with the VM gone: %v", err)
	}
	if _, statErr := os.Stat(ws); !os.IsNotExist(statErr) {
		t.Errorf("workspace disk must be deleted once the VM is gone: %v", statErr)
	}
	for _, dir := range []string{
		filepath.Join(root, "sandboxes", id),
		filepath.Join(root, "ca", id),
		filepath.Join(root, "secrets", id),
	} {
		if _, statErr := os.Stat(dir); !os.IsNotExist(statErr) {
			t.Errorf("state tree %s must be forgotten: %v", dir, statErr)
		}
	}
}
