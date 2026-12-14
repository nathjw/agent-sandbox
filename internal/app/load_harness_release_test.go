package app

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"asb/internal/harnesses"
	"asb/internal/state"
)

func daemonFixture(t *testing.T, broken string) (string, state.HarnessRelease) {
	t.Helper()
	dir := t.TempDir()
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
	tmux := map[string]string{"platform": "linux", "arch": "x64"}
	add("BUILD_INFO.json", harnesses.BuildInfo{FormatVersion: 1, Target: harnesses.DaemonTarget, Tag: "v1.2.3", Version: "1.2.3", SourceDate: "today", SourceCommit: commit, SchemaCompatibility: schema})
	add("asb-bundle.json", map[string]any{"formatVersion": 1, "sourceCommit": commit, "runtimeSourceCommit": commit, "compatibility": schema, "acpSignature": sig, "tmux": tmux, "target": "linux/amd64", "profile": "ao_local"})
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
	return filename, state.HarnessRelease{Repository: "org/repo", Target: harnesses.DaemonTarget, Tag: "v1.2.3", SourceCommit: commit, SourceDate: "today", Schema: schema, SHA256: fmt.Sprintf("%x", sha256.Sum256(content)), Size: int64(len(content))}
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
			root := t.TempDir()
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

func TestHarnessUpdatePlanAndRecovery(t *testing.T) {
	_, rel := daemonFixture(t, "")
	source := harnesses.ReleaseSource{Repository: rel.Repository, Access: "private", Target: rel.Target, Policy: "stable"}
	m := &harnesses.Manifest{Name: "orchestrator", Release: &source}
	original := state.HarnessBundle{Current: "local", Compatibility: "schema1"}
	st := &state.State{SchemaVersion: state.SchemaVersion, HarnessBundles: map[string]state.HarnessBundle{m.Name: original}}
	plan, err := planHarnessUpdate(t.Context(), st, m, HarnessUpdateOptions{})
	if err != nil || plan.Offer != nil || !strings.Contains(plan.String(), "pinned") {
		t.Fatal(plan, err)
	}
	offer := &harnesses.Offer{Release: rel}
	plan, err = selectHarnessUpdate(plan, offer)
	if err != nil || plan.Action != "update" {
		t.Fatal(plan, err)
	}
	candidate := nextReceipt(original, state.HarnessBundle{Current: "new", Compatibility: rel.Schema, Release: &rel, Backup: "saved"})
	if candidate.PreviousRelease != nil || candidate.Previous != "local" {
		t.Fatal(candidate)
	}
	plan.Installed = candidate
	for _, change := range []string{"same", "downgrade", "republish"} {
		other := rel
		if change == "downgrade" {
			other.Tag = "v1.2.2"
		}
		if change == "republish" {
			other.SHA256 = "changed"
		}
		p, err := selectHarnessUpdate(plan, &harnesses.Offer{Release: other})
		if change == "same" && (err != nil || p.Action != "current") || change != "same" && err == nil {
			t.Fatal(p, err)
		}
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
	if _, err := planHarnessUpdate(t.Context(), interrupted, m, HarnessUpdateOptions{}); err == nil || !strings.Contains(err.Error(), "saved") {
		t.Fatal(err)
	}
	if _, err := planHarnessUpdate(t.Context(), interrupted, m, HarnessUpdateOptions{Resume: true}); err != nil {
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

func TestHarnessLockAndIdleClaim(t *testing.T) {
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
	busy := errors.New("busy")
	opts := LoadOptions{update: &HarnessUpdateOptions{Claim: func(context.Context, state.HarnessRelease) error { return busy }}}
	tx := &harnessBundleTransaction{Changed: true, Receipt: state.HarnessBundle{Release: &state.HarnessRelease{}}}
	if err := flow.activateHarnessBundle(t.Context(), nil, nil, nil, "", tx, opts); !errors.Is(err, busy) || tx.Started {
		t.Fatal("failed claim did not defer switch")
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
	root := t.TempDir()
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
		out, err := exec.Command(python, "-I", "-c", daemonStatePython, data, current, root, action, value, "unit").CombinedOutput()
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
	dir := t.TempDir()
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
