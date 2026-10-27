// Disk operations: the base-disk copy, the workspace
// disk, the qemu-img info/resize/delete plumbing and the offline ApplySizing.
// The semantic reference is internal/hyperv/disks.go — the guards here are
// ports of the Hyper-V counterparts (create-vm.ps1 / DeleteCloneVhdx /
// ResizeDisk texts move with the contract).
//
// Spawn shapes on this backend (the ONE invocation contract is runner.go):
// qemu-img is a separate binary path with no URI (s.qemuImg); every virsh
// call rides the runner's pinned -c qemu:///system. PrepareBaseDisk spawns
// NOTHING — it is a plain Go copy (no conversion), which keeps it
// portable, hermetically testable and hash-stable for the verified bytes.
package libvirt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"asb/internal/virt"
	"libvirt.org/go/libvirtxml"
)

// PrepareBaseDisk materialises the backend's base disk at dst (virt.Provider
// contract: conversion ONLY — download + SHA256 verify of the source stay
// with the caller).
//
// Two source shapes:
//   - qcow2 (Ubuntu's cloud image): a PLAIN COPY. io.Copy of the verified bytes
//     preserves them hash-stable and needs no spawn.
//   - anything else (Kali ships a raw disk.raw inside a tar.xz): `qemu-img
//     convert -O qcow2`, which also keeps the image sparse — copying a 12 GiB
//     raw disk would materialise every zero byte.
//
// os.Chmod 0444 marks the result read-only (backing files must stay read-only
// + path-stable; on the libvirt host the dir pool's DAC is managed by
// libvirt's storage layer).
//
// An existing dst is REFUSED (error, never a silent overwrite) — the caller
// owns the .tmp→rename promotion discipline, same as the Hyper-V backend.
// dst's parent dir must exist (the virt.VMSpec.DiskPath convention): the
// caller owns the layout, the provider stays side-effect-free.
func (s *Service) PrepareBaseDisk(ctx context.Context, src, dst string) error {
	if _, err := os.Stat(dst); err == nil {
		return fmt.Errorf("refusing to overwrite existing base disk %s (delete it first — the verified bytes must not be clobbered)", dst)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("base disk %s: %w", dst, err)
	}
	if !isQCow2(src) {
		return s.convertBaseToQcow2(ctx, src, dst)
	}
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("base disk copy: %w", err)
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return fmt.Errorf("base disk copy: %w", err)
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(dst) // don't leave a half-written base behind
		return fmt.Errorf("base disk copy %s → %s: %w", src, dst, err)
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(dst)
		return fmt.Errorf("base disk copy %s → %s: %w", src, dst, err)
	}
	if err := os.Chmod(dst, 0o444); err != nil {
		return fmt.Errorf("base disk %s: marking read-only failed: %w", dst, err)
	}
	return nil
}

// isQCow2 sniffs the qcow2 magic ("QFI\xfb") at offset 0 — a spawn-free format
// check, so the verified-qcow2 copy path stays free of qemu-img invocations.
// An unreadable file is reported as not-qcow2 (the caller's convert then fails
// loudly with qemu-img's own diagnosis).
func isQCow2(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var magic [4]byte
	if _, err := io.ReadFull(f, magic[:]); err != nil {
		return false
	}
	return magic == [4]byte{'Q', 'F', 'I', 0xfb}
}

// convertBaseToQcow2 converts a non-qcow2 base image (Kali's raw disk) into a
// sparse qcow2 base disk, then marks it read-only. A plain copy would
// materialise every zero byte of a 12 GiB raw disk.
func (s *Service) convertBaseToQcow2(ctx context.Context, src, dst string) error {
	if _, err := s.qemuImg(ctx, "convert", "-O", "qcow2", src, dst); err != nil {
		_ = os.Remove(dst)
		return fmt.Errorf("base disk convert %s → %s: %w", src, dst, err)
	}
	if err := os.Chmod(dst, 0o444); err != nil {
		_ = os.Remove(dst)
		return fmt.Errorf("base disk %s: marking read-only failed: %w", dst, err)
	}
	return nil
}

