package libvirt

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"libvirt.org/go/libvirtxml"
)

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
