// Package configrepo: centralized profile/agent/harness configuration from
// a git repo. The user points asb at a repo whose root holds agents/,
// profiles/, and harnesses/; pulls replace/add files in the same-named
// <stateRoot> dirs (existing untracked files are NEVER deleted), and the
// pulled commit is recorded. All git access rides the host `git` binary —
// the same credential chain the user already has (gh auth / credential
// manager), so private repos work out of the box.
package configrepo

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

// Config is the persisted state (<stateRoot>/config-repo.json).
type Config struct {
	URL        string `json:"url"`
	LastCommit string `json:"lastCommit"`
}

// FileName is the state file at the state root.
const FileName = "config-repo.json"

// CacheDir is the local clone cache under the state root.
const CacheDir = "config-repo"

// ErrUnreachable marks a transport/access failure of the CHANGE CHECK — the
// caller (auto-sync on every command) warns and continues with the local
// copies; an explicit `asb config pull` surfaces it as a hard error.
var ErrUnreachable = errors.New("config repo unreachable")

// Path returns the state file path.
func Path(stateRoot string) string { return filepath.Join(stateRoot, FileName) }

// Load reads the config; nil (no error) when not configured.
func Load(stateRoot string) (*Config, error) {
	raw, err := os.ReadFile(Path(stateRoot))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var c Config
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, fmt.Errorf("parse %s: %w", Path(stateRoot), err)
	}
	if c.URL == "" {
		return nil, fmt.Errorf("parse %s: url missing", Path(stateRoot))
	}
	return &c, nil
}

// Save persists the config (0600 like the other state-root files).
func Save(stateRoot string, c *Config) error {
	raw, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(Path(stateRoot), raw, 0o600)
}