// EnsureWorkspaceDisk ensures the workspace disk exists at the given size
// and is COLD-attached to the VM (virt.Provider contract, idempotent).
// Implementation:
//
//  1. a missing file is `qemu-img create -f qcow2 <path> <sizeBytes>` — the
//     NotExist check must be exact because `qemu-img create` silently
//     OVERWRITES an existing image (a transient stat error fails loud
//     instead of ever reaching the create);
//  2. `virsh dumpxml <vm>` decides attach vs no-op: a disk whose source
//     file is already the SAME host path means fully done (idempotent);
//     a missing VM errors — dumpxml's not-found surfaces verbatim;
//  3. otherwise `virsh attach-disk <vm> <path> <target>` with --config
//     (the persistent config carries it across boots) PLUS --live when the
//     domain is RUNNING: create attaches the workspace disk to an already-
//     started sandbox and the in-guest prep (prepare-disks.sh growpart on
//     vdb) runs in the SAME pipeline — a config-only attach on an active
//     domain would leave the guest blind to its own data disk until reboot.
//     --subdriver qcow2 --targetbus virtio — virtio-blk is what libvirt
//     realises for the "SCSI-attached" workspace-disk contract (the
//     Hyper-V flavour), target =
//     the next free vdX letter from the XML (nextVirtioTarget).
func (s *Service) EnsureWorkspaceDisk(ctx context.Context, vm, path string, sizeBytes int64) error {
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		if _, err := s.qemuImg(ctx, "create", "-f", "qcow2",
			path, strconv.FormatInt(sizeBytes, 10)); err != nil {
			return fmt.Errorf("workspace disk create for %s: %w", vm, err)
		}
	} else if err != nil {
		// Anything but a clean NotExist must NOT fall through to create —
		// qemu-img create would silently overwrite whatever is there.
		return fmt.Errorf("workspace disk %s: %w", path, err)
	}

	out, err := s.runner.Run(ctx, "dumpxml", vm)
	if err != nil {
		return fmt.Errorf("workspace disk attach to %s: %w", vm, err)
	}
	var dom libvirtxml.Domain
	if err := dom.Unmarshal(out); err != nil {
		return fmt.Errorf("parse domain XML for %s: %w", vm, err)
	}
	if domainHasDiskFile(&dom, path) {
		return nil // same host path already attached — the contract's no-op
	}
	target, err := nextVirtioTarget(&dom)
	if err != nil {
		return err
	}
	args := []string{"attach-disk", vm, path, target, "--config", "--subdriver", "qcow2", "--targetbus", "virtio"}
	if domStateRunning(out) {
		// hot-attach leg: the running guest sees the disk immediately (the
		// --config leg above already persisted it for future boots)
		args = append(args, "--live")
	}
	if _, err := s.runner.Run(ctx, args...); err != nil {
		return fmt.Errorf("attach workspace disk %s to %s: %w", path, vm, err)
	}
	return nil
}

// domStateRunning reports whether a dumpxml document describes an ACTIVE
// domain (<domain type=… id='N'> — the id attribute is present iff running;
// an inactive domain's dump carries no id). A parse ambiguity is treated as
// inactive: the caller's --config-only attach is always safe, the extra
// --live is merely an optimisation.
func domStateRunning(domXML string) bool {
	var dom libvirtxml.Domain
	if err := dom.Unmarshal(domXML); err != nil {
		return false
	}
	return dom.ID != nil && *dom.ID > 0
}

// domainHasDiskFile reports whether the domain already carries a file-backed
// disk at host path (cleaned-path comparison — the XML records exactly what
// attach-disk was given, but trailing separators are not a difference).
func domainHasDiskFile(dom *libvirtxml.Domain, path string) bool {
	want := filepath.Clean(path)
	if dom.Devices == nil {
		return false
	}
	for _, d := range dom.Devices.Disks {
		if d.Source != nil && d.Source.File != nil && filepath.Clean(d.Source.File.File) == want {
			return true
		}
	}
	return false
}

