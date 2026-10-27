// Disk/sizing tests (service_test.go stub-runner pattern): scripted
// qemu-img info JSON fixtures (relative + absolute backing, malformed),
// argv assertions for EVERY spawn via LIBVIRT_TEST_LOG, idempotency paths
// for EnsureWorkspaceDisk (missing file creates; already-attached no-ops;
// next-vdX selection), the grow-only + DeleteCloneDisk guards (including
// the templates-evil traversal edge) and ApplySizing's unit conversion +
// two-leg vCPU sequence. PrepareBaseDisk asserts NO spawn at all (pure-Go
// copy contract). Fully hermetic: no virsh, no qemu-img, no KVM.
package libvirt

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// diskPair is one (target dev, source file) for the dumpxml fixture.
type diskPair struct{ dev, file string }

// domainFixture renders a minimal domain XML whose <disk> elements carry
// the given virtio disks (+ a SATA cdrom when withCdrom — the seed-ISO
// shape, whose sda target must NOT participate in vdX selection).
func domainFixture(t *testing.T, withCdrom bool, disks ...diskPair) string {
	t.Helper()
	var b strings.Builder
	b.WriteString(`<domain type='kvm'><name>asb-sbx-x</name><devices>`)
	for _, d := range disks {
		fmt.Fprintf(&b, `<disk type='file' device='disk'><driver name='qemu' type='qcow2'/><source file='%s'/><target dev='%s' bus='virtio'/></disk>`, d.file, d.dev)
	}
	if withCdrom {
		b.WriteString(`<disk device='cdrom'><target dev='sda' bus='sata'/></disk>`)
	}
	b.WriteString(`</devices></domain>`)
	return b.String()
}

