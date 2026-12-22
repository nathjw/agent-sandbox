package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"asb/internal/oauth"
	"asb/internal/secrets"
	"asb/internal/state"
)

type oauthWorkerHarness struct {
	env     *Env
	manager oauth.Manager
	ctx     context.Context
	wg      sync.WaitGroup
	starts  atomic.Int32
	errors  chan error
}

func newOAuthWorkerHarness(t *testing.T) *oauthWorkerHarness {
	t.Helper()
	root := t.TempDir()
	if _, err := secrets.EnsureAgeKey(root); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	h := &oauthWorkerHarness{env: &Env{StateRoot: root}, manager: oauth.Manager{Root: root, Provider: oauth.Claude()}, ctx: ctx, errors: make(chan error, 32)}
	if err := h.manager.Save(oauth.Token{AccessToken: "access-secret", RefreshToken: "refresh-secret", ExpiresAt: time.Now().Add(time.Hour).UnixMilli(), Scopes: oauth.Claude().Scopes}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		done := make(chan struct{})
		go func() { h.wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("worker does not exit")
			return
		}
		close(h.errors)
		for err := range h.errors {
			if err != nil && !errors.Is(err, context.Canceled) {
				t.Errorf("worker: %v", err)
			}
		}
	})
	return h
}

func noOAuthWorkerCycle(context.Context, *Env, map[string][32]byte) error { return nil }

func (h *oauthWorkerHarness) launch(hash string, cycle func(context.Context, *Env, map[string][32]byte) error) func() error {
	return func() error {
		h.starts.Add(1)
		h.wg.Add(1)
		go func() { defer h.wg.Done(); h.errors <- runOAuthWorker(h.ctx, h.env, hash, cycle) }()
		return nil
	}
}

func waitOAuthWorkerTest(t *testing.T, condition func() bool) {
	t.Helper()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for !condition() {
		select {
		case <-timer.C:
			t.Fatal("worker condition does not converge")
		case <-tick.C:
		}
	}
}

func rejectLegacyWorkerStop(context.Context, *Env, OAuthWorkerStatus) error {
	return errors.New("unexpected legacy shutdown")
}

func TestEnsureGatewayRenewal(t *testing.T) {
	h := newOAuthWorkerHarness(t)
	h.env.testOAuthWorker = func(ctx context.Context) error {
		return ensureOAuthWorker(ctx, h.env, "build-a", true, h.launch("build-a", noOAuthWorkerCycle), rejectLegacyWorkerStop)
	}
	for range 2 {
		if running, err := EnsureGatewayRenewal(h.ctx, h.env); err != nil || !running {
			t.Fatalf("ensure renewal: running=%v, err=%v", running, err)
		}
	}
	if h.starts.Load() != 1 {
		t.Fatalf("worker starts = %d, want 1", h.starts.Load())
	}
}

