package app

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"asb/internal/config"
	"asb/internal/oauth"
	"asb/internal/state"
	"asb/internal/virt"
)

type OAuthWorkerStatus struct {
	PID        int       `json:"pid"`
	BuildHash  string    `json:"buildHash,omitempty"`
	CLIs       []string  `json:"clis"`
	InstanceID string    `json:"instanceId,omitempty"`
	Stopping   bool      `json:"stopping,omitempty"`
	Heartbeat  time.Time `json:"heartbeat"`
	LastError  string    `json:"lastError,omitempty"`
}

func ReadOAuthWorkerStatus(root string) OAuthWorkerStatus {
	var s OAuthWorkerStatus
	b, err := os.ReadFile(filepath.Join(root, "oauth", "worker.json"))
	if err == nil {
		_ = json.Unmarshal(b, &s)
	}
	return s
}

// EnsureGatewayRenewal starts or reuses the worker for existing logins without
// prompting for authorization or enrolling any new gateways.
func EnsureGatewayRenewal(ctx context.Context, env *Env) (running bool, err error) {
	active, err := oauthConfigured(env.StateRoot)
	if err != nil || !active {
		return false, err
	}
	if err := EnsureOAuthWorker(ctx, env); err != nil {
		return false, err
	}
	return true, nil
}

