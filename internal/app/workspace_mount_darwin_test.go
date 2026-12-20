package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"golang.org/x/sys/unix"
)

func TestMountRequiresEmptyDirectory(t *testing.T) {
	root := t.TempDir()
	empty := filepath.Join(root, "empty")
	if _, err := emptyMountPoint(empty); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "project")
	if err := os.WriteFile(file, []byte("project"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(empty, link); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{root, file, link} {
		if _, err := emptyMountPoint(path); err == nil {
			t.Errorf("accepted unsafe path %s", path)
		}
	}
	if _, err := emptyMountPoint(empty, root); err == nil {
		t.Error("mounted inside state root")
	}
	if p, err := mountPath(filepath.Join(link, "child")); err != nil || filepath.Base(filepath.Dir(p)) != "empty" {
		t.Fatalf("parent alias: %q, %v", p, err)
	}
}

func TestMountIdentity(t *testing.T) {
	fs := unix.Statfs_t{Owner: uint32(os.Getuid()), Fsid: unix.Fsid{Val: [2]int32{5, 6}}}
	copy(fs.Fstypename[:], "nfs")
	copy(fs.Mntfromname[:], "localhost:/")
	m := workspaceMount{FSID: fs.Fsid}
	if !m.matches(&fs) || m.matches(nil) {
		t.Fatal("incorrect local NFS identity")
	}
	other := fs
	other.Fsid.Val[0]++
	if m.matches(&other) {
		t.Fatal("would eject a replacement filesystem")
	}
	other = fs
	other.Owner++
	if m.matches(&other) {
		t.Fatal("would eject another user's mount")
	}
	other = fs
	copy(other.Mntfromname[:], "remote:/")
	if m.matches(&other) {
		t.Fatal("would eject remote NFS")
	}
}

func TestStaleMountCleanupIsScoped(t *testing.T) {
	env := &Env{StateRoot: t.TempDir()}
	dir := mountDir(env, "demo")
	local := t.TempDir()
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	record, err := json.Marshal(workspaceMount{Path: local})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"default", "other"} {
		if err := os.WriteFile(mountRecord(dir, name), record, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := UnmountWorkspace(t.Context(), env, "demo", "other"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(mountRecord(dir, "default")); err != nil {
		t.Fatal("default receipt removed during targeted unmount")
	}
	if _, err := os.Stat(mountRecord(dir, "other")); !os.IsNotExist(err) {
		t.Fatal("stale receipt not removed")
	}
	for range 2 {
		if err := UnmountWorkspace(t.Context(), env, "demo", ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(local); err != nil {
		t.Fatal("local directory must survive")
	}
	if err := os.WriteFile(mountRecord(dir, "default"), []byte("bad record"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := DeleteSandbox(context.Background(), env, "demo", DeleteOptions{Force: true}); err == nil {
		t.Fatal("force delete ignored an unreadable mount record")
	}
}

func TestMountCommandUsesLoopbackAndSynchronousWrites(t *testing.T) {
	args := rcloneArgs("/path with spaces", "/data/workspace/project", "/key", "/cache", 23456)
	if !slices.Equal(args[:3], []string{"nfsmount", ":sftp:/data/workspace/project", "/path with spaces"}) {
		t.Fatal(args)
	}
	for flag, value := range map[string]string{
		"--addr": "127.0.0.1:0", "--sftp-host": "127.0.0.1", "--sftp-user": "agent",
		"--sftp-port": "23456", "--sftp-key-file": "/key", "--sftp-shell-type": "none",
		"--vfs-cache-mode": "writes", "--vfs-write-back": "0s", "--config": os.DevNull,
	} {
		i := slices.Index(args, flag)
		if i < 0 || i+1 >= len(args) || args[i+1] != value {
			t.Fatalf("bad %s in %v", flag, args)
		}
	}
}
