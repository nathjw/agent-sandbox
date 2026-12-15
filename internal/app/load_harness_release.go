package app

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"asb/internal/harnesses"
	"asb/internal/state"
)

func (r *RunFlow) lockHarness(ctx context.Context, id string) (func(), error) {
	return state.AcquireFileLockContext(ctx, filepath.Join(r.Env.SandboxDir(id), "harness.lock"))
}

// ResumeHarness completes a pinned bundle deployment interrupted during activation.
func (r *RunFlow) ResumeHarness(ctx context.Context, id string) error {
	unlock, err := r.lockHarness(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	if err := r.retireDaemonSchedule(ctx, id); err != nil {
		return err
	}
	m, _, err := harnesses.Load(r.Env.StateRoot, orchestrator)
	if err != nil {
		return err
	}
	st, err := r.loadState(id)
	if err != nil {
		return err
	}
	if st.HarnessPending[orchestrator].Current == "" {
		return fmt.Errorf("no interrupted bundle deployment")
	}
	_, err = r.loadHarnessLocked(ctx, id, m, LoadOptions{resume: true})
	return err
}

func verifyCachedArchive(filename string, release state.HarnessRelease) error {
	f, err := os.Open(filename)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, release.Size+1))
	if err != nil {
		return err
	}
	if n != release.Size || fmt.Sprintf("%x", h.Sum(nil)) != release.SHA256 {
		return fmt.Errorf("daemon archive size or SHA-256 mismatch")
	}
	return nil
}

// A verified receipt, not the moving stable tag, selects a recreated VM's
// archive. Missing cache entries may only be replenished with identical bytes.
func releaseArchive(ctx context.Context, root string, source harnesses.ReleaseSource, release state.HarnessRelease, offer *harnesses.Offer) (string, error) {
	if release.Repository != source.Repository || release.Target != source.Target || release.Size <= 0 || release.Size > 1<<30 || len(release.SHA256) != 64 || strings.Trim(release.SHA256, "0123456789abcdef") != "" {
		return "", fmt.Errorf("invalid managed release receipt")
	}
	dir := filepath.Join(root, "harness-bundles")
	filename := filepath.Join(dir, release.SHA256+".tar.gz")
	if err := verifyCachedArchive(filename, release); err == nil {
		return filename, nil
	} else if !os.IsNotExist(err) {
		return "", err
	}
	if offer == nil {
		source.Policy, source.Tag = "exact", release.Tag
		var err error
		offer, err = source.Resolve(ctx)
		if err != nil {
			return "", err
		}
	}
	if offer.Release != release {
		return "", fmt.Errorf("exact release differs from retained receipt")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(dir, ".download-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(f.Name())
	err = offer.Download(ctx, f)
	closeErr := f.Close()
	if err != nil {
		return "", err
	}
	if closeErr != nil {
		return "", closeErr
	}
	if err := verifyCachedArchive(f.Name(), release); err != nil {
		return "", err
	}
	if err := os.Rename(f.Name(), filename); err != nil {
		return "", err
	}
	return filename, nil
}
