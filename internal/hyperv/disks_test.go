// P1 focused tests for the disk mechanics moved out of vmfactory: the
// batched Get-VHD parse (DiskInfo) and the template-parent guard body
// (DeleteCloneDisk) — argument construction asserted against the stub
// runner binary (service_test.go pattern).
package hyperv

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"asb/internal/virt"
)

// TestDiskInfoParsing pins the "path|size|parent" parse: VirtualSize +
// Parent carried through, an empty Parent (fixed disk) survives as "", junk
// lines and non-numeric sizes are skipped, unresolved paths stay absent.
func TestDiskInfoParsing(t *testing.T) {
	reset := SetRunnerBinaryForTests(stubBinary(t))
	t.Cleanup(reset)
	s := NewService(NewRunner())
	t.Setenv("HYPERV_TEST_VHD", writeFile(t, strings.Join([]string{
		`C:\sb\default\sandbox.vhdx|16106127360|C:\tpl\asb-sbx-template-abc.vhdx`,
		`C:\sb\default\gateway.vhdx|8589934592|`,
		"junk-line-no-pipes",
		`C:\sb\default\ws.vhdx|notanumber|C:\x`,
		`C:\sb\default\partial|123`,
	}, "\n")))
	bodyPath := filepath.Join(t.TempDir(), "body")
	t.Setenv("HYPERV_TEST_BODY", bodyPath)

	res, err := s.DiskInfo(context.Background(),
		`C:\sb\default\sandbox.vhdx`, `C:\sb\default\gateway.vhdx`, `C:\sb\default\gone.vhdx`)
	if err != nil {
		t.Fatalf("DiskInfo: %v", err)
	}
	if got := res[`C:\sb\default\sandbox.vhdx`]; got != (virt.DiskInfo{VirtualSize: 16106127360, Parent: `C:\tpl\asb-sbx-template-abc.vhdx`}) {
		t.Errorf("differencing entry wrong: %+v", got)
	}
	if got := res[`C:\sb\default\gateway.vhdx`]; got != (virt.DiskInfo{VirtualSize: 8589934592, Parent: ""}) {
		t.Errorf("fixed-disk entry wrong: %+v", got)
	}
	if _, ok := res[`C:\sb\default\gone.vhdx`]; ok {
		t.Error("unresolved path must be absent from the map")
	}
	// batching contract: ALL paths ride ONE query body.
	raw, _ := os.ReadFile(bodyPath)
	for _, p := range []string{`'C:\sb\default\sandbox.vhdx'`, `'C:\sb\default\gateway.vhdx'`, `'C:\sb\default\gone.vhdx'`} {
		if !strings.Contains(string(raw), p) {
			t.Errorf("path %s missing from the single query body: %q", p, string(raw))
		}
	}
}

// TestDiskInfoEmptyInput: no paths → no spawn, empty map.
func TestDiskInfoEmptyInput(t *testing.T) {
	s := NewService(NewRunner())
	res, err := s.DiskInfo(context.Background())
	if err != nil || len(res) != 0 {
		t.Errorf("DiskInfo() = %v, %v; want empty/nil", res, err)
	}
}

