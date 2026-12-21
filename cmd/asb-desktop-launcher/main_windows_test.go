package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDesktopCommand(t *testing.T) {
	root := filepath.Join(t.TempDir(), "Test User", ".asb-desktop")
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	pointer := filepath.Join(root, "versions")
	if _, err := desktopCommand(root); err == nil {
		t.Fatal("accepted missing version")
	}
	for _, tc := range []struct{ versions, want string }{
		{"v0.2.0\n", "v0.2.0"},
		{"v1.10.3\nv0.2.0\n", "v1.10.3"},
		{"v0.2.0\nv1.10.3\n", "v0.2.0"},
		{"", ""},
		{"..\\other\nv0.2.0\n", ""},
		{"v0.2.0-dev\n", ""},
		{"v01.2.0\n", ""},
		{"v0.2.0\njunk\n", ""},
		{"v0.2.0\nv0.1.0\nv0.0.1\n", ""},
	} {
		if err := os.WriteFile(pointer, []byte(tc.versions), 0600); err != nil {
			t.Fatal(err)
		}
		cmd, err := desktopCommand(root)
		if tc.want == "" {
			if err == nil {
				t.Errorf("accepted %q", tc.versions)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(root, "releases", tc.want, "app", "agent-sandbox.exe")
		if cmd.Dir != root || cmd.Path != target || len(cmd.Args) != 1 || cmd.Args[0] != target {
			t.Errorf("wrong command for %q: %+v", tc.versions, cmd)
		}
	}
}
