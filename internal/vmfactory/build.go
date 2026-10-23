package vmfactory

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"asb/internal/state"
	"asb/internal/virt"
)

// Image spec table: two templates.
var imageTemplates = map[string]string{
	state.ImageKeySandbox: "sandbox-template.user-data.yaml.template",
	state.ImageKeyGateway: "gateway-template.user-data.yaml.template",
}

// imageBaseNames maps image key → VM base name.
var imageBaseNames = map[string]string{
	state.ImageKeySandbox: TemplateSandboxBaseName,
	state.ImageKeyGateway: TemplateGatewayBaseName,
}

// imageSizing maps image key → template sizing.
func imageSizing(key string) (sizeBytes, memoryBytes, cpus int64) {
	if key == state.ImageKeySandbox {
		return TemplateSandboxDiskBytes, TemplateMemoryBytes, TemplateCPUs
	}
	return TemplateGatewayDiskBytes, TemplateMemoryBytes, TemplateCPUs
}

// BuildOptions control one vm build.
type BuildOptions struct {
	Force  bool
	Images []string // keys; nil = both
	// Nested bakes the nested-sandbox toolchain into the sandbox template:
	// the KVM/libvirt userspace + group membership a sandbox needs to run
	// `asb` itself. Off by default — the packages are ~1 GB of disk and
	// useless on a sandbox that only hosts agents. A template built with
	// Nested=false cannot be used as a nested host, so the flag is part of
	// the template's identity (it changes the content hash).
	Nested bool
}

// Build runs the template build sequence per selected image.
// Persisted entries for unselected keys are preserved (selective rebuild).
// The base image is ensured FIRST (first run downloads + converts; later
// runs no-op when the VHDX exists).
func (b *Builder) Build(ctx context.Context, opts BuildOptions) (map[string]string, error) {
	if b.SSHKey == nil {
		return nil, fmt.Errorf("builder SSHKey (guest deps) not wired")
	}
	if _, err := b.EnsureBaseImage(ctx); err != nil {
		return nil, fmt.Errorf("base image: %w", err)
	}
	keys := opts.Images
	if len(keys) == 0 {
		keys = []string{state.ImageKeySandbox, state.ImageKeyGateway}
	}
	bi, err := LoadBuildInfo(b.StateRoot)
	if err != nil {
		return nil, err
	}
	// recovery sweep FIRST: a previous build killed mid-flight
	// (CLI killed, power loss) left a half-built VM + VHDX + seed ISO that no
	// pointer references — the fresh-suffix naming means this build would
	// never look at it again. One sweep before building removes those; it is
	// fail-safe (skips everything when the clone-parent scan cannot run) and
	// free when there is nothing to remove. Sandbox-referenced parents are
	// never touched, so running sandboxes are unaffected. The on-disk
	// build-info IS the correct view here (no in-flight mutations yet).
	if err := b.SweepTemplates(ctx, bi); err != nil {
		// never block a build on cleanup (best-effort); the post-build sweep
		// below retries with the fresh build-info in place.
		_ = err
	}
	hashes := map[string]string{}
	for _, key := range keys {
		tplFile, ok := imageTemplates[key]
		if !ok {
			return nil, fmt.Errorf("unknown image key %q (valid: sandbox, gateway)", key)
		}
		// Nested toolchain: the sandbox template carries a {{ASB_NESTED_PKGS}}
		// token where the KVM/libvirt package block belongs. A nested build
		// expands it; a normal build drops it to nothing. Resolution happens
		// BEFORE the content hash, so --nested is part of the template's
		// identity: flipping the flag changes the hash and forces the rebuild
		// the different guest contents require.
		// ONE source of truth: opts.Nested OR b.Nested. b.Nested is what
		// TemplateHashes() (the build-if-changed gate) reads, so a caller that
		// set the field but passed empty options would otherwise hash the nested
		// body and build the lean one — the template then lacks the toolchain
		// while the gate believes it is current. Accepting either makes that
		// mismatch impossible.
		nested := (opts.Nested || b.Nested) && key == state.ImageKeySandbox
		// Build-host egress proxy: "" on a host with direct egress (renders
		// nothing); set when this host itself egresses through a proxy (a nested
		// build), so the TEMPLATE VM's cloud-init can reach apt/npm at all.
		rendered, hash, err := ExpandTemplateFull(b.ArtifactsFS, key, tplFile, b.HostPubkey, b.ProviderID(), nested, b.BuildProxy, b.BuildProxyCA)
		if err != nil {
			return nil, err
		}
		hashes[key] = hash
		// up to date = hash matches AND the pointed-at VHDX actually exists
		// (self-heal: a build-info entry referencing a deleted file — sweep
		// bug, manual cleanup, interrupted save — must REBUILD, not skip;
		// otherwise every clone fails on Get-VHD of a missing parent).
		if existing := bi.Get(key); existing != nil && existing.ContentHash == hash && !opts.Force && b.templateVhdxExists(existing.TemplateVmName) {
			continue // up to date
		}
		if err := b.buildOne(ctx, key, rendered, hash, bi); err != nil {
			return nil, err
		}
	}
	if err := state.NewBuildInfoStore(b.StateRoot).Save(bi); err != nil {
		return nil, err
	}
	// ONE post-build sweep, run AFTER Save: the sweep's "current" set must be
	// the FINAL build-info — Save happens once, here — because the sweep
	// keeps exactly the templates the current build-info points at. Sweeping
	// per buildOne would consult the STALE on-disk build-info, so the
	// just-built templates were not "current" in that view and the sweep
	// would delete them as orphans (build-info pointing at template names
	// whose VM+VHDX the mid-build sweep had already removed; the next
	// `asb new` then failed at clone with Get-VHD "not an existing virtual
	// hard disk file").
	_ = b.SweepTemplates(ctx, bi)
	return hashes, nil
}

