// Template-artefact lifecycle (§vm-factory template build + §15 delete):
// one reusable sweep so rebuilds and sandbox deletions leave no orphans.
package vmfactory

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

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
// Implementation rides ONE PowerShell invocation over ALL sandboxes (spawn
// cost dominates; §warm-run batching) and prints "path|parent" per clone.
// Per-item failures are silenced: a missing/detached clone VHDX must not fail
// the whole batch.
func referencedTemplateVhdxs(ctx context.Context, b *Builder) (map[string]bool, error) {
	sandboxesDir := filepath.Dir(TemplateDir(b.StateRoot)) // <stateRoot>/sandboxes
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
	var sb strings.Builder
	sb.WriteString("$ErrorActionPreference='SilentlyContinue'; ")
	for _, p := range clones {
		sb.WriteString(fmt.Sprintf("$v=Get-VHD -Path %s; if ($v -and $v.ParentPath) { Write-Output (%s + '|' + $v.ParentPath) }; ",
			psQuote(p), psQuote(p)))
	}
	out, err := b.Hyperv.Runner().Run(ctx, sb.String())
	if err != nil {
		return nil, err
	}
	known := map[string]bool{}
	for _, p := range clones {
		known[p] = true
	}
	refs := parseParents(out, known)
	return refs, nil
}

// parseParents extracts "path|parent" lines whose path is a known clone.
func parseParents(out string, known map[string]bool) map[string]bool {
	refs := map[string]bool{}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		p, parent, ok := strings.Cut(line, "|")
		if !ok || !known[strings.TrimSpace(p)] {
			continue
		}
		refs[strings.ToLower(strings.TrimSpace(parent))] = true
	}
	return refs
}

// SweepTemplates is the reusable template-artefact cleanup (§vm-factory):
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
// STALE names and deletes the just-built templates as "orphans" (the
// 2026-10-09 field failure: `asb build --force` left build-info pointing at
// a fresh pair the mid-build sweep had already removed). Build passes its
// in-memory bi; callers without one pass nil → load from disk.
//
// This replaces the build-time pointer-only delete (a single point of
// failure: build-info loss orphaned the old pair forever) and leaves existing
// sandboxes intact — a superseded template whose clones still exist is kept
// until the last referencing sandbox is deleted.
//
// Fail-safe direction: if the clone-parent scan cannot run (Hyper-V down,
// pwsh spawn failed), the sweep aborts WITHOUT deleting anything rather than
// risk removing a parent in use (§22 fail-safe over fail-fast for cleanup).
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
		protected[strings.ToLower(filepath.Join(TemplateDir(b.StateRoot), liveName+".vhdx"))] = true
	}
	for parent := range refs {
		protected[parent] = true
	}
	tplDir := TemplateDir(b.StateRoot)
	entries, err := os.ReadDir(tplDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	// stale VMs: one pwsh spawn listing all VM names; a template-named VM
	// that is neither current nor parent-protected is removed (its VHDX is
	// handled by the file pass below; a protected VHDX keeps its VM only if
	// the VM name matches a liveName whose VHDX is protected — the VM pass
	// must therefore consult the SAME protection set via the name→VHDX map).
	out, err := b.Hyperv.Runner().Run(ctx, "Get-VM | ForEach-Object { Write-Output $_.Name }")
	if err != nil {
		return err
	}
	for _, line := range strings.Split(out, "\n") {
		vmName := strings.TrimSpace(line)
		if vmName == "" {
			continue
		}
		stale := false
		for _, base := range imageBaseNames {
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
			// (§03 3i debug aid); a superseded-but-protected template's ISO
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

// SweepAfterDelete re-runs the sweep after a sandbox delete (§15): the
// deleted sandbox may have been the LAST referencer of a superseded template;
// the stale pair is now removable. Best-effort by design: a cleanup failure
// must never fail the delete (the next build/start sweep re-attempts).
func SweepAfterDelete(ctx context.Context, b *Builder) {
	_ = b.SweepTemplates(ctx, nil)
}