// EnsureOAuthWorker upgrades the shared worker when the caller can preserve renewal.
func EnsureOAuthWorker(ctx context.Context, env *Env) error {
	if env.testOAuthWorker != nil {
		return env.testOAuthWorker(ctx)
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	binary, err := os.ReadFile(exe)
	if err != nil {
		return err
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(binary))
	workerExe, err := prepareOAuthWorker(env.StateRoot, exe, digest, binary)
	if err != nil {
		return err
	}
	hasVMAccess := runtime.GOOS != "windows" || Elevated()
	return ensureOAuthWorker(ctx, env, digest, hasVMAccess, func() error {
		return startOAuthWorker(env, workerExe)
	}, stopLegacyOAuthWorker)
}

func prepareOAuthWorker(root, exe, digest string, binary []byte) (string, error) {
	dir := filepath.Join(root, "oauth", "bin")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	path := filepath.Join(dir, "asb-"+digest[:16]+filepath.Ext(exe))
	if _, err := os.Stat(path); err == nil {
		return path, nil
	} else if !os.IsNotExist(err) {
		return "", err
	}
	f, err := os.CreateTemp(dir, ".asb-worker-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(f.Name())
	if err = f.Chmod(0o700); err == nil {
		_, err = f.Write(binary)
	}
	closeErr := f.Close()
	if err != nil {
		return "", err
	}
	if closeErr != nil {
		return "", closeErr
	}
	if err := os.Rename(f.Name(), path); err != nil {
		if _, statErr := os.Stat(path); statErr != nil {
			return "", err
		}
	}
	return path, nil
}

func startOAuthWorker(env *Env, exe string) error {
	log, err := os.OpenFile(filepath.Join(env.StateRoot, "oauth", "worker.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer log.Close()
	root, err := filepath.Abs(env.StateRoot)
	if err != nil {
		return err
	}
	diskRoot, err := filepath.Abs(env.DiskRoot)
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, "__oauth-worker", root, diskRoot)
	cmd.Stdout, cmd.Stderr = log, log
	detachOAuthWorker(cmd)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start OAuth renewal worker: %w", err)
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

// RunOAuthWorker renews the shared session and distributes access tokens to
// registered, running gateways through their host-only SSH management channel.
func RunOAuthWorker(ctx context.Context, env *Env) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	binary, err := os.ReadFile(exe)
	if err != nil {
		return err
	}
	return runOAuthWorker(ctx, env, fmt.Sprintf("%x", sha256.Sum256(binary)), refreshOAuthGateways)
}

func runOAuthWorker(ctx context.Context, env *Env, buildHash string, cycle func(context.Context, *Env, map[string][32]byte) error) error {
	release, err := state.AcquireFileLock(filepath.Join(env.StateRoot, "oauth", "worker.lock"))
	if err != nil {
		return err
	}
	defer release()
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		return err
	}
	status := OAuthWorkerStatus{PID: os.Getpid(), BuildHash: buildHash, InstanceID: fmt.Sprintf("%x", nonce)}
	// An empty list reports no tools. Older workers omit the field entirely.
	status.CLIs = []string{}
	for _, p := range oauth.Providers() {
		if _, err := exec.LookPath(p.Name); err == nil {
			status.CLIs = append(status.CLIs, p.Name)
		}
	}
	stopPath, _ := oauthWorkerStopPath(env.StateRoot, status.InstanceID)
	defer os.Remove(stopPath)
	stopRequested := make(chan struct{})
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
		control := time.NewTicker(100 * time.Millisecond)
		defer control.Stop()
		for {
			select {
			case <-heartbeatCtx.Done():
				return
			case <-ticker.C:
				writeStatus()
			case <-control.C:
				if _, err := os.Stat(stopPath); err == nil {
					mu.Lock()
					status.Stopping = true
					mu.Unlock()
					close(stopRequested)
					control.Stop()
					writeStatus()
				}
			}
		}
	}()
	defer func() { cancel(); <-heartbeatDone; _ = os.Remove(filepath.Join(env.StateRoot, "oauth", "worker.json")) }()
	applied := map[string][32]byte{}
	for {
		select {
		case <-stopRequested:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		cycleCtx, cycleCancel := context.WithTimeout(ctx, 4*time.Minute)
		err := cycle(cycleCtx, env, applied)
		cycleCancel()
		mu.Lock()
		if err != nil {
			status.LastError = err.Error()
		} else {
			status.LastError = ""
		}
		mu.Unlock()
		if active, loadErr := oauthConfigured(env.StateRoot); loadErr == nil && !active {
			return nil
		}
		select {
		case <-stopRequested:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(30 * time.Second):
		}
	}
}

// A nil applied cache is a logout pass. It only reconciles registrations
// that lost a provider, without attempting to renew any other login.
func refreshOAuthGateways(ctx context.Context, env *Env, applied map[string][32]byte) error {
	var renewalErr error
	entries, err := os.ReadDir(filepath.Join(env.StateRoot, "oauth", "targets"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	needed := oauthProviders{}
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
		registered, err := readOAuthTarget(env, st)
		if err != nil {
			renewalErr = errors.Join(renewalErr, err)
			continue
		}
		if len(registered) == 0 {
			continue
		}
		for name, active := range registered {
			if active {
				needed[name] = true
			}
		}
		states = append(states, st)
		names = append(names, st.VMS.Gateway.Name, st.VMS.Sandbox.Name)
	}
	if len(names) == 0 {
		return renewalErr
	}
	if applied != nil {
		for _, p := range oauth.Providers() {
			if !needed[p.Name] {
				continue
			}
			m := oauth.Manager{Root: env.StateRoot, Provider: p}
			t, err := m.Load()
			if err == nil && t != nil {
				_, err = m.Access(ctx)
			}
			if err != nil {
				renewalErr = errors.Join(renewalErr, fmt.Errorf("%s: %w", p.DisplayName, err))
			}
		}
	}
	facts, err := env.VMRuntime().SnapshotVMs(ctx, names)
	if err != nil {
		return err
	}
	snap := snapshotFromFacts(env.VMRuntime(), facts)
	for _, st := range states {
		fact := facts[st.VMS.Gateway.Name]
		if fact.State != virt.StateRunning {
			continue
		}
		registered, err := readOAuthTarget(env, st)
		if err != nil {
			renewalErr = errors.Join(renewalErr, err)
			continue
		}
		if len(registered) == 0 {
			continue
		}
		remaining := registered.configured(env.StateRoot)
		if !maps.Equal(remaining, registered) {
			delete(applied, st.VMS.Gateway.Name)
			if err := syncOAuthSandbox(ctx, env, st, snap, remaining, true); err != nil {
				renewalErr = errors.Join(renewalErr, err)
			}
			continue
		}
		if applied == nil || !remaining.hasActive() {
			continue
		}
		profile, err := config.Load(env.StateRoot, st.Config.ProfileName)
		if err != nil {
			renewalErr = errors.Join(renewalErr, err)
			continue
		}
		body, err := remaining.renderSecrets(env, st, profile.InjectGitCredentials)
		if err != nil {
			renewalErr = errors.Join(renewalErr, err)
			continue
		}
		hash := sha256.Sum256([]byte(body))
		if previous, ok := applied[st.VMS.Gateway.Name]; ok && previous == hash {
			continue
		}
		g := &GatewayAdapter{HostStateRoot: env.StateRoot, Guest: &GuestAdapter{VMName: st.VMS.Gateway.Name, Key: loadGuestKey(env), ResolveIP: snap.ResolveIP()}}
		g.CurrentSecretInclude = func() (string, error) { return remaining.renderSecrets(env, st, profile.InjectGitCredentials) }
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
	return refreshOAuthGateways(ctx, env, nil)
}
