package state

import (
	"testing"
	"time"
)

// The run-time advisory fires only when BOTH sides are known and they differ:
// an untracked template or a never-checked host must stay silent (no false
// "your base is old" on every run).
func TestBaseImageStale(t *testing.T) {
	const remote = "aaaa"
	const other = "bbbb"
	cases := []struct {
		name string
		bi   *BuildInfo
		want bool
	}{
		{"never checked", &BuildInfo{Images: map[string]*TemplateBuildInfo{ImageKeySandbox: {BaseImageHash: remote}}}, false},
		{"no template entry", &BuildInfo{Images: map[string]*TemplateBuildInfo{}, Remote: &RemoteImageInfo{SHA256: remote}}, false},
		{"untracked template", &BuildInfo{Images: map[string]*TemplateBuildInfo{ImageKeySandbox: {}}, Remote: &RemoteImageInfo{SHA256: remote}}, false},
		{"current", &BuildInfo{Images: map[string]*TemplateBuildInfo{ImageKeySandbox: {BaseImageHash: remote}}, Remote: &RemoteImageInfo{SHA256: remote}}, false},
		{"behind upstream", &BuildInfo{Images: map[string]*TemplateBuildInfo{ImageKeySandbox: {BaseImageHash: other}}, Remote: &RemoteImageInfo{SHA256: remote}}, true},
		{"case-insensitive digest", &BuildInfo{Images: map[string]*TemplateBuildInfo{ImageKeySandbox: {BaseImageHash: "AAAA"}}, Remote: &RemoteImageInfo{SHA256: remote}}, false},
	}
	for _, tc := range cases {
		if got := tc.bi.BaseImageStale(); got != tc.want {
			t.Errorf("%s: BaseImageStale = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// RemoteCheckDue is the once-a-day gate: absent/zero → due; fresh → not due;
// older than the age → due.
func TestRemoteCheckDue(t *testing.T) {
	age := 24 * time.Hour
	if !(&BuildInfo{}).RemoteCheckDue(age) {
		t.Error("a never-checked build-info must be due")
	}
	if !(&BuildInfo{Remote: &RemoteImageInfo{}}).RemoteCheckDue(age) {
		t.Error("a zero CheckedAt must be due")
	}
	fresh := &BuildInfo{Remote: &RemoteImageInfo{CheckedAt: time.Now().Add(-time.Hour)}}
	if fresh.RemoteCheckDue(age) {
		t.Error("an hour-old check must not be due")
	}
	stale := &BuildInfo{Remote: &RemoteImageInfo{CheckedAt: time.Now().Add(-25 * time.Hour)}}
	if !stale.RemoteCheckDue(age) {
		t.Error("a 25-hour-old check must be due")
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
		Remote: &RemoteImageInfo{SHA256: "abc123", CheckedAt: time.Now().UTC().Truncate(time.Second)},
	}
	if err := store.Save(bi); err != nil {
		t.Fatal(err)
	}
	got, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if got.Remote == nil || got.Remote.SHA256 != "abc123" {
		t.Fatalf("Remote = %+v", got.Remote)
	}
	if e := got.Get(ImageKeySandbox); e == nil || e.BaseImageHash != "abc123" {
		t.Fatalf("sandbox entry = %+v", got.Get(ImageKeySandbox))
	}
	if got.BaseImageStale() {
		t.Error("round-tripped current entry reported stale")
	}
}