// existingFile creates an empty file (DiskInfo/EnsureWorkspaceDisk stat it;
// the stub ignores its content — the canned JSON comes from env fixtures).
func existingFile(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("stub image bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestPrepareBaseDiskCopiesVerifiedBytes pins the "no conversion" shape:
// a plain copy (verified bytes hash-stable), the read-only mark, and NO
// spawn at all — the log stays empty because the stub would have logged.
func TestPrepareBaseDiskCopiesVerifiedBytes(t *testing.T) {
	s := stubService(t)
	dir := t.TempDir()
	src := filepath.Join(dir, "noble-server-cloudimg-amd64.img")
	dst := filepath.Join(dir, "base", "noble.qcow2")

	// a qcow2 source (the magic is what selects the plain-copy path)
	content := make([]byte, 64<<10)
	copy(content, []byte{'Q', 'F', 'I', 0xfb})
	for i := 4; i < len(content); i++ {
		content[i] = byte(i*7 + i>>9)
	}
	if err := os.MkdirAll(filepath.Dir(src), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatal(err) // parent dirs must exist (VMSpec.DiskPath convention)
	}
	if err := os.WriteFile(src, content, 0o644); err != nil {
		t.Fatal(err)
	}

	logPath := stubLog(t)
	t.Setenv("LIBVIRT_TEST_LOG", logPath)
	if err := s.PrepareBaseDisk(context.Background(), src, dst); err != nil {
		t.Fatalf("PrepareBaseDisk: %v", err)
	}
	if lines := readLog(t, logPath); len(lines) != 0 {
		t.Errorf("PrepareBaseDisk must not spawn (plain-Go copy): %v", lines)
	}

	got, err := os.ReadFile(dst)
	if err != nil {
		t.Fatalf("dst missing: %v", err)
	}
	if sha256.Sum256(got) != sha256.Sum256(content) {
		t.Errorf("copy is not byte-identical to the verified source (%d vs %d bytes)", len(got), len(content))
	}
	fi, err := os.Stat(dst)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o444 {
		t.Errorf("base disk must be marked read-only (0444), got %v", fi.Mode().Perm())
	}
	// Windows: clear the read-only bit again so TempDir cleanup can remove it.
	if err := os.Chmod(dst, 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestPrepareBaseDiskConvertsRawSource: a non-qcow2 source (Kali's raw
// disk.raw) goes through `qemu-img convert -O qcow2` — a plain copy would
// materialise every zero byte of a 12 GiB raw disk — and the result is marked
// read-only like the copy path.
func TestPrepareBaseDiskConvertsRawSource(t *testing.T) {
	s := stubService(t)
	dir := t.TempDir()
	src := filepath.Join(dir, "kali.disk.raw")
	dst := filepath.Join(dir, "base", "kali.qcow2")
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatal(err)
	}
	// raw: no qcow2 magic
	if err := os.WriteFile(src, []byte{0xeb, 0x63, 0x90, 0x00, 0, 0, 0, 0}, 0o644); err != nil {
		t.Fatal(err)
	}
	logPath := stubLog(t)
	t.Setenv("LIBVIRT_TEST_LOG", logPath)
	t.Setenv("LIBVIRT_TEST_TOUCH_DST", "1")
	if err := s.PrepareBaseDisk(context.Background(), src, dst); err != nil {
		t.Fatalf("PrepareBaseDisk: %v", err)
	}
	lines := readLog(t, logPath)
	if len(lines) != 1 || !strings.HasPrefix(lines[0], "convert -O qcow2 ") {
		t.Fatalf("want one qemu-img convert invocation, got %v", lines)
	}
	fi, err := os.Stat(dst)
	if err != nil {
		t.Fatalf("dst missing: %v", err)
	}
	if fi.Mode().Perm() != 0o444 {
		t.Errorf("converted base disk must be read-only (0444), got %v", fi.Mode().Perm())
	}
	if err := os.Chmod(dst, 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestPrepareBaseDiskRefusesOverwrite: an existing dst is an error and the
// existing bytes are never clobbered (the caller owns the tmp→rename dance).
func TestPrepareBaseDiskRefusesOverwrite(t *testing.T) {
	s := stubService(t)
	dir := t.TempDir()
	dst := filepath.Join(dir, "base", "noble.qcow2")
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, []byte("KEEP"), 0o644); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(dir, "src.img")

	logPath := stubLog(t)
	t.Setenv("LIBVIRT_TEST_LOG", logPath)
	err := s.PrepareBaseDisk(context.Background(), src, dst)
	if err == nil || !strings.Contains(err.Error(), "refusing to overwrite") {
		t.Errorf("existing dst must be refused loudly, got %v", err)
	}
	if b, _ := os.ReadFile(dst); string(b) != "KEEP" {
		t.Errorf("existing dst was clobbered: %q", b)
	}
	if lines := readLog(t, logPath); len(lines) != 0 {
		t.Errorf("no spawn may precede the refusal: %v", lines)
	}
}

// TestPrepareBaseDiskMissingSource: an unreadable source is a loud error —
// the base disk is the verified bytes, silence here would fabricate one.
func TestPrepareBaseDiskMissingSource(t *testing.T) {
	s := stubService(t)
	err := s.PrepareBaseDisk(context.Background(), filepath.Join(t.TempDir(), "missing.img"), filepath.Join(t.TempDir(), "out.qcow2"))
	if err == nil {
		t.Error("missing source must error")
	}
}

// TestEnsureWorkspaceDiskCreatesAndAttaches: missing file → qemu-img create
// → dumpxml → attach-disk with the next free letter (vdb — vda is the
// system disk create.go authors) and the exact option set.
func TestEnsureWorkspaceDiskCreatesAndAttaches(t *testing.T) {
	s := stubService(t)
	dir := t.TempDir()
	ws := filepath.Join(dir, "workspaces", "ws.qcow2")
	logPath := stubLog(t)
	t.Setenv("LIBVIRT_TEST_LOG", logPath)
	t.Setenv("LIBVIRT_TEST_DUMPXML", stubFile(t, "dom.xml",
		domainFixture(t, false, diskPair{"vda", filepath.Join(dir, "clones", "sys.qcow2")})))

	if err := s.EnsureWorkspaceDisk(context.Background(), "asb-sbx-x", ws, 100<<30); err != nil {
		t.Fatalf("EnsureWorkspaceDisk: %v", err)
	}
	lines := readLog(t, logPath)
	if len(lines) != 3 {
		t.Fatalf("want create+dumpxml+attach, got %d: %v", len(lines), lines)
	}
	if want := "create -f qcow2 " + ws + " 107374182400"; lines[0] != want {
		t.Errorf("create argv = %q, want %q", lines[0], want)
	}
	if lines[1] != "-c qemu:///system dumpxml asb-sbx-x" {
		t.Errorf("dumpxml argv = %q", lines[1])
	}
	if want := "-c qemu:///system attach-disk asb-sbx-x " + ws + " vdb --config --subdriver qcow2 --targetbus virtio"; lines[2] != want {
		t.Errorf("attach argv = %q, want %q", lines[2], want)
	}
}

// TestEnsureWorkspaceDiskIdempotentNoOp: the file exists AND a disk with the
// same host path is already attached → single dumpxml probe, nothing else.
func TestEnsureWorkspaceDiskIdempotentNoOp(t *testing.T) {
	s := stubService(t)
	dir := t.TempDir()
	ws := filepath.Join(dir, "workspaces", "ws.qcow2")
	existingFile(t, ws)
	logPath := stubLog(t)
	t.Setenv("LIBVIRT_TEST_LOG", logPath)
	t.Setenv("LIBVIRT_TEST_DUMPXML", stubFile(t, "dom.xml",
		domainFixture(t, false, diskPair{"vda", filepath.Join(dir, "sys.qcow2")}, diskPair{"vdb", ws})))

	if err := s.EnsureWorkspaceDisk(context.Background(), "asb-sbx-x", ws, 100<<30); err != nil {
		t.Fatalf("EnsureWorkspaceDisk: %v", err)
	}
	if lines := readLog(t, logPath); len(lines) != 1 || !strings.Contains(lines[0], " dumpxml ") {
		t.Errorf("already-attached must be a dumpxml-only no-op (no create/attach): %v", lines)
	}
}

// TestEnsureWorkspaceDiskNextVdX: selection skips used letters AND non-vd
// targets (the seed cdrom rides sda) — vda+vdb used → vdc.
func TestEnsureWorkspaceDiskNextVdX(t *testing.T) {
	s := stubService(t)
	dir := t.TempDir()
	ws := filepath.Join(dir, "workspaces", "ws.qcow2")
	existingFile(t, ws)
	logPath := stubLog(t)
	t.Setenv("LIBVIRT_TEST_LOG", logPath)
	t.Setenv("LIBVIRT_TEST_DUMPXML", stubFile(t, "dom.xml", domainFixture(t, true,
		diskPair{"vda", filepath.Join(dir, "sys.qcow2")},
		diskPair{"vdb", filepath.Join(dir, "other.qcow2")})))

	if err := s.EnsureWorkspaceDisk(context.Background(), "asb-sbx-x", ws, 100<<30); err != nil {
		t.Fatalf("EnsureWorkspaceDisk: %v", err)
	}
	lines := readLog(t, logPath)
	if len(lines) != 2 { // no create (file exists) — dumpxml + attach
		t.Fatalf("existing file must not re-create: %v", lines)
	}
	if want := "-c qemu:///system attach-disk asb-sbx-x " + ws + " vdc --config --subdriver qcow2 --targetbus virtio"; lines[1] != want {
		t.Errorf("attach argv = %q, want the next free letter vdc: %q", lines[1], want)
	}
}

// runningDomainFixture is domainFixture with an active-domain id attribute
// (dumpxml of a RUNNING domain carries id='N'; an inactive one carries none
// - the attribute domStateRunning keys off).
func runningDomainFixture(t *testing.T, withCdrom bool, disks ...diskPair) string {
	t.Helper()
	return strings.Replace(domainFixture(t, withCdrom, disks...),
		"<domain type='kvm'>", "<domain type='kvm' id='7'>", 1)
}

// TestEnsureWorkspaceDiskHotAttachWhenRunning: a RUNNING domain gets the
// --live leg appended to the persistent --config attach (the create
// pipeline attaches the workspace disk to an already-started sandbox and
// the in-guest prep runs in the SAME pipeline - a config-only attach would
// leave the guest blind to its own data disk until reboot).
func TestEnsureWorkspaceDiskHotAttachWhenRunning(t *testing.T) {
	s := stubService(t)
	dir := t.TempDir()
	ws := filepath.Join(dir, "workspaces", "ws.qcow2")
	existingFile(t, ws)
	logPath := stubLog(t)
	t.Setenv("LIBVIRT_TEST_LOG", logPath)
	t.Setenv("LIBVIRT_TEST_DUMPXML", stubFile(t, "dom.xml",
		runningDomainFixture(t, false, diskPair{"vda", filepath.Join(dir, "sys.qcow2")})))

	if err := s.EnsureWorkspaceDisk(context.Background(), "asb-sbx-x", ws, 100<<30); err != nil {
		t.Fatalf("EnsureWorkspaceDisk: %v", err)
	}
	lines := readLog(t, logPath)
	if len(lines) != 2 { // existing file: no create - dumpxml + attach
		t.Fatalf("want dumpxml+attach, got %d: %v", len(lines), lines)
	}
	if want := "-c qemu:///system attach-disk asb-sbx-x " + ws + " vdb --config --subdriver qcow2 --targetbus virtio --live"; lines[1] != want {
		t.Errorf("hot-attach argv = %q, want --config + --live: %q", lines[1], want)
	}
}

// TestEnsureWorkspaceDiskIdempotentNoOpWhenRunning: the already-attached
// no-op holds for an ACTIVE domain too - a rerun against the running VM
// must not re-attach (the hot-attach leg never bypasses idempotency).
func TestEnsureWorkspaceDiskIdempotentNoOpWhenRunning(t *testing.T) {
	s := stubService(t)
	dir := t.TempDir()
	ws := filepath.Join(dir, "workspaces", "ws.qcow2")
	existingFile(t, ws)
	logPath := stubLog(t)
	t.Setenv("LIBVIRT_TEST_LOG", logPath)
	t.Setenv("LIBVIRT_TEST_DUMPXML", stubFile(t, "dom.xml",
		runningDomainFixture(t, false, diskPair{"vda", filepath.Join(dir, "sys.qcow2")}, diskPair{"vdb", ws})))

	if err := s.EnsureWorkspaceDisk(context.Background(), "asb-sbx-x", ws, 100<<30); err != nil {
		t.Fatalf("EnsureWorkspaceDisk: %v", err)
	}
	if lines := readLog(t, logPath); len(lines) != 1 || !strings.Contains(lines[0], " dumpxml ") {
		t.Errorf("already-attached running domain must be a dumpxml-only no-op: %v", lines)
	}
}

// TestEnsureWorkspaceDiskMissingVMSurfaces: dumpxml's not-found surfaces —
// never a silent create-without-attach against a nonexistent VM.
func TestEnsureWorkspaceDiskMissingVMSurfaces(t *testing.T) {
	s := stubService(t)
	ws := filepath.Join(t.TempDir(), "ws.qcow2")
	existingFile(t, ws)
	logPath := stubLog(t)
	t.Setenv("LIBVIRT_TEST_LOG", logPath)
	t.Setenv("LIBVIRT_TEST_FAIL", "dumpxml")
	t.Setenv("LIBVIRT_TEST_ERRMSG", "error: failed to get domain 'asb-gone'")

	err := s.EnsureWorkspaceDisk(context.Background(), "asb-gone", ws, 100<<30)
	if err == nil || !strings.Contains(err.Error(), "asb-gone") {
		t.Errorf("missing VM must error naming it, got %v", err)
	}
	if lines := readLog(t, logPath); len(lines) != 1 || !strings.Contains(lines[0], " dumpxml ") {
		t.Errorf("no attach may follow a failed probe: %v", lines)
	}
}

// TestDiskInfoResolvesBacking: virtual-size comes straight from the JSON,
// the relative backing-filename resolves to an ABSOLUTE path under the
// image's own dir (qcow2 recordings are relative to it), absolute ones pass
// through, absent backing → "", and each path costs exactly one invocation.
func TestDiskInfoResolvesBacking(t *testing.T) {
	s := stubService(t)
	dir := t.TempDir()
	a := filepath.Join(dir, "overlays", "a.qcow2")
	b := filepath.Join(dir, "clones", "b.qcow2")
	existingFile(t, a)
	existingFile(t, b)

	t.Run("relative backing, one invocation per path", func(t *testing.T) {
		logPath := stubLog(t)
		t.Setenv("LIBVIRT_TEST_LOG", logPath)
		t.Setenv("LIBVIRT_TEST_QEMUINFO", stubFile(t, "info.json",
			`{"virtual-size": 10737418240, "backing-filename": "parent.qcow2", "format": "qcow2"}`))

		res, err := s.DiskInfo(context.Background(), a, b)
		if err != nil {
			t.Fatalf("DiskInfo: %v", err)
		}
		if len(res) != 2 {
			t.Fatalf("want both paths, got %+v", res)
		}
		if info := res[a]; info.VirtualSize != 10737418240 || info.Parent != filepath.Join(dir, "overlays", "parent.qcow2") {
			t.Errorf("a = %+v (want parent under its own dir)", info)
		}
		if info := res[b]; info.VirtualSize != 10737418240 || info.Parent != filepath.Join(dir, "clones", "parent.qcow2") {
			t.Errorf("b = %+v (want parent under its own dir)", info)
		}
		lines := readLog(t, logPath)
		if len(lines) != 2 {
			t.Fatalf("want one qemu-img invocation per path, got %v", lines)
		}
		if lines[0] != "info --output=json "+a || lines[1] != "info --output=json "+b {
			t.Errorf("info argvs wrong: %v", lines)
		}
	})

	t.Run("absolute backing passes through", func(t *testing.T) {
		abs := filepath.Join(dir, "templates", "t.qcow2")
		t.Setenv("LIBVIRT_TEST_QEMUINFO", stubFile(t, "info-abs.json",
			fmt.Sprintf(`{"virtual-size": 5, "backing-filename": %q}`, abs)))
		res, err := s.DiskInfo(context.Background(), a)
		if err != nil {
			t.Fatalf("DiskInfo: %v", err)
		}
		if res[a].Parent != abs {
			t.Errorf("absolute parent must pass through cleaned, got %q", res[a].Parent)
		}
	})

	t.Run("no backing", func(t *testing.T) {
		t.Setenv("LIBVIRT_TEST_QEMUINFO", stubFile(t, "info-base.json", `{"virtual-size": 10737418240, "format": "qcow2"}`))
		res, err := s.DiskInfo(context.Background(), a)
		if err != nil {
			t.Fatalf("DiskInfo: %v", err)
		}
		if res[a].Parent != "" {
			t.Errorf("base disk parent must be empty, got %q", res[a].Parent)
		}
	})
}

// TestDiskInfoAbsentPathsAndFailures: a missing path is ABSENT from the map
// with NO spawn (contract: the sweep queries clones that may be gone);
// a qemu-img failure or malformed JSON on an EXISTING path is a loud error
// (a silently-wrong empty map would defeat the resize/delete guards).
func TestDiskInfoAbsentPathsAndFailures(t *testing.T) {
	s := stubService(t)
	dir := t.TempDir()
	live := filepath.Join(dir, "live.qcow2")
	existingFile(t, live)
	gone := filepath.Join(dir, "gone.qcow2")

	t.Run("missing path absent, no spawn", func(t *testing.T) {
		logPath := stubLog(t)
		t.Setenv("LIBVIRT_TEST_LOG", logPath)
		res, err := s.DiskInfo(context.Background(), gone)
		if err != nil {
			t.Fatalf("missing path must be absent, not an error: %v", err)
		}
		if _, ok := res[gone]; ok {
			t.Errorf("missing path must be absent from the map: %+v", res)
		}
		if lines := readLog(t, logPath); len(lines) != 0 {
			t.Errorf("missing path must cost no spawn: %v", lines)
		}
	})

	t.Run("qemu-img failure on existing path", func(t *testing.T) {
		t.Setenv("LIBVIRT_TEST_FAIL", "info")
		if _, err := s.DiskInfo(context.Background(), live); err == nil {
			t.Error("qemu-img failure on an existing path must be a loud error")
		}
	})

	t.Run("malformed JSON on existing path", func(t *testing.T) {
		t.Setenv("LIBVIRT_TEST_QEMUINFO", stubFile(t, "junk.json", "not json at all"))
		_, err := s.DiskInfo(context.Background(), live)
		if err == nil || !strings.Contains(err.Error(), "unparseable") {
			t.Errorf("malformed JSON must error, got %v", err)
		}
	})
}

// TestResizeDiskRefusesShrink: requested < virtual-size errors naming BOTH
// sizes (hyperv ResizeDisk guard text) and qemu-img resize is NEVER spawned.
func TestResizeDiskRefusesShrink(t *testing.T) {
	s := stubService(t)
	path := filepath.Join(t.TempDir(), "disk.qcow2")
	existingFile(t, path)
	logPath := stubLog(t)
	t.Setenv("LIBVIRT_TEST_LOG", logPath)
	t.Setenv("LIBVIRT_TEST_QEMUINFO", stubFile(t, "info.json", `{"virtual-size": 10737418240}`))

	err := s.ResizeDisk(context.Background(), path, 5<<30)
	if err == nil || !strings.Contains(err.Error(), "refusing to shrink") ||
		!strings.Contains(err.Error(), "5368709120") || !strings.Contains(err.Error(), "10737418240") ||
		!strings.Contains(err.Error(), "grow-only") {
		t.Errorf("want grow-only refusal naming both sizes, got %v", err)
	}
	if lines := readLog(t, logPath); len(lines) != 1 || !strings.HasPrefix(lines[0], "info ") {
		t.Errorf("guard must fire before any resize spawn: %v", lines)
	}
}

// TestResizeDiskGrowsAbsolute: a grow spawns qemu-img resize with the
// ABSOLUTE size (never +N — idempotent, Resize-VHD -SizeBytes parity).
func TestResizeDiskGrowsAbsolute(t *testing.T) {
	s := stubService(t)
	path := filepath.Join(t.TempDir(), "disk.qcow2")
	existingFile(t, path)
	logPath := stubLog(t)
	t.Setenv("LIBVIRT_TEST_LOG", logPath)
	t.Setenv("LIBVIRT_TEST_QEMUINFO", stubFile(t, "info.json", `{"virtual-size": 10737418240}`))

	if err := s.ResizeDisk(context.Background(), path, 20<<30); err != nil {
		t.Fatalf("ResizeDisk: %v", err)
	}
	lines := readLog(t, logPath)
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "info ") ||
		lines[1] != "resize "+path+" 21474836480" {
		t.Errorf("want info + absolute resize, got %v", lines)
	}
}

// TestResizeDiskUnresolvableFallsThrough: a path DiskInfo cannot resolve
// (info failure or missing file) falls through to qemu-img's own loud
// failure — hyperv parity, the backstop lives in the spawn.
func TestResizeDiskUnresolvableFallsThrough(t *testing.T) {
	s := stubService(t)
	live := filepath.Join(t.TempDir(), "live.qcow2")
	existingFile(t, live)

	t.Run("info failure falls through", func(t *testing.T) {
		logPath := stubLog(t)
		t.Setenv("LIBVIRT_TEST_LOG", logPath)
		t.Setenv("LIBVIRT_TEST_FAIL", "info")
		if err := s.ResizeDisk(context.Background(), live, 20<<30); err != nil {
			t.Fatalf("unresolvable path must fall through to the resize backstop, got %v", err)
		}
		lines := readLog(t, logPath)
		if len(lines) != 2 || !strings.HasPrefix(lines[1], "resize ") {
			t.Errorf("resize spawn must still happen: %v", lines)
		}
	})

	t.Run("missing file falls through to native failure", func(t *testing.T) {
		t.Setenv("LIBVIRT_TEST_FAIL", "resize")
		t.Setenv("LIBVIRT_TEST_ERRMSG", "qemu-img: error: Could not open 'gone.qcow2': No such file or directory")
		err := s.ResizeDisk(context.Background(), filepath.Join(t.TempDir(), "gone.qcow2"), 20<<30)
		if err == nil || !strings.Contains(err.Error(), "No such file") {
			t.Errorf("native qemu-img failure must surface, got %v", err)
		}
	})
}

// TestDeleteCloneDiskGuard pins the DeleteCloneVhdx port: only a clone whose
// RESOLVED parent is a LIVE template disk under templateDir is removable —
// outside-dir (incl. the templates-evil traversal edge), parentless and
// not-live clones are refused loudly and left in place.
func TestDeleteCloneDiskGuard(t *testing.T) {
	s := stubService(t)
	dir := t.TempDir()
	templates := filepath.Join(dir, "templates")
	clone := filepath.Join(dir, "clones", "clone.qcow2")
	existingFile(t, clone)

	t.Run("happy path removes", func(t *testing.T) {
		existingFile(t, filepath.Join(templates, "t.qcow2"))
		t.Setenv("LIBVIRT_TEST_QEMUINFO", stubFile(t, "info.json",
			`{"virtual-size": 10, "backing-filename": "../templates/t.qcow2"}`))
		logPath := stubLog(t)
		t.Setenv("LIBVIRT_TEST_LOG", logPath)
		if err := s.DeleteCloneDisk(context.Background(), clone, templates); err != nil {
			t.Fatalf("DeleteCloneDisk: %v", err)
		}
		if _, err := os.Stat(clone); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("clone must be removed, stat err = %v", err)
		}
		if lines := readLog(t, logPath); len(lines) != 1 || !strings.HasPrefix(lines[0], "info ") {
			t.Errorf("exactly one qemu-img info may spawn: %v", lines)
		}
		existingFile(t, clone) // restore for later phases
	})

	t.Run("traversal edge: sibling of templateDir", func(t *testing.T) {
		// "templates-evil" shares the raw string prefix with "templates" —
		// only the CLEANED, separator-aware match may refuse it.
		evil := filepath.Join(dir, "templates-evil", "t.qcow2")
		t.Setenv("LIBVIRT_TEST_QEMUINFO", stubFile(t, "info-evil.json",
			`{"virtual-size": 10, "backing-filename": "../templates-evil/t.qcow2"}`))
		err := s.DeleteCloneDisk(context.Background(), clone, templates)
		if err == nil || !strings.Contains(err.Error(), "refusing to delete") ||
			!strings.Contains(err.Error(), evil) || !strings.Contains(err.Error(), templates) {
			t.Errorf("want refusal naming parent + templateDir, got %v", err)
		}
		if _, err := os.Stat(clone); err != nil {
			t.Errorf("refused clone must be left in place: %v", err)
		}
	})

	t.Run("not a differencing disk", func(t *testing.T) {
		t.Setenv("LIBVIRT_TEST_QEMUINFO", stubFile(t, "info-base.json", `{"virtual-size": 10}`))
		err := s.DeleteCloneDisk(context.Background(), clone, templates)
		if err == nil || !strings.Contains(err.Error(), "not a differencing disk (no parent)") {
			t.Errorf("parentless clone must be refused, got %v", err)
		}
		if _, err := os.Stat(clone); err != nil {
			t.Errorf("refused clone must be left in place: %v", err)
		}
	})

	t.Run("parent recorded but not live", func(t *testing.T) {
		// Under templateDir, but the file is gone — not a LIVE template.
		t.Setenv("LIBVIRT_TEST_QEMUINFO", stubFile(t, "info-dead.json",
			`{"virtual-size": 10, "backing-filename": "../templates/dead.qcow2"}`))
		err := s.DeleteCloneDisk(context.Background(), clone, templates)
		if err == nil || !strings.Contains(err.Error(), "not a live template disk") {
			t.Errorf("dead parent must be refused, got %v", err)
		}
		if _, err := os.Stat(clone); err != nil {
			t.Errorf("refused clone must be left in place: %v", err)
		}
	})

	t.Run("parent recorded but a directory", func(t *testing.T) {
		// A directory under templateDir is not a template disk — hyperv's
		// -contains port enumerates FILES only; the guard must stay exactly
		// as strict (fail-closed on corrupt/absurd metadata).
		if err := os.Mkdir(filepath.Join(templates, "dir.qcow2"), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("LIBVIRT_TEST_QEMUINFO", stubFile(t, "info-dir.json",
			`{"virtual-size": 10, "backing-filename": "../templates/dir.qcow2"}`))
		err := s.DeleteCloneDisk(context.Background(), clone, templates)
		if err == nil || !strings.Contains(err.Error(), "not a live template disk") {
			t.Errorf("directory parent must be refused, got %v", err)
		}
		if _, err := os.Stat(clone); err != nil {
			t.Errorf("refused clone must be left in place: %v", err)
		}
	})

	t.Run("missing clone is a benign no-op", func(t *testing.T) {
		logPath := stubLog(t)
		t.Setenv("LIBVIRT_TEST_LOG", logPath)
		if err := s.DeleteCloneDisk(context.Background(), filepath.Join(dir, "nope.qcow2"), templates); err != nil {
			t.Errorf("missing clone must be a clean no-op, got %v", err)
		}
		if lines := readLog(t, logPath); len(lines) != 0 {
			t.Errorf("missing clone must cost no spawn: %v", lines)
		}
	})
}

// TestApplySizingSequence pins the ApplySizing shape end-to-end: the two
// vCPU legs (maximum FIRST — the boot-count leg is refused above the
// configured maximum, and --maximum alone would leave the boot count
// UNTOUCHED, Bugzilla 847198), the balloon-shaped memory pair (setmaxmem
// raises the ceiling BEFORE setmem moves the target, so a grow past the create
// size works), the exact bytes→KiB conversion (16 GiB → 16777216 KiB), then
// the guarded disk grow.
func TestApplySizingSequence(t *testing.T) {
	s := stubService(t)
	diskPath := filepath.Join(t.TempDir(), "disk.qcow2")
	existingFile(t, diskPath)
	logPath := stubLog(t)
	t.Setenv("LIBVIRT_TEST_LOG", logPath)
	t.Setenv("LIBVIRT_TEST_QEMUINFO", stubFile(t, "info.json", `{"virtual-size": 10737418240}`))

	if err := s.ApplySizing(context.Background(), "asb-sbx-x", 8, 16<<30, diskPath, 20<<30); err != nil {
		t.Fatalf("ApplySizing: %v", err)
	}
	lines := readLog(t, logPath)
	if len(lines) != 6 {
		t.Fatalf("want setvcpus×2 + setmaxmem + setmem + info + resize, got %d: %v", len(lines), lines)
	}
	if lines[0] != "-c qemu:///system setvcpus asb-sbx-x 8 --config --maximum" {
		t.Errorf("maximum leg must be first: %q", lines[0])
	}
	if lines[1] != "-c qemu:///system setvcpus asb-sbx-x 8 --config" {
		t.Errorf("boot-count leg second: %q", lines[1])
	}
	if lines[2] != "-c qemu:///system setmaxmem asb-sbx-x 16777216 --config" {
		t.Errorf("setmaxmem must precede setmem (raise the ceiling first): %q", lines[2])
	}
	if lines[3] != "-c qemu:///system setmem asb-sbx-x 16777216 --config" {
		t.Errorf("setmem argv = %q (want 17179869184 bytes → 16777216 KiB)", lines[3])
	}
	if lines[4] != "info --output=json "+diskPath {
		t.Errorf("disk guard argv = %q", lines[4])
	}
	if lines[5] != "resize "+diskPath+" 21474836480" {
		t.Errorf("absolute resize argv = %q", lines[5])
	}
}

// TestApplySizingRefusesShrinkAfterCpuMem: the disk leg rides the grow-only
// guard — a refused shrink errors AFTER cpu/mem are applied (hyperv failure
// semantics: a retry re-applies cpu/mem idempotently) and resize never spawns.
func TestApplySizingRefusesShrinkAfterCpuMem(t *testing.T) {
	s := stubService(t)
	diskPath := filepath.Join(t.TempDir(), "disk.qcow2")
	existingFile(t, diskPath)
	logPath := stubLog(t)
	t.Setenv("LIBVIRT_TEST_LOG", logPath)
	t.Setenv("LIBVIRT_TEST_QEMUINFO", stubFile(t, "info.json", `{"virtual-size": 10737418240}`))

	err := s.ApplySizing(context.Background(), "asb-sbx-x", 8, 16<<30, diskPath, 5<<30)
	if err == nil || !strings.Contains(err.Error(), "refusing to shrink") ||
		!strings.Contains(err.Error(), "5368709120") || !strings.Contains(err.Error(), "10737418240") {
		t.Errorf("want grow-only refusal naming both sizes, got %v", err)
	}
	lines := readLog(t, logPath)
	if len(lines) != 5 || !strings.Contains(lines[0], " setvcpus ") || !strings.Contains(lines[3], " setmem ") {
		t.Errorf("cpu/mem must be applied before the refused disk leg: %v", lines)
	}
	for _, l := range lines {
		if strings.HasPrefix(l, "resize ") {
			t.Errorf("refused shrink must never spawn resize: %v", lines)
		}
	}
}

// TestApplySizingMaxLegFallback: a REFUSED maximum (shrink below the current
// boot count) is retried after the boot-count leg — three setvcpus spawns in
// order, no error. The stub fails exactly the FIRST invocation via
// LIBVIRT_TEST_FAIL_NTH (a one-shot failure LIBVIRT_TEST_FAIL cannot script).
func TestApplySizingMaxLegFallback(t *testing.T) {
	s := stubService(t)
	diskPath := filepath.Join(t.TempDir(), "disk.qcow2")
	existingFile(t, diskPath)
	logPath := stubLog(t)
	t.Setenv("LIBVIRT_TEST_LOG", logPath)
	t.Setenv("LIBVIRT_TEST_FAIL_NTH", "1")
	t.Setenv("LIBVIRT_TEST_ERRMSG", "error: invalid argument: requested vcpus is greater than max allowable vcpus for the domain: 4 > 8")
	t.Setenv("LIBVIRT_TEST_QEMUINFO", stubFile(t, "info.json", `{"virtual-size": 10737418240}`))

	if err := s.ApplySizing(context.Background(), "asb-sbx-x", 4, 16<<30, diskPath, 20<<30); err != nil {
		t.Fatalf("cpu shrink must succeed via the fallback, got %v", err)
	}
	lines := readLog(t, logPath)
	if len(lines) != 7 {
		t.Fatalf("want 3×setvcpus + setmaxmem + setmem + info + resize, got %d: %v", len(lines), lines)
	}
	if lines[0] != "-c qemu:///system setvcpus asb-sbx-x 4 --config --maximum" ||
		lines[1] != "-c qemu:///system setvcpus asb-sbx-x 4 --config" ||
		lines[2] != "-c qemu:///system setvcpus asb-sbx-x 4 --config --maximum" {
		t.Errorf("fallback order wrong (max, current, max): %v", lines[:3])
	}
	if !strings.Contains(lines[4], " setmem ") {
		t.Errorf("setmem must follow the vCPU legs: %v", lines)
	}
}

// TestApplySizingRefusesUnalignedMemory: setmem's unsuffixed argument is
// KiB — a byte count that is not a multiple of 1024 has no exact KiB form,
// and truncating the division would silently apply LESS memory than
// requested. Refused loudly before ANY spawn.
func TestApplySizingRefusesUnalignedMemory(t *testing.T) {
	s := stubService(t)
	logPath := stubLog(t)
	t.Setenv("LIBVIRT_TEST_LOG", logPath)

	err := s.ApplySizing(context.Background(), "asb-sbx-x", 4, 16<<30+5, "unused", 20<<30)
	if err == nil || !strings.Contains(err.Error(), "not a multiple of 1024") {
		t.Errorf("non-KiB-aligned memory must be refused loudly, got %v", err)
	}
	if lines := readLog(t, logPath); len(lines) != 0 {
		t.Errorf("the alignment refusal must precede every spawn: %v", lines)
	}
}

// TestApplySizingBothLegsFailLoud: a failing boot-count leg surfaces the
// error naming both attempts — never a silent partial sizing.
func TestApplySizingBothLegsFailLoud(t *testing.T) {
	s := stubService(t)
	logPath := stubLog(t)
	t.Setenv("LIBVIRT_TEST_LOG", logPath)
	t.Setenv("LIBVIRT_TEST_FAIL", "setvcpus")
	t.Setenv("LIBVIRT_TEST_ERRMSG", "error: internal error: daemon is wedged")

	err := s.ApplySizing(context.Background(), "asb-sbx-x", 4, 16<<30, "unused", 20<<30)
	if err == nil || !strings.Contains(err.Error(), "setvcpus") || !strings.Contains(err.Error(), "wedged") {
		t.Errorf("both-legs failure must surface, got %v", err)
	}
	if lines := readLog(t, logPath); len(lines) != 2 {
		t.Errorf("max leg + boot-count leg, no retry after a failed boot-count: %v", lines)
	}
}

// TestContainedInSeparatorAware pins the traversal-edge discipline: CLEANED
// paths + separator-aware prefix, so a sibling directory sharing the raw
// string prefix ("templates-evil") is refused and ".." cannot walk out.
func TestContainedInSeparatorAware(t *testing.T) {
	sep := string(filepath.Separator)
	root := filepath.Join("var", "lib", "libvirt", "asb")
	dir := filepath.Join(root, "templates")
	cases := []struct {
		path string
		want bool
	}{
		{filepath.Join(dir, "t.qcow2"), true},
		{filepath.Join(dir, "nested", "t.qcow2"), true},
		{root + sep + "templates-evil" + sep + "t.qcow2", false}, // raw-prefix sibling
		{root + sep + "templates2" + sep + "t.qcow2", false},
		{root + sep + "template" + sep + "t.qcow2", false},
		{dir, false},                             // the dir itself is not under it
		{dir + sep + ".." + sep + "evil", false}, // Clean escapes
		{root + sep + "other" + sep + "t.qcow2", false},
	}
	for _, c := range cases {
		if got := containedIn(c.path, dir); got != c.want {
			t.Errorf("containedIn(%q, %q) = %v, want %v", c.path, dir, got, c.want)
		}
	}
	if !containedIn(filepath.Join(dir, "t.qcow2"), dir+sep) {
		t.Error("trailing separator on templateDir must not change the verdict")
	}
	// Windows-literal spellings pin the native-separator behavior on the
	// platform where backslashes are actual separators; on Linux they are
	// opaque strings with no traversal meaning, so they are skipped there.
	if runtime.GOOS == "windows" {
		if !containedIn(`C:\var\lib\libvirt\asb\templates\t.qcow2`, `C:\var\lib\libvirt\asb\templates`) {
			t.Error("windows literal: direct child must be contained")
		}
		if containedIn(`C:\var\lib\libvirt\asb\templates-evil\t.qcow2`, `C:\var\lib\libvirt\asb\templates`) {
			t.Error("windows literal: raw-prefix sibling must be refused")
		}
	}
}
