package vmfactory

import (
	"os"
	"path/filepath"
	"testing"

	"asb/internal/state"
)

// TestDiskRootSplit pins the T5 disk-root contract (linux-kvm plan §4): with
// DiskRoot set, DISK artefacts (template paths, base image) resolve under
// DiskRoot while build-info (STATE) stays in StateRoot. With DiskRoot "" the
// legacy layout is byte-identical (both roots collapse to StateRoot).
func TestDiskRootSplit(t *testing.T) {
	stateRoot := t.TempDir()
	diskRoot := t.TempDir()
	if stateRoot == diskRoot {
		t.Fatal("distinct roots required for the split assertion")
	}

	// diskRoot() fallback: "" == StateRoot (Hyper-V byte-identical).
	b0 := &Builder{StateRoot: stateRoot}
	if got := b0.diskRoot(); got != stateRoot {
		t.Fatalf("diskRoot() with empty DiskRoot = %q, want StateRoot %q", got, stateRoot)
	}
	// explicit DiskRoot wins.
	b := &Builder{StateRoot: stateRoot, DiskRoot: diskRoot}
	if got := b.diskRoot(); got != diskRoot {
		t.Fatalf("diskRoot() = %q, want the DiskRoot %q", got, diskRoot)
	}

	// build-info is STATE: it lives (and loads) under StateRoot only.
	bi := &state.BuildInfo{}
	bi.Set(state.ImageKeySandbox, &state.TemplateBuildInfo{
		TemplateVmName: "asb-sbx-test-abc123",
	})
	if err := state.NewBuildInfoStore(stateRoot).Save(bi); err != nil {
		t.Fatalf("save build-info: %v", err)
	}
	if _, err := os.Stat(filepath.Join(stateRoot, ".build-info.json")); err != nil {
		t.Fatalf("build-info must live under the state root: %v", err)
	}

	// the template DISK resolves under DiskRoot and is found there; the
	// file must NOT be required under the state root.
	tplPath, err := b.TemplatePathFor(bi, state.ImageKeySandbox)
	if err != nil {
		t.Fatalf("TemplatePathFor: %v", err)
	}
	want := filepath.Join(diskRoot, "sandboxes", ".templates", "asb-sbx-test-abc123.vhdx")
	if tplPath != want {
		t.Fatalf("TemplatePathFor = %q, want %q (under DiskRoot)", tplPath, want)
	}
	if err := os.MkdirAll(filepath.Dir(want), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(want, []byte("qcow2-despite-the-suffix"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := b.TemplateVhdx(state.ImageKeySandbox); got != want {
		t.Fatalf("TemplateVhdx = %q, want %q (DiskRoot + build-info from StateRoot)", got, want)
	}
	if !b.templateVhdxExists("asb-sbx-test-abc123") {
		t.Fatal("templateVhdxExists must probe DiskRoot")
	}
	// the state root carries no template dir in the split layout.
	if _, err := os.Stat(filepath.Join(stateRoot, "sandboxes", ".templates")); !os.IsNotExist(err) {
		t.Fatalf("no template dir must exist under the state root in the split layout (err=%v)", err)
	}

	// base image paths compose under the disk root too.
	vhdx, sha := BaseImagePaths(diskRoot)
	if vhdx != filepath.Join(diskRoot, "base", BaseImageName) || sha != vhdx+".sha256" {
		t.Fatalf("BaseImagePaths(diskRoot) = (%q, %q)", vhdx, sha)
	}
}

// TestTemplateVhdxForLegacyLayout pins the package-level resolver: it still
// composes from the state root it is handed (all pre-split callers).
func TestTemplateVhdxForLegacyLayout(t *testing.T) {
	root := t.TempDir()
	bi := &state.BuildInfo{}
	bi.Set(state.ImageKeyGateway, &state.TemplateBuildInfo{TemplateVmName: "asb-gw-test-def456"})
	p, err := TemplateVhdxFor(root, bi, state.ImageKeyGateway)
	if err != nil {
		t.Fatalf("TemplateVhdxFor: %v", err)
	}
	if want := filepath.Join(root, "sandboxes", ".templates", "asb-gw-test-def456.vhdx"); p != want {
		t.Fatalf("TemplateVhdxFor = %q, want %q", p, want)
	}
	if _, err := TemplateVhdxFor(root, bi, state.ImageKeySandbox); err == nil {
		t.Fatal("expected the no-template error for an unbuilt key")
	}
}