func TestEnsureGatewayRenewalWithUnreadableLogin(t *testing.T) {
	h := newOAuthWorkerHarness(t)
	calls := 0
	h.env.testOAuthWorker = func(context.Context) error { calls++; return nil }
	if err := os.WriteFile(filepath.Join(h.env.StateRoot, "oauth", "claude-source.json"), []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	if running, err := EnsureGatewayRenewal(h.ctx, h.env); err == nil || running || calls != 0 {
		t.Fatalf("unreadable login: running=%v, calls=%d, err=%v", running, calls, err)
	}
	codex := oauth.Manager{Root: h.env.StateRoot, Provider: oauth.Codex()}
	if err := codex.Save(oauth.Token{AccessToken: "access", RefreshToken: "refresh"}); err != nil {
		t.Fatal(err)
	}
	if running, err := EnsureGatewayRenewal(h.ctx, h.env); err != nil || !running || calls != 1 {
		t.Fatalf("second login: running=%v, calls=%d, err=%v", running, calls, err)
	}
}

func TestEnsureGatewayRenewalReportsStartupFailure(t *testing.T) {
	h := newOAuthWorkerHarness(t)
	want := errors.New("worker unavailable")
	h.env.testOAuthWorker = func(context.Context) error { return want }
	if running, err := EnsureGatewayRenewal(h.ctx, h.env); running || !errors.Is(err, want) {
		t.Fatalf("ensure renewal: running=%v, err=%v", running, err)
	}
}

func TestOAuthWorkerDesktopFirstHyperVAccess(t *testing.T) {
	h := newOAuthWorkerHarness(t)
	ensure := func(build string, hasVMAccess bool) error {
		return ensureOAuthWorker(h.ctx, h.env, build, hasVMAccess, h.launch(build, noOAuthWorkerCycle), rejectLegacyWorkerStop)
	}
	if err := ensure("build-a", false); err == nil || h.starts.Load() != 0 {
		t.Fatalf("desktop without VM access: err=%v, starts=%d", err, h.starts.Load())
	}
	if err := ensure("build-a", true); err != nil {
		t.Fatal(err)
	}
	before := ReadOAuthWorkerStatus(h.env.StateRoot)
	if err := ensure("build-b", false); err == nil || h.starts.Load() != 1 || ReadOAuthWorkerStatus(h.env.StateRoot).InstanceID != before.InstanceID {
		t.Fatalf("desktop without VM access replaces elevated worker: %v", err)
	}
}

func oauthWorkerToolDir(t *testing.T, name string) string {
	t.Helper()
	dir := t.TempDir()
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if err := os.WriteFile(filepath.Join(dir, name), nil, 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestOAuthWorkerDesktopFirstProviderPath(t *testing.T) {
	h := newOAuthWorkerHarness(t)
	codex := oauth.Manager{Root: h.env.StateRoot, Provider: oauth.Codex()}
	if err := codex.Save(oauth.Token{AccessToken: "access", RefreshToken: "refresh"}); err != nil {
		t.Fatal(err)
	}
	desktop, shell := t.TempDir(), oauthWorkerToolDir(t, "codex")
	h.env.testOAuthWorker = func(ctx context.Context) error {
		return ensureOAuthWorker(ctx, h.env, "build-a", true, h.launch("build-a", noOAuthWorkerCycle), rejectLegacyWorkerStop)
	}
	ensure := func(path string) OAuthWorkerStatus {
		t.Helper()
		t.Setenv("PATH", path)
		if running, err := EnsureGatewayRenewal(h.ctx, h.env); err != nil || !running {
			t.Fatalf("ensure renewal: running=%v, err=%v", running, err)
		}
		return ReadOAuthWorkerStatus(h.env.StateRoot)
	}
	// Dedicated Claude login can renew even when the desktop lacks Codex.
	before := ensure(desktop)
	if before.CLIs == nil || len(before.CLIs) != 0 {
		t.Fatalf("worker without tools should report an explicit empty list, got %#v", before.CLIs)
	}
	claude := oauthWorkerToolDir(t, "claude")
	if ensure(claude).InstanceID != before.InstanceID {
		t.Fatal("dedicated Claude login does not require the Claude CLI")
	}
	after := ensure(shell)
	if before.InstanceID == "" || after.InstanceID == before.InstanceID {
		t.Fatal("shell reuses desktop worker without Codex")
	}
	if ensure(desktop).InstanceID != after.InstanceID || ensure(shell).InstanceID != after.InstanceID || h.starts.Load() != 2 {
		t.Fatal("repeated launches replace the capable worker")
	}

	// Linked Claude also needs its CLI. A caller that only has Claude must
	// leave Codex running until a shell with both tools can take over.
	source, err := json.Marshal(map[string]string{"directory": t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.env.StateRoot, "oauth", "claude-source.json"), source, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", claude)
	if _, err := EnsureGatewayRenewal(h.ctx, h.env); err == nil || ReadOAuthWorkerStatus(h.env.StateRoot).InstanceID != after.InstanceID {
		t.Fatalf("caller missing Codex should keep the working provider: %v", err)
	}
	both := ensure(claude + string(os.PathListSeparator) + shell)
	if both.InstanceID == after.InstanceID || ensure(shell).InstanceID != both.InstanceID || h.starts.Load() != 3 {
		t.Fatal("worker with both tools does not take over and stay active")
	}
}

func TestOAuthWorkerDefersDesktopUpgradeWithoutCodex(t *testing.T) {
	for _, tc := range []struct {
		name       string
		preUpgrade bool
	}{
		{"unreported tools", true},
		{"reported Codex", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newOAuthWorkerHarness(t)
			codex := oauth.Manager{Root: h.env.StateRoot, Provider: oauth.Codex()}
			if err := codex.Save(oauth.Token{AccessToken: "access", RefreshToken: "refresh"}); err != nil {
				t.Fatal(err)
			}
			shell := oauthWorkerToolDir(t, "codex")
			ensure := func(build string) OAuthWorkerStatus {
				t.Helper()
				if err := ensureOAuthWorker(h.ctx, h.env, build, true, h.launch(build, noOAuthWorkerCycle), rejectLegacyWorkerStop); err != nil {
					t.Fatal(err)
				}
				return ReadOAuthWorkerStatus(h.env.StateRoot)
			}
			t.Setenv("PATH", shell)
			before := ensure("shell-build")
			if tc.preUpgrade {
				// Keep the lifetime lock and control loop live, but publish the
				// status format from before workers reported their tools.
				body, err := json.Marshal(map[string]any{
					"pid": before.PID, "instanceId": before.InstanceID,
					"buildHash": before.BuildHash, "heartbeat": before.Heartbeat,
				})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(h.env.StateRoot, "oauth", "worker.json"), body, 0600); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("PATH", t.TempDir())
			// Desktop startup and a subsequent foreground harness launch.
			for range 2 {
				if got := ensure("desktop-build"); got.InstanceID != before.InstanceID || h.starts.Load() != 1 {
					t.Fatal("desktop without Codex replaces the live shell worker")
				}
			}
			t.Setenv("PATH", shell)
			if got := ensure("desktop-build"); got.BuildHash != "desktop-build" || h.starts.Load() != 2 {
				t.Fatal("capable caller cannot complete the deferred upgrade")
			}
		})
	}
}

func TestOAuthWorkerReusesCurrentBuild(t *testing.T) {
	h := newOAuthWorkerHarness(t)
	if err := h.launch("build-a", noOAuthWorkerCycle)(); err != nil {
		t.Fatal(err)
	}
	waitOAuthWorkerTest(t, func() bool { return oauthWorkerReady(ReadOAuthWorkerStatus(h.env.StateRoot), "build-a") })
	before := ReadOAuthWorkerStatus(h.env.StateRoot)
	if err := ensureOAuthWorker(h.ctx, h.env, "build-a", true, h.launch("build-a", noOAuthWorkerCycle), rejectLegacyWorkerStop); err != nil {
		t.Fatal(err)
	}
	if h.starts.Load() != 1 || ReadOAuthWorkerStatus(h.env.StateRoot).InstanceID != before.InstanceID {
		t.Fatal("matching worker is restarted")
	}
}

func TestOAuthWorkerConcurrentUpgradeFinishesRotationBeforeHandoff(t *testing.T) {
	h := newOAuthWorkerHarness(t)
	refreshStarted := make(chan struct{})
	finishRefresh := make(chan struct{})
	var once sync.Once
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		once.Do(func() { close(refreshStarted) })
		select {
		case <-finishRefresh:
		case <-r.Context().Done():
			return
		}
		fmt.Fprint(w, `{"access_token":"rotated-access","refresh_token":"rotated-refresh","expires_in":3600}`)
	}))
	defer server.Close()
	defer func() {
		select {
		case <-finishRefresh:
		default:
			close(finishRefresh)
		}
	}()
	h.manager.Provider.TokenURL = server.URL
	token, err := h.manager.Load()
	if err != nil {
		t.Fatal(err)
	}
	token.ExpiresAt = 1
	if err := h.manager.Save(*token); err != nil {
		t.Fatal(err)
	}
	cycle := func(ctx context.Context, _ *Env, _ map[string][32]byte) error {
		_, err := h.manager.Access(ctx)
		return err
	}
	if err := h.launch("build-a", cycle)(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-refreshStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("refresh does not start")
	}
	before := ReadOAuthWorkerStatus(h.env.StateRoot)
	results := make(chan error, 12)
	for range 12 {
		go func() {
			results <- ensureOAuthWorker(h.ctx, h.env, "build-b", true, h.launch("build-b", noOAuthWorkerCycle), rejectLegacyWorkerStop)
		}()
	}
	waitOAuthWorkerTest(t, func() bool { return ReadOAuthWorkerStatus(h.env.StateRoot).Stopping })
	if h.starts.Load() != 1 {
		t.Fatal("replacement starts during an in-flight token refresh")
	}
	close(finishRefresh)
	for range 12 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	after := ReadOAuthWorkerStatus(h.env.StateRoot)
	if after.BuildHash != "build-b" || after.InstanceID == before.InstanceID || h.starts.Load() != 2 {
		t.Fatal("concurrent callers do not converge on one current worker")
	}
	saved, err := h.manager.Load()
	if err != nil || saved.RefreshToken != "rotated-refresh" || requests.Load() != 1 {
		t.Fatalf("rotation does not survive handoff: %v", err)
	}
}

