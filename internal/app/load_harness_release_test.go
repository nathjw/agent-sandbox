package app

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"asb/internal/harnesses"
	"asb/internal/oauth"
	"asb/internal/secrets"
	"asb/internal/state"
)

func TestHarnessResumeEnsuresGatewayRenewalWithoutWarmRefresh(t *testing.T) {
	env := startFixture(t, "sbx")
	env.testProvider = &startOrderProvider{running: map[string]bool{
		"asb-sbx-sbx-abc123": true, "asb-gw-sbx-abc123": true,
	}}
	if _, err := secrets.EnsureAgeKey(env.StateRoot); err != nil {
		t.Fatal(err)
	}
	m := oauth.Manager{Root: env.StateRoot, Provider: oauth.Codex()}
	if err := m.Save(oauth.Token{AccessToken: "access", RefreshToken: "refresh", Scopes: m.Provider.Scopes}); err != nil {
		t.Fatal(err)
	}
	calls := 0
	env.testOAuthWorker = func(context.Context) error {
		calls++
		return errors.New("unavailable")
	}
	// Stop at pattern compilation before any guest operations. Recovery
	// continues past a worker failure without attempting interactive login.
	manifest := &harnesses.Manifest{Name: orchestrator, URLPattern: "["}
	_, err := startFlow(env, env.testProvider).loadHarnessLocked(t.Context(), "sbx", manifest, LoadOptions{resume: true})
	if calls != 1 || err == nil || !strings.Contains(err.Error(), "urlPattern") {
		t.Fatalf("worker calls=%d, resume error=%v", calls, err)
	}
}