// templateVhdxExists reports whether the template VHDX a build-info entry
// points at is actually on disk (self-heal: a pointer to a
// missing file must trigger a rebuild, never a skip).
func (b *Builder) templateVhdxExists(liveName string) bool {
	if liveName == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(TemplateDir(b.DiskRoot), liveName+".vhdx"))
	return err == nil
}

// buildOne builds ONE template (render → … → stop + build-info).
func (b *Builder) buildOne(ctx context.Context, key, rendered, hash string, bi *state.BuildInfo) error {
	liveName := imageBaseNames[key] + "-" + NewSuffix()
	tplDir := TemplateDir(b.DiskRoot)
	vhdxPath := filepath.Join(tplDir, liveName+".vhdx")
	isoPath := filepath.Join(tplDir, liveName+"-seed.iso")
	sizeBytes, memoryBytes, cpus := imageSizing(key)

	// render
	if err := WriteSeedISO(isoPath, liveName, rendered); err != nil {
		return fmt.Errorf("write seed ISO: %w", err)
	}
	// disk + machine + boot (one provider invocation; the backend owns VHDX
	// creation — build-template.ps1 under the Hyper-V backend)
	spec := virt.VMSpec{
		Name:           liveName,
		DiskPath:       vhdxPath,
		SourceDisk:     b.BaseVhdxPath,
		SourceDiskSize: sizeBytes,
		SeedISO:        isoPath,
		MemoryBytes:    memoryBytes,
		CPUs:           cpus,
	}
	if err := b.Hyperv.CreateVM(ctx, spec); err != nil {
		return fmt.Errorf("build-template %s: %w", key, err)
	}
	// ssh-wait (InsecureIgnoreHostKey scoped to this connection;
	// NOT gated on Get-VMNetworkAdapter.IPAddresses — generic image has no KVP yet)
	if err := b.SSHKey.WaitSSH(ctx, liveName, 300*time.Second); err != nil {
		return b.failTemplate(key, liveName, fmt.Errorf("ssh wait: %w", err))
	}
	// cloud-init wait
	clean, degraded, diag, err := b.SSHKey.WaitCloudInit(ctx, liveName, 1800*time.Second)
	if err != nil {
		return b.failTemplate(key, liveName, fmt.Errorf("cloud-init: %w\n%s", err, diag))
	}
	if degraded {
		_ = diag // warn at console layer; continue on degraded cloud-init
	}
	_ = clean
	// host-IP gate: KVP-reported Default-Switch IPv4, bounded 60 s
	if err := b.waitVMIP(ctx, liveName, 60*time.Second); err != nil {
		return b.failTemplate(key, liveName, err)
	}
	// finalize: the guest-agent assertion is provider-specific —
	// the builder owns the provider and passes its package ("" = skip)
	if err := b.SSHKey.FinalizeTemplate(ctx, liveName, b.GuestAgentPackage()); err != nil {
		return b.failTemplate(key, liveName, fmt.Errorf("finalize: %w", err))
	}
	// stop (graceful; template VMs always left Stopped)
	if err := b.Hyperv.StopVM(ctx, liveName); err != nil {
		return b.failTemplate(key, liveName, fmt.Errorf("stop: %w", err))
	}
	// build-info: fresh suffixed name. The PREVIOUS template is NOT deleted
	// here — SweepTemplates is the single cleanup authority and Build runs it
	// ONCE after Save (see Build: a mid-build sweep consults stale on-disk
	// build-info and deletes the just-built templates). bi.Set only mutates
	// the caller's in-memory record; the pointer reaches disk with Save.
	bi.Set(key, &state.TemplateBuildInfo{
		TemplateVmName: liveName,
		ContentHash:    hash,
		BuiltAt:        time.Now().UTC(),
		AsbVersion:     b.Version,
	})
	return nil
}

