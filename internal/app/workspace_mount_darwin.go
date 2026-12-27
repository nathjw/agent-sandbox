package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"asb/internal/cli"
	"asb/internal/guest"
	"asb/internal/state"
	"asb/internal/virt"

	"golang.org/x/sys/unix"
)

// Remember the kernel mount identity, not a PID or just a path. A user can
// eject the volume in Finder and reuse the directory for a different disk.
type workspaceMount struct {
	Path string
	FSID unix.Fsid
}

func mountAt(path string) (*unix.Statfs_t, error) {
	// Avoid calling stat on a dead NFS server during stop/delete.
	for {
		n, err := unix.Getfsstat(nil, unix.MNT_NOWAIT)
		if err != nil {
			return nil, err
		}
		list := make([]unix.Statfs_t, n+8)
		n, err = unix.Getfsstat(list, unix.MNT_NOWAIT)
		if err != nil {
			return nil, err
		}
		if n >= len(list) {
			continue
		}
		for i := range list[:n] {
			if unix.ByteSliceToString(list[i].Mntonname[:]) == path {
				return &list[i], nil
			}
		}
		return nil, nil
	}
}

func localNFS(fs *unix.Statfs_t) bool {
	return fs != nil && fs.Owner == uint32(os.Getuid()) &&
		unix.ByteSliceToString(fs.Fstypename[:]) == "nfs" &&
		unix.ByteSliceToString(fs.Mntfromname[:]) == "localhost:/"
}

func (m workspaceMount) matches(fs *unix.Statfs_t) bool {
	return localNFS(fs) && fs.Fsid == m.FSID
}

func mountDir(env *Env, id string) string {
	return filepath.Join(env.StateRoot, "mounts", id)
}

func lockMounts(ctx context.Context, dir string) (func(), error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	return state.AcquireFileLockContext(ctx, filepath.Join(dir, "lock"))
}

func mountRecord(dir, workspace string) string {
	return filepath.Join(dir, workspace+".json")
}

func readMount(path string) (workspaceMount, error) {
	var m workspaceMount
	data, err := os.ReadFile(path)
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal(data, &m); err != nil {
		return m, fmt.Errorf("read mount record %s: %w", path, err)
	}
	if !filepath.IsAbs(m.Path) || m.Path != filepath.Clean(m.Path) {
		return m, fmt.Errorf("invalid mount path in %s", path)
	}
	return m, nil
}

// Resolve the parent before comparing receipts (e.g. /var and /private/var).
// Never follow a final symlink over a user's existing directory.
func mountPath(path string) (string, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(path))
	if os.IsNotExist(err) {
		return path, nil
	}
	if err != nil {
		return "", err
	}
	return filepath.Join(parent, filepath.Base(path)), nil
}

func emptyMountPoint(path string, roots ...string) (string, error) {
	if err := os.MkdirAll(path, 0700); err != nil {
		return "", err
	}
	fi, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !fi.IsDir() {
		return "", fmt.Errorf("mount point must be a directory, not a symlink or file: %s", path)
	}
	path, err = filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	// A future state or disk cleanup must never traverse a mounted guest.
	for _, root := range roots {
		if root == "" {
			continue
		}
		root, err = filepath.EvalSymlinks(root)
		if err != nil {
			return "", err
		}
		rel, err := filepath.Rel(strings.ToLower(root), strings.ToLower(path))
		if err != nil || filepath.IsLocal(rel) {
			return "", fmt.Errorf("choose a mount point outside %s", root)
		}
	}
	if fs, err := mountAt(path); err != nil {
		return "", err
	} else if fs != nil {
		return "", fmt.Errorf("%s is already mounted", path)
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return "", err
	}
	if len(entries) != 0 {
		return "", fmt.Errorf("mount point must be empty: %s", path)
	}
	return path, nil
}

// The label is used for both the local directory and the mount record.
// "@" cannot occur in a workspace name, including on case-insensitive Macs.
const dataMountLabel = "@data"

func mountTarget(st *state.State, workspace string) (label, remote string, err error) {
	if workspace == "" {
		return dataMountLabel, "/data", nil
	}
	if err := cli.ValidateWorkspaceName(workspace); err != nil {
		return "", "", err
	}
	ws := st.WorkspaceByName(workspace)
	if ws == nil || ws.InVmPath != "/data/workspace/"+workspace {
		return "", "", fmt.Errorf("unknown workspace %q in sandbox %q", workspace, st.ID)
	}
	return workspace, ws.InVmPath, nil
}