func TestOAuthWorkerRecoversStaleHeartbeatWithoutSignallingPID(t *testing.T) {
	h := newOAuthWorkerHarness(t)
	path := filepath.Join(h.env.StateRoot, "oauth", "worker.json")
	body, _ := json.Marshal(OAuthWorkerStatus{PID: os.Getpid(), Heartbeat: time.Now(), BuildHash: "build-b"})
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ensureOAuthWorker(h.ctx, h.env, "build-b", true, h.launch("build-b", noOAuthWorkerCycle), rejectLegacyWorkerStop); err != nil {
		t.Fatal(err)
	}
	if !oauthWorkerReady(ReadOAuthWorkerStatus(h.env.StateRoot), "build-b") || h.starts.Load() != 1 {
		t.Fatal("stale heartbeat is mistaken for an active worker")
	}
}

func TestOAuthWorkerLegacyStopWaitsForCredentialTransaction(t *testing.T) {
	h := newOAuthWorkerHarness(t)
	workerRelease, err := state.AcquireFileLock(filepath.Join(h.env.StateRoot, "oauth", "worker.lock"))
	if err != nil {
		t.Fatal(err)
	}
	var releaseOnce sync.Once
	defer releaseOnce.Do(workerRelease)
	body, _ := json.Marshal(OAuthWorkerStatus{PID: os.Getpid(), Heartbeat: time.Now()})
	if err := os.WriteFile(filepath.Join(h.env.StateRoot, "oauth", "worker.json"), body, 0o600); err != nil {
		t.Fatal(err)
	}
	credentialRelease, err := state.AcquireFileLock(filepath.Join(h.env.StateRoot, "oauth", "claude.lock"))
	if err != nil {
		t.Fatal(err)
	}
	var stopped atomic.Bool
	stop := func(context.Context, *Env, OAuthWorkerStatus) error {
		guard, err := state.TryAcquireFileLock(filepath.Join(h.env.StateRoot, "oauth", "claude.lock"))
		if err != nil {
			return err
		}
		if guard != nil {
			guard()
			return errors.New("legacy stop does not hold the credential lock")
		}
		stopped.Store(true)
		releaseOnce.Do(workerRelease)
		return nil
	}
	result := make(chan error, 1)
	go func() {
		result <- ensureOAuthWorker(h.ctx, h.env, "build-b", true, h.launch("build-b", noOAuthWorkerCycle), stop)
	}()
	select {
	case err := <-result:
		credentialRelease()
		t.Fatalf("handoff completes while credentials are locked: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	if stopped.Load() {
		credentialRelease()
		t.Fatal("legacy process is stopped during rotation")
	}
	credentialRelease()
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	if !stopped.Load() || !oauthWorkerReady(ReadOAuthWorkerStatus(h.env.StateRoot), "build-b") {
		t.Fatal("legacy worker is not replaced")
	}
}

func TestOAuthWorkerUpgradeCancellationRetainsCredentialAndAllowsRetry(t *testing.T) {
	h := newOAuthWorkerHarness(t)
	entered := make(chan struct{})
	finish := make(chan struct{})
	var once sync.Once
	cycle := func(ctx context.Context, _ *Env, _ map[string][32]byte) error {
		once.Do(func() { close(entered) })
		select {
		case <-finish:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if err := h.launch("build-a", cycle)(); err != nil {
		t.Fatal(err)
	}
	<-entered
	ctx, cancel := context.WithTimeout(h.ctx, 200*time.Millisecond)
	defer cancel()
	err := ensureOAuthWorker(ctx, h.env, "build-b", true, h.launch("build-b", noOAuthWorkerCycle), rejectLegacyWorkerStop)
	if !errors.Is(err, context.DeadlineExceeded) || h.starts.Load() != 1 {
		t.Fatalf("cancellation: %v", err)
	}
	close(finish)
	if token, err := h.manager.Load(); err != nil || token.RefreshToken != "refresh-secret" {
		t.Fatal("cancelled upgrade alters credentials")
	}
	if err := ensureOAuthWorker(h.ctx, h.env, "build-b", true, h.launch("build-b", noOAuthWorkerCycle), rejectLegacyWorkerStop); err != nil {
		t.Fatal(err)
	}
}

func TestOAuthWorkerStopRequestRejectsPathTraversal(t *testing.T) {
	for _, id := range []string{"", "../worker.json", "../../secrets", "0123"} {
		if _, err := oauthWorkerStopPath(t.TempDir(), id); err == nil {
			t.Fatalf("invalid instance accepted: %q", id)
		}
	}
}

func TestOAuthWorkerRefusesToStopUnrelatedLegacyProcess(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "windows" {
		t.Skip("legacy process migration runs on Linux and Windows")
	}
	h := newOAuthWorkerHarness(t)
	if err := stopLegacyOAuthWorker(h.ctx, h.env, OAuthWorkerStatus{PID: os.Getpid(), Heartbeat: time.Now()}); err == nil {
		t.Fatal("an unrelated process is accepted as the legacy worker")
	}
}

func TestOAuthWorkerReadinessRequiresTheRequestedBuild(t *testing.T) {
	h := newOAuthWorkerHarness(t)
	ctx, cancel := context.WithTimeout(h.ctx, 200*time.Millisecond)
	defer cancel()
	err := ensureOAuthWorker(ctx, h.env, "build-b", true, func() error {
		body, _ := json.Marshal(OAuthWorkerStatus{PID: os.Getpid(), BuildHash: "build-a", InstanceID: "00112233445566778899aabbccddeeff", Heartbeat: time.Now()})
		return os.WriteFile(filepath.Join(h.env.StateRoot, "oauth", "worker.json"), body, 0o600)
	}, rejectLegacyWorkerStop)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("wrong build is accepted as ready: %v", err)
	}
	if err := ensureOAuthWorker(h.ctx, h.env, "build-b", true, h.launch("build-b", noOAuthWorkerCycle), rejectLegacyWorkerStop); err != nil {
		t.Fatal(err)
	}
}
