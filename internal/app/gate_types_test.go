package app

import (
	"strings"
	"testing"
	"time"

	"asb/internal/state"
)

// fakeMeta is a repoMeta stub for gate-table tests.
type fakeMeta struct {
	gitRepo bool
	dirty   bool
	branch  string
	head    string
	origin  string
}

func (f fakeMeta) IsGitRepo() bool { return f.gitRepo }
func (f fakeMeta) IsDirty() bool   { return f.dirty }
func (f fakeMeta) Branch() string  { return f.branch }
func (f fakeMeta) Head() string    { return f.head }
func (f fakeMeta) Origin() string  { return f.origin }

var (
	inSync = fakeMeta{gitRepo: true, branch: "main", head: "aaa", origin: "o"}
	// In-sync needs same branch+HEAD, NO SOURCE WIP, clean
	// destination. Source WIP must block the no-op (real bug #9: the gate
	// only checked the destination, so source-side uncommitted changes
	// never transferred and "already in sync" fired wrongly).
	srcWIP = fakeMeta{gitRepo: true, dirty: true, branch: "main", head: "aaa", origin: "o"}
	dstWIP = fakeMeta{gitRepo: true, dirty: true, branch: "main", head: "aaa", origin: "o"}
	// dst head distinct from src head: diverged unless dst is an ancestor.
	diverged = fakeMeta{gitRepo: true, branch: "main", head: "bbb", origin: "o"}
)

func TestSyncGatesInSync(t *testing.T) {
	allow, inSync, reason := SyncGates(inSync, inSync, false, false, false)
	if !allow || !inSync {
		t.Fatalf("identical clean repos must be in-sync: allow=%v inSync=%v reason=%v", allow, inSync, reason)
	}
}

func TestSyncGatesSourceWIPNotInSync(t *testing.T) {
	allow, inSync, _ := SyncGates(srcWIP, inSync, false, false, false)
	if !allow {
		t.Fatal("source WIP with clean destination must be allowed to transfer")
	}
	if inSync {
		t.Fatal("source WIP must NOT fire the in-sync no-op (in-sync requires no source WIP)")
	}
}

func TestSyncGatesDirtyDestinationRefused(t *testing.T) {
	allow, inSync, reason := SyncGates(inSync, dstWIP, false, false, false)
	if allow || inSync {
		t.Fatalf("dirty destination must refuse without --force: allow=%v reason=%v", allow, reason)
	}
	if reason != ErrDirtyDestination || !strings.Contains(reason.Error(), "uncommitted") {
		t.Fatalf("refusal reason must mention uncommitted changes, got %q", reason)
	}
}

func TestSyncGatesDivergenceRefused(t *testing.T) {
	// Divergence: destination has commits the source lacks → refuse without
	// --force (real gap: this gate was never implemented). Distinct heads:
	// equal heads would be the in-sync case (ancestor ⇒ not diverged).
	allow, _, reason := SyncGates(inSync, diverged, false, false, true)
	if allow {
		t.Fatalf("dst-ahead divergence must refuse without --force, got reason=%v", reason)
	}
	if !strings.Contains(reason.Error(), "commits") {
		t.Fatalf("refusal reason must mention destination commits, got %q", reason)
	}
}

func TestSyncGatesNoDivergenceWhenAncestor(t *testing.T) {
	// dst head ancestor of src head = fast-forwardable → allowed
	allow, _, _ := SyncGates(inSync, diverged, false, false, false)
	if !allow {
		t.Fatal("non-diverged transfer must be allowed")
	}
}

func TestSyncGatesDivergenceOverriddenByForce(t *testing.T) {
	allow, inSync, _ := SyncGates(inSync, diverged, true, false, true)
	if !allow || inSync {
		t.Fatalf("--force must override divergence: allow=%v inSync=%v", allow, inSync)
	}
}

func TestSyncGatesFullBypassesAll(t *testing.T) {
	allow, inSync, _ := SyncGates(srcWIP, dstWIP, true, false, true)
	if !allow || inSync {
		t.Fatalf("--full must bypass gates and the no-op: allow=%v inSync=%v", allow, inSync)
	}
}

func TestSyncGatesForceOverridesDirty(t *testing.T) {
	allow, inSync, _ := SyncGates(inSync, dstWIP, false, true, false)
	if !allow || inSync {
		t.Fatalf("--force must override a dirty destination: allow=%v inSync=%v", allow, inSync)
	}
}

func TestDstAheadOf(t *testing.T) {
	probe := func(dst, src string) (bool, error) {
		return dst == "anc", nil // dstIsAncestor only when dst=="anc"
	}
	if dstAheadOf(probe, "", "src") {
		t.Fatal("empty dst head = no divergence possible")
	}
	if !dstAheadOf(probe, "dst", "") {
		t.Fatal("unborn src over committed dst = diverged (src push would orphan dst commits)")
	}
	if dstAheadOf(probe, "anc", "src") {
		t.Fatal("dst ancestor of src = fast-forwardable, not diverged")
	}
	if !dstAheadOf(probe, "not", "src") {
		t.Fatal("dst not an ancestor of src = diverged")
	}
	if !dstAheadOf(func(string, string) (bool, error) { return false, errTest{} }, "d", "s") {
		t.Fatal("probe failure must fail CLOSED (refuse without --force)")
	}
}