// TestDeleteCloneDiskGuardBody pins the verbatim guard: Get-VHD → ParentPath
// → template-dir membership → Remove-Item, with the contract throw texts.
func TestDeleteCloneDiskGuardBody(t *testing.T) {
	reset := SetRunnerBinaryForTests(stubBinary(t))
	t.Cleanup(reset)
	s := NewService(NewRunner())
	bodyPath := filepath.Join(t.TempDir(), "body")
	t.Setenv("HYPERV_TEST_BODY", bodyPath)

	clone := `C:\root\sandboxes\default\sandbox.vhdx`
	tplDir := `C:\root\sandboxes\.templates`
	if err := s.DeleteCloneDisk(context.Background(), clone, tplDir); err != nil {
		t.Fatalf("DeleteCloneDisk: %v", err)
	}
	raw, rerr := os.ReadFile(bodyPath)
	if rerr != nil {
		t.Fatalf("stub did not capture body: %v", rerr)
	}
	body := string(raw)
	for _, want := range []string{
		`Get-VHD -Path 'C:\root\sandboxes\default\sandbox.vhdx' -ErrorAction SilentlyContinue`,
		`$parent = $vhd.ParentPath`,
		`Refusing to delete 'C:\root\sandboxes\default\sandbox.vhdx': not a differencing disk (no parent).`,
		`Get-ChildItem -LiteralPath 'C:\root\sandboxes\.templates' -Filter *.vhdx`,
		`Refusing to delete 'C:\root\sandboxes\default\sandbox.vhdx': parent '$parent' is not a template VHDX.`,
		`Remove-Item -LiteralPath 'C:\root\sandboxes\default\sandbox.vhdx' -Force`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("guard body missing %q:\n%s", want, body)
		}
	}
}

// TestLastProgressLine — moved with convertQcow2ToVhdx from vmfactory.
func TestLastProgressLine(t *testing.T) {
	in := "(0.00/100%)\r(50.00/100%)\r(100.00/100%)\r"
	if got := lastProgressLine(in); got != "(100.00/100%)" {
		t.Fatalf("got %q", got)
	}
	if got := lastProgressLine(""); got != "" {
		t.Fatalf("empty input: got %q", got)
	}
}

// TestResizeDiskGrowPinsArgv: a grow passes the guard and reaches
// Resize-VHD with the exact argv (the stub overwrites HYPERV_TEST_BODY per
// invocation, so the captured body is the LAST spawn — the Resize-VHD one).
func TestResizeDiskGrowPinsArgv(t *testing.T) {
	reset := SetRunnerBinaryForTests(stubBinary(t))
	t.Cleanup(reset)
	s := NewService(NewRunner())
	t.Setenv("HYPERV_TEST_VHD", writeFile(t, `C:\x\disk.vhdx|1000|`))
	bodyPath := filepath.Join(t.TempDir(), "body")
	t.Setenv("HYPERV_TEST_BODY", bodyPath)

	if err := s.ResizeDisk(context.Background(), `C:\x\disk.vhdx`, 2000); err != nil {
		t.Fatalf("ResizeDisk grow: %v", err)
	}
	raw, _ := os.ReadFile(bodyPath)
	body := string(raw)
	if !strings.Contains(body, `Resize-VHD -Path 'C:\x\disk.vhdx' -SizeBytes 2000`) {
		t.Errorf("grow must reach Resize-VHD verbatim, body:\n%s", body)
	}
	if strings.Contains(body, "Get-VHD") {
		t.Errorf("captured body must be the final Resize-VHD spawn, not the guard's Get-VHD:\n%s", body)
	}
}

// TestResizeDiskRefusesShrink pins the virt.Provider contract: a shrink
// errors and Resize-VHD is NEVER invoked (the captured body stays the
// guard's Get-VHD spawn — the stub only rewrites the file on a new spawn).
func TestResizeDiskRefusesShrink(t *testing.T) {
	reset := SetRunnerBinaryForTests(stubBinary(t))
	t.Cleanup(reset)
	s := NewService(NewRunner())
	t.Setenv("HYPERV_TEST_VHD", writeFile(t, `C:\x\disk.vhdx|1000|`))
	bodyPath := filepath.Join(t.TempDir(), "body")
	t.Setenv("HYPERV_TEST_BODY", bodyPath)

	err := s.ResizeDisk(context.Background(), `C:\x\disk.vhdx`, 999)
	if err == nil {
		t.Fatal("shrink must error (grow-only contract)")
	}
	if !strings.Contains(err.Error(), "grow-only") {
		t.Errorf("error must name the contract: %v", err)
	}
	raw, _ := os.ReadFile(bodyPath)
	if body := string(raw); strings.Contains(body, "Resize-VHD") {
		t.Errorf("Resize-VHD must not run for a shrink, body:\n%s", body)
	}
}

