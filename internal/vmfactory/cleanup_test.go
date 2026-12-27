package vmfactory

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"asb/internal/hyperv"
	"asb/internal/state"
)

// The sweep is a filesystem + name-level pass whose Hyper-V reads are TWO
// pwsh spawns: (1) per-clone Get-VHD ParentPath scan, (2) Get-VM name list.
// Tests inject a stub binary that pattern-matches the script body and prints
// canned output (hyperv.SetRunnerBinaryForTests seam), so the full sweep —
// protection logic included — runs on any OS.

const stubPwshGo = `package main

import (
	"os"
	"strings"
)

func main() {
	body := strings.Join(os.Args[1:], " ")
	switch {
	case strings.Contains(body, "Get-VHD"):
		if p, ok := os.LookupEnv("ASB_TEST_PARENTS"); ok {
			if b, err := os.ReadFile(p); err == nil {
				os.Stdout.Write(b)
			}
		}
	case strings.Contains(body, "Get-VM |"):
		if p, ok := os.LookupEnv("ASB_TEST_VMS"); ok {
			if b, err := os.ReadFile(p); err == nil {
				os.Stdout.Write(b)
			}
		}
	}
	if strings.Contains(body, "Remove-VM") {
		if p, ok := os.LookupEnv("ASB_TEST_VMREMOVALS"); ok {
			f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
			if err == nil {
				f.WriteString(body + "\n")
				f.Close()
			}
		}
	}
}
`

// stubBinary builds the Go stub ONCE per test-binary run (shared across
// sweep tests). The sh stub was not executable as a Win32 application and
// cmd batch cannot carry the multi-line -Command argv; a Go stub runs
// everywhere Go runs.
var stubOnce struct {
	sync.Once
	path string
	err  error
}

func stubBinary(t *testing.T) string {
	t.Helper()
	stubOnce.Do(func() {
		// NOT t.TempDir(): the first test's cleanup would delete the binary
		// while later tests in the same run still need it.
		dir, err := os.MkdirTemp("", "asb-sweep-stub")
		if err != nil {
			stubOnce.err = err
			return
		}
		src := filepath.Join(dir, "stub_main.go")
		if err := os.WriteFile(src, []byte(stubPwshGo), 0o644); err != nil {
			stubOnce.err = err
			return
		}
		out := filepath.Join(dir, "stub.exe")
		cmd := exec.Command("go", "build", "-o", out, src)
		if b, err := cmd.CombinedOutput(); err != nil {
			stubOnce.err = fmt.Errorf("go build stub: %w: %s", err, b)
			return
		}
		stubOnce.path = out
	})
	if stubOnce.err != nil {
		t.Fatalf("stub build: %v", stubOnce.err)
	}
	return stubOnce.path
}

type sweepFixture struct {
	t       *testing.T
	root    string
	tplDir  string
	builder *Builder
	parents string // file: clone|parent lines
	vms     string // file: VM names
	vmdel   string // file: Remove-VM bodies appended by the stub
}

