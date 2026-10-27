// VM creation: the qcow2 overlay + the domain XML + the
// define/start/wait sequence. This is the load-bearing surface — the
// deterministic MACs authored here are what SnapshotVMs, the netplan push
// (MAC-matched) and clean-traffic anti-spoof all key off.
package libvirt

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"os"
	"strconv"

	"asb/internal/virt"
	"libvirt.org/go/libvirtxml"
)

// CreateVM materialises ONE VM per spec:
//
//  1. grow-only guard: `qemu-img info --output=json` the SourceDisk and
//     refuse spec.SourceDiskSize < the parent's virtual size (create-vm.ps1's
//     "-SizeBytes must be >= the parent's MAXIMUM" guard, ported verbatim —
//     here there is no script, so the guard IS this function);
//  2. `qemu-img create -f qcow2 -b <SourceDisk> -F qcow2 <DiskPath> <size>`
//     — the ms-scale clone overlay; the backing path is recorded in the
//     qcow2, so the parent must stay read-only + path-stable;
//  3. author the domain XML (buildDomainXML) → `virsh define <file>` →
//     `virsh start` → poll domstate running within spec.StartTimeout
//     (0 → the 300 s default budget).
//
// Called ONCE per VM — deliberately NO existence guard
// (create-vm.ps1 parity): a name collision means the caller's state
// is wrong, and `virsh define` fails loudly on the duplicate name; that
// error propagates verbatim.
//
// Template-build parity (SeedISO set): the Hyper-V build-template.ps1 pins
// ONE Default-Switch NIC inside the script ("spec.NICs are not passed
// there"), so a spec with NO NICs gets the mgmt plane here — the DHCP
// channel the ssh-wait/cloud-init sequence rides — and the mgmt NETWORK is
// ensured (idempotent define/start) before the define: a template build runs
// before create's EnsureNetwork step, and a domain referencing an undefined
// network fails at define time. Clone specs (SeedISO == "") are untouched —
// the create pipeline's network step has already ensured every plane they
// reference, so their spawn sequence stays byte-identical.
func (s *Service) CreateVM(ctx context.Context, spec virt.VMSpec) error {
	if spec.SeedISO != "" {
		if len(spec.NICs) == 0 {
			spec.NICs = []virt.NICSpec{{Network: mgmtNetworkName}}
		}
		if err := s.ensureNetwork(ctx, mgmtNetworkName, mustMgmtNetworkXML(), true); err != nil {
			return fmt.Errorf("ensure management network for %s: %w", spec.Name, err)
		}
	}
	if err := s.guardGrowOnly(ctx, spec); err != nil {
		return err
	}
	if _, err := s.qemuImg(ctx,
		"create", "-f", "qcow2", "-b", spec.SourceDisk, "-F", "qcow2",
		spec.DiskPath, strconv.FormatInt(spec.SourceDiskSize, 10),
	); err != nil {
		return fmt.Errorf("qcow2 overlay create for %s: %w", spec.Name, err)
	}
	xml, err := buildDomainXML(spec)
	if err != nil {
		return err
	}
	if err := s.define(ctx, spec.Name, xml); err != nil {
		return err
	}
	if _, err := s.runner.Run(ctx, "start", spec.Name); err != nil {
		// A fresh-defined domain cannot be active; any start failure is real.
		return fmt.Errorf("start %s: %w", spec.Name, err)
	}
	budget := spec.StartTimeout
	if budget <= 0 {
		budget = defaultStartBudget
	}
	return s.waitVMRunning(ctx, spec.Name, budget)
}

// qemuImg runs one qemu-img invocation (separate binary path — no URI).
func (s *Service) qemuImg(ctx context.Context, args ...string) (string, error) {
	return runBinary(ctx, qemuImgBinary(), args...)
}

// qemuImgInfoVM is the slice of `qemu-img info --output=json` the guard
// needs (virtual-size is the virtual/maximum size in bytes).
type qemuImgInfoVM struct {
	VirtualSize int64  `json:"virtual-size"`
	Format      string `json:"format"`
}

// guardGrowOnly refuses a clone smaller than its parent's virtual size —
// create-vm.ps1's text and semantics ("Disks are grow-only", the guard stays
// in the backend). A qemu-img failure here is loud:
// an unreadable parent must never produce a silently-wrong overlay.
func (s *Service) guardGrowOnly(ctx context.Context, spec virt.VMSpec) error {
	out, err := s.qemuImg(ctx, "info", "--output=json", spec.SourceDisk)
	if err != nil {
		return fmt.Errorf("parent disk check for %s: %w", spec.Name, err)
	}
	var info qemuImgInfoVM
	if err := json.Unmarshal([]byte(out), &info); err != nil {
		return fmt.Errorf("parent disk check for %s: qemu-img info --output=json unparseable: %w", spec.Name, err)
	}
	if spec.SourceDiskSize < info.VirtualSize {
		return fmt.Errorf("clone size %d bytes is smaller than the template parent's virtual size %d bytes (%s). Disks are grow-only",
			spec.SourceDiskSize, info.VirtualSize, spec.SourceDisk)
	}
	return nil
}

