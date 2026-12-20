// Template-artefact lifecycle (template build + delete):
// one reusable sweep so rebuilds and sandbox deletions leave no orphans.
package vmfactory

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"asb/internal/distro"
	"asb/internal/state"
)

// referencedTemplateVhdxs returns the template VHDX paths every recorded
// sandbox still depends on: each sandbox's clone VHDXs (sandbox.vhdx +
// gateway.vhdx) are differencing disks whose Hyper-V ParentPath points at the
// template they were created from. A sandbox whose parent is already gone
// yields nothing (nothing left to protect); a full-copy clone (no parent)
// contributes nothing either — the full-copy fallback was never used in
// practice and such a clone has no template lineage at all.
//
// Implementation rides ONE provider query over ALL sandboxes (spawn
// cost dominates; batching — hyperv.DiskInfo batches every
// Get-VHD into one pwsh spawn). Per-item failures are silenced: a
// missing/detached clone VHDX is absent from the result and must not fail
// the whole batch.
func referencedTemplateVhdxs(ctx context.Context, b *Builder) (map[string]bool, error) {
	sandboxesDir := filepath.Dir(TemplateDir(b.DiskRoot)) // <diskRoot>/sandboxes
	entries, err := os.ReadDir(sandboxesDir)
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]bool{}, nil
		}
		return nil, err
	}
	var clones []string
	for _, en := range entries {
		if !en.IsDir() || strings.HasPrefix(en.Name(), ".") {
			continue
		}
		for _, n := range []string{"sandbox.vhdx", "gateway.vhdx"} {
			p := filepath.Join(sandboxesDir, en.Name(), n)
			if fi, err := os.Stat(p); err == nil && fi.Size() > 0 {
				clones = append(clones, p)
			}
		}
	}
	if len(clones) == 0 {
		return map[string]bool{}, nil
	}
	infos, err := b.Hyperv.DiskInfo(ctx, clones...)
	if err != nil {
		return nil, err
	}
	refs := map[string]bool{}
	for _, p := range clones {
		if info, ok := infos[p]; ok && info.Parent != "" {
			refs[strings.ToLower(info.Parent)] = true
		}
	}
	return refs, nil
}