// Remove forgets the configuration (local profiles/agents stay).
func Remove(stateRoot string) error {
	err := os.Remove(Path(stateRoot))
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

// netSlowArgs bounds the offline cost of network-touching git invocations
// (the auto-check on every command): an unreachable repo host fails after
// ~15 s of <1 KB/s stall instead of a full TCP timeout on EVERY command.
// Failures stay warn-and-continue (Sync wraps ErrUnreachable).
var netSlowArgs = []string{"-c", "http.lowSpeedLimit=1000", "-c", "http.lowSpeedTime=15"}

// gitOut runs git in dir ("" = cwd) and returns trimmed stdout.
func gitOut(dir string, args ...string) (string, error) {
	argv := append([]string{"-c", "core.quotepath=false"}, args...)
	if dir != "" {
		argv = append([]string{"-C", dir}, argv...)
	}
	out, err := exec.Command("git", argv...).Output()
	if err != nil {
		msg := ""
		if ee, ok := err.(*exec.ExitError); ok {
			msg = strings.TrimSpace(string(ee.Stderr))
		}
		return "", fmt.Errorf("git %s: %s", strings.Join(args, " "), msg)
	}
	return strings.TrimSpace(string(out)), nil
}

// gitOutNet is gitOut with the low-speed bounds (ls-remote/fetch/clone —
// the calls that can block on an unreachable host).
func gitOutNet(dir string, args ...string) (string, error) {
	return gitOut(dir, append(append([]string{}, netSlowArgs...), args...)...)
}

// ExpandURL turns the GitHub owner/repo shorthand into an https URL; full
// URLs and local paths ride verbatim.
func ExpandURL(u string) string {
	u = strings.TrimSpace(u)
	u = strings.TrimSuffix(u, ".git")
	// scp-like ssh syntax (git@host:owner/repo) is already a full URL shape.
	if strings.Contains(u, "://") || strings.Contains(u, ":\\") || strings.HasPrefix(u, "/") || scpLikeRe.MatchString(u) {
		return u
	}
	parts := strings.Split(u, "/")
	if len(parts) == 2 && parts[0] != "" && parts[1] != "" {
		return "https://github.com/" + parts[0] + "/" + parts[1]
	}
	return u
}

// scpLikeRe matches git@host:path (ssh remote syntax) — never shorthand.
var scpLikeRe = regexp.MustCompile(`^[^/]+@[^/]+:`)

// HeadSHA resolves the current commit of <url>'s main branch via ls-remote
// (the cheap change check — no clone/fetch). Errors when main is missing or
// the repo is unreachable.
func HeadSHA(url string) (string, error) {
	out, err := gitOutNet("", "ls-remote", url, "main")
	if err != nil {
		return "", err
	}
	sha, _, _ := strings.Cut(out, "\t")
	sha = strings.TrimSpace(sha)
	if sha == "" {
		return "", fmt.Errorf("no main branch on %s", url)
	}
	return sha, nil
}

// syncedDirs is the repo↔state-root synced set: every folder REQUIRED at
// the repo root and mirrored into the same-named <stateRoot> dir.
var syncedDirs = []string{"agents", "profiles", "harnesses"}

// Sync pulls the config repo into the state root when it changed.
//
// Semantics:
//   - not configured → no-op (false, "", 0, nil)
//   - !force && recorded commit == remote main head → no-op (the cheap
//     ls-remote check only; no fetch, no copy)
//   - otherwise: fetch/clone into the cache, require every syncedDirs
//     folder at the repo root, MIRROR each tree into the same-named
//     <stateRoot> dir (add + replace; never delete untracked files),
//     record the pulled commit.
//
// force (asb config set/pull) always re-copies — also repairs a hand-edited
// local tree. A change-check transport failure returns ErrUnreachable
// (wrapped) WITHOUT touching anything.
func Sync(stateRoot, url, lastCommit string, force bool) (pulled bool, commit string, files int, err error) {
	head, err := HeadSHA(url)
	if err != nil {
		return false, "", 0, fmt.Errorf("%w: %v", ErrUnreachable, err)
	}
	if !force && lastCommit != "" && lastCommit == head {
		return false, head, 0, nil
	}
	cache := filepath.Join(stateRoot, CacheDir)
	if err := refreshCache(cache, url); err != nil {
		return false, "", 0, err
	}
	// Shape contract: every synced folder must exist at the repo root. A
	// repo predating a new synced dir hits this on its first post-change
	// sync — name EVERY missing dir and the exact repair, because the
	// obvious fix has a trap: git won't track an empty dir, so a bare
	// mkdir-and-push silently changes nothing.
	var missing []string
	for _, d := range syncedDirs {
		if info, err := os.Stat(filepath.Join(cache, d)); err != nil || !info.IsDir() {
			missing = append(missing, d+"/")
		}
	}
	if len(missing) > 0 {
		folders := "folder"
		if len(missing) > 1 {
			folders = "folders"
		}
		return false, "", 0, fmt.Errorf(
			"config repo %s: missing %s %s at the repo root — add each dir to the repo and push to main (git won't track an empty dir: keep a .gitkeep file inside)",
			url, strings.Join(missing, ", "), folders)
	}
	for _, d := range syncedDirs {
		n, err := mirrorTree(filepath.Join(cache, d), filepath.Join(stateRoot, d))
		if err != nil {
			return false, "", 0, err
		}
		files += n
	}
	if err := Save(stateRoot, &Config{URL: url, LastCommit: head}); err != nil {
		return false, "", 0, err
	}
	return true, head, files, nil
}

// refreshCache makes the cache clone match the remote main (fetch + reset;
// a corrupted cache is re-cloned once).
func refreshCache(cache, url string) error {
	if _, err := os.Stat(filepath.Join(cache, ".git")); err == nil {
		if err := fetchReset(cache, url); err == nil {
			return nil
		}
		// corrupted/shallow-broken cache → nuke + fresh clone once
		_ = os.RemoveAll(cache)
	}
	return clone(cache, url)
}

func fetchReset(cache, url string) error {
	if _, err := gitOut(cache, "remote", "set-url", "origin", url); err != nil {
		return err
	}
	if _, err := gitOutNet(cache, "fetch", "--depth", "1", "origin", "main"); err != nil {
		return err
	}
	if _, err := gitOut(cache, "reset", "--hard", "FETCH_HEAD"); err != nil {
		return err
	}
	_, err := gitOut(cache, "clean", "-fd")
	return err
}

func clone(cache, url string) error {
	if err := os.MkdirAll(filepath.Dir(cache), 0o755); err != nil {
		return err
	}
	_, err := gitOutNet("", "clone", "--depth", "1", "--branch", "main", url, cache)
	return err
}

// mirrorTree copies src (a directory tree) into dst (created): files are
// added or REPLACED; existing dst files absent from src are kept (no
// deletes). Returns the number of files copied.
func mirrorTree(src, dst string) (int, error) {
	count := 0
	err := filepath.WalkDir(src, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s: unsupported entry %q (only regular files)", src, rel)
		}
		if err := copyFile(path, target); err != nil {
			return err
		}
		count++
		return nil
	})
	if err != nil {
		return count, err
	}
	// the trees may be empty (no WalkDir callback fired for files): make the
	// destination exist so the mirror is observable.
	return count, os.MkdirAll(dst, 0o755)
}

func copyFile(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".asb-tmp"
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	// replace = remove-then-rename (os.Rename alone fails on Windows when
	// dst exists); the tmp+rename pair keeps a crash from leaving a half
	// written file at the real path.
	if err := os.Remove(dst); err != nil && !os.IsNotExist(err) {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dst)
}
