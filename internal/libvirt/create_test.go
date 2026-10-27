// Create-side tests: the grow-only guard, the CreateVM spawn sequence,
// and the domain XML shape — the XML is authored by buildDomainXML (a pure
// function) and asserted by UNMARSHALLING it back through libvirtxml (no
// string matching on markup). The deterministic MACs get their own
// stability/uniqueness/shape tests: they are load-bearing for
// SnapshotVMs and the netplan push.
package libvirt

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"asb/internal/virt"
	"libvirt.org/go/libvirtxml"
)

// testSpec is the realistic 3-NIC gateway clone (NICs [mgmt, priv, egress]).
func testSpec() virt.VMSpec {
	return virt.VMSpec{
		Name:           "asb-gw-x-abc123",
		DiskPath:       "/var/lib/libvirt/asb/clones/asb-gw-x-abc123.qcow2",
		SourceDisk:     "/var/lib/libvirt/asb/templates/asb-gw-template-abc.qcow2",
		SourceDiskSize: 15 << 30,
		MemoryBytes:    16 << 30,
		CPUs:           8,
		NICs: []virt.NICSpec{
			{Network: "asb-mgmt"},
			{Network: "asb-priv-7"},
			{Network: "asb-egress"},
		},
	}
}

// TestDeterministicMACStability: same (name, role) ALWAYS → same MAC;
// different name or role → different MAC. This is the GetNicMAC
// contract (MACs are assigned deterministically at clone time).
func TestDeterministicMACStability(t *testing.T) {
	a := deterministicMAC("asb-sbx-x-abc123", 0)
	if a != deterministicMAC("asb-sbx-x-abc123", 0) {
		t.Fatal("same inputs must yield the same MAC (spawn-free lease lookup depends on it)")
	}
	if a == deterministicMAC("asb-sbx-y-abc123", 0) {
		t.Error("different name must yield a different MAC")
	}
	if a == deterministicMAC("asb-sbx-x-abc123", 1) {
		t.Error("different NIC role must yield a different MAC")
	}
}

// TestDeterministicMACShape: 52:54:00 (QEMU's unicast + locally-
// administered prefix: I/G bit clear, U/L bit set), lowercase hex, valid
// MAC syntax per net.ParseMAC.
func TestDeterministicMACShape(t *testing.T) {
	for i := 0; i < 50; i++ {
		mac := deterministicMAC(fmt.Sprintf("asb-sbx-shape-%d", i), i%3)
		if !strings.HasPrefix(mac, "52:54:00:") {
			t.Fatalf("mac %q lacks the 52:54:00 OUI", mac)
		}
		if len(mac) != 17 || mac != strings.ToLower(mac) {
			t.Fatalf("mac %q is not 17-char lowercase", mac)
		}
		parsed, err := net.ParseMAC(mac)
		if err != nil {
			t.Fatalf("mac %q does not parse: %v", mac, err)
		}
		if parsed[0]&0x01 != 0 {
			t.Fatalf("mac %q is multicast (I/G bit set)", mac)
		}
		if parsed[0]&0x02 == 0 {
			t.Fatalf("mac %q is universally administered (U/L bit clear)", mac)
		}
	}
}

// TestDeterministicMACUniqueness: no collisions across a realistic name
// set (sandbox/gateway pairs + templates) × the three NIC roles.
func TestDeterministicMACUniqueness(t *testing.T) {
	seen := map[string]string{}
	for i := 0; i < 100; i++ {
		names := []string{
			fmt.Sprintf("asb-sbx-%04d-abc123", i),
			fmt.Sprintf("asb-gw-%04d-abc123", i),
			fmt.Sprintf("asb-sbx-template-%04d", i),
		}
		for _, n := range names {
			for role := 0; role < 3; role++ {
				mac := deterministicMAC(n, role)
				if prev, ok := seen[mac]; ok {
					t.Fatalf("MAC collision %s: %s vs %s", mac, prev, n)
				}
				seen[mac] = n
			}
		}
	}
}