// nextVirtioTarget picks the next free vdX device letter from the domain's
// existing disks (create.go authors the system disk as vda, so the
// workspace rides vdb, vdc, …). Non-vd targets (the seed ISO on sda, sata,
// ide, …) are ignored; 26 virtio disks would be a caller bug, failed loud.
func nextVirtioTarget(dom *libvirtxml.Domain) (string, error) {
	used := map[byte]bool{}
	if dom.Devices != nil {
		for _, d := range dom.Devices.Disks {
			if d.Target == nil {
				continue
			}
			dev := d.Target.Dev
			if len(dev) == 3 && dev[0] == 'v' && dev[1] == 'd' && dev[2] >= 'a' && dev[2] <= 'z' {
				used[dev[2]] = true
			}
		}
	}
	for c := byte('a'); c <= 'z'; c++ {
		if !used[c] {
			return "vd" + string(c), nil
		}
	}
	return "", errors.New("no free virtio (vdX) target letter in the domain's disk set")
}

// qemuImgInfoJSON is the slice of `qemu-img info --output=json` this backend
// reads: virtual-size (the virtual/MAXIMUM size in bytes) and the raw
// backing-filename recording (possibly relative to the image's directory).
type qemuImgInfoJSON struct {
	VirtualSize     int64  `json:"virtual-size"`
	BackingFilename string `json:"backing-filename"`
}

// DiskInfo returns VirtualSize + Parent for each queried path (virt.Provider
// contract: paths the backend cannot resolve are ABSENT from the map).
//
// DEVIATION from the interface comment's "all paths in ONE query": qemu-img
// takes exactly ONE image per invocation — no batching flag exists — so
// this loop pays ONE INVOCATION PER PATH
// (libvirt has no spawn cost).
//
// The stat comes FIRST to keep the two failure modes apart: a missing/
// unresolvable path is silently ABSENT (the sweep queries clones that
// may be gone — it must not fail the batch), while a qemu-img FAILURE (or
// unparseable output) on an EXISTING path is a loud error — a silently-
// wrong empty map would defeat the DeleteCloneDisk/ResizeDisk guards.
//
// Parent is the recorded backing-filename RESOLVED to an absolute path:
// relative recordings ride the image's own directory (resolveBackingPath).
func (s *Service) DiskInfo(ctx context.Context, paths ...string) (map[string]virt.DiskInfo, error) {
	res := map[string]virt.DiskInfo{}
	for _, p := range paths {
		if _, err := os.Stat(p); err != nil {
			continue
		}
		out, err := s.qemuImg(ctx, "info", "--output=json", p)
		if err != nil {
			return nil, fmt.Errorf("qemu-img info %s: %w", p, err)
		}
		var raw qemuImgInfoJSON
		if err := json.Unmarshal([]byte(out), &raw); err != nil {
			return nil, fmt.Errorf("qemu-img info %s: unparseable JSON: %w", p, err)
		}
		res[p] = virt.DiskInfo{
			VirtualSize: raw.VirtualSize,
			Parent:      resolveBackingPath(p, raw.BackingFilename),
		}
	}
	return res, nil
}

// resolveBackingPath resolves a qcow2's recorded backing-filename to an
// absolute host path: qemu-img records RELATIVE names relative to the
// image's own directory, absolute recordings pass through cleaned.
func resolveBackingPath(imagePath, backing string) string {
	if backing == "" {
		return ""
	}
	if filepath.IsAbs(backing) {
		return filepath.Clean(backing)
	}
	return filepath.Clean(filepath.Join(filepath.Dir(imagePath), backing))
}

// ResizeDisk grows one disk to sizeBytes (grow-only). CONTRACT
// (virt.Provider): a shrink must error, never silently shrink — the guard
// mirrors hyperv's ResizeDisk (Resize-VHD WOULD shrink, and
// qemu-img resize behaves the same WITHOUT --shrink, so the explicit
// DiskInfo-based guard is enforced here too — one extra spawn on this rare
// interactive verb is the price of the contract). The resize argv is the
// ABSOLUTE size, not +N: idempotent and matching Resize-VHD -SizeBytes
// semantics.
//
// A path DiskInfo cannot resolve (missing file, info failure) falls through
// to qemu-img resize's own loud failure — hyperv parity ("a size Get-VHD
// cannot resolve falls through to Resize-VHD's native loud failure").
func (s *Service) ResizeDisk(ctx context.Context, path string, sizeBytes int64) error {
	if infos, err := s.DiskInfo(ctx, path); err == nil {
		if info, ok := infos[path]; ok && sizeBytes < info.VirtualSize {
			return fmt.Errorf("refusing to shrink %s to %d bytes: current virtual size is %d - disks are grow-only",
				path, sizeBytes, info.VirtualSize)
		}
	}
	_, err := s.qemuImg(ctx, "resize", path, strconv.FormatInt(sizeBytes, 10))
	return err
}

