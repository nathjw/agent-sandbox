package app

import (
	"context"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"time"

	"asb/internal/oauth"
	"asb/internal/state"
)

const oauthWorkerHandoffTimeout = 5 * time.Minute

func oauthWorkerStopPath(root, instance string) (string, error) {
	b, err := hex.DecodeString(instance)
	if err != nil || len(b) != 16 {
		return "", fmt.Errorf("OAuth worker instance identity is invalid")
	}
	return filepath.Join(root, "oauth", "worker-stop-"+instance), nil
}

func oauthWorkerReady(status OAuthWorkerStatus, buildHash string) bool {
	return status.BuildHash == buildHash && oauthWorkerLive(status)
}

func oauthWorkerLive(status OAuthWorkerStatus) bool {
	age := time.Since(status.Heartbeat)
	_, identityErr := oauthWorkerStopPath("", status.InstanceID)
	return status.PID > 0 && identityErr == nil && !status.Stopping && age >= 0 && age < 20*time.Second
}

// A shell can supply tools absent from the desktop PATH. Keep a working
// provider when a later caller lacks its CLI, including during upgrades.
func reuseOAuthWorker(root string, status OAuthWorkerStatus, buildHash string) (bool, error) {
	if !oauthWorkerLive(status) {
		return false, nil
	}
	gainsTool := false
	var missing string
	for _, p := range oauth.Providers() {
		_, err := exec.LookPath(p.Name)
		available := err == nil
		// An older worker may have any required tool. Only a caller with
		// all of them can safely replace it.
		workerMayHave := status.CLIs == nil || slices.Contains(status.CLIs, p.Name)
		if available == workerMayHave {
			continue
		}
		m := oauth.Manager{Root: root, Provider: p}
		if !m.NeedsRenewalCLI() {
			continue
		}
		if available {
			gainsTool = true
		} else {
			missing = p.Name
		}
	}
	if missing != "" {
		if gainsTool {
			return false, fmt.Errorf("keeping the existing gateway renewal worker: add %s to PATH and run asb auth ensure-renewal", missing)
		}
		// A build change alone can wait for a capable caller. Foreground
		// commands can continue using the live worker.
		return true, nil
	}
	return status.BuildHash == buildHash && !gainsTool, nil
}

// ensureOAuthWorker serializes startup and upgrades independently of the
// lifetime lock. A replacement starts only after the previous owner releases it.
func ensureOAuthWorker(ctx context.Context, env *Env, buildHash string, hasVMAccess bool, start func() error, stopLegacy func(context.Context, *Env, OAuthWorkerStatus) error) error {
	// The detached process inherits the caller's token. Check access before
	// taking the startup lock or asking an existing owner to stop.
	if !hasVMAccess {
		return fmt.Errorf("gateway renewal requires Hyper-V access: run as administrator or join Hyper-V Administrators")
	}
	ctx, cancel := context.WithTimeout(ctx, oauthWorkerHandoffTimeout)
	defer cancel()
	release, err := state.AcquireFileLockContext(ctx, filepath.Join(env.StateRoot, "oauth", "worker-start.lock"))
	if err != nil {
		return fmt.Errorf("coordinate OAuth worker: %w", err)
	}
	defer release()
	lifetimePath := filepath.Join(env.StateRoot, "oauth", "worker.lock")
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		lifetimeRelease, err := state.TryAcquireFileLock(lifetimePath)
		if err != nil {
			return err
		}
		if lifetimeRelease != nil {
			// The lock proves there is no active owner, even if a crashed
			// worker leaves a recent heartbeat or its PID is reused.
			_ = os.Remove(filepath.Join(env.StateRoot, "oauth", "worker.json"))
			lifetimeRelease()
			if err := start(); err != nil {
				return err
			}
			return waitOAuthWorkerReady(ctx, env.StateRoot, buildHash)
		}
		status := ReadOAuthWorkerStatus(env.StateRoot)
		if reuse, err := reuseOAuthWorker(env.StateRoot, status, buildHash); err != nil || reuse {
			return err
		}
		if status.PID <= 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(100 * time.Millisecond):
				continue
			}
		}
		if status.InstanceID != "" {
			if err := stopOAuthWorkerInstance(ctx, env.StateRoot, status); err != nil {
				return err
			}
		} else {
			// A worker without the control protocol receives a process stop
			// only while the credential lock excludes token rotation.
			guard, err := state.AcquireFileLockContext(ctx, filepath.Join(env.StateRoot, "oauth", "claude.lock"))
			if err != nil {
				return fmt.Errorf("wait for OAuth refresh before worker upgrade: %w", err)
			}
			err = stopLegacyWorkerLocked(ctx, env, status, stopLegacy)
			guard()
			if err != nil {
				return err
			}
		}
	}
}

func stopOAuthWorkerInstance(ctx context.Context, root string, status OAuthWorkerStatus) error {
	path, err := oauthWorkerStopPath(root, status.InstanceID)
	if err != nil {
		return err
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		return err
	}
	defer os.Remove(path)
	release, err := state.AcquireFileLockContext(ctx, filepath.Join(root, "oauth", "worker.lock"))
	if err != nil {
		return fmt.Errorf("wait for OAuth worker to finish its current refresh and stop: %w", err)
	}
	release()
	return nil
}

func stopLegacyWorkerLocked(ctx context.Context, env *Env, status OAuthWorkerStatus, stop func(context.Context, *Env, OAuthWorkerStatus) error) error {
	lifetimePath := filepath.Join(env.StateRoot, "oauth", "worker.lock")
	release, err := state.TryAcquireFileLock(lifetimePath)
	if err != nil {
		return err
	}
	if release != nil {
		release()
		return nil
	}
	current := ReadOAuthWorkerStatus(env.StateRoot)
	if current.PID != status.PID || current.InstanceID != "" {
		return nil
	}
	if err := stop(ctx, env, current); err != nil {
		return fmt.Errorf("stop legacy OAuth worker safely: %w", err)
	}
	release, err = state.AcquireFileLockContext(ctx, lifetimePath)
	if err != nil {
		return fmt.Errorf("wait for legacy OAuth worker to exit: %w", err)
	}
	release()
	return nil
}

func waitOAuthWorkerReady(ctx context.Context, root, buildHash string) error {
	ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	for {
		if oauthWorkerReady(ReadOAuthWorkerStatus(root), buildHash) {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("OAuth renewal worker for the current build does not report ready; inspect %s: %w", filepath.Join(root, "oauth", "worker.log"), ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// isOAuthWorkerExecutable binds a legacy process to this state's private
// worker cache before a platform-specific process handle receives a stop.
func isOAuthWorkerExecutable(root, exe string) bool {
	root, err := filepath.Abs(root)
	if err != nil {
		return false
	}
	dir, err := filepath.EvalSymlinks(filepath.Join(root, "oauth", "bin"))
	if err != nil {
		return false
	}
	exe, err = filepath.EvalSymlinks(exe)
	if err != nil {
		return false
	}
	name := filepath.Base(exe)
	if len(name) < 20 || name[:4] != "asb-" {
		return false
	}
	if _, err := hex.DecodeString(name[4:20]); err != nil {
		return false
	}
	return sameOAuthWorkerDirectory(dir, filepath.Dir(exe))
}