// TestBuildDomainXML: unmarshal the marshalled XML and assert the
// load-bearing elements — kvm/q35/BIOS (no loader, no nvram device), fixed
// memory+vcpus, on_reboot restart, virtio disk with the overlay path, NICs
// in spec order with deterministic MACs, serial+console pty, and NOTHING
// else (no spice, no USB, no tablet — unused devices are QEMU CVE surface).
func TestBuildDomainXML(t *testing.T) {
	spec := testSpec()
	var dom libvirtxml.Domain
	if err := dom.Unmarshal(mustXML(t, spec)); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	if dom.Type != "kvm" {
		t.Errorf("domain type = %q, want kvm", dom.Type)
	}
	if dom.Name != spec.Name {
		t.Errorf("name = %q, want %q", dom.Name, spec.Name)
	}
	if dom.Memory == nil || dom.Memory.Value != uint(spec.MemoryBytes) || dom.Memory.Unit != "b" {
		t.Errorf("memory wrong: %+v (want %d bytes)", dom.Memory, spec.MemoryBytes)
	}
	// The balloon pair: currentMemory pins what the guest boots with, and the
	// virtio balloon is the only mechanism this backend can change memory with
	// after boot (setmem/setmaxmem).
	if dom.CurrentMemory == nil || dom.CurrentMemory.Value != uint(spec.MemoryBytes) || dom.CurrentMemory.Unit != "b" {
		t.Errorf("currentMemory wrong: %+v (want %d bytes)", dom.CurrentMemory, spec.MemoryBytes)
	}
	if dom.Devices == nil || dom.Devices.MemBalloon == nil || dom.Devices.MemBalloon.Model != "virtio" {
		t.Errorf("no virtio memballoon element (setmem/setmaxmem need it)")
	}
	if dom.VCPU == nil || dom.VCPU.Value != uint(spec.CPUs) {
		t.Errorf("vcpus wrong: %+v (want %d)", dom.VCPU, spec.CPUs)
	}
	if dom.OS == nil || dom.OS.Type == nil {
		t.Fatal("no os/type element")
	}
	if dom.OS.Type.Type != "hvm" || dom.OS.Type.Arch != "x86_64" || dom.OS.Type.Machine != "q35" {
		t.Errorf("os/type wrong: %+v (want hvm/x86_64/q35 — BIOS boot)", dom.OS.Type)
	}
	if dom.OS.Loader != nil || dom.OS.NVRam != nil {
		t.Errorf("BIOS boot must have NO loader/nvram: %+v %+v", dom.OS.Loader, dom.OS.NVRam)
	}
	if len(dom.OS.BootDevices) != 1 || dom.OS.BootDevices[0].Dev != "hd" {
		t.Errorf("boot devices wrong: %+v", dom.OS.BootDevices)
	}
	if dom.OnReboot != "restart" {
		t.Errorf("on_reboot = %q, want restart", dom.OnReboot)
	}
	if dom.Features == nil || dom.Features.ACPI == nil || dom.Features.APIC == nil {
		t.Errorf("acpi/apic features missing: %+v", dom.Features)
	}

	// exactly ONE disk (no SeedISO → no cdrom), virtio, overlay path
	disks := dom.Devices.Disks
	if len(disks) != 1 {
		t.Fatalf("want 1 disk (seedless clone), got %d", len(disks))
	}
	d := disks[0]
	if d.Device != "disk" || d.Target == nil || d.Target.Dev != "vda" || d.Target.Bus != "virtio" {
		t.Errorf("system disk wrong: device=%q target=%+v", d.Device, d.Target)
	}
	if d.Source == nil || d.Source.File == nil || d.Source.File.File != spec.DiskPath {
		t.Errorf("disk source wrong: %+v (want file %s)", d.Source, spec.DiskPath)
	}
	if d.Driver == nil || d.Driver.Name != "qemu" || d.Driver.Type != "qcow2" {
		t.Errorf("disk driver wrong: %+v", d.Driver)
	}

	// NICs: spec order, network sources, virtio, deterministic MACs
	if len(dom.Devices.Interfaces) != 3 {
		t.Fatalf("want 3 interfaces, got %d", len(dom.Devices.Interfaces))
	}
	for i, nic := range dom.Devices.Interfaces {
		if nic.MAC == nil || nic.MAC.Address != deterministicMAC(spec.Name, i) {
			t.Errorf("interface %d MAC wrong: %+v (want %s)", i, nic.MAC, deterministicMAC(spec.Name, i))
		}
		if nic.Source == nil || nic.Source.Network == nil || nic.Source.Network.Network != spec.NICs[i].Network {
			t.Errorf("interface %d source wrong: %+v (want network %s)", i, nic.Source, spec.NICs[i].Network)
		}
		if nic.Model == nil || nic.Model.Type != "virtio" {
			t.Errorf("interface %d model wrong: %+v", i, nic.Model)
		}
	}

	// serial + console pty (the console channel)
	if len(dom.Devices.Serials) != 1 || dom.Devices.Serials[0].Target == nil ||
		dom.Devices.Serials[0].Target.Port == nil || *dom.Devices.Serials[0].Target.Port != 0 {
		t.Errorf("serial wrong: %+v", dom.Devices.Serials)
	}
	if len(dom.Devices.Consoles) != 1 || dom.Devices.Consoles[0].Target == nil ||
		dom.Devices.Consoles[0].Target.Type != "serial" {
		t.Errorf("console wrong: %+v", dom.Devices.Consoles)
	}

	// host-passthrough CPU (libvirt's default qemu64 model lacks the
	// feature set modern static binaries need; Hyper-V exposes host features
	// by construction - this is the parity element) and the qemu guest-agent
	// virtio channel (the device the packaged qemu-guest-agent unit binds to
	// - without it the finalize-template assertion fails with systemctl 3).
	if dom.CPU == nil || dom.CPU.Mode != "host-passthrough" {
		t.Errorf("cpu mode wrong: %+v (want host-passthrough)", dom.CPU)
	}
	if len(dom.Devices.Channels) != 1 || dom.Devices.Channels[0].Target == nil ||
		dom.Devices.Channels[0].Target.VirtIO == nil ||
		dom.Devices.Channels[0].Target.VirtIO.Name != "org.qemu.guest_agent.0" {
		t.Errorf("guest-agent channel wrong: %+v", dom.Devices.Channels)
	}

	// no spice graphics, no USB redirection, no tablet, no nvram device
	if len(dom.Devices.Graphics) != 0 {
		t.Errorf("graphics must be absent, got %+v", dom.Devices.Graphics)
	}
	if len(dom.Devices.Inputs) != 0 {
		t.Errorf("input devices (tablet) must be absent, got %+v", dom.Devices.Inputs)
	}
	if len(dom.Devices.RedirDevs) != 0 || len(dom.Devices.Hubs) != 0 || len(dom.Devices.Smartcards) != 0 {
		t.Errorf("USB redirection/hubs/smartcards must be absent: %+v", dom.Devices)
	}
	if dom.Devices.NVRAM != nil {
		t.Errorf("nvram device must be absent (BIOS boot): %+v", dom.Devices.NVRAM)
	}
}