// failTemplate raises TemplateBuildFailed after best-effort cleanup:
// Stop-VM -TurnOff + delete VHDX + VM — provider DestroyVM, errors ignored).
func (b *Builder) failTemplate(key, liveName string, cause error) error {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	_ = b.Hyperv.DestroyVM(ctx, liveName)
	_ = RemoveFile(TemplateDir(b.DiskRoot), liveName+".vhdx")
	return &TemplateBuildFailed{Role: key, LiveName: liveName, Cause: cause}
}

// TemplateBuildFailed is the typed per-VM build error.
type TemplateBuildFailed struct {
	Role     string
	LiveName string
	Cause    error
}

func (e *TemplateBuildFailed) Error() string {
	return fmt.Sprintf("template build failed for %s (%s): %v", e.Role, e.LiveName, e.Cause)
}

func (e *TemplateBuildFailed) Unwrap() error { return e.Cause }

// deleteTemplateVM removes a template VM + VHDX by its SUFFIXED name
// (provider DestroyVM + the file remove).
func (b *Builder) deleteTemplateVM(ctx context.Context, liveName string) error {
	if err := b.Hyperv.DestroyVM(ctx, liveName); err != nil {
		return err
	}
	return RemoveFile(TemplateDir(b.DiskRoot), liveName+".vhdx")
}

// waitVMIP polls the provider's management-IP source for an IPv4 (the
// KVP-reported Default-Switch IPv4 on Hyper-V, the lease file on libvirt).
func (b *Builder) waitVMIP(ctx context.Context, liveName string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		ip, err := b.Hyperv.GetVMIP(ctx, liveName)
		if err == nil && ip != "" {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("template %s reported no management IPv4 within %s (the guest agent or the management network is unhealthy)", liveName, timeout)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

// RemoveFile removes dir/name if present (best-effort helper).
func RemoveFile(dir, name string) error {
	return remove(filepath.Join(dir, name))
}

func remove(p string) error {
	err := os.Remove(p)
	if err != nil && os.IsNotExist(err) {
		return nil
	}
	return err
}

// TemplateHashes returns the current content hashes for both image keys
// (computed at call time from the embedded templates + wired pubkey).
func (b *Builder) TemplateHashes() map[string]string {
	out := map[string]string{}
	for key, file := range map[string]string{
		state.ImageKeySandbox: "sandbox-template.user-data.yaml.template",
		state.ImageKeyGateway: "gateway-template.user-data.yaml.template",
	} {
		nested := b.Nested && key == state.ImageKeySandbox
		_, hash, err := ExpandTemplateFull(b.ArtifactsFS, key, file, b.HostPubkey, b.ProviderID(), nested, b.BuildProxy, b.BuildProxyCA)
		if err != nil {
			continue
		}
		out[key] = hash
	}
	return out
}

// TemplateVhdx resolves the live template VHDX path for one image key
// (build-info templateVmName; empty when unbuilt).
func (b *Builder) TemplateVhdx(key string) string {
	bi, err := LoadBuildInfo(b.StateRoot)
	if err != nil {
		return ""
	}
	p, err := b.TemplatePathFor(bi, key)
	if err != nil {
		return ""
	}
	return p
}

// TemplatePathFor resolves the live template disk path for one image key
// from the given build-info (the clone steps' resolver, disk-root aware:
// build-info may be loaded from the state root while the DISK it names
// lives under DiskRoot).
func (b *Builder) TemplatePathFor(bi *state.BuildInfo, key string) (string, error) {
	info := bi.Get(key)
	if info == nil || info.TemplateVmName == "" {
		return "", fmt.Errorf("no template built for %q — run 'asb build' first", key)
	}
	return filepath.Join(TemplateDir(b.DiskRoot), info.TemplateVmName+".vhdx"), nil
}

// BuildWithGuests is Build with an explicit guest-deps wiring (vm build verb).
func (b *Builder) BuildWithGuests(ctx context.Context, opts BuildOptions, deps GuestDeps) (map[string]string, error) {
	prev := b.SSHKey
	b.SSHKey = deps
	defer func() { b.SSHKey = prev }()
	return b.Build(ctx, opts)
}