// SweepTemplates is the reusable template-artefact cleanup:
// called after a NEW template build and after every sandbox delete so both
// paths converge on one rule —
//
//	KEEP every template VM + VHDX (+ its seed ISO) that is either the CURRENT
//	build-info template or the clone parent of any recorded sandbox; REMOVE
//	everything else under .templates/ (stale VMs, stale VHDXs, stale seed
//	ISOs).
//
// bi is the CALLER's build-info view — the authority for "current". This
// matters mid-build: Build mutates its in-memory bi per template but only
// SAVES at the end, so a sweep that re-loads from disk mid-build sees the
// STALE names and deletes the just-built templates as "orphans". Build
// passes its in-memory bi; callers without one pass nil → load from disk.
//
// The sweep keeps existing sandboxes intact — a superseded template whose
// clones still exist is kept until the last referencing sandbox is deleted.
//
// Fail-safe direction: if the clone-parent scan cannot run (Hyper-V down,
// pwsh spawn failed), the sweep aborts WITHOUT deleting anything rather than
// risk removing a parent in use (fail-safe over fail-fast for cleanup).
func (b *Builder) SweepTemplates(ctx context.Context, bi *state.BuildInfo) error {
	if bi == nil {
		var err error
		bi, err = LoadBuildInfo(b.StateRoot)
		if err != nil {
			return err
		}
	}
	// current: liveNames protected by build-info (the FRESH templates must
	// survive even with zero sandboxes referencing them).
	current := map[string]bool{}
	for _, entry := range bi.Images {
		if entry != nil && entry.TemplateVmName != "" {
			current[entry.TemplateVmName] = true
		}
	}
	refs, err := referencedTemplateVhdxs(ctx, b)
	if err != nil {
		return fmt.Errorf("template sweep skipped (clone-parent scan failed): %w", err)
	}
	// protected VHDX paths (lowercased) = current build-info VHDXs + every
	// clone-referenced parent.
	protected := map[string]bool{}
	for liveName := range current {
		protected[strings.ToLower(filepath.Join(TemplateDir(b.DiskRoot), liveName+".vhdx"))] = true
	}
	for parent := range refs {
		protected[parent] = true
	}
	tplDir := TemplateDir(b.DiskRoot)
	entries, err := os.ReadDir(tplDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	// stale VMs: one pwsh spawn listing all VM names (provider ListVMs);
	// a template-named VM
	// that is neither current nor parent-protected is removed (its VHDX is
	// handled by the file pass below; a protected VHDX keeps its VM only if
	// the VM name matches a liveName whose VHDX is protected — the VM pass
	// must therefore consult the SAME protection set via the name→VHDX map).
	names, err := b.Hyperv.ListVMs(ctx, "")
	if err != nil {
		return err
	}
	for _, vmName := range names {
		stale := false
		for _, base := range templateBaseNames() {
			if strings.HasPrefix(vmName, base+"-") {
				stale = true
				break
			}
		}
		if !stale || current[vmName] {
			continue
		}
		if protected[strings.ToLower(filepath.Join(tplDir, vmName+".vhdx"))] {
			// VHDX still parents a live sandbox's clone: keep the VM with it
			// (a stopped template VM is exactly what a superseded-but-in-use
			// template is; deleting the VM but keeping the VHDX would leave a
			// half-orphan the next create cannot clean).
			continue
		}
		_ = b.deleteTemplateVM(ctx, vmName)
	}
	// files: stale VHDXs + stale seed ISOs.
	for _, en := range entries {
		name := en.Name()
		if en.IsDir() {
			continue
		}
		isVhdx := strings.HasSuffix(name, ".vhdx")
		isIso := strings.HasSuffix(name, "-seed.iso")
		if !isVhdx && !isIso {
			continue
		}
		if isVhdx {
			if protected[strings.ToLower(filepath.Join(tplDir, name))] {
				continue
			}
		} else {
			// seed ISO follows its VM: keep only for a CURRENT template
			// (a debug aid); a superseded-but-protected template's ISO
			// goes too — the VM/VHDX pair is what must survive, the ISO has
			// no runtime role after provisioning.
			liveName := strings.TrimSuffix(name, "-seed.iso")
			if current[liveName] {
				continue
			}
		}
		_ = os.Remove(filepath.Join(tplDir, name))
	}
	return nil
}

// SweepBaseImages removes base disks no surviving template parents, together
// with their .sha256 sidecars. Bases are content-addressed, so an upgrade
// leaves the previous generations on disk for the templates and clones that
// still depend on them; this sweep is what reclaims them once the last
// referencing template is gone.
//
// keepPaths are extra bases to protect (the ones this build resolved: an
// acquisition whose template build then failed must survive for the retry).
// bi is the caller's post-sweep build-info view.
//
// Protection is read from DISK (each surviving template's parent), not from
// build-info: superseded-but-in-use templates have no build-info entry, and
// only the provider knows what a template actually parents.
//
// Fail-safe direction, same as SweepTemplates: if the parent scan cannot run,
// nothing is deleted.
func (b *Builder) SweepBaseImages(ctx context.Context, bi *state.BuildInfo, keepPaths ...string) error {
	if bi == nil {
		// Load it: the "current published image" protection below reads the
		// cached upstream digest, and a nil view would silently drop that
		// protection — which is exactly how deleting the LAST sandbox used to
		// delete the freshly downloaded base and force a re-download.
		loaded, err := LoadBuildInfo(b.StateRoot)
		if err != nil {
			return err
		}
		bi = loaded
	}
	baseDir := filepath.Join(b.DiskRoot, "base")
	entries, err := os.ReadDir(baseDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	// Every template VHDX still on disk (the template sweep already ran, so
	// this is exactly the current + clone-protected set).
	tplDir := TemplateDir(b.DiskRoot)
	var tpls []string
	if tplEntries, err := os.ReadDir(tplDir); err == nil {
		for _, en := range tplEntries {
			if en.IsDir() || !strings.HasSuffix(en.Name(), ".vhdx") {
				continue
			}
			tpls = append(tpls, filepath.Join(tplDir, en.Name()))
		}
	}
	protected := map[string]bool{}
	for _, keep := range keepPaths {
		if keep != "" {
			protected[strings.ToLower(keep)] = true
		}
	}
	// The CURRENT published image of every distro is kept even when no template
	// parents it yet: a build that acquires a base and then fails (or a build of
	// a DIFFERENT distro, whose sweep runs with only its own base in hand) must
	// not force a re-download on the next attempt.
	{
		for _, id := range distro.IDs() {
			if remote := bi.Remote[id]; remote != nil && remote.SHA256 != "" {
				d, err := distro.Get(id)
				if err != nil {
					continue
				}
				d, err = distro.ImageForArch(d, b.GuestArch)
				if err != nil {
					continue
				}
				protected[strings.ToLower(BasePathForDigest(b.DiskRoot, d, remote.SHA256))] = true
			}
		}
	}
	if len(tpls) > 0 {
		infos, err := b.Hyperv.DiskInfo(ctx, tpls...)
		if err != nil {
			return fmt.Errorf("base sweep skipped (template-parent scan failed): %w", err)
		}
		for _, info := range infos {
			if info.Parent != "" {
				protected[strings.ToLower(info.Parent)] = true
			}
		}
	}
	for _, en := range entries {
		name := en.Name()
		if en.IsDir() || !strings.HasSuffix(name, ".vhdx") || strings.HasSuffix(name, ".tmp") {
			continue
		}
		p := filepath.Join(baseDir, name)
		if protected[strings.ToLower(p)] {
			continue
		}
		_ = os.Remove(p)
		_ = os.Remove(p + ".sha256")
	}
	// sidecars whose disk is already gone (an interrupted acquisition)
	for _, en := range entries {
		if en.IsDir() || !strings.HasSuffix(en.Name(), ".sha256") {
			continue
		}
		disk := filepath.Join(baseDir, strings.TrimSuffix(en.Name(), ".sha256"))
		if _, err := os.Stat(disk); os.IsNotExist(err) {
			_ = os.Remove(filepath.Join(baseDir, en.Name()))
		}
	}
	return nil
}

// SweepAfterDelete re-runs the sweep after a sandbox delete: the
// deleted sandbox may have been the LAST referencer of a superseded template;
// the stale pair is now removable. Best-effort by design: a cleanup failure
// must never fail the delete (the next build/start sweep re-attempts).
func SweepAfterDelete(ctx context.Context, b *Builder) {
	_ = b.SweepTemplates(ctx, nil)
	// the template sweep may have released the last template parenting an old
	// base: reclaim it in the same pass
	_ = b.SweepBaseImages(ctx, nil)
}