// TestBuildDomainXMLSeedISO: SeedISO set → template build — the cidata ISO
// rides as a SATA cdrom (readonly, sda) next to the system disk.
func TestBuildDomainXMLSeedISO(t *testing.T) {
	spec := testSpec()
	spec.SeedISO = "/var/lib/libvirt/asb/templates/asb-sbx-template-abc-seed.iso"
	var dom libvirtxml.Domain
	if err := dom.Unmarshal(mustXML(t, spec)); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	disks := dom.Devices.Disks
	if len(disks) != 2 {
		t.Fatalf("want 2 disks (system + seed cdrom), got %d", len(disks))
	}
	cd := disks[1]
	if cd.Device != "cdrom" {
		t.Errorf("second disk device = %q, want cdrom", cd.Device)
	}
	if cd.Source == nil || cd.Source.File == nil || cd.Source.File.File != spec.SeedISO {
		t.Errorf("cdrom source wrong: %+v (want %s)", cd.Source, spec.SeedISO)
	}
	if cd.Target == nil || cd.Target.Dev != "sda" || cd.Target.Bus != "sata" {
		t.Errorf("cdrom target wrong: %+v (want sda/sata)", cd.Target)
	}
	if cd.ReadOnly == nil {
		t.Error("cdrom must be readonly")
	}

	// the template path carries the SAME load-bearing elements as the clone
	// (asserted on both spec shapes): host-passthrough CPU + guest-agent
	// channel - the finalize-template sequence depends on both.
	if dom.CPU == nil || dom.CPU.Mode != "host-passthrough" {
		t.Errorf("cpu mode wrong: %+v (want host-passthrough)", dom.CPU)
	}
	if len(dom.Devices.Channels) != 1 || dom.Devices.Channels[0].Target == nil ||
		dom.Devices.Channels[0].Target.VirtIO == nil ||
		dom.Devices.Channels[0].Target.VirtIO.Name != "org.qemu.guest_agent.0" {
		t.Errorf("guest-agent channel wrong: %+v", dom.Devices.Channels)
	}
}

