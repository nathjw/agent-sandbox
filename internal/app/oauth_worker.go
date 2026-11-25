package app

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"asb/internal/config"
	"asb/internal/state"
	"asb/internal/virt"
)

type OAuthWorkerStatus struct {
	PID       int       `json:"pid"`
	Heartbeat time.Time `json:"heartbeat"`
	LastError string    `json:"lastError,omitempty"`
}

func ReadOAuthWorkerStatus(root string) OAuthWorkerStatus {
	var s OAuthWorkerStatus
	b, err := os.ReadFile(filepath.Join(root, "oauth", "worker.json"))
	if err == nil {
		_ = json.Unmarshal(b, &s)
	}
	return s
}

// EnsureOAuthWorker starts one detached renewal process per state root.
// The worker's OS lock is authoritative; heartbeat files only report liveness.
func EnsureOAuthWorker(ctx context.Context, env *Env) error {
	if env.testOAuthWorker != nil {
		return env.testOAuthWorker(ctx)
	}
	status := ReadOAuthWorkerStatus(env.StateRoot)
	if status.PID > 0 && time.Since(status.Heartbeat) < 20*time.Second {
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	dir := filepath.Join(env.StateRoot, "oauth")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	// A versioned worker copy survives go-run cleanup and lets Windows
	// replace the CLI executable while renewal continues in the background.
	binary, err := os.ReadFile(exe)
	if err != nil {
		return err
	}
	digest := sha256.Sum256(binary)
	binDir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		return err
	}
	workerExe := filepath.Join(binDir, fmt.Sprintf("asb-%x%s", digest[:8], filepath.Ext(exe)))
	if _, err := os.Stat(workerExe); os.IsNotExist(err) {
		tmp := fmt.Sprintf("%s.%d.tmp", workerExe, os.Getpid())
		if err := os.WriteFile(tmp, binary, 0o700); err != nil {
			return err
		}
		if err := os.Rename(tmp, workerExe); err != nil {
			_ = os.Remove(tmp)
			if _, statErr := os.Stat(workerExe); statErr != nil {
				return err
			}
		}
	} else if err != nil {
		return err
	}
	log, err := os.OpenFile(filepath.Join(dir, "worker.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer log.Close()
	cmd := exec.Command(workerExe, "__oauth-worker", env.StateRoot, env.DiskRoot)
	cmd.Stdout = log
	cmd.Stderr = log
	detachOAuthWorker(cmd)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start OAuth renewal worker: %w", err)
	}
	go func() { _ = cmd.Wait() }()
	deadline := time.NewTimer(35 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return fmt.Errorf("OAuth renewal worker does not report ready; inspect %s", filepath.Join(dir, "worker.log"))
		case <-tick.C:
			if s := ReadOAuthWorkerStatus(env.StateRoot); s.PID > 0 && time.Since(s.Heartbeat) < 20*time.Second {
				return nil
			}
		}
	}
}

// RunOAuthWorker renews the shared session and distributes access tokens to
// registered, running gateways through their host-only SSH management channel.
func RunOAuthWorker(ctx context.Context, env *Env) error {
	release, err := state.AcquireFileLock(filepath.Join(env.StateRoot, "oauth", "worker.lock"))
	if err != nil {
		return err
	}
	defer release()
	status := OAuthWorkerStatus{PID: os.Getpid()}
	var mu sync.Mutex
	writeStatus := func() {
		mu.Lock()
		defer mu.Unlock()
		status.Heartbeat = time.Now().UTC()
		body, _ := json.Marshal(status)
		path := filepath.Join(env.StateRoot, "oauth", "worker.json")
		if os.WriteFile(path+".tmp", body, 0o600) == nil {
			_ = os.Rename(path+".tmp", path)
		}
	}
	writeStatus()
	heartbeatCtx, cancel := context.WithCancel(ctx)
	heartbeatDone := make(chan struct{})
	go func() {
		defer close(heartbeatDone)
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-heartbeatCtx.Done():
				return
			case <-ticker.C:
				writeStatus()
			}
		}
	}()
	defer func() { cancel(); <-heartbeatDone; _ = os.Remove(filepath.Join(env.StateRoot, "oauth", "worker.json")) }()
	applied := map[string][32]byte{}
	for {
		cycleCtx, cycleCancel := context.WithTimeout(ctx, 4*time.Minute)
		err := refreshOAuthGateways(cycleCtx, env, applied)
		cycleCancel()
		mu.Lock()
		if err != nil {
			status.LastError = err.Error()
		} else {
			status.LastError = ""
		}
		mu.Unlock()
		if token, loadErr := oauthManager(env).Load(); loadErr == nil && token == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(30 * time.Second):
		}
	}
}

func refreshOAuthGateways(ctx context.Context, env *Env, applied map[string][32]byte) error {
	m := oauthManager(env)
	t, err := m.Load()
	if err != nil {
		return err
	}
	var renewalErr error
	if t != nil {
		_, renewalErr = m.Access(ctx)
	}
	entries, err := os.ReadDir(filepath.Join(env.StateRoot, "oauth", "targets"))
	if os.IsNotExist(err) {
		return renewalErr
	}
	if err != nil {
		return err
	}
	var states []*state.State
	var names []string
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		st, err := state.NewStore(env.SandboxDir(entry.Name())).Load()
		if err != nil || st.VMS == nil {
			continue
		}
		registered, _ := os.ReadFile(filepath.Join(env.StateRoot, "oauth", "targets", entry.Name()))
		if string(registered) != st.VMS.Gateway.Name {
			continue
		}
		states = append(states, st)
		names = append(names, st.VMS.Gateway.Name)
	}
	if len(names) == 0 {
		return renewalErr
	}
	facts, err := env.VMRuntime().SnapshotVMs(ctx, names)
	if err != nil {
		return err
	}
	for _, st := range states {
		fact := facts[st.VMS.Gateway.Name]
		if fact.State != virt.StateRunning {
			continue
		}
		profile, err := config.Load(env.StateRoot, st.Config.ProfileName)
		if err != nil {
			renewalErr = errors.Join(renewalErr, err)
			continue
		}
		if t == nil {
			if err := ActivateOAuthSandbox(ctx, env, st); err != nil {
				renewalErr = errors.Join(renewalErr, err)
			}
			continue
		}
		body, err := renderOAuthGatewaySecrets(env, st, profile.InjectGitCredentials)
		if err != nil {
			renewalErr = errors.Join(renewalErr, err)
			continue
		}
		hash := sha256.Sum256([]byte(body))
		if previous, ok := applied[st.VMS.Gateway.Name]; ok && previous == hash {
			continue
		}
		g := &GatewayAdapter{HostStateRoot: env.StateRoot, Guest: &GuestAdapter{VMName: st.VMS.Gateway.Name, Key: loadGuestKey(env), ResolveIP: env.ResolveVMIP()}}
		g.CurrentSecretInclude = func() (string, error) { return renderOAuthGatewaySecrets(env, st, profile.InjectGitCredentials) }
		if err := g.PushSecretInclude(ctx, body); err != nil {
			renewalErr = errors.Join(renewalErr, fmt.Errorf("OAuth access-token deployment to %s failed", st.ID))
			continue
		}
		applied[st.VMS.Gateway.Name] = hash
	}
	return renewalErr
}

// ClearOAuthGateways removes deployed access tokens from running registered
// gateways. No native host credential is removed or revoked.
func ClearOAuthGateways(ctx context.Context, env *Env) error {
	return refreshOAuthGateways(ctx, env, map[string][32]byte{})
}
