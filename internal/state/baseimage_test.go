package state

import (
	"testing"
	"time"
)

// The run-time advisory fires only when BOTH sides are known and they differ:
// an untracked template or a never-checked distro must stay silent (no false
// "your base is old" on every run). Distros are tracked independently.
func TestBaseImageStale(t *testing.T) {
	const remote = "aaaa"
	const other = "bbbb"
	cases := []struct {
		name   string
		bi     *BuildInfo
		distro string
		want   bool
	}{
		{"never checked", &BuildInfo{Images: map[string]*TemplateBuildInfo{ImageKeySandbox: {BaseImageHash: remote}}}, "ubuntu", false},
		{"no template entry", &BuildInfo{Images: map[string]*TemplateBuildInfo{}, Remote: map[string]*RemoteImageInfo{"ubuntu": {SHA256: remote}}}, "ubuntu", false},
		{"untracked template", &BuildInfo{Images: map[string]*TemplateBuildInfo{ImageKeySandbox: {}}, Remote: map[string]*RemoteImageInfo{"ubuntu": {SHA256: remote}}}, "ubuntu", false},
		{"current", &BuildInfo{Images: map[string]*TemplateBuildInfo{ImageKeySandbox: {BaseImageHash: remote}}, Remote: map[string]*RemoteImageInfo{"ubuntu": {SHA256: remote}}}, "ubuntu", false},
		{"behind upstream", &BuildInfo{Images: map[string]*TemplateBuildInfo{ImageKeySandbox: {BaseImageHash: other}}, Remote: map[string]*RemoteImageInfo{"ubuntu": {SHA256: remote}}}, "ubuntu", true},
		{"case-insensitive digest", &BuildInfo{Images: map[string]*TemplateBuildInfo{ImageKeySandbox: {BaseImageHash: "AAAA"}}, Remote: map[string]*RemoteImageInfo{"ubuntu": {SHA256: remote}}}, "ubuntu", false},
		{"empty distro id", &BuildInfo{Images: map[string]*TemplateBuildInfo{ImageKeySandbox: {BaseImageHash: other}}, Remote: map[string]*RemoteImageInfo{"ubuntu": {SHA256: remote}}}, "", false},
		{"kali current, ubuntu behind", &BuildInfo{
			Images: map[string]*TemplateBuildInfo{
				ImageKeySandbox:          {BaseImageHash: other},
				"sandbox-kali":           {BaseImageHash: remote},
			},
			Remote: map[string]*RemoteImageInfo{"ubuntu": {SHA256: remote}, "kali": {SHA256: remote}},
		}, "kali", false},
	}
	for _, tc := range cases {
		if got := tc.bi.BaseImageStale(tc.distro); got != tc.want {
			t.Errorf("%s: BaseImageStale(%q) = %v, want %v", tc.name, tc.distro, got, tc.want)
		}
	}
}

// RemoteCheckDue is the once-a-day gate per distro: absent/zero → due; fresh →
// not due; older than the age → due.
func TestRemoteCheckDue(t *testing.T) {
	age := 24 * time.Hour
	if !(&BuildInfo{}).RemoteCheckDue("ubuntu", age) {
		t.Error("a never-checked distro must be due")
	}
	fresh := &BuildInfo{Remote: map[string]*RemoteImageInfo{"ubuntu": {CheckedAt: time.Now().Add(-time.Hour)}}}
	if fresh.RemoteCheckDue("ubuntu", age) {
		t.Error("an hour-old check must not be due")
	}
	if !fresh.RemoteCheckDue("kali", age) {
		t.Error("a never-checked distro must be due even when another is fresh")
	}
	stale := &BuildInfo{Remote: map[string]*RemoteImageInfo{"ubuntu": {CheckedAt: time.Now().Add(-25 * time.Hour)}}}
	if !stale.RemoteCheckDue("ubuntu", age) {
		t.Error("a 25-hour-old check must be due")
	}
}

// The image-key vocabulary: Ubuntu keeps the historical key, other distros are
// suffixed, and an empty (pre-distro) record reads as Ubuntu.
func TestSandboxImageKeyFor(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"", ImageKeySandbox},
		{"ubuntu", ImageKeySandbox},
		{"kali", "sandbox-kali"},
	} {
		if got := SandboxImageKeyFor(tc.in); got != tc.want {
			t.Errorf("SandboxImageKeyFor(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// build-info round-trips the new base fields (the run advisory depends on them
// surviving a save/load).
func TestBuildInfoBaseFieldsRoundTrip(t *testing.T) {
	root := t.TempDir()
	store := NewBuildInfoStore(root)
	bi := &BuildInfo{
		Images: map[string]*TemplateBuildInfo{
			ImageKeySandbox: {TemplateVmName: "asb-sbx-t-1", BaseImageHash: "abc123"},
		},
		Remote: map[string]*RemoteImageInfo{
			"ubuntu": {SHA256: "abc123", CheckedAt: time.Now().UTC().Truncate(time.Second)},
			"kali":   {SHA256: "def456", CheckedAt: time.Now().UTC().Truncate(time.Second)},
		},
	}
	if err := store.Save(bi); err != nil {
		t.Fatal(err)
	}
	got, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if got.Remote["ubuntu"] == nil || got.Remote["ubuntu"].SHA256 != "abc123" {
		t.Fatalf("ubuntu remote = %+v", got.Remote["ubuntu"])
	}
	if got.Remote["kali"] == nil || got.Remote["kali"].SHA256 != "def456" {
		t.Fatalf("kali remote = %+v", got.Remote["kali"])
	}
	if e := got.Get(ImageKeySandbox); e == nil || e.BaseImageHash != "abc123" {
		t.Fatalf("sandbox entry = %+v", got.Get(ImageKeySandbox))
	}
	if got.BaseImageStale("ubuntu") {
		t.Error("round-tripped current entry reported stale")
	}
}