func newSweepFixture(t *testing.T, ids ...string) *sweepFixture {
	t.Helper()
	root := t.TempDir()
	tplDir := TemplateDir(root)
	if err := os.MkdirAll(tplDir, 0o755); err != nil {
		t.Fatal(err)
	}
	stub := stubBinary(t)
	reset := hyperv.SetRunnerBinaryForTests(stub)
	t.Cleanup(reset)
	f := &sweepFixture{
		t:      t,
		root:   root,
		tplDir: tplDir,
		parents: func() string {
			p := filepath.Join(t.TempDir(), "parents")
			_ = os.WriteFile(p, nil, 0o644)
			return p
		}(),
		vms: func() string {
			p := filepath.Join(t.TempDir(), "vms")
			_ = os.WriteFile(p, nil, 0o644)
			return p
		}(),
		vmdel: filepath.Join(t.TempDir(), "vmremovals"),
	}
	if err := os.WriteFile(f.vmdel, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ASB_TEST_PARENTS", f.parents)
	t.Setenv("ASB_TEST_VMS", f.vms)
	t.Setenv("ASB_TEST_VMREMOVALS", f.vmdel)
	f.builder = &Builder{StateRoot: root, DiskRoot: root, Hyperv: hyperv.NewService(hyperv.NewRunner())}
	for _, id := range ids {
		if err := os.MkdirAll(filepath.Join(root, "sandboxes", id), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

// sweep runs the sweep with the DISK build-info loaded (the post-save view
// callers without an in-flight build have).
func (f *sweepFixture) sweep() error {
	bi, err := LoadBuildInfo(f.root)
	if err != nil {
		return err
	}
	return f.builder.SweepTemplates(context.Background(), bi)
}

func (f *sweepFixture) writeTemplate(liveName string) {
	f.t.Helper()
	for _, suffix := range []string{".vhdx", "-seed.iso"} {
		if err := os.WriteFile(filepath.Join(f.tplDir, liveName+suffix), []byte("x"), 0o644); err != nil {
			f.t.Fatal(err)
		}
	}
}

func (f *sweepFixture) setBuildInfo(current map[string]string) {
	f.t.Helper()
	bi := &state.BuildInfo{Images: map[string]*state.TemplateBuildInfo{}}
	for key, name := range current {
		if name == "" {
			continue
		}
		bi.Images[key] = &state.TemplateBuildInfo{TemplateVmName: name}
	}
	if err := state.NewBuildInfoStore(f.root).Save(bi); err != nil {
		f.t.Fatal(err)
	}
}

func (f *sweepFixture) addClone(id, file, parentVhdx string) {
	f.t.Helper()
	clone := filepath.Join(f.root, "sandboxes", id, file)
	if err := os.WriteFile(clone, []byte("clone"), 0o644); err != nil {
		f.t.Fatal(err)
	}
	pf, err := os.OpenFile(f.parents, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		f.t.Fatal(err)
	}
	defer pf.Close()
	// hyperv.DiskInfo's line format: "path|VirtualSize|ParentPath".
	_, _ = pf.WriteString(clone + "|16106127360|" + parentVhdx + "\n")
}

func (f *sweepFixture) setVMs(names ...string) {
	f.t.Helper()
	if err := os.WriteFile(f.vms, []byte(strings.Join(names, "\n")), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *sweepFixture) vmRemoved(name string) bool {
	f.t.Helper()
	b, _ := os.ReadFile(f.vmdel)
	return strings.Contains(string(b), "'"+name+"'")
}

func (f *sweepFixture) exists(rel string) bool {
	f.t.Helper()
	_, err := os.Stat(filepath.Join(f.root, rel))
	return err == nil
}

func TestSweepRemovesSupersededUnreferencedTemplate(t *testing.T) {
	f := newSweepFixture(t) // no sandboxes
	f.writeTemplate("asb-sbx-template-old")
	f.writeTemplate("asb-sbx-template-new")
	f.setBuildInfo(map[string]string{"sandbox": "asb-sbx-template-new"})
	f.setVMs("asb-sbx-template-old", "asb-sbx-template-new")
	if err := f.sweep(); err != nil {
		t.Fatal(err)
	}
	if f.exists("sandboxes/.templates/asb-sbx-template-old.vhdx") {
		t.Error("superseded unreferenced VHDX must be removed")
	}
	if f.exists("sandboxes/.templates/asb-sbx-template-old-seed.iso") {
		t.Error("superseded unreferenced seed ISO must be removed")
	}
	if !f.exists("sandboxes/.templates/asb-sbx-template-new.vhdx") ||
		!f.exists("sandboxes/.templates/asb-sbx-template-new-seed.iso") {
		t.Error("current template pair must survive the sweep")
	}
	if !f.vmRemoved("asb-sbx-template-old") {
		t.Error("superseded unreferenced VM must get the Stop-VM/Remove-VM pass")
	}
	if f.vmRemoved("asb-sbx-template-new") {
		t.Error("current template VM must NOT be removed")
	}
}

func TestSweepKeepsTemplateReferencedBySandboxClone(t *testing.T) {
	f := newSweepFixture(t, "default")
	f.writeTemplate("asb-sbx-template-old")
	f.writeTemplate("asb-sbx-template-new")
	f.setBuildInfo(map[string]string{"sandbox": "asb-sbx-template-new"})
	f.setVMs("asb-sbx-template-old", "asb-sbx-template-new")
	f.addClone("default", "sandbox.vhdx", filepath.Join(f.tplDir, "asb-sbx-template-old.vhdx"))
	if err := f.sweep(); err != nil {
		t.Fatal(err)
	}
	if !f.exists("sandboxes/.templates/asb-sbx-template-old.vhdx") {
		t.Fatal("clone-referenced template VHDX must be KEPT (existing VMs keep working)")
	}
	if f.exists("sandboxes/.templates/asb-sbx-template-old-seed.iso") {
		t.Error("seed ISO of a superseded-but-referenced template must still go (no runtime role)")
	}
	if f.vmRemoved("asb-sbx-template-old") {
		t.Error("referenced template VM must not be removed while clones parent on it")
	}
	if !f.exists("sandboxes/.templates/asb-sbx-template-new.vhdx") {
		t.Error("current template must survive")
	}
}

func TestSweepRunsAfterLastReferencingSandboxIsDeleted(t *testing.T) {
	// post-delete state: the referencing clone is GONE, the stale pair + VM
	// remain → sweep cleans them.
	f := newSweepFixture(t)
	f.writeTemplate("asb-sbx-template-old")
	f.writeTemplate("asb-sbx-template-new")
	f.setBuildInfo(map[string]string{"sandbox": "asb-sbx-template-new"})
	f.setVMs("asb-sbx-template-old")
	if err := f.sweep(); err != nil {
		t.Fatal(err)
	}
	if f.exists("sandboxes/.templates/asb-sbx-template-old.vhdx") {
		t.Error("stale template must be removed once no clone references it")
	}
	if !f.vmRemoved("asb-sbx-template-old") {
		t.Error("stale template VM must be removed post-delete")
	}
}

func TestSweepRemovesOrphanedMidBuildAttempt(t *testing.T) {
	// killed-mid-build recovery: a template VM/VHDX/ISO build-info does not
	// know about and no clone references.
	f := newSweepFixture(t)
	f.writeTemplate("asb-sbx-template-abc123")
	f.writeTemplate("asb-sbx-template-current")
	f.setBuildInfo(map[string]string{"sandbox": "asb-sbx-template-current"})
	f.setVMs("asb-sbx-template-abc123")
	if err := f.sweep(); err != nil {
		t.Fatal(err)
	}
	if f.exists("sandboxes/.templates/asb-sbx-template-abc123.vhdx") ||
		f.exists("sandboxes/.templates/asb-sbx-template-abc123-seed.iso") {
		t.Error("orphaned build attempt must be swept (VHDX + seed ISO)")
	}
	if !f.vmRemoved("asb-sbx-template-abc123") {
		t.Error("orphaned build-attempt VM must be removed")
	}
}

func TestSweepIgnoresNonTemplateArtifacts(t *testing.T) {
	f := newSweepFixture(t)
	f.setBuildInfo(map[string]string{})
	for _, name := range []string{"notes.txt", "asb-sbx-template.vhdx.bak"} {
		if err := os.WriteFile(filepath.Join(f.tplDir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.sweep(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"notes.txt", "asb-sbx-template.vhdx.bak"} {
		if !f.exists("sandboxes/.templates/" + name) {
			t.Errorf("non-template file %s must survive the sweep", name)
		}
	}
}

func TestSweepLeavesTemplatesOutsideDiskRoot(t *testing.T) {
	f := newSweepFixture(t)
	f.setBuildInfo(map[string]string{})
	f.writeTemplate("asb-sbx-template-local")
	f.setVMs("asb-sbx-template-local", "asb-gw-template-elsewhere")
	if err := f.sweep(); err != nil {
		t.Fatal(err)
	}
	if f.vmRemoved("asb-gw-template-elsewhere") || !f.vmRemoved("asb-sbx-template-local") {
		t.Fatal("sweep must remove only stale template VMs with a disk in this root")
	}
}

func TestSweepAfterDeleteNeverFailsTheDelete(t *testing.T) {
	f := newSweepFixture(t)
	f.writeTemplate("asb-sbx-template-old")
	f.setBuildInfo(map[string]string{})
	SweepAfterDelete(context.Background(), f.builder) // best-effort wrapper: must not panic/propagate
}

func TestSweepWithStaleBuildInfoKeepsFreshTemplates(t *testing.T) {
	// REGRESSION GUARD: a mid-build sweep that re-loads build-info FROM DISK
	// — but Build saves build-info only at
	// the END, so a mid-build sweep would see the OLD names as "current" and
	// delete the JUST-BUILT pair as orphans. The caller's in-memory bi
	// (passed here as the post-build view) must be the authority: the fresh
	// pair survives; the superseded pair goes only when no clone references it.
	f := newSweepFixture(t) // no sandboxes: nothing holds the old pair
	f.writeTemplate("asb-sbx-template-old")
	f.writeTemplate("asb-sbx-template-fresh")
	f.setBuildInfo(map[string]string{"sandbox": "asb-sbx-template-old"}) // disk = pre-save
	f.setVMs("asb-sbx-template-old", "asb-sbx-template-fresh")
	// in-memory view AFTER bi.Set (what Build passes post-Save)
	freshBI := &state.BuildInfo{Images: map[string]*state.TemplateBuildInfo{
		"sandbox": {TemplateVmName: "asb-sbx-template-fresh"},
	}}
	if err := f.builder.SweepTemplates(context.Background(), freshBI); err != nil {
		t.Fatal(err)
	}
	if !f.exists("sandboxes/.templates/asb-sbx-template-fresh.vhdx") ||
		!f.exists("sandboxes/.templates/asb-sbx-template-fresh-seed.iso") {
		t.Fatal("freshly built template must survive a sweep passed the in-memory (fresh) build-info")
	}
	if f.vmRemoved("asb-sbx-template-fresh") {
		t.Error("freshly built template VM must NOT be removed by the post-build sweep")
	}
	if f.exists("sandboxes/.templates/asb-sbx-template-old.vhdx") {
		t.Error("superseded unreferenced template must still be removed (sweep did its job)")
	}
}

func TestTemplateVhdxExistsSelfHeal(t *testing.T) {
	f := newSweepFixture(t)
	if f.builder.templateVhdxExists("") {
		t.Error("empty name must report missing")
	}
	if f.builder.templateVhdxExists("asb-sbx-template-ghost") {
		t.Error("missing file must report missing")
	}
	f.writeTemplate("asb-sbx-template-real")
	if !f.builder.templateVhdxExists("asb-sbx-template-real") {
		t.Error("existing file must report present")
	}
}