// DeleteCloneDisk removes a clone disk under the PARENT GUARD (parent must
// be a template qcow2 under templateDir
// — guard identical to DeleteCloneVhdx): the clone's RESOLVED backing path
// must name a LIVE template disk under templateDir before os.Remove (the
// throw texts are part of the contract); the prefix test is containedIn's
// CLEANED,
// separator-aware match so "…/templates" can never admit "…/templates-evil".
//
// A missing clone is a benign no-op (teardown-sandbox.ps1's `if (-not $vhd)
// { return }`), keeping the delete verb idempotent.
func (s *Service) DeleteCloneDisk(ctx context.Context, clonePath, templateDir string) error {
	if _, err := os.Stat(clonePath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("delete clone disk %s: %w", clonePath, err)
	}
	out, err := s.qemuImg(ctx, "info", "--output=json", clonePath)
	if err != nil {
		return fmt.Errorf("qemu-img info %s: %w", clonePath, err)
	}
	var raw qemuImgInfoJSON
	if err := json.Unmarshal([]byte(out), &raw); err != nil {
		return fmt.Errorf("qemu-img info %s: unparseable JSON: %w", clonePath, err)
	}
	parent := resolveBackingPath(clonePath, raw.BackingFilename)
	if parent == "" {
		return fmt.Errorf("refusing to delete %s: not a differencing disk (no parent)", clonePath)
	}
	if !containedIn(parent, templateDir) {
		return fmt.Errorf("refusing to delete %s: parent %s is not a template disk under %s",
			clonePath, parent, templateDir)
	}
	if fi, err := os.Stat(parent); err != nil {
		return fmt.Errorf("refusing to delete %s: parent %s is not a live template disk under %s: %w",
			clonePath, parent, templateDir, err)
	} else if fi.IsDir() {
		// A directory under templateDir is not a template disk — hyperv's
		// -contains match enumerates FILES only (Get-ChildItem); keep the
		// port exactly as strict.
		return fmt.Errorf("refusing to delete %s: parent %s is not a live template disk under %s (it is a directory)",
			clonePath, parent, templateDir)
	}
	return os.Remove(clonePath)
}

// containedIn reports whether path lies under dir — computed on CLEANED
// paths with a SEPARATOR-AWARE prefix (filepath.Clean + trailing-separator
// HasPrefix), never a raw string prefix: raw matching would admit a sibling
// directory spelled with the templateDir as a prefix ("templates-evil"),
// which is exactly the traversal edge the DeleteCloneDisk guard closes.
func containedIn(path, dir string) bool {
	path = filepath.Clean(path)
	dir = filepath.Clean(dir)
	if !strings.HasSuffix(dir, string(filepath.Separator)) {
		dir += string(filepath.Separator)
	}
	return strings.HasPrefix(path, dir)
}

