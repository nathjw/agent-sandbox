// Dynamic memory is the ONLY memory mode on Hyper-V: create-vm.ps1 and
// build-template.ps1 enable it (startup = minimum = the requested size, maximum
// double), ApplySizing keeps that shape, and the one exception is nested
// virtualization — Hyper-V rejects dynamic memory together with exposed
// virtualization extensions, so a nested sandbox keeps fixed memory.
package hyperv

import (
	"context"
	"io/fs"
	"strings"
	"testing"

	asb "asb"
)

// The two scripts that create VMs must enable dynamic memory with the
// documented shape; neither may leave the fixed-memory call on the default
// path.
func TestScriptsEnableDynamicMemory(t *testing.T) {
	root := asb.ArtifactFS()
	for _, name := range []string{"scripts/hyperv/create-vm.ps1", "scripts/hyperv/build-template.ps1"} {
		raw, err := fs.ReadFile(root, name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		body := string(raw)
		want := "-DynamicMemoryEnabled $true -StartupBytes $MemoryBytes -MinimumBytes $MemoryBytes -MaximumBytes ($MemoryBytes * 2)"
		if !strings.Contains(body, want) {
			t.Errorf("%s does not enable dynamic memory with the documented shape (%q)", name, want)
		}
		if strings.Contains(body, "-DynamicMemoryEnabled $false -StartupBytes $MemoryBytes | Out-Null\nSet-VMProcessor -VMName $LiveName") {
			t.Errorf("%s still sets fixed memory on the default path", name)
		}
	}
}

// The nested path is the exception: Hyper-V refuses dynamic memory with
// exposed virtualization extensions, so create-vm.ps1 must fall back to fixed
// memory there — and only there.
func TestCreateVMNestedDisablesDynamicMemory(t *testing.T) {
	raw, err := fs.ReadFile(asb.ArtifactFS(), "scripts/hyperv/create-vm.ps1")
	if err != nil {
		t.Fatal(err)
	}
	body := string(raw)
	nestedAt := strings.Index(body, "$NestedVirt -eq 'true'")
	if nestedAt < 0 {
		t.Fatal("create-vm.ps1 has no nested branch")
	}
	tail := body[nestedAt:]
	fixedAt := strings.Index(tail, "-DynamicMemoryEnabled $false")
	if fixedAt < 0 {
		t.Fatal("the nested branch must fall back to fixed memory (Hyper-V rejects dynamic memory with exposed extensions)")
	}
	// the fixed-memory call must come BEFORE the extensions are exposed: the
	// memory mode and the processor setting are validated together
	extAt := strings.Index(tail, "ExposeVirtualizationExtensions")
	if extAt < 0 || fixedAt > extAt {
		t.Error("the fixed-memory fallback must precede Set-VMProcessor -ExposeVirtualizationExtensions")
	}
	// and the fallback must not leak into the non-nested path
	head := body[:nestedAt]
	if strings.Contains(head, "-DynamicMemoryEnabled $false") {
		t.Error("the default (non-nested) path must never disable dynamic memory")
	}
}

// ApplySizing keeps the create-time shape: startup = minimum = requested,
// maximum double. A resize must not silently downgrade the VM to fixed memory.
func TestApplySizingKeepsDynamicMemory(t *testing.T) {
	reset := SetRunnerBinaryForTests(stubBinary(t))
	t.Cleanup(reset)
	t.Setenv("HYPERV_TEST_VHD", writeFile(t, `C:\x\sandbox.vhdx|1000000|`))

	// Capture EVERY script body through the runner's debug log: the canned
	// HYPERV_TEST_BODY file only ever holds the LAST invocation's body, and
	// ApplySizing runs the memory leg and then the disk legs.
	runner := NewRunner()
	var bodies []string
	runner.DebugLog = func(line string) { bodies = append(bodies, line) }
	s := NewService(runner)
	if err := s.ApplySizing(context.Background(), "asb-sbx-x", 4, 8<<30, `C:\x\sandbox.vhdx`, 2000); err == nil {
		t.Fatal("expected the disk shrink to be refused")
	}
	body := strings.Join(bodies, "\n")
	want := "-DynamicMemoryEnabled $true -StartupBytes 8589934592 -MinimumBytes 8589934592 -MaximumBytes 17179869184"
	if !strings.Contains(body, want) {
		t.Errorf("ApplySizing must keep dynamic memory (%q), body:\n%s", want, body)
	}
	if strings.Contains(body, "-DynamicMemoryEnabled $false") {
		t.Errorf("ApplySizing downgraded the VM to fixed memory:\n%s", body)
	}
}
