package qcow2

import (
	"path/filepath"
	"runtime"
	"testing"
)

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