// ApplySizing applies cpu/memory sizing + one disk grow (sizing;
// Stopped-only is enforced at the CLI layer). Offline domain edit:
// `virsh setvcpus <vm> <n> --config --maximum` + `virsh setmem <vm> <KiB>
// --config`, then the disk leg via the SAME grow-only guard as ResizeDisk.
//
// Units: virsh setmem takes KIBIBYTES (manpage: the unsuffixed size
// argument "defaults to kibibytes (blocks of 1024 bytes)"; `setmem` (not
// "setmemory") is the documented virsh spelling). memoryBytes is therefore
// divided by 1024 — and a value that is NOT a multiple of 1024 is refused
// loudly BEFORE any spawn: the sizing flags accept bare bytes, and
// truncating the division would silently apply LESS memory than requested.
//
// The vCPU leg is TWO spawns and the order is load-bearing: libvirt keeps a
// separate boot count and maximum, and `--config --maximum` alone leaves
// the boot count UNTOUCHED (Bugzilla 847198's transcript: after
// `setvcpus --config --maximum 20`, `current config` stayed 10 — a
// maximum-only resize would silently boot with the OLD count). So:
//
//  1. `--config --maximum` raises the ceiling FIRST — the boot-count leg is
//     refused above the configured maximum ("requested vcpus is greater
//     than max allowable vcpus");
//  2. `--config` moves the boot count.
//
// A REFUSED maximum leg (a shrink below the current count) is retried
// after the boot-count leg, which makes the shrink admissible — cpus may
// move up OR DOWN.
//
// Failure semantics (hyperv parity): cpu/mem are applied FIRST and the disk
// leg runs AFTER, so a refused shrink (or any disk-leg error) leaves the
// cpu/mem changes APPLIED while the disk stays unchanged — the caller
// surfaces the disk error and a retry of the same verb re-applies cpu/mem
// idempotently before retrying the disk leg. A path DiskInfo cannot resolve
// falls through to qemu-img's native loud failure (ResizeDisk).
func (s *Service) ApplySizing(ctx context.Context, vm string, cpus, memoryBytes int64, diskPath string, diskBytes int64) error {
	// KiB-alignment gate BEFORE any spawn (see Units above): a non-multiple
	// of 1024 has no exact KiB form, so applying it would be a silent wrong
	// answer (fail-closed everywhere).
	if memoryBytes%1024 != 0 {
		return fmt.Errorf("memory %d bytes is not a multiple of 1024 (libvirt setmem takes kibibytes): round the size to a whole KiB and retry", memoryBytes)
	}
	count := strconv.FormatInt(cpus, 10)
	if _, err := s.runner.Run(ctx, "setvcpus", vm, count, "--config", "--maximum"); err != nil {
		// Ceiling refused — a shrink below the current boot count: set the
		// boot count first (admissible against the old ceiling), then the
		// maximum. Any other failure re-surfaces through the same legs.
		if _, err2 := s.runner.Run(ctx, "setvcpus", vm, count, "--config"); err2 != nil {
			return fmt.Errorf("setvcpus %s: %w (maximum leg: %v)", vm, err2, err)
		}
		if _, err := s.runner.Run(ctx, "setvcpus", vm, count, "--config", "--maximum"); err != nil {
			return fmt.Errorf("setvcpus %s --maximum: %w", vm, err)
		}
	} else if _, err := s.runner.Run(ctx, "setvcpus", vm, count, "--config"); err != nil {
		return fmt.Errorf("setvcpus %s: %w", vm, err)
	}
	// Memory, balloon-shaped: raise the CEILING first (setmaxmem), then the
	// balloon target (setmem). setmem alone is bounded by the ceiling the
	// domain was defined with, so without the max leg a grow above the create
	// size fails; without setmem the guest keeps its old target. A SHRINK is
	// the reverse — setmaxmem refuses to go below the current target — so a
	// refused max leg sets the target first and retries, exactly like the
	// vcpu maximum legs above.
	kib := strconv.FormatInt(memoryBytes/1024, 10)
	if _, err := s.runner.Run(ctx, "setmaxmem", vm, kib, "--config"); err != nil {
		if _, err2 := s.runner.Run(ctx, "setmem", vm, kib, "--config"); err2 != nil {
			return fmt.Errorf("setmem %s: %w (maximum leg: %v)", vm, err2, err)
		}
		if _, err := s.runner.Run(ctx, "setmaxmem", vm, kib, "--config"); err != nil {
			return fmt.Errorf("setmaxmem %s: %w", vm, err)
		}
	} else if _, err := s.runner.Run(ctx, "setmem", vm, kib, "--config"); err != nil {
		return fmt.Errorf("setmem %s: %w", vm, err)
	}
	return s.ResizeDisk(ctx, diskPath, diskBytes)
}
