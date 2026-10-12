package vmfactory

import (
	"context"
	"fmt"
	"io/fs"
	"path/filepath"
	"time"

	"asb/internal/state"
	"asb/internal/virt"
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

// Clone creates ONE VM via the provider's seedless-clone contract
// (create-vm.ps1 under the Hyper-V backend, 10-arg shape, §vm-factory):
// differencing VHDX (size ≥ parent max enforced by the script), Gen-2 VM,
// fixed memory, cpus, Secure Boot Off, cold NICs, Time Sync on, Start-VM +
// bounded wait. Called ONCE per VM — a name collision fails loudly.
func (b *Builder) Clone(ctx context.Context, spec CloneSpec, opts CreateVMOptions) error {
	// NIC order is positional (§vm-factory): [mgmt, private, extras…].
	nics := make([]virt.NICSpec, 0, 2+len(spec.ExtraSwitch))
	nics = append(nics, virt.NICSpec{Network: opts.DefaultSwitch}, virt.NICSpec{Network: spec.PrivateSw})
	for _, sw := range spec.ExtraSwitch {
		nics = append(nics, virt.NICSpec{Network: sw})
	}
	err := b.Hyperv.CreateVM(ctx, virt.VMSpec{
		Name:           spec.VmName,
		DiskPath:       spec.CloneVhdx,
		SourceDisk:     spec.TemplateVhdx,
		SourceDiskSize: spec.SizeBytes,
		MemoryBytes:    spec.MemoryBytes,
		CPUs:           spec.CPUs,
		NICs:           nics,
	})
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

// TemplateVhdxFor resolves the live template VHDX path from build-info
// (§host-layout: clone steps read templateVmName from this file, never from
// the base constant).
func TemplateVhdxFor(stateRoot string, bi *state.BuildInfo, key string) (string, error) {
	info := bi.Get(key)
	if info == nil || info.TemplateVmName == "" {
		return "", fmt.Errorf("no template built for %q — run 'asb build' first", key)
	}
	return filepath.Join(TemplateDir(stateRoot), info.TemplateVmName+".vhdx"), nil
}

// DeleteCloneVhdx removes a clone VHDX with the template-parent guard
// (§vm-factory): thin wrapper over the provider's DeleteCloneDisk — the
// guard body lives in the backend (the throw texts are part of the §15
// contract and move with it).
func (b *Builder) DeleteCloneVhdx(ctx context.Context, cloneVhdx string) error {
	return b.Hyperv.DeleteCloneDisk(ctx, cloneVhdx, TemplateDir(b.diskRoot()))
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