// MountWorkspace exposes /data by default or one explicitly requested workspace.
// The per-sandbox lock is also held across teardown, so a new mount cannot
// slip between the unmount check and a poweroff.
func MountWorkspace(ctx context.Context, env *Env, id, workspace, path string) (string, error) {
	dir := mountDir(env, id)
	unlock, err := lockMounts(ctx, dir)
	if err != nil {
		return "", err
	}
	defer unlock()
	st, err := loadMutableWorkspace(state.NewStore(env.SandboxDir(id)))
	if err != nil {
		return "", err
	}
	label, remote, err := mountTarget(st, workspace)
	if err != nil {
		return "", err
	}
	if st.VMS == nil {
		return "", fmt.Errorf("sandbox %q has no VM record", id)
	}
	addr, err := virt.ResolveSSH(ctx, env.VMRuntime(), st.VMS.Sandbox.Name)
	if err != nil {
		return "", err
	}
	host, port := guest.SSHHostPort(addr)
	if host != "127.0.0.1" || port == 22 {
		return "", fmt.Errorf("no forwarded SSH port, run 'asb start %s' first", id)
	}
	if path == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		path = filepath.Join(home, "asb-mounts", id, label)
	}
	path, err = mountPath(path)
	if err != nil {
		return "", err
	}
	record := mountRecord(dir, label)
	if old, err := readMount(record); err == nil {
		fs, err := mountAt(old.Path)
		if err != nil {
			return "", err
		}
		if old.matches(fs) {
			if old.Path == path {
				return old.Path, nil
			}
			return "", fmt.Errorf("%s is mounted at %s, unmount it first", remote, old.Path)
		}
	} else if !os.IsNotExist(err) {
		return "", err
	}
	exe, err := exec.LookPath("rclone")
	if err != nil {
		return "", errors.New("mount requires rclone with nfsmount support (brew install rclone)")
	}
	path, err = emptyMountPoint(path, env.StateRoot, env.DiskRoot)
	if err != nil {
		return "", err
	}
	key := filepath.Join(env.StateRoot, "ssh", "id_ed25519")
	return launchMount(ctx, exe, record, path, remote, key, port)
}

func rcloneArgs(path, remote, key, cache string, port int) []string {
	// Writes mode allows editors to seek and rename. Zero write-back delay
	// makes close synchronous, so a subsequent unmount needn't wait on a timer.
	return []string{"nfsmount", ":sftp:" + remote, path,
		"--config", os.DevNull, "--addr", "127.0.0.1:0",
		"--sftp-host", "127.0.0.1", "--sftp-port", strconv.Itoa(port),
		"--sftp-user", "agent", "--sftp-key-file", key, "--sftp-shell-type", "none",
		// A miss in one mount must not hide a file created through the
		// other mount or by the agent. Match rclone's directory refresh.
		"--option", "nonegnamecache,actimeo=1",
		"--dir-cache-time", "1s", "--cache-dir", cache,
		"--vfs-cache-mode", "writes", "--vfs-write-back", "0s"}
}

func launchMount(ctx context.Context, exe, record, path, remote, key string, port int) (string, error) {
	log, err := os.OpenFile(record+".log", os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return "", err
	}
	defer log.Close()
	cmd := exec.Command(exe, rcloneArgs(path, remote, key, record+".cache", port)...)
	// Keep user rclone remotes, environment overrides and unrelated credentials
	// out of the long-lived mount process.
	cmd.Env = []string{"HOME=" + os.Getenv("HOME"), "PATH=/usr/bin:/bin:/usr/sbin:/sbin"}
	cmd.Dir = "/"
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return "", err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			_ = cmd.Process.Signal(syscall.SIGTERM)
			return "", fmt.Errorf("mount: %w (see %s)", ctx.Err(), log.Name())
		case err := <-done:
			return "", fmt.Errorf("rclone nfsmount exited (%v, see %s)", err, log.Name())
		case <-ticker.C:
			fs, err := mountAt(path)
			if err != nil || fs != nil && !localNFS(fs) {
				_ = cmd.Process.Signal(syscall.SIGTERM)
				return "", fmt.Errorf("could not verify local NFS mount at %s", path)
			}
			if fs == nil {
				continue
			}
			data, err := json.Marshal(workspaceMount{Path: path, FSID: fs.Fsid})
			if err == nil {
				err = os.WriteFile(record+".tmp", data, 0600)
			}
			if err == nil {
				err = os.Rename(record+".tmp", record)
			}
			if err != nil {
				_ = cmd.Process.Signal(syscall.SIGTERM)
				return "", err
			}
			return path, nil
		}
	}
}

func unmountRecord(ctx context.Context, record string) error {
	m, err := readMount(record)
	if err != nil {
		return err
	}
	fs, err := mountAt(m.Path)
	if err != nil {
		return err
	}
	if m.matches(fs) {
		// Normal umount flushes writes and causes rclone nfsmount to exit.
		// Do not force a busy editor off its files, even on delete --force.
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, "/sbin/umount", m.Path).CombinedOutput()
		if err != nil {
			return fmt.Errorf("unmount %s: %w: %s", m.Path, err, strings.TrimSpace(string(out)))
		}
		// Only discard the private cache after a clean eject. A missing
		// volume might have unsent edits after a crash.
		if err := os.RemoveAll(record + ".cache"); err != nil {
			return err
		}
	}
	return os.Remove(record)
}

// An empty workspace selects every mount owned by this sandbox.
func detachWorkspaceMounts(ctx context.Context, env *Env, id, workspace string) (func(), error) {
	if env == nil || env.StateRoot == "" {
		return func() {}, nil
	}
	dir := mountDir(env, id)
	unlock, err := lockMounts(ctx, dir)
	if err != nil {
		return nil, err
	}
	files, err := os.ReadDir(dir)
	if err == nil {
		for _, file := range files {
			name, ok := strings.CutSuffix(file.Name(), ".json")
			if !ok || workspace != "" && name != workspace {
				continue
			}
			if err = unmountRecord(ctx, mountRecord(dir, name)); err != nil {
				break
			}
		}
	}
	if err != nil {
		unlock()
		return nil, err
	}
	return unlock, nil
}

func UnmountWorkspace(ctx context.Context, env *Env, id, workspace string) error {
	if workspace != "" {
		if err := cli.ValidateWorkspaceName(workspace); err != nil {
			return err
		}
	}
	unlock, err := detachWorkspaceMounts(ctx, env, id, workspace)
	if err == nil {
		unlock()
	}
	return err
}
