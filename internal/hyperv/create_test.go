// Focused tests for CreateVM's two
// dispatch contracts (build-template / create-vm arg shapes), DestroyVM's
// script body, and ListVMs' query shapes — argument construction asserted
// against the stub runner binary (service_test.go pattern). The artifact
// scripts load through a minimal MapFS (the stub never executes the body;
// it only captures argv), keeping this package's tests independent of the
// embedded tree.
package hyperv

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"asb/internal/artifacts"
	"asb/internal/virt"
)

// wireTestScripts points the artifact loader at minimal marker scripts and
// restores the unwired state afterwards (TestServiceLoudWithoutArtifactFS
// pins the loud no-FS error, so the FS must not leak).
func wireTestScripts(t *testing.T) {
	t.Helper()
	artifacts.SetFS(fstest.MapFS{
		"scripts/hyperv/create-vm.ps1":      {Data: []byte("# create-vm contract marker")},
		"scripts/hyperv/build-template.ps1": {Data: []byte("# build-template contract marker")},
	})
	t.Cleanup(func() { artifacts.SetFS(nil) })
}

func capturePath(t *testing.T, name string) string {
	t.Helper()
	return filepath.Join(t.TempDir(), name)
}

// TestCreateVMCloneArgumentShape pins the 11-arg create-vm.ps1 contract:
// name, differencing=true, parent, disk path, size, memory, cpus,
// NICs[0]=mgmt, NICs[1]=private, NICs[2:] comma-joined ("" when none),
// nested-virt — exactly the arg order vmfactory.Clone emits.
func TestCreateVMCloneArgumentShape(t *testing.T) {
	reset := SetRunnerBinaryForTests(stubBinary(t))
	t.Cleanup(reset)
	wireTestScripts(t)
	capPath := capturePath(t, "args")
	t.Setenv("HYPERV_TEST_ARGS", capPath)

	s := NewService(NewRunner())
	err := s.CreateVM(context.Background(), virt.VMSpec{
		Name:           "asb-sbx-x-abc123",
		DiskPath:       `C:\sb\default\sandbox.vhdx`,
		SourceDisk:     `C:\tpl\asb-sbx-template-abc.vhdx`,
		SourceDiskSize: 15 << 30,
		MemoryBytes:    16 << 30,
		CPUs:           8,
		NICs: []virt.NICSpec{
			{Network: "Default Switch"},
			{Network: "asb-priv-x"},
			{Network: "asb-egress"},
		},
	})
	if err != nil {
		t.Fatalf("CreateVM: %v", err)
	}
	raw, rerr := os.ReadFile(capPath)
	if rerr != nil {
		t.Fatalf("stub did not capture args: %v", rerr)
	}
	want := strings.Join([]string{
		Escape("asb-sbx-x-abc123"),
		Escape("true"),
		Escape(`C:\tpl\asb-sbx-template-abc.vhdx`),
		Escape(`C:\sb\default\sandbox.vhdx`),
		Escape("16106127360"),
		Escape("17179869184"),
		Escape("8"),
		Escape("Default Switch"),
		Escape("asb-priv-x"),
		Escape("asb-egress"),
		Escape("false"), // $11 NestedVirt: off by default
	}, "\n")
	if got := strings.ReplaceAll(string(raw), "\r\n", "\n"); got != want {
		t.Errorf("create-vm args mismatch:\n got %q\nwant %q", got, want)
	}
}