// TestCreateVMSequence pins the whole happy-path spawn sequence (the
// CreateVM contract): qemu-img info (the grow-only guard) → qemu-img create
// with the exact -b/-F overlay argv → virsh define → start → domstate
// polls. The absence of any existence-guard call before define is the
// fail-loud contract.
func TestCreateVMSequence(t *testing.T) {
	s := stubService(t)
	spec := testSpec()

	logPath := stubLog(t)
	t.Setenv("LIBVIRT_TEST_LOG", logPath)
	t.Setenv("LIBVIRT_TEST_DOMSTATE", stubFile(t, "state.txt", "running\n"))
	t.Setenv("LIBVIRT_TEST_QEMUINFO", stubFile(t, "info.json",
		`{"virtual-size": 10737418240, "filename": "parent.qcow2", "format": "qcow2"}`))
	spec.StartTimeout = 5 * time.Second

	if err := s.CreateVM(context.Background(), spec); err != nil {
		t.Fatalf("CreateVM: %v", err)
	}
	lines := readLog(t, logPath)
	if len(lines) != 5 {
		t.Fatalf("expected 5 invocations (info, create, define, start, domstate), got %d: %v", len(lines), lines)
	}
	if want := "info --output=json " + spec.SourceDisk; lines[0] != want {
		t.Errorf("guard argv = %q, want %q", lines[0], want)
	}
	if want := "create -f qcow2 -b " + spec.SourceDisk + " -F qcow2 " + spec.DiskPath + " 16106127360"; lines[1] != want {
		t.Errorf("overlay create argv = %q, want %q", lines[1], want)
	}
	if !strings.HasPrefix(lines[2], "-c qemu:///system define ") || !strings.HasSuffix(lines[2], ".xml") {
		t.Errorf("define argv = %q (want the -c pair + define <tempfile>)", lines[2])
	}
	if lines[3] != "-c qemu:///system start "+spec.Name {
		t.Errorf("start argv = %q", lines[3])
	}
	if lines[4] != "-c qemu:///system domstate "+spec.Name {
		t.Errorf("wait argv = %q", lines[4])
	}
}

// TestCreateVMGrowOnlyGuard: SourceDiskSize below the parent's virtual
// size refuses (create-vm.ps1 semantics — "Disks are grow-only") BEFORE
// any overlay/define spawn; an unreadable parent is equally loud.
func TestCreateVMGrowOnlyGuard(t *testing.T) {
	s := stubService(t)
	spec := testSpec()

	logPath := stubLog(t)
	t.Setenv("LIBVIRT_TEST_LOG", logPath)
	t.Setenv("LIBVIRT_TEST_QEMUINFO", stubFile(t, "info.json", `{"virtual-size": 10737418240}`))
	spec.SourceDiskSize = 5 << 30 // 5 GiB < the parent's 10 GiB

	err := s.CreateVM(context.Background(), spec)
	if err == nil || !strings.Contains(err.Error(), "grow-only") ||
		!strings.Contains(err.Error(), "5368709120") || !strings.Contains(err.Error(), "10737418240") {
		t.Errorf("want grow-only refusal naming both sizes, got %v", err)
	}
	if lines := readLog(t, logPath); len(lines) != 1 || !strings.HasPrefix(lines[0], "info ") {
		t.Errorf("guard must fire before any create/define: %v", lines)
	}

	// qemu-img failure → loud parent-disk-check error, never a proceed
	t.Setenv("LIBVIRT_TEST_FAIL", "info")
	if err := s.CreateVM(context.Background(), spec); err == nil || !strings.Contains(err.Error(), "parent disk check") {
		t.Errorf("unreadable parent must fail loudly, got %v", err)
	}
}