// define writes the domain XML to a temp file and runs `virsh define
// <file>` — virsh takes a path, there is no argv form. The file is removed
// after; the define failure carries the name-collision hint (the contract
// is fail-loud, never an existence guard).
func (s *Service) define(ctx context.Context, name, xml string) error {
	f, err := os.CreateTemp("", "asb-libvirt-define-*.xml")
	if err != nil {
		return fmt.Errorf("define %s: %w", name, err)
	}
	path := f.Name()
	defer os.Remove(path)
	if _, err := f.WriteString(xml); err != nil {
		_ = f.Close()
		return fmt.Errorf("define %s: %w", name, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("define %s: %w", name, err)
	}
	if _, err := s.runner.Run(ctx, "define", path); err != nil {
		return fmt.Errorf("virsh define %s failed (a name collision means the caller's state is wrong — no existence guard by contract): %w",
			name, err)
	}
	return nil
}

// buildDomainXML authors the CreateVM domain with go/libvirtxml:
//
//   - type kvm, q35 machine, BIOS/SeaBIOS boot (no <loader>/<nvram> —
//     cloud images boot fine, no Secure Boot to disable);
//   - memory (spec.MemoryBytes bytes, unit=b) with an EXPLICIT virtio balloon
//     and <currentMemory> equal to it. KVM has no automatic overcommit — the
//     balloon is the mechanism, and `asb resize --memory` is the trigger: a
//     resize raises the ceiling (setmaxmem) before the balloon target
//     (setmem), so a guest can grow without a recreate. Nothing reclaims idle
//     guest memory on its own here (that needs a host manager, which asb is
//     not), so the ceiling is what a host budgets against;
//   - <cpu mode='host-passthrough'/>: libvirt's default model is qemu64 — a
//     Pentium-era feature set (no SSE4.2/POPCNT/AVX) — on which modern
//     static binaries (bun/claude installer) BUSY-SPIN. The Hyper-V backend
//     exposes host CPU features by construction; host-passthrough is the
//     libvirt parity (local VMs — no live-migration portability concern);
//   - <on_reboot>restart</on_reboot>;
//   - the system disk = spec.DiskPath on virtio (target vda);
//   - the seed ISO as a SATA cdrom (target sda) iff spec.SeedISO != ""
//     (template build vs seedless clone dispatch);
//   - NICs from spec.NICs IN ORDER with deterministic MACs (role index =
//     slice index) and the virtio model — plus the ethN GUEST naming scheme
//     via the cloud-init libvirt fragments (net.ifnames=0 baked into grub at
//     template-build time: the clone-stable netplan matches the name "eth0",
//     Hyper-V's hv_netvsc default; virtio would otherwise land as ensX);
//   - serial + console on pty (the SSH/console channel);
//   - the qemu guest-agent virtio channel (org.qemu.guest_agent.0) — the
//     device the packaged qemu-guest-agent unit binds to; without it the
//     agent has nothing to open and the finalize-template assertion
//     (GuestAgentPackage) fails with systemctl's exit 3 (inactive);
//   - NOTHING else: no spice graphics, no USB controller/redirection, no
//     tablet — unused devices are QEMU CVE surface.
func buildDomainXML(spec virt.VMSpec) (string, error) {
	disks := []libvirtxml.DomainDisk{{
		Device: "disk",
		Driver: &libvirtxml.DomainDiskDriver{Name: "qemu", Type: "qcow2"},
		Source: &libvirtxml.DomainDiskSource{File: &libvirtxml.DomainDiskSourceFile{File: spec.DiskPath}},
		Target: &libvirtxml.DomainDiskTarget{Dev: "vda", Bus: "virtio"},
	}}
	if spec.SeedISO != "" {
		disks = append(disks, libvirtxml.DomainDisk{
			Device:   "cdrom",
			Driver:   &libvirtxml.DomainDiskDriver{Name: "qemu", Type: "raw"},
			Source:   &libvirtxml.DomainDiskSource{File: &libvirtxml.DomainDiskSourceFile{File: spec.SeedISO}},
			Target:   &libvirtxml.DomainDiskTarget{Dev: "sda", Bus: "sata"},
			ReadOnly: &libvirtxml.DomainDiskReadOnly{},
		})
	}

	interfaces := make([]libvirtxml.DomainInterface, 0, len(spec.NICs))
	for i, nic := range spec.NICs {
		interfaces = append(interfaces, libvirtxml.DomainInterface{
			MAC: &libvirtxml.DomainInterfaceMAC{Address: deterministicMAC(spec.Name, i)},
			Source: &libvirtxml.DomainInterfaceSource{
				Network: &libvirtxml.DomainInterfaceSourceNetwork{Network: nic.Network},
			},
			Model: &libvirtxml.DomainInterfaceModel{Type: "virtio"},
		})
	}

	zero := uint(0)
	// Nested virtualization on libvirt needs NO domain-XML change: the guest
	// sees VMX/SVM through <cpu mode='host-passthrough'/> exactly when the host
	// CPU exposes them, and its own kvm module then loads against the guest's
	// emulated VMX. NestedVirt is therefore carried on the spec for the
	// capability check (Service.NestedVirtSupported) and for the record, not to
	// alter this document.
	//
	// MAC spoofing (the Hyper-V side's inseparable partner) has no libvirt
	// counterpart to toggle: QEMU's virtio NICs do not filter source MACs, so
	// an inner VM's frames leave normally. The anti-spoof pinning asb applies
	// with clean-traffic is a different concern — it pins the GUEST's own MAC
	// per NIC, which stays correct for a nested host (the guest still sources
	// from its own MACs; only its inner VMs' frames differ, and those are
	// NATed by the nested gateway before they reach this plane).
	dom := &libvirtxml.Domain{
		Type:          "kvm",
		Name:          spec.Name,
		Memory:        &libvirtxml.DomainMemory{Value: uint(spec.MemoryBytes), Unit: "b"},
		CurrentMemory: &libvirtxml.DomainCurrentMemory{Value: uint(spec.MemoryBytes), Unit: "b"},
		VCPU:          &libvirtxml.DomainVCPU{Value: uint(spec.CPUs)},
		OS: &libvirtxml.DomainOS{
			Type:        &libvirtxml.DomainOSType{Arch: "x86_64", Machine: "q35", Type: "hvm"},
			BootDevices: []libvirtxml.DomainBootDevice{{Dev: "hd"}},
		},
		Features: &libvirtxml.DomainFeatureList{
			ACPI: &libvirtxml.DomainFeature{},
			APIC: &libvirtxml.DomainFeatureAPIC{},
		},
		OnReboot: "restart",
		CPU:      &libvirtxml.DomainCPU{Mode: "host-passthrough"},
		Devices: &libvirtxml.DomainDeviceList{
			Disks:      disks,
			Interfaces: interfaces,
			Serials: []libvirtxml.DomainSerial{{
				Source: &libvirtxml.DomainChardevSource{Pty: &libvirtxml.DomainChardevSourcePty{}},
				Target: &libvirtxml.DomainSerialTarget{Port: &zero},
			}},
			Consoles: []libvirtxml.DomainConsole{{
				Source: &libvirtxml.DomainChardevSource{Pty: &libvirtxml.DomainChardevSourcePty{}},
				Target: &libvirtxml.DomainConsoleTarget{Type: "serial", Port: &zero},
			}},
			Channels: []libvirtxml.DomainChannel{{
				Source: &libvirtxml.DomainChardevSource{UNIX: &libvirtxml.DomainChardevSourceUNIX{}},
				Target: &libvirtxml.DomainChannelTarget{
					VirtIO: &libvirtxml.DomainChannelTargetVirtIO{Name: "org.qemu.guest_agent.0"},
				},
			}},
			// An EXPLICIT virtio balloon. libvirt normally adds one implicitly,
			// but the balloon is the ONLY way this backend can change a guest's
			// memory after boot (setmem/setmaxmem ride it), so it is stated
			// rather than assumed.
			MemBalloon: &libvirtxml.DomainMemBalloon{Model: "virtio"},
			// An EXPLICIT VGA adapter. Without a <video> element libvirt adds
			// none, and a guest whose kernel cmdline carries `console=tty0`
			// (Kali's cloud image does) has no console device to bind: the
			// kernel resets before printing anything and the VM reboot-loops
			// (observed live — Kali's cloud kernel; Ubuntu's tolerates the
			// absence). A headless VGA costs nothing and is never displayed.
			Videos: []libvirtxml.DomainVideo{{
				Model: libvirtxml.DomainVideoModel{Type: "vga"},
			}},
		},
	}
	xml, err := dom.Marshal()
	if err != nil {
		return "", fmt.Errorf("author domain XML for %s: %w", spec.Name, err)
	}
	return xml, nil
}

// deterministicMAC derives the load-bearing stable MAC:
// three
// bytes of FNV-1a over (VM name, 0x00 separator, NIC role index as
// big-endian u16), rendered 52:54:00:xx:xx:xx. The same name+role ALWAYS
// yields the same MAC, which is why:
//
//   - SnapshotVMs is spawn-free: name → MAC → asb-mgmt lease line;
//   - the netplan push MAC-matches the NICs it configures;
//   - clean-traffic anti-spoof can pin the MAC in domain XML.
//
// The 52:54:00 prefix is QEMU's conventional unicast + locally-administered
// OUI (0x52: I/G bit clear, U/L bit set). Role index = index in spec.NICs
// ([0] = management). Same name on two hosts yields the same MACs — fine:
// duplicate names cannot coexist on one daemon (define fails first), and
// different daemons never share a bridge.
func deterministicMAC(vm string, nicIndex int) string {
	h := fnv.New64a()
	_, _ = h.Write([]byte(vm))
	_, _ = h.Write([]byte{0})
	var idx [2]byte
	binary.BigEndian.PutUint16(idx[:], uint16(nicIndex))
	_, _ = h.Write(idx[:])
	sum := h.Sum(nil)
	return fmt.Sprintf("52:54:00:%02x:%02x:%02x", sum[0], sum[1], sum[2])
}
