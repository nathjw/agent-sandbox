package vmfactory

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"asb/internal/distro"
	"asb/internal/state"
	"asb/internal/virt"
)

// templateSSHWait bounds each template-build SSH wait. A healthy guest leases
// and answers within ~15-30 s; the recreate retry covers a slow first boot, so
// a long per-attempt window only delays the failure report.
const templateSSHWait = 120 * time.Second

// Image spec table: two templates.
var imageTemplates = map[string]string{
	state.ImageKeySandbox: "sandbox-template.user-data.yaml.template",
	state.ImageKeyGateway: "gateway-template.user-data.yaml.template",
}

// imageSizing maps image key → template sizing. Every sandbox distro uses the
// sandbox baseline, raised to the distro's floor when its base image is larger
// (a differencing template cannot be smaller than its parent); only the gateway
// differs.
func imageSizing(key string) (sizeBytes, memoryBytes, cpus int64) {
	if key == state.ImageKeyGateway {
		return TemplateGatewayDiskBytes, TemplateMemoryBytes, TemplateCPUs
	}
	disk := int64(TemplateSandboxDiskBytes)
	if d, err := DistroForImageKey(key); err == nil && d.MinDiskBytes > disk {
		disk = d.MinDiskBytes
	}
	return disk, TemplateMemoryBytes, TemplateCPUs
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
// The base image is resolved FIRST: the upstream check runs on every build,
// and a newly published image is acquired beside the old ones
// (content-addressed), so existing templates keep parenting the file they were
// built from. A new base is part of the build-if-changed gate, so the
// templates rebuild onto it without --force.
func (b *Builder) Build(ctx context.Context, opts BuildOptions) (map[string]string, error) {
	if (opts.Nested || b.Nested) && b.GuestArch == "arm64" {
		return nil, fmt.Errorf("nested sandboxes require an amd64 guest")
	}
	if b.SSHKey == nil {
		return nil, fmt.Errorf("builder SSHKey (guest deps) not wired")
	}
	keys := opts.Images
	if len(keys) == 0 {
		keys = []string{state.ImageKeySandbox, state.ImageKeyGateway}
	}
	// Resolve each selected key's distro, then ensure ONE base per distro: the
	// gateway and Ubuntu sandbox share the Ubuntu base; a Kali sandbox acquires
	// its own. Bases are acquired before any template work so a failed download
	// never leaves a half-built template behind.
	bases := map[string]BaseImage{} // distro id → base
	for _, key := range keys {
		d, err := DistroForImageKey(key)
		if err != nil {
			return nil, err
		}
		d, err = distro.ImageForArch(d, b.GuestArch)
		if err != nil {
			return nil, err
		}
		if _, done := bases[d.ID]; done {
			continue
		}
		base, _, err := b.EnsureBaseImage(ctx, d)
		if err != nil {
			return nil, fmt.Errorf("%s base image: %w", d.ID, err)
		}
		bases[d.ID] = base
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
		tplFile, ok := templateFileFor(key)
		if !ok {
			return nil, fmt.Errorf("unknown image key %q (valid: %s)", key, strings.Join(KnownImageKeys(), ", "))
		}
		d, err := DistroForImageKey(key)
		if err != nil {
			return nil, err
		}
		base := bases[d.ID]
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
		rendered, hash, err := ExpandTemplateFull(b.ArtifactsFS, key, tplFile, b.HostPubkey, b.ProviderID(), d.ID, nested, b.BuildProxy, b.BuildProxyCA)
		if err != nil {
			return nil, err
		}
		hashes[key] = hash
		var alternate string
		if key == state.ImageKeySandbox {
			_, alternate, err = ExpandTemplateFull(b.ArtifactsFS, key, tplFile, b.HostPubkey, b.ProviderID(), d.ID, !nested, b.BuildProxy, b.BuildProxyCA)
			if err != nil {
				return nil, err
			}
		}
		// up to date = the rendered hash matches, the pointed-at VHDX actually
		// exists (self-heal: a build-info entry referencing a deleted file —
		// sweep bug, manual cleanup, interrupted save — must REBUILD, not
		// skip; otherwise every clone fails on Get-VHD of a missing parent),
		// and the template was built from the base this build resolved.
		existing := bi.Get(key)
		if existing != nil && existing.ContentHash == hash && !opts.Force &&
			b.templateVhdxExists(existing.TemplateVmName) && b.templateBaseMatches(existing, base) {
			// Backfill variant information on a cache hit as well.
			existing.Nested, existing.AlternateContentHash = nested, alternate
			b.statusf("%s template is current (%s)", key, existing.TemplateVmName)
			continue // up to date
		}
		if err := b.buildOne(ctx, key, rendered, hash, base, bi); err != nil {
			return nil, err
		}
		if key == state.ImageKeySandbox {
			recordUbuntuVariant(bi.Get(key), existing, nested, alternate, opts.Force)
		}
	}
	// An offline fallback leaves the last successful upstream observation intact.
	for _, base := range bases {
		if base.upstreamCheckedAt.IsZero() || base.SHA256 == "" {
			continue
		}
		if bi.Remote == nil {
			bi.Remote = map[string]*state.RemoteImageInfo{}
		}
		bi.Remote[base.Distro] = &state.RemoteImageInfo{SHA256: base.SHA256, CheckedAt: base.upstreamCheckedAt}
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
	// Base sweep LAST: once superseded templates are gone, a base no surviving
	// template parents is unreachable and can be removed. The keep set is every
	// base this build resolved (an acquisition that produced no template — a
	// failed build — must not be swept out from under the next attempt).
	keep := make([]string, 0, len(bases))
	for _, base := range bases {
		if base.Path != "" {
			keep = append(keep, base.Path)
		}
	}
	_ = b.SweepBaseImages(ctx, bi, keep...)
	return hashes, nil
}

// recordUbuntuVariant carries the previous build time through a run of
// variant switches. A forced rebuild or a different parent starts a new run.
func recordUbuntuVariant(current, previous *state.TemplateBuildInfo, nested bool, alternate string, force bool) {
	current.Nested, current.AlternateContentHash = nested, alternate
	if force || previous == nil || previous.ContentHash != alternate ||
		!strings.EqualFold(previous.BaseImageHash, current.BaseImageHash) {
		return
	}
	current.EquivalentSince = previous.EquivalentSince
	if current.EquivalentSince.IsZero() {
		current.EquivalentSince = previous.BuiltAt
	}
}

// templateBaseMatches reports whether an existing template was built from the
// base this build resolved.
//
// An entry written before base tracking has BaseImageHash "": the only base
// that could have parented it is the legacy fixed-name disk, so the entry
// matches when that disk holds this digest. The digest is backfilled so the
// next build (and the run advisory) sees it — a no-op build stays a no-op
// instead of rebuilding both templates once for bookkeeping.
func (b *Builder) templateBaseMatches(existing *state.TemplateBuildInfo, base BaseImage) bool {
	if base.SHA256 == "" {
		return existing.BaseImageHash == ""
	}
	if strings.EqualFold(existing.BaseImageHash, base.SHA256) {
		return true
	}
	if existing.BaseImageHash != "" {
		return false
	}
	legacyVhdx, _ := BaseImagePaths(b.DiskRoot)
	if !fileExists(legacyVhdx) {
		return false
	}
	if !strings.EqualFold(readBaseSidecar(legacyVhdx), base.SHA256) {
		return false
	}
	existing.BaseImageHash = base.SHA256
	return true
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
func (b *Builder) buildOne(ctx context.Context, key, rendered, hash string, base BaseImage, bi *state.BuildInfo) (err error) {
	baseName, ok := TemplateBaseNameFor(key)
	if !ok {
		return fmt.Errorf("no template base name for image key %q", key)
	}
	liveName := baseName + "-" + NewSuffix()
	start := time.Now()
	stage := func(label string) {
		b.statusf("%s: %s (elapsed %s)", liveName, label, time.Since(start).Round(time.Second))
	}
	defer func() {
		if err != nil {
			stage("build failed")
		} else {
			stage("template ready")
		}
	}()
	tplDir := TemplateDir(b.DiskRoot)
	vhdxPath := filepath.Join(tplDir, liveName+".vhdx")
	isoPath := filepath.Join(tplDir, liveName+"-seed.iso")
	sizeBytes, memoryBytes, cpus := imageSizing(key)

	// render
	stage("writing seed ISO")
	d, derr := DistroForImageKey(key)
	if derr != nil {
		return derr
	}
	if err := WriteSeedISO(isoPath, liveName, rendered, SeedNetworkConfig(d.ID)); err != nil {
		return fmt.Errorf("write seed ISO: %w", err)
	}
	// disk + machine + boot (one provider invocation; the backend owns VHDX
	// creation — build-template.ps1 under the Hyper-V backend)
	spec := virt.VMSpec{
		Name:           liveName,
		DiskPath:       vhdxPath,
		SourceDisk:     base.Path,
		SourceDiskSize: sizeBytes,
		SeedISO:        isoPath,
		MemoryBytes:    memoryBytes,
		CPUs:           cpus,
	}
	stage("creating and booting VM")
	if err := b.Hyperv.CreateVM(ctx, spec); err != nil {
		return fmt.Errorf("build-template %s: %w", key, err)
	}
	// ssh-wait (InsecureIgnoreHostKey scoped to this connection;
	// NOT gated on Get-VMNetworkAdapter.IPAddresses — generic image has no KVP yet).
	// ONE recreate retry: a first boot that never leases an address (device/DHCP
	// race on a slow or nested host) is not worth failing a 15-minute build
	// over. The second failure is the one reported, with the provider's view of
	// the guest attached by the guest deps.
	// 120 s per attempt: a healthy guest leases and answers SSH within ~15-30 s
	// (measured), so five minutes only delayed the failure report. The recreate
	// retry covers a slow first boot.
	stage("waiting for SSH")
	if err := b.SSHKey.WaitSSH(ctx, liveName, templateSSHWait); err != nil {
		stage("SSH unavailable; recreating VM for retry")
		if rerr := b.recreateForRetry(ctx, liveName, spec); rerr != nil {
			return b.failTemplate(key, liveName, fmt.Errorf("ssh wait: %w (recreate retry failed: %v)", err, rerr))
		}
		if err2 := b.SSHKey.WaitSSH(ctx, liveName, templateSSHWait); err2 != nil {
			return b.failTemplate(key, liveName, fmt.Errorf("ssh wait (after one recreate): %w", err2))
		}
	}
	// cloud-init wait
	stage("waiting for cloud-init (timeout 30m)")
	clean, degraded, diag, err := b.SSHKey.WaitCloudInit(ctx, liveName, 1800*time.Second)
	if err != nil {
		return b.failTemplate(key, liveName, fmt.Errorf("cloud-init: %w\n%s", err, diag))
	}
	if degraded {
		b.statusf("%s: cloud-init is degraded:\n%s", liveName, diag)
	}
	_ = clean
	// host-IP gate: KVP-reported Default-Switch IPv4, bounded 60 s
	stage("waiting for management IP")
	if err := b.waitVMIP(ctx, liveName, 60*time.Second); err != nil {
		return b.failTemplate(key, liveName, err)
	}
	// finalize: the guest-agent assertion is provider-specific —
	// the builder owns the provider and passes its package ("" = skip)
	stage("finalizing template")
	if err := b.SSHKey.FinalizeTemplate(ctx, liveName, b.GuestAgentPackage()); err != nil {
		return b.failTemplate(key, liveName, fmt.Errorf("finalize: %w", err))
	}
	// stop (graceful; template VMs always left Stopped)
	stage("stopping template")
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
		BaseImageHash:  base.SHA256,
	})
	return nil
}

func (b *Builder) statusf(format string, args ...any) {
	if b.Status != nil {
		b.Status(fmt.Sprintf(format, args...))
	}
}

// recreateForRetry destroys a template VM that never came up and creates it
// again from the SAME spec (same seed ISO, same fresh-suffix name): the
// retry must not re-render or re-acquire anything, only re-run the boot.
func (b *Builder) recreateForRetry(ctx context.Context, liveName string, spec virt.VMSpec) error {
	if err := b.Hyperv.DestroyVM(ctx, liveName); err != nil {
		return err
	}
	if err := RemoveFile(TemplateDir(b.DiskRoot), liveName+".vhdx"); err != nil {
		return err
	}
	return b.Hyperv.CreateVM(ctx, spec)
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

// TemplateHashes returns the current content hashes for the given image keys
// (computed at call time from the embedded templates + wired pubkey). No keys
// = gateway + every supported distro's sandbox template.
func (b *Builder) TemplateHashes(keys ...string) map[string]string {
	if len(keys) == 0 {
		keys = KnownImageKeys()
	}
	out := map[string]string{}
	for _, key := range keys {
		file, ok := templateFileFor(key)
		if !ok {
			continue
		}
		d, err := DistroForImageKey(key)
		if err != nil {
			continue
		}
		nested := b.Nested && key != state.ImageKeyGateway
		_, hash, err := ExpandTemplateFull(b.ArtifactsFS, key, file, b.HostPubkey, b.ProviderID(), d.ID, nested, b.BuildProxy, b.BuildProxyCA)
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