// TestCreateVMBudget: start-wait bounded by spec.StartTimeout (0 → the 300 s
// default — pinned via the constant, not by burning wall time).
func TestCreateVMBudget(t *testing.T) {
	s := stubService(t)
	spec := testSpec()
	spec.StartTimeout = 15 * time.Millisecond
	t.Setenv("LIBVIRT_TEST_DOMSTATE", stubFile(t, "state.txt", "paused\n"))
	t.Setenv("LIBVIRT_TEST_QEMUINFO", stubFile(t, "info.json", `{"virtual-size": 10737418240}`))
	err := s.CreateVM(context.Background(), spec)
	if err == nil || !strings.Contains(err.Error(), "did not reach running") {
		t.Errorf("want StartTimeout budget error, got %v", err)
	}
}

// TestCreateVMDefineFailsLoudly: a name collision surfaces virsh's define
// error with the fail-loud hint — no existence guard by contract (asserted
// in TestCreateVMSequence: nothing is queried before define).
func TestCreateVMDefineFailsLoudly(t *testing.T) {
	s := stubService(t)
	spec := testSpec()
	t.Setenv("LIBVIRT_TEST_QEMUINFO", stubFile(t, "info.json", `{"virtual-size": 10737418240}`))
	t.Setenv("LIBVIRT_TEST_FAIL", "define")
	t.Setenv("LIBVIRT_TEST_ERRMSG", "error: operation failed: domain 'asb-gw-x-abc123' already exists with uuid ...")
	err := s.CreateVM(context.Background(), spec)
	if err == nil || !strings.Contains(err.Error(), "virsh define") || !strings.Contains(err.Error(), "no existence guard") {
		t.Errorf("want loud define failure, got %v", err)
	}
}

// mustXML builds the spec's domain XML or fails the test.
func mustXML(t *testing.T, spec virt.VMSpec) string {
	t.Helper()
	xml, err := buildDomainXML(spec)
	if err != nil {
		t.Fatalf("buildDomainXML: %v", err)
	}
	return xml
}

// templateSpec is the build-template shape the vmfactory authors (build.go):
// base-disk overlay + seed ISO + NO NICs (the Hyper-V build-template.ps1
// pins the Default-Switch NIC inside the script, so the spec never carries
// one - the libvirt backend must add the mgmt plane itself).
func templateSpec() virt.VMSpec {
	spec := testSpec()
	spec.SeedISO = "/var/lib/libvirt/asb/sandboxes/.templates/asb-sbx-template-abc-seed.iso"
	spec.NICs = nil
	return spec
}

