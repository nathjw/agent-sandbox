// Package selfupdate manages stable releases of the host CLI.
package selfupdate

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"asb/internal/state"

	"golang.org/x/mod/semver"
)

const releases = "https://github.com/nathjw/agent-sandbox/releases"
const releaseAPI = "https://api.github.com/repos/nathjw/agent-sandbox/releases"

type preferences struct {
	NextCheck time.Time
	Skipped   string
}

type updater struct {
	current, executable, baseURL, apiURL, asset, prefsPath string
	now                                                    func() time.Time
	in                                                     io.Reader
	out                                                    io.Writer
}

func stable(tag string) bool {
	return semver.IsValid(tag) && semver.Canonical(tag) == tag && semver.Prerelease(tag) == ""
}

// Run checks the host binary. Automatic checks are best effort and only run
// for stable builds. An explicit upgrade bypasses both suppression choices.
func Run(ctx context.Context, root, version string, automatic, checkOnly bool) error {
	current, _, _ := strings.Cut(version, "+")
	if !stable("v" + current) {
		if automatic {
			return nil
		}
		return fmt.Errorf("development build: run the release installer to switch to stable releases")
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	asset := "asb-" + runtime.GOOS + "-" + runtime.GOARCH
	if runtime.GOOS == "windows" {
		asset += ".exe"
	}
	u := updater{
		current: "v" + current, executable: exe, baseURL: releases, apiURL: releaseAPI, asset: asset,
		prefsPath: filepath.Join(root, "cli-update.json"),
		now:       time.Now, in: os.Stdin, out: os.Stderr,
	}
	return u.run(ctx, automatic, checkOnly)
}

func (u updater) save(p preferences) error {
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return os.WriteFile(u.prefsPath, data, 0600)
}

func (u updater) run(ctx context.Context, automatic, checkOnly bool) error {
	unlock, err := state.TryAcquireFileLock(u.prefsPath + ".lock")
	if err != nil || unlock == nil {
		if automatic {
			return nil
		}
		if err != nil {
			return err
		}
		return fmt.Errorf("another asb upgrade check is running")
	}
	defer unlock()

	var p preferences
	timeout := 15 * time.Second
	if automatic {
		data, _ := os.ReadFile(u.prefsPath)
		_ = json.Unmarshal(data, &p)
		if u.now().Before(p.NextCheck) {
			return nil
		}
		timeout = 3 * time.Second
		// Throttle failed attempts too, so offline use stays responsive.
		p.NextCheck = u.now().Add(6 * time.Hour)
		if err := u.save(p); err != nil {
			return nil
		}
	}
	checkCtx, cancel := context.WithTimeout(ctx, timeout)
	tag, err := u.latest(checkCtx)
	cancel()
	if err != nil {
		if automatic {
			return nil
		}
		return err
	}
	if semver.Compare(tag, u.current) <= 0 {
		if !automatic {
			fmt.Fprintf(u.out, "asb %s is up to date.\n", u.current)
		}
		return nil
	}
	if checkOnly {
		fmt.Fprintf(u.out, "asb %s is available (current %s). Run asb upgrade to install it.\n", tag, u.current)
		return nil
	}
	if automatic {
		if p.Skipped == tag {
			return nil
		}
		fmt.Fprintf(u.out, "asb %s is available (current %s).\n[1] Update now  [2] Skip for 24h  [3] Skip this version  (default 2): ", tag, u.current)
		answer, err := bufio.NewReader(u.in).ReadString('\n')
		if err != nil {
			return nil
		}
		switch strings.TrimSpace(answer) {
		case "1":
		case "3":
			p.Skipped = tag
			return u.save(p)
		default:
			p.NextCheck = u.now().Add(24 * time.Hour)
			return u.save(p)
		}
	}
	fmt.Fprintf(u.out, "Installing asb %s…\n", tag)
	downloadCtx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	if err := u.install(downloadCtx, tag); err != nil {
		return err
	}
	fmt.Fprintf(u.out, "Installed asb %s. The next invocation uses it.\n", tag)
	return nil
}