type errTest struct{}

func (errTest) Error() string { return "probe failed" }

// mergeBaseAncestor maps the in-guest/host probe exit codes (bug #12: the
// first mapping inverted the fast-forward case — `exit <= 1 && exit != 1`
// is true only for 0, so a src head unknown to the destination (≥2, the
// normal forward case) was treated as DIVERGED and refused).
func TestMergeBaseAncestor(t *testing.T) {
	cases := []struct {
		exit    int
		anc     bool
		diverge bool // anc==false → dstAheadOf will refuse
	}{
		{0, true, false},   // dst ancestor of src → allow
		{1, false, true},   // dst not ancestor → diverged
		{2, true, false},   // src unresolvable → forward case → allow
		{128, true, false}, // git generic error on src → forward case → allow
		{3, false, true},   // dst unresolvable → fail closed
	}
	for _, c := range cases {
		anc, err := mergeBaseAncestor(c.exit)
		if err != nil {
			t.Fatalf("exit %d: unexpected error %v", c.exit, err)
		}
		if anc != c.anc {
			t.Fatalf("exit %d: ancestor=%v want %v", c.exit, anc, c.anc)
		}
		// dstAheadOf must refuse exactly when the mapping says diverged
		if got := dstAheadOf(func(string, string) (bool, error) { return anc, nil }, "d", "s"); got != c.diverge {
			t.Fatalf("exit %d: dstAheadOf=%v want %v", c.exit, got, c.diverge)
		}
	}
}

func TestTemplatesChanged(t *testing.T) {
	created := time.Now().UTC().Truncate(time.Second)
	st := &state.State{CreatedAt: created, VMS: &state.VMS{}, Refresh: state.Refresh{TemplateImageHash: "original"}}
	builds := &state.BuildInfo{}
	check := func(want bool) {
		t.Helper()
		if got := TemplatesChanged(st, builds); got != want {
			t.Fatalf("TemplatesChanged = %v, want %v", got, want)
		}
	}
	check(false)
	builds.Set(state.ImageKeySandbox, &state.TemplateBuildInfo{ContentHash: "updated"})
	check(true)
	st.Config.Distro = "kali"
	check(false)
	b := &state.TemplateBuildInfo{TemplateVmName: "kali", ContentHash: "original", BuiltAt: created.Add(time.Millisecond)}
	builds.Set("sandbox-kali", b)
	check(false)
	b.ContentHash = "new"
	check(true)
	st.Refresh.TemplateImageHash = ""
	check(false)
	b.BuiltAt = created.Add(time.Minute)
	check(true)
	st.VMS.Sandbox.Template = "kali"
	check(false)
	b.TemplateVmName = "new-base"
	check(true)
	st.VMS.Sandbox.Template = "new-base"
	builds.Set(state.ImageKeyGateway, &state.TemplateBuildInfo{TemplateVmName: "gw", BuiltAt: created.Add(time.Minute)})
	check(true)
	st.VMS.Gateway.Template = "gw"
	check(false)
	st.VMS.Gateway.Template = "old"
	check(true)
}

func TestTemplatesChangedUbuntuVariants(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	pair := func(nested bool, hash string) *state.State {
		return &state.State{CreatedAt: now, Config: state.Config{Nested: nested},
			VMS:     &state.VMS{Sandbox: state.VMRef{Template: hash + "-old", BaseImageHash: "base"}, Gateway: state.VMRef{Template: "gw"}},
			Refresh: state.Refresh{TemplateImageHash: hash}}
	}
	lean, nested := pair(false, "lean"), pair(true, "nested")
	builds := &state.BuildInfo{}
	builds.Set(state.ImageKeyGateway, &state.TemplateBuildInfo{TemplateVmName: "gw"})
	b := &state.TemplateBuildInfo{TemplateVmName: "nested-new", ContentHash: "nested", AlternateContentHash: "lean", Nested: true, BaseImageHash: "base", BuiltAt: now.Add(time.Hour), EquivalentSince: now.Add(-time.Hour)}
	builds.Set(state.ImageKeySandbox, b)
	check := func(standard, withNested bool) {
		t.Helper()
		if a, n := TemplatesChanged(lean, builds), TemplatesChanged(nested, builds); a != standard || n != withNested {
			t.Errorf("standard/nested drift = %v/%v, want %v/%v", a, n, standard, withNested)
		}
	}
	check(false, false)
	b.TemplateVmName = "lean-new"
	b.Nested = false
	b.ContentHash, b.AlternateContentHash = "lean", "nested"
	check(false, false)
	b.AlternateContentHash = "nested-fix"
	check(false, true)
	b.AlternateContentHash = "nested"
	b.BaseImageHash = "updated"
	check(true, true)
	b.BaseImageHash = "base"
	b.EquivalentSince = time.Time{}
	check(true, false) // explicit rebuild of only the standard variant
	lean.VMS.Sandbox.Template = b.TemplateVmName
	check(false, false)
	builds.Get(state.ImageKeyGateway).TemplateVmName = "gw2"
	check(true, true)
}