// TestCreateVMTemplateBuildAddsMgmtNIC pins the SeedISO-and-no-NICs auto-NIC
// (template-build parity): the mgmt NETWORK is ensured (net-info absent
// leg: net-define + net-autostart + net-start) BEFORE the define - a domain
// referencing an undefined network fails at define time - and the defined
// domain carries exactly ONE interface, on asb-mgmt, with the role-0
// deterministic MAC (the DHCP channel WaitSSH/WaitCloudInit ride).
func TestCreateVMTemplateBuildAddsMgmtNIC(t *testing.T) {
	s := stubService(t)
	spec := templateSpec()

	logPath := stubLog(t)
	capture := filepath.Join(t.TempDir(), "defined.xml")
	t.Setenv("LIBVIRT_TEST_LOG", logPath)
	t.Setenv("LIBVIRT_TEST_CAPTURE_DEFINE", capture)
	t.Setenv("LIBVIRT_TEST_FAIL", "net-info")
	t.Setenv("LIBVIRT_TEST_ERRMSG", "error: Network not found: no network with matching name 'asb-mgmt'")
	t.Setenv("LIBVIRT_TEST_QEMUINFO", stubFile(t, "info.json",
		`{"virtual-size": 10737418240, "filename": "parent.qcow2", "format": "qcow2"}`))
	t.Setenv("LIBVIRT_TEST_DOMSTATE", stubFile(t, "state.txt", "running\n"))
	spec.StartTimeout = 5 * time.Second

	if err := s.CreateVM(context.Background(), spec); err != nil {
		t.Fatalf("CreateVM: %v", err)
	}
	lines := readLog(t, logPath)
	if len(lines) != 9 {
		t.Fatalf("expected 9 invocations (net-info, net-define, net-autostart, net-start, info, create, define, start, domstate), got %d: %v", len(lines), lines)
	}
	if lines[0] != "-c qemu:///system net-info asb-mgmt" {
		t.Errorf("net probe argv = %q", lines[0])
	}
	if !strings.HasPrefix(lines[1], "-c qemu:///system net-define ") {
		t.Errorf("net define argv = %q", lines[1])
	}
	if lines[2] != "-c qemu:///system net-autostart asb-mgmt" {
		t.Errorf("net-autostart argv = %q", lines[2])
	}
	if lines[3] != "-c qemu:///system net-start asb-mgmt" {
		t.Errorf("net-start argv = %q", lines[3])
	}
	if want := "info --output=json " + spec.SourceDisk; lines[4] != want {
		t.Errorf("guard argv = %q, want %q", lines[4], want)
	}
	if !strings.HasPrefix(lines[6], "-c qemu:///system define ") {
		t.Errorf("define argv = %q", lines[6])
	}

	// the defined domain: exactly one NIC - the mgmt plane, role-0 MAC.
	raw, err := os.ReadFile(capture)
	if err != nil {
		t.Fatalf("captured define XML: %v", err)
	}
	var dom libvirtxml.Domain
	if err := dom.Unmarshal(string(raw)); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(dom.Devices.Interfaces) != 1 {
		t.Fatalf("want 1 auto-added interface, got %d: %+v", len(dom.Devices.Interfaces), dom.Devices.Interfaces)
	}
	nic := dom.Devices.Interfaces[0]
	if nic.Source == nil || nic.Source.Network == nil || nic.Source.Network.Network != mgmtNetworkName {
		t.Errorf("auto NIC source wrong: %+v (want network %s)", nic.Source, mgmtNetworkName)
	}
	if nic.MAC == nil || nic.MAC.Address != deterministicMAC(spec.Name, 0) {
		t.Errorf("auto NIC MAC wrong: %+v (want %s)", nic.MAC, deterministicMAC(spec.Name, 0))
	}
	// the seed ISO rides the auto-NIC spec too (the cdrom shape).
	found := false
	for _, d := range dom.Devices.Disks {
		if d.Device == "cdrom" {
			found = true
		}
	}
	if !found {
		t.Error("seed cdrom missing from the template-build domain")
	}
}

// TestCreateVMTemplateBuildKeepsExplicitNICs: a SeedISO spec that DOES
// carry NICs is authored verbatim (no silent append) - the auto-add is a
// default, not a merge - and the mgmt network is still ensured first.
func TestCreateVMTemplateBuildKeepsExplicitNICs(t *testing.T) {
	s := stubService(t)
	spec := templateSpec()
	spec.NICs = []virt.NICSpec{{Network: "asb-mgmt"}, {Network: "asb-priv-7"}}

	logPath := stubLog(t)
	capture := filepath.Join(t.TempDir(), "defined.xml")
	t.Setenv("LIBVIRT_TEST_LOG", logPath)
	t.Setenv("LIBVIRT_TEST_CAPTURE_DEFINE", capture)
	t.Setenv("LIBVIRT_TEST_FAIL", "net-info")
	t.Setenv("LIBVIRT_TEST_ERRMSG", "error: Network not found: no network with matching name 'asb-mgmt'")
	t.Setenv("LIBVIRT_TEST_QEMUINFO", stubFile(t, "info.json", `{"virtual-size": 10737418240}`))
	t.Setenv("LIBVIRT_TEST_DOMSTATE", stubFile(t, "state.txt", "running\n"))
	spec.StartTimeout = 5 * time.Second

	if err := s.CreateVM(context.Background(), spec); err != nil {
		t.Fatalf("CreateVM: %v", err)
	}
	lines := readLog(t, logPath)
	if len(lines) != 9 {
		t.Fatalf("expected 9 invocations, got %d: %v", len(lines), lines)
	}
	raw, err := os.ReadFile(capture)
	if err != nil {
		t.Fatalf("captured define XML: %v", err)
	}
	var dom libvirtxml.Domain
	if err := dom.Unmarshal(string(raw)); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(dom.Devices.Interfaces) != 2 {
		t.Fatalf("want the 2 explicit interfaces verbatim, got %d", len(dom.Devices.Interfaces))
	}
	for i, want := range spec.NICs {
		if dom.Devices.Interfaces[i].Source.Network.Network != want.Network {
			t.Errorf("interface %d = %q, want %q (verbatim NIC order)",
				i, dom.Devices.Interfaces[i].Source.Network.Network, want.Network)
		}
	}
}