// TestCreateVMCloneNestedArgShape pins the nested-virt argument: the 11th
// positional is "true" exactly when the spec asks for nested virtualization.
// The script is the only place the Hyper-V processor/NIC toggles are authored,
// so this test is what keeps the flag from silently defaulting off.
func TestCreateVMCloneNestedArgShape(t *testing.T) {
	reset := SetRunnerBinaryForTests(stubBinary(t))
	t.Cleanup(reset)
	wireTestScripts(t)
	capPath := capturePath(t, "args")
	t.Setenv("HYPERV_TEST_ARGS", capPath)

	s := NewService(NewRunner())
	if err := s.CreateVM(context.Background(), virt.VMSpec{
		Name:           "asb-sbx-x-abc123",
		DiskPath:       `C:\sb\default\sandbox.vhdx`,
		SourceDisk:     `C:\tpl\asb-sbx-template-abc.vhdx`,
		SourceDiskSize: 15 << 30,
		MemoryBytes:    16 << 30,
		CPUs:           8,
		NICs: []virt.NICSpec{
			{Network: "Default Switch"},
			{Network: "asb-priv-x"},
		},
		NestedVirt: true,
	}); err != nil {
		t.Fatalf("CreateVM: %v", err)
	}
	raw, rerr := os.ReadFile(capPath)
	if rerr != nil {
		t.Fatalf("stub did not capture args: %v", rerr)
	}
	args := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
	if len(args) < 11 {
		t.Fatalf("create-vm got %d args, want 11: %q", len(args), args)
	}
	if args[10] != "true" {
		t.Errorf("nested-virt arg (%d) = %q, want \"true\"", 11, args[10])
	}
}

// TestCreateVMNestedUnsupportedFailsLoud pins the failure mode: a host that
// cannot expose virtualization extensions must REFUSE the create rather than
// boot a guest whose inner hypervisor will never start. A silent downgrade
// would surface much later, as a mystery inside the sandbox.
func TestCreateVMNestedUnsupportedFailsLoud(t *testing.T) {
	reset := SetRunnerBinaryForTests(stubBinary(t))
	t.Cleanup(reset)
	wireTestScripts(t)
	t.Setenv("HYPERV_TEST_NO_NESTED", "1")

	s := NewService(NewRunner())
	err := s.CreateVM(context.Background(), virt.VMSpec{
		Name:           "asb-sbx-x-abc123",
		DiskPath:       `C:\sb\default\sandbox.vhdx`,
		SourceDisk:     `C:\tpl\asb-sbx-template-abc.vhdx`,
		SourceDiskSize: 15 << 30,
		MemoryBytes:    16 << 30,
		CPUs:           8,
		NICs: []virt.NICSpec{
			{Network: "Default Switch"},
			{Network: "asb-priv-x"},
		},
		NestedVirt: true,
	})
	if err == nil {
		t.Fatal("CreateVM with NestedVirt on an unsupported host: want error, got nil")
	}
	if !strings.Contains(err.Error(), "cannot expose it") {
		t.Errorf("error should name the unsupported capability, got: %v", err)
	}
}

// TestCreateVMTemplateArgumentShape pins the 7-arg build-template.ps1
// contract (name, base, template vhdx, size, memory, cpus, seed ISO).
func TestCreateVMTemplateArgumentShape(t *testing.T) {
	reset := SetRunnerBinaryForTests(stubBinary(t))
	t.Cleanup(reset)
	wireTestScripts(t)
	capPath := capturePath(t, "args")
	t.Setenv("HYPERV_TEST_ARGS", capPath)

	s := NewService(NewRunner())
	err := s.CreateVM(context.Background(), virt.VMSpec{
		Name:           "asb-sbx-template-abc",
		DiskPath:       `C:\tpl\asb-sbx-template-abc.vhdx`,
		SourceDisk:     `C:\base\noble-server-cloudimg-amd64.vhdx`,
		SourceDiskSize: 15 << 30,
		MemoryBytes:    2 << 30,
		CPUs:           2,
		SeedISO:        `C:\tpl\asb-sbx-template-abc-seed.iso`,
		NICs:           []virt.NICSpec{{Network: "Default Switch"}},
	})
	if err != nil {
		t.Fatalf("CreateVM: %v", err)
	}
	raw, rerr := os.ReadFile(capPath)
	if rerr != nil {
		t.Fatalf("stub did not capture args: %v", rerr)
	}
	want := strings.Join([]string{
		Escape("asb-sbx-template-abc"),
		Escape(`C:\base\noble-server-cloudimg-amd64.vhdx`),
		Escape(`C:\tpl\asb-sbx-template-abc.vhdx`),
		Escape("16106127360"),
		Escape("2147483648"),
		Escape("2"),
		Escape(`C:\tpl\asb-sbx-template-abc-seed.iso`),
	}, "\n")
	if got := strings.ReplaceAll(string(raw), "\r\n", "\n"); got != want {
		t.Errorf("build-template args mismatch:\n got %q\nwant %q", got, want)
	}
}