func daemonFixture(t *testing.T, broken string) (string, state.HarnessRelease) {
	t.Helper()
	dir := guestTempDir(t)
	filename := filepath.Join(dir, "linux.tar.gz")
	f, err := os.Create(filename)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	add := func(name string, body any) {
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		if broken == name {
			data = []byte("{}")
		}
		if err := tw.WriteHeader(&tar.Header{Name: "resources/" + name, Mode: 0700, Size: int64(len(data))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	commit := strings.Repeat("f", 40)
	schema := "ao-sqlite-" + strings.Repeat("a", 40)
	sig := strings.Repeat("c", 64)
	target, platform, arch := harnesses.DaemonTarget, "linux/amd64", "x64"
	if strings.HasPrefix(broken, "arm64") {
		target, platform, arch = harnesses.DaemonARM64Target, "linux/arm64", "arm64"
		if broken == "arm64-platform" {
			platform = "linux/amd64"
		}
		if broken == "arm64-tmux" {
			arch = "x64"
		}
	}
	tmux := map[string]string{"platform": "linux", "arch": arch}
	add("BUILD_INFO.json", harnesses.BuildInfo{FormatVersion: 1, Target: target, Tag: "v1.2.3", Version: "1.2.3", SourceDate: "today", SourceCommit: commit, SchemaCompatibility: schema})
	add("asb-bundle.json", map[string]any{"formatVersion": 1, "sourceCommit": commit, "runtimeSourceCommit": commit, "compatibility": schema, "acpSignature": sig, "tmux": tmux, "target": platform, "profile": "ao_local"})
	add("tmux/VERSIONS.json", tmux)
	add("acp-runtime/.ao-acp-runtime.json", map[string]string{"signature": sig})
	for _, name := range []string{"daemon/ao", "acp-runtime/node/bin/node", "tmux/bin/tmux", "install/install-daemon.py", "install/local-daemon.py", "install/update-daemon.py", "install/release_feed.py",
		"acp-runtime/node_modules/@agentclientprotocol/claude-agent-acp/dist/index.js", "acp-runtime/node_modules/@agentclientprotocol/claude-agent-acp/dist/acp-agent.js"} {
		if broken != name {
			add(name, "fixture")
		}
	}
	if err := errors.Join(tw.Close(), gz.Close(), f.Close()); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(filename)
	if err != nil {
		t.Fatal(err)
	}
	return filename, state.HarnessRelease{Repository: "org/repo", Target: target, Tag: "v1.2.3", SourceCommit: commit, SourceDate: "today", Schema: schema, SHA256: fmt.Sprintf("%x", sha256.Sum256(content)), Size: int64(len(content))}
}

func TestHarnessARM64Identity(t *testing.T) {
	for _, name := range []string{"arm64", "arm64-platform", "arm64-tmux"} {
		file, release := daemonFixture(t, name)
		_, err := inspectHarnessArchive(file, &release)
		if (name == "arm64") != (err == nil) {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

func TestHarnessEmbeddedIdentity(t *testing.T) {
	for _, bad := range []string{"", "BUILD_INFO.json", "asb-bundle.json", "tmux/VERSIONS.json", "acp-runtime/.ao-acp-runtime.json", "daemon/ao", "install/local-daemon.py", "commit", "schema"} {
		t.Run(bad, func(t *testing.T) {
			file, release := daemonFixture(t, bad)
			if bad == "commit" {
				release.SourceCommit = strings.Repeat("b", 40)
			}
			if bad == "schema" {
				release.Schema = "ao-sqlite-" + strings.Repeat("b", 40)
			}
			_, err := inspectHarnessArchive(file, &release)
			if (bad == "") != (err == nil) {
				t.Fatalf("%q: %v", bad, err)
			}
		})
	}
}

func TestHarnessRecreateExactOffline(t *testing.T) {
	for _, provider := range []string{"hyperv", "libvirt"} {
		t.Run(provider, func(t *testing.T) {
			t.Setenv("ASB_PROVIDER", provider)
			file, rel := daemonFixture(t, "")
			root := guestTempDir(t)
			cached, digest, err := cacheHarnessBundle(root, file)
			if err != nil {
				t.Fatal(err)
			}
			store := state.NewStore(filepath.Join(root, "sandboxes", "dev"))
			original := state.HarnessBundle{Release: &rel, Archive: cached, SHA256: digest, Compatibility: rel.Schema, Current: "/home/agent/.ao/host/releases/fork-" + digest}
			st := &state.State{ID: "dev", SchemaVersion: state.SchemaVersion, Harnesses: map[string]string{"orchestrator": "old"}, HarnessBundles: map[string]state.HarnessBundle{"orchestrator": original}, VMS: &state.VMS{Sandbox: state.VMRef{Name: "replacement"}}}
			if err := store.Save(st); err != nil {
				t.Fatal(err)
			}
			saved, err := store.Load()
			if err != nil {
				t.Fatal(err)
			}
			receipt := saved.HarnessBundles["orchestrator"]
			if *receipt.Release != rel || receipt.Release.Target != "daemon-linux-x64" {
				t.Fatal(receipt)
			}
			source := harnesses.ReleaseSource{Repository: rel.Repository, Access: "private", Target: rel.Target, Policy: "stable"}
			t.Setenv("PATH", t.TempDir())
			path, err := releaseArchive(t.Context(), root, source, *receipt.Release, nil)
			if err != nil || path != cached {
				t.Fatalf("offline cache: %s %v", path, err)
			}
			bytes, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			bytes[len(bytes)-1] ^= 1
			if err := os.WriteFile(path, bytes, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := releaseArchive(t.Context(), root, source, rel, nil); err == nil {
				t.Fatal("accepted corrupt cached archive")
			}
		})
	}
}

func TestHarnessBundleRecovery(t *testing.T) {
	_, rel := daemonFixture(t, "")
	source := harnesses.ReleaseSource{Repository: rel.Repository, Access: "private", Target: rel.Target, Policy: "stable"}
	m := &harnesses.Manifest{Name: "orchestrator", Release: &source}
	original := state.HarnessBundle{Current: "local", Compatibility: "schema1"}
	st := &state.State{SchemaVersion: state.SchemaVersion, HarnessBundles: map[string]state.HarnessBundle{m.Name: original}}
	candidate := nextReceipt(original, state.HarnessBundle{Current: "new", Compatibility: rel.Schema, Release: &rel, Backup: "saved"})
	if candidate.PreviousRelease != nil || candidate.Previous != "local" {
		t.Fatal(candidate)
	}
	st.HarnessPending = map[string]state.HarnessBundle{m.Name: candidate}
	store := state.NewStore(t.TempDir())
	if err := store.Save(st); err != nil {
		t.Fatal(err)
	}
	interrupted, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	tx := harnessBundleTransaction{Original: interrupted.HarnessBundles[m.Name], Receipt: interrupted.HarnessPending[m.Name], Previous: "local", Switching: true}
	if tx.canRestore() {
		t.Fatal("automatic rollback across a migration")
	}
	tx.Receipt.Compatibility = "schema1"
	if !tx.canRestore() {
		t.Fatal("compatible restore blocked")
	}
}

func TestHarnessResumeAfterFirstSwitch(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("runs Linux guest commands")
	}
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("requires Python")
	}
	archive, release := daemonFixture(t, "")
	root := guestTempDir(t)
	stage := func() (string, string) {
		out, err := exec.Command(python, "-c", stageHarnessBundlePython, archive, root, release.SHA256, "resources/daemon/ao").CombinedOutput()
		if err != nil {
			t.Fatal(err, string(out))
		}
		var staged struct{ Release, Previous string }
		if err := json.Unmarshal(out, &staged); err != nil {
			t.Fatal(err)
		}
		return staged.Release, staged.Previous
	}
	target, previous := stage()
	if previous != "" {
		t.Fatal(previous)
	}
	pending := state.HarnessBundle{Release: &release, Current: target, SHA256: release.SHA256}
	store := state.NewStore(t.TempDir())
	if err := store.Save(&state.State{SchemaVersion: state.SchemaVersion, HarnessPending: map[string]state.HarnessBundle{"orchestrator": pending}}); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(python, "-c", activateHarnessBundlePython, root, target).CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	// The process exits before recording success. The next staging pass
	// discovers the pending target through the guest's current symlink.
	st, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	candidate, active := stage()
	selected := st.HarnessPending["orchestrator"]
	if candidate != selected.Current || active != candidate {
		t.Fatalf("unexpected stage %q, %q", candidate, active)
	}
	tx := harnessBundleTransaction{Resume: true, Original: st.HarnessBundles["orchestrator"]}
	if err := tx.validateActiveBundle(active, selected, false); err != nil {
		t.Fatal(err)
	}
	if tx.validateActiveBundle("unrelated", selected, false) == nil {
		t.Fatal("resumed over unrelated deployment")
	}
	tx.Resume = false
	if tx.validateActiveBundle(active, selected, false) == nil {
		t.Fatal("untracked local deployment replaced")
	}
}

func TestHarnessResumeUntrackedTakeover(t *testing.T) {
	const name = "orchestrator"
	local := state.HarnessBundle{Current: "/host/releases/local"}
	pending := nextReceipt(local, state.HarnessBundle{Current: "/host/releases/stable", Release: &state.HarnessRelease{Tag: "v1.0.0"}})
	store := state.NewStore(t.TempDir())
	st := &state.State{SchemaVersion: state.SchemaVersion, VMS: &state.VMS{Sandbox: state.VMRef{Name: "dev"}}}
	if err := store.Save(st); err != nil {
		t.Fatal(err)
	}
	st.HarnessPending = map[string]state.HarnessBundle{name: pending}
	if err := store.SaveHarness(st); err != nil {
		t.Fatal(err)
	}
	saved, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	tx := harnessBundleTransaction{Original: saved.HarnessBundles[name], Resume: true}
	selected := saved.HarnessPending[name]
	for _, active := range []string{local.Current, pending.Current} {
		if err := tx.validateActiveBundle(active, selected, false); err != nil {
			t.Errorf("resume with current %q: %v", active, err)
		}
	}
	if tx.validateActiveBundle("/host/releases/unrelated", selected, false) == nil {
		t.Error("accepted unrelated target")
	}
	tx.Original.Current = "/host/releases/tracked"
	if tx.validateActiveBundle(local.Current, selected, true) == nil {
		t.Error("pending predecessor overrode successful receipt")
	}
}

func TestHarnessResumeRetainedRollback(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("runs Linux guest commands")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("requires Python")
	}
	root := guestTempDir(t)
	bundle := &harnesses.BundleSpec{Root: root, Executable: "resources/daemon/ao", Verify: "{release}/resources/daemon/ao version"}
	old := filepath.Join(root, "releases", "legacy")
	current := filepath.Join(root, "releases", "current-build")
	exe := filepath.Join(old, bundle.Executable)
	for _, dir := range []string{filepath.Dir(exe), current} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(exe, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	switchTo := func(target string) {
		if out, err := exec.Command("python3", "-c", activateHarnessBundlePython, root, target).CombinedOutput(); err != nil {
			t.Fatal(err, string(out))
		}
	}
	switchTo(current)
	original := state.HarnessBundle{Current: current, Previous: old, Compatibility: "schema", PreviousCompatibility: "schema", Archive: "current.tar.gz"}
	target := state.HarnessBundle{Current: original.Previous, Archive: original.PreviousArchive, Compatibility: original.PreviousCompatibility}
	run := func(ctx context.Context, cmd string, _ time.Duration) (int, string, string, error) {
		out, err := exec.CommandContext(ctx, "bash", "-c", cmd).CombinedOutput()
		if err != nil {
			return 1, "", string(out), err
		}
		return 0, string(out), "", nil
	}
	tx := harnessBundleTransaction{Original: original}
	prepared, err := tx.prepareRetainedBundle(t.Context(), bundle, target, true, run)
	if err != nil {
		t.Fatal(err)
	}
	prepared.Receipt.Backup = "saved"
	store := state.NewStore(t.TempDir())
	st := &state.State{
		SchemaVersion:  state.SchemaVersion,
		VMS:            &state.VMS{Sandbox: state.VMRef{Name: "vm"}},
		Harnesses:      map[string]string{"ao": "vm"},
		HarnessBundles: map[string]state.HarnessBundle{"ao": original},
	}
	if err := store.Save(st); err != nil {
		t.Fatal(err)
	}
	st.HarnessPending = map[string]state.HarnessBundle{"ao": prepared.Receipt}
	if err := store.SaveHarness(st); err != nil {
		t.Fatal(err)
	}
	saved, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	pending := saved.HarnessPending["ao"]
	resume := func(sameVM bool) (*harnessBundleTransaction, error) {
		tx := harnessBundleTransaction{Original: saved.HarnessBundles["ao"], Resume: true}
		return tx.prepareRetainedBundle(t.Context(), bundle, pending, sameVM, run)
	}
	for _, active := range []string{current, old} {
		switchTo(active)
		resumed, err := resume(true)
		if err != nil {
			t.Fatalf("resume on %s: %v", active, err)
		}
		if !resumed.Resume || !resumed.Changed || resumed.Previous != current || resumed.Receipt.Current != old || resumed.Receipt.Backup != "saved" || resumed.Receipt.ExecutableSHA256 == "" {
			t.Fatalf("lost rollback plan: %+v", resumed)
		}
	}
	if _, err := resume(false); err == nil {
		t.Error("accepted replacement VM")
	}
	pending.Compatibility = "different"
	if _, err := resume(true); err == nil {
		t.Error("accepted incompatible pending rollback")
	}
	pending.Compatibility = original.Compatibility
	switchTo(root)
	if _, err := resume(true); err == nil {
		t.Error("accepted unrelated active release")
	}
	switchTo(old)
	if err := os.WriteFile(exe, []byte("#!/bin/sh\nexit 0 # changed\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := resume(true); err == nil {
		t.Error("accepted modified executable")
	}
	// A predecessor fingerprint from initial adoption also applies before
	// the first rollback, even when the executable still passes "version".
	original.PreviousExecutableSHA256 = pending.ExecutableSHA256
	switchTo(current)
	tx = harnessBundleTransaction{Original: original}
	if _, err := tx.prepareRetainedBundle(t.Context(), bundle, target, true, run); err == nil {
		t.Fatal("accepted changed predecessor before rollback")
	}
}

func TestHarnessStableReturnAfterMigration(t *testing.T) {
	_, stable := daemonFixture(t, "")
	installed := state.HarnessBundle{Current: "stable-A", SHA256: stable.SHA256, Compatibility: stable.Schema, Release: &stable}
	for _, schema := range []string{"different", "", stable.Schema} {
		local := nextReceipt(installed, state.HarnessBundle{Current: "local-B", SHA256: "local", Compatibility: schema})
		err := validatePreviousDigest(local, stable.SHA256)
		if (err == nil) != (schema == stable.Schema) {
			t.Errorf("return to previous stable with schema %q: %v", schema, err)
		}
	}
}

func TestHarnessDeploymentLock(t *testing.T) {
	flow := &RunFlow{Env: &Env{StateRoot: t.TempDir()}}
	unlock, err := flow.lockHarness(t.Context(), "dev")
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := flow.lockHarness(ctx, "dev"); err == nil {
		t.Fatal("overlapping deployment")
	}
}

func TestDaemonBackupAndPairingRetention(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("runs Linux guest commands")
	}
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("requires Python")
	}
	root := guestTempDir(t)
	data := filepath.Join(root, "data")
	current := filepath.Join(root, "release")
	write := func(file, text string) {
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if path := os.Getenv("ASB_TEST_AO_HELPER"); path != "" {
		helper, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		write(filepath.Join(current, "resources/install/local-daemon.py"), string(helper))
	}
	var wrongHost, allowAnonymous atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/identity":
			host := "retained"
			if wrongHost.Load() {
				host = "wrong"
			}
			fmt.Fprintf(w, `{"hostId":%q,"apiVersion":1}`, host)
		case "/api/v1/projects":
			if !allowAnonymous.Load() && r.Header.Get("Authorization") != "Bearer test-password" {
				w.WriteHeader(http.StatusUnauthorized)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	port := strings.TrimPrefix(server.URL, "http://127.0.0.1:")
	write(filepath.Join(data, "mobile/config.json"), fmt.Sprintf(`{"enabled":true,"loopbackOnly":false,"lastPort":%s,"password":"test-password"}`, port))
	write(filepath.Join(data, "mobile/identity.json"), `{"hostId":"retained"}`)
	devices := filepath.Join(data, "mobile/access-devices.json")
	write(devices, `{"devices":[{"id":"client","tokenHash":"original"}]}`)
	write(filepath.Join(data, "settings.json"), `{"user":"unchanged"}`)
	exe := filepath.Join(current, "resources/daemon/ao")
	status, _ := json.Marshal(map[string]any{"pid": 42, "executablePath": exe, "dataDir": data, "state": "ready"})
	write(exe, "#!/bin/sh\necho '"+string(status)+"'\n")
	write(filepath.Join(root, "systemctl"), "#!/bin/sh\necho 42\n")
	t.Setenv("PATH", root+":"+os.Getenv("PATH"))
	sql := `import sqlite3,sys
db=sqlite3.connect(sys.argv[1])
if len(sys.argv)>2:
 db.execute("create table sessions(name)")
 db.execute("insert into sessions values ('retained')")
 db.commit()
assert db.execute("select name from sessions").fetchall()==[("retained",)]`
	if out, err := exec.Command(python, "-c", sql, filepath.Join(data, "ao.db"), "create").CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	run := func(action, value string) (string, error) {
		out, err := exec.Command(python, "-I", "-c", daemonStatePython, data, current, root, action, value, "unit", port).CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	saved, err := run("backup", "digest")
	if err != nil {
		t.Fatal(err, saved)
	}
	for _, digest := range []string{"digest", "different"} {
		out, err := exec.Command(python, "-I", "-c", checkDaemonBackupPython, data, saved, current, digest, "unit").CombinedOutput()
		if (digest == "digest") != (err == nil) {
			t.Fatalf("resume %s: %v %s", digest, err, out)
		}
	}
	for _, dir := range []string{data, saved} {
		if out, err := exec.Command(python, "-c", sql, filepath.Join(dir, "ao.db")).CombinedOutput(); err != nil {
			t.Fatal(err, string(out))
		}
		if content, err := os.ReadFile(filepath.Join(dir, "settings.json")); err != nil || string(content) != `{"user":"unchanged"}` {
			t.Fatal(err, string(content))
		}
	}
	if out, err := run("verify", saved); err != nil {
		t.Fatal(err, out)
	}
	wrongHost.Store(true)
	if _, err := run("verify", saved); err == nil {
		t.Fatal("accepted wrong listener identity")
	}
	wrongHost.Store(false)
	allowAnonymous.Store(true)
	if _, err := run("verify", saved); err == nil {
		t.Fatal("accepted unauthenticated projects")
	}
	allowAnonymous.Store(false)
	// Device-only configurations omit the pairing password and false
	// loopbackOnly flag. First install has no prior pairing snapshot.
	configPath := filepath.Join(data, "mobile/config.json")
	config, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	write(configPath, fmt.Sprintf(`{"enabled":true,"lastPort":%s,"requireDeviceCredentials":true}`, port))
	if out, err := run("verify", ""); err != nil {
		t.Fatal(err, out)
	}
	if _, err := run("verify", saved); err == nil {
		t.Fatal("accepted changed listener configuration")
	}
	write(configPath, string(config))
	write(devices, `{"devices":[]}`)
	if _, err := run("verify", saved); err == nil {
		t.Fatal("lost pairing accepted")
	}
}

// Opt in with the path to a config checkout and a published test tag.
// Exercise the real host transport without launching or installing a daemon.
func TestHarnessPublishedRelease(t *testing.T) {
	root, tag := os.Getenv("ASB_TEST_RELEASE_CONFIG"), os.Getenv("ASB_TEST_RELEASE_TAG")
	if root == "" || tag == "" {
		t.Skip("requires a release config and tag")
	}
	manifest, _, err := harnesses.Load(root, "orchestrator")
	if err != nil {
		t.Fatal(err)
	}
	source := *manifest.Release
	source.Policy, source.Tag = "exact", tag
	offer, err := source.Resolve(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	dir := guestTempDir(t)
	archive, err := releaseArchive(t.Context(), dir, source, offer.Release, offer)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := inspectHarnessArchive(archive, &offer.Release); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if cached, err := releaseArchive(ctx, dir, source, offer.Release, nil); err != nil || cached != archive {
		t.Fatalf("cache reuse: %s %v", cached, err)
	}
}

// The Linux guest scripts require canonical paths. macOS aliases /var to /private/var.
func guestTempDir(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return root
}