// TestResizeDiskUnresolvableFallsThrough: a path Get-VHD cannot resolve is
// absent from the map → the guard skips → Resize-VHD runs and fails natively
// (behavior preserved for missing files).
func TestResizeDiskUnresolvableFallsThrough(t *testing.T) {
	reset := SetRunnerBinaryForTests(stubBinary(t))
	t.Cleanup(reset)
	s := NewService(NewRunner())
	// HYPERV_TEST_VHD unset → the stub prints nothing for the Get-VHD spawn
	// → DiskInfo returns an empty map.
	bodyPath := filepath.Join(t.TempDir(), "body")
	t.Setenv("HYPERV_TEST_BODY", bodyPath)

	if err := s.ResizeDisk(context.Background(), `C:\x\gone.vhdx`, 999); err != nil {
		t.Fatalf("unresolvable path must fall through to Resize-VHD, got: %v", err)
	}
	raw, _ := os.ReadFile(bodyPath)
	if body := string(raw); !strings.Contains(body, `Resize-VHD -Path 'C:\x\gone.vhdx' -SizeBytes 999`) {
		t.Errorf("Resize-VHD must run verbatim for an unresolvable path, body:\n%s", body)
	}
}

// TestApplySizingGrowReachesResizeVHD: the P1-review guard applies to the
// ApplySizing disk leg too — a grow passes and the final spawn is the
// Resize-VHD leg (the stub overwrites HYPERV_TEST_BODY per invocation).
func TestApplySizingGrowReachesResizeVHD(t *testing.T) {
	reset := SetRunnerBinaryForTests(stubBinary(t))
	t.Cleanup(reset)
	s := NewService(NewRunner())
	t.Setenv("HYPERV_TEST_VHD", writeFile(t, `C:\x\sandbox.vhdx|1000|`))
	bodyPath := filepath.Join(t.TempDir(), "body")
	t.Setenv("HYPERV_TEST_BODY", bodyPath)

	if err := s.ApplySizing(context.Background(), "asb-sbx-x", 4, 8*1024*1024*1024, `C:\x\sandbox.vhdx`, 2000); err != nil {
		t.Fatalf("ApplySizing grow: %v", err)
	}
	raw, _ := os.ReadFile(bodyPath)
	if body := string(raw); !strings.Contains(body, `Resize-VHD -Path 'C:\x\sandbox.vhdx' -SizeBytes 2000`) {
		t.Errorf("disk leg must reach Resize-VHD verbatim, body:\n%s", body)
	}
}

// TestApplySizingRefusesShrink pins the grow-only contract on the sizing
// path: a disk shrink errors and Resize-VHD is NEVER invoked (the captured
// body stays the guard's Get-VHD spawn).
func TestApplySizingRefusesShrink(t *testing.T) {
	reset := SetRunnerBinaryForTests(stubBinary(t))
	t.Cleanup(reset)
	s := NewService(NewRunner())
	t.Setenv("HYPERV_TEST_VHD", writeFile(t, `C:\x\sandbox.vhdx|1000|`))
	bodyPath := filepath.Join(t.TempDir(), "body")
	t.Setenv("HYPERV_TEST_BODY", bodyPath)

	err := s.ApplySizing(context.Background(), "asb-sbx-x", 4, 8*1024*1024*1024, `C:\x\sandbox.vhdx`, 999)
	if err == nil {
		t.Fatal("disk shrink must error (grow-only contract)")
	}
	if !strings.Contains(err.Error(), "grow-only") {
		t.Errorf("error must name the contract: %v", err)
	}
	raw, _ := os.ReadFile(bodyPath)
	if body := string(raw); strings.Contains(body, "Resize-VHD") {
		t.Errorf("Resize-VHD must not run for a shrink, body:\n%s", body)
	}
}