// TestCreateVMRejectsTooFewNICs: the clone contract needs [mgmt, private]
// at minimum — a wiring bug must fail loudly, not emit empty switch names.
func TestCreateVMRejectsTooFewNICs(t *testing.T) {
	s := NewService(NewRunner())
	err := s.CreateVM(context.Background(), virt.VMSpec{Name: "x", NICs: []virt.NICSpec{{Network: "Default Switch"}}})
	if err == nil || !strings.Contains(err.Error(), "at least [management, private] NICs") {
		t.Errorf("want loud NIC-count error, got %v", err)
	}
}

// TestDestroyVMScriptBody pins the exact force-stop + remove body the
// template-failure and sweep paths share.
func TestDestroyVMScriptBody(t *testing.T) {
	reset := SetRunnerBinaryForTests(stubBinary(t))
	t.Cleanup(reset)
	bodyPath := capturePath(t, "body")
	t.Setenv("HYPERV_TEST_BODY", bodyPath)

	s := NewService(NewRunner())
	if err := s.DestroyVM(context.Background(), "asb-sbx-template-abc"); err != nil {
		t.Fatalf("DestroyVM: %v", err)
	}
	raw, rerr := os.ReadFile(bodyPath)
	if rerr != nil {
		t.Fatalf("stub did not capture body: %v", rerr)
	}
	want := "Stop-VM -Name 'asb-sbx-template-abc' -TurnOff -Force -ErrorAction SilentlyContinue; " +
		"Remove-VM -Name 'asb-sbx-template-abc' -Force -ErrorAction SilentlyContinue"
	if !strings.Contains(string(raw), want) {
		t.Errorf("DestroyVM body mismatch:\n got %q\nwant substring %q", string(raw), want)
	}
}

// TestListVMsAllAndPrefix pins both query shapes: "" = the sweep's exact
// all-VMs script; a prefix = the orphan scan's
// wildcard shape.
func TestListVMsAllAndPrefix(t *testing.T) {
	reset := SetRunnerBinaryForTests(stubBinary(t))
	t.Cleanup(reset)
	s := NewService(NewRunner())

	vmsPath := writeFile(t, "asb-sbx-template-old\n\nasb-gw-template-new\n")
	t.Setenv("HYPERV_TEST_VMS", vmsPath)
	bodyPath := capturePath(t, "body")
	t.Setenv("HYPERV_TEST_BODY", bodyPath)

	names, err := s.ListVMs(context.Background(), "")
	if err != nil {
		t.Fatalf("ListVMs(all): %v", err)
	}
	if len(names) != 2 || names[0] != "asb-sbx-template-old" || names[1] != "asb-gw-template-new" {
		t.Errorf("all-names = %v", names)
	}
	raw, _ := os.ReadFile(bodyPath)
	if !strings.Contains(string(raw), "Get-VM | ForEach-Object { Write-Output $_.Name }") {
		t.Errorf("all-VMs query shape drifted: %q", string(raw))
	}

	bodyPath2 := capturePath(t, "body2")
	t.Setenv("HYPERV_TEST_BODY", bodyPath2)
	names, err = s.ListVMs(context.Background(), "asb-sbx-x-")
	if err != nil {
		t.Fatalf("ListVMs(prefix): %v", err)
	}
	_ = names
	raw, _ = os.ReadFile(bodyPath2)
	if !strings.Contains(string(raw), "Get-VM -Name 'asb-sbx-x-*' -ErrorAction SilentlyContinue | ForEach-Object { Write-Output $_.Name }") {
		t.Errorf("prefix query shape wrong: %q", string(raw))
	}
}
