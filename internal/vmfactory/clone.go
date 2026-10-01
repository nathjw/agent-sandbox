package vmfactory

import (
	"context"
	"fmt"
	"io/fs"
	"path/filepath"
	"time"

	"asb/internal/hyperv"
	"asb/internal/state"
)

// CloneSpec is one clone (sandbox or gateway) for create step `clone`.
type CloneSpec struct {
	VmName       string
	TemplateVhdx string // parent (from build-info templateVmName → .templates/<name>.vhdx)
	CloneVhdx    string
	SizeBytes    int64
	MemoryBytes  int64
	CPUs         int64
	PrivateSw    string
	ExtraSwitch  []string // gateway: ["asb-egress"]
}

// CreateVMOptions passes the Default-Switch name + workspace disk attach for
// the sandbox.
type CreateVMOptions struct {
	DefaultSwitch     string
	WorkspaceDiskPath string // sandbox only; "" = none
	WorkspaceDiskSize int64
}

// Clone creates ONE VM via create-vm.ps1 (10-arg contract, §vm-factory):
// differencing VHDX (size ≥ parent max enforced by the script), Gen-2 VM,
// fixed memory, cpus, Secure Boot Off, cold NICs, Time Sync on, Start-VM +
// bounded wait. Called ONCE per VM — a name collision fails loudly.
func (b *Builder) Clone(ctx context.Context, spec CloneSpec, opts CreateVMOptions) error {
	script, err := hyperv.LoadScript("scripts/hyperv/create-vm.ps1")
	if err != nil {
		return err
	}
	extras := ""
	if len(spec.ExtraSwitch) > 0 {
		extras = joinCSV(spec.ExtraSwitch)
	}
	_, err = b.Hyperv.Runner().Run(ctx, script,
		spec.VmName,
		"true",
		spec.TemplateVhdx,
		spec.CloneVhdx,
		fmt.Sprintf("%d", spec.SizeBytes),
		fmt.Sprintf("%d", spec.MemoryBytes),
		fmt.Sprintf("%d", spec.CPUs),
		opts.DefaultSwitch,
		spec.PrivateSw,
		extras,
	)
	if err != nil {
		return fmt.Errorf("clone %s: %w", spec.VmName, err)
	}
	// sandbox only: workspace VHDX ensure + SCSI attach (idempotent)
	if opts.WorkspaceDiskPath != "" {
		if err := b.Hyperv.EnsureWorkspaceDisk(ctx, spec.VmName, opts.WorkspaceDiskPath, opts.WorkspaceDiskSize); err != nil {
			return fmt.Errorf("workspace disk attach %s: %w", spec.VmName, err)
		}
	}
	return nil
}

func joinCSV(items []string) string {
	out := ""
	for i, s := range items {
		if i > 0 {
			out += ","
		}
		out += s
	}
	return out
}

// TemplateVhdxFor resolves the live template VHDX path from build-info
// (§host-layout: clone steps read templateVmName from this file, never from
// the base constant).
func TemplateVhdxFor(stateRoot string, bi *state.BuildInfo, key string) (string, error) {
	info := bi.Get(key)
	if info == nil || info.TemplateVmName == "" {
		return "", fmt.Errorf("no template built for %q — run 'asb vm build' first", key)
	}
	return filepath.Join(TemplateDir(stateRoot), info.TemplateVmName+".vhdx"), nil
}

// DeleteCloneVhdx removes a clone VHDX with the template-parent guard
// (§vm-factory): Get-VHD <clone>.ParentPath must reference a LIVE template
// VHDX before Remove-Item (guards against deleting a template/base/workspace
// disk).
func (b *Builder) DeleteCloneVhdx(ctx context.Context, cloneVhdx string) error {
	script := fmt.Sprintf(`
$vhd = Get-VHD -Path %s -ErrorAction SilentlyContinue
if (-not $vhd) { return }
$parent = $vhd.ParentPath
if (-not $parent) { throw "Refusing to delete %s: not a differencing disk (no parent)." }
$templates = Get-ChildItem -LiteralPath %s -Filter *.vhdx -ErrorAction SilentlyContinue | ForEach-Object { $_.FullName }
if (-not ($templates -contains $parent)) { throw "Refusing to delete %s: parent '$parent' is not a template VHDX." }
Remove-Item -LiteralPath %s -Force
`, psQuote(cloneVhdx), psQuote(cloneVhdx), psQuote(TemplateDir(b.StateRoot)), psQuote(cloneVhdx), psQuote(cloneVhdx))
	_, err := b.Hyperv.Runner().Run(ctx, script)
	return err
}

// BaseImagePaths are the base image locations (§constants configuration).
func BaseImagePaths(stateRoot string) (vhdx, shaFile string) {
	vhdx = filepath.Join(stateRoot, "base", BaseImageName)
	return vhdx, vhdx + ".sha256"
}

// BaseImagePresent reports whether the converted base image exists.
func BaseImagePresent(stateRoot string) bool {
	vhdx, _ := BaseImagePaths(stateRoot)
	return fileExists(vhdx)
}

// ArtifactNames exposes the embedded tree root (used by higher layers).
func ArtifactNames(root fs.FS) ([]string, error) {
	entries, err := fs.ReadDir(root, ".")
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out, nil
}

// CloneDeadlines (§constants timeouts): clone (New-VHD + New-VM) 300 s.
const CloneTimeout = 300 * time.Second
