package app

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"asb/internal/state"
	"asb/internal/tailnet"
)

func TestEmbeddedPublisherArchive(t *testing.T) {
	arch := GuestArch()
	want, err := tailnet.BundleDigest(arch)
	if os.IsNotExist(err) {
		t.Skip("source build without a generated guest bundle")
	}
	if err != nil {
		t.Fatal(err)
	}
	archive, err := tailnet.Bundle(t.TempDir(), arch)
	if err != nil {
		t.Fatal(err)
	}
	cached, got, err := cacheHarnessBundle(t.TempDir(), archive)
	if err != nil || got != want {
		t.Fatalf("embedded archive identity: %v", err)
	}
	meta, err := inspectHarnessArchive(cached, nil)
	if err != nil || len(meta.publisherHash) != 64 || !strings.HasPrefix(meta.Compatibility, "asb-node-v1/tsnet-v") {
		t.Fatalf("invalid publisher identity or storage compatibility: %v", err)
	}
}

func publisherArchive(t *testing.T, root, version string) state.HarnessBundle {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "publisher")
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	w := tar.NewWriter(gz)
	exe := "#!/bin/sh\ntest \"$1\" = version && echo " + version + "\n"
	for name, data := range map[string]string{
		"resources/bin/publisher":   exe,
		"resources/asb-bundle.json": `{"formatVersion":1,"compatibility":"tsnet-test"}`,
	} {
		if err := w.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: 0755, Size: int64(len(data))}); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	for _, closer := range []func() error{w.Close, gz.Close, f.Close} {
		if err := closer(); err != nil {
			t.Fatal(err)
		}
	}
	cached, digest, err := cacheHarnessBundle(t.TempDir(), f.Name())
	if err != nil {
		t.Fatal(err)
	}
	return state.HarnessBundle{SHA256: digest, Current: root + "/releases/fork-" + digest, Archive: cached, Compatibility: "tsnet-test", ExecutableSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(exe)))}
}

func TestPublisherInterruptedBundleUpgrade(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("runs Linux guest commands")
	}
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("requires Python")
	}
	flow, m, st, _, _ := publisherPair(t)
	store := state.NewStore(flow.Env.SandboxDir(st.ID))
	data := guestTempDir(t)
	root := filepath.Join(data, "harness")
	m.Bundle.Root = root
	node := filepath.Join(data, "node", "tailscaled.state")
	if err := os.Mkdir(filepath.Dir(node), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(node, []byte("retained"), 0600); err != nil {
		t.Fatal(err)
	}
	a, b, other := publisherArchive(t, root, "A"), publisherArchive(t, root, "B"), publisherArchive(t, root, "other")
	stage := func(candidate state.HarnessBundle) stagedHarnessBundle {
		t.Helper()
		out, err := exec.Command(python, "-c", stageHarnessBundlePython, candidate.Archive, root, candidate.SHA256, m.Bundle.Executable).CombinedOutput()
		if err != nil {
			t.Fatal(err, string(out))
		}
		var staged stagedHarnessBundle
		if err := json.Unmarshal(out, &staged); err != nil || staged.Release != candidate.Current {
			t.Fatalf("stage: %s %v", out, err)
		}
		return staged
	}
	activate := func(target string) {
		t.Helper()
		if out, err := exec.Command(python, "-c", activateHarnessBundlePython, root, target).CombinedOutput(); err != nil {
			t.Fatal(err, string(out))
		}
	}
	run := func(ctx context.Context, command string, _ time.Duration) (int, string, string, error) {
		out, err := exec.CommandContext(ctx, "sh", "-c", command).CombinedOutput()
		return 0, string(out), "", err
	}
	stage(a)
	activate(a.Current)
	st.Harnesses = map[string]string{m.Name: st.VMS.Sandbox.Name}
	st.HarnessBundles = map[string]state.HarnessBundle{m.Name: a}
	if err := store.SaveHarness(st); err != nil {
		t.Fatal(err)
	}
	prepare := func(staged stagedHarnessBundle) (*harnessBundleTransaction, error) {
		saved, err := store.Load()
		if err != nil {
			t.Fatal(err)
		}
		meta, err := inspectHarnessArchive(b.Archive, nil)
		if err != nil {
			t.Fatal(err)
		}
		if meta.publisherHash != b.ExecutableSHA256 || meta.Compatibility != b.Compatibility {
			t.Fatal("incorrect embedded publisher metadata")
		}
		if err := checkPublisherUpgrade(saved, m, b.SHA256); err != nil {
			return nil, err
		}
		tx := &harnessBundleTransaction{Original: saved.HarnessBundles[m.Name]}
		return tx.verifyStaged(t.Context(), m, b, staged, meta, saved.Harnesses[m.Name] == st.VMS.Sandbox.Name, false, run)
	}
	first, err := prepare(stage(b))
	if err != nil {
		t.Fatal(err)
	}
	if err := flow.recordPendingBundle(st, m.Name, first.Receipt); err != nil {
		t.Fatal(err)
	}
	pending, err := store.Load()
	if err != nil || pending.HarnessBundles[m.Name].Current != a.Current || pending.HarnessPending[m.Name].Current != b.Current {
		t.Fatalf("candidate not durable before switch: %v", err)
	}
	if err := checkPublisherUpgrade(pending, m, other.SHA256); err == nil {
		t.Fatal("accepted a different embedded publisher")
	}
	activate(first.Receipt.Current)
	// The process exits after the atomic symlink switch, before success is saved.
	retry, err := prepare(stage(b))
	if err != nil {
		t.Fatalf("same-VM upgrade cannot retry: %v", err)
	}
	if !retry.Changed || retry.Previous != a.Current || retry.Receipt.Previous != a.Current || retry.Receipt.Current != b.Current {
		t.Fatalf("lost upgrade history: %+v", retry)
	}
	if !retry.Switching || !retry.canRestore() {
		t.Fatal("compatible verified predecessor cannot be restored")
	}
	if err := retry.verifyPublisherRestore(t.Context(), m, run); err != nil {
		t.Fatal(err)
	}
	activate(retry.Previous)
	if restored, err := prepare(stage(b)); err != nil || restored.Previous != a.Current {
		t.Fatalf("cannot retry after rollback: %v", err)
	}
	activate(b.Current)
	bad := stage(b)
	bad.PreviousSHA256 = other.ExecutableSHA256
	if _, err := prepare(bad); err == nil {
		t.Fatal("accepted a different active executable")
	}
	stage(other)
	activate(other.Current)
	if _, err := prepare(stage(b)); err == nil {
		t.Fatal("unrelated current target accepted")
	}
	activate(b.Current)
	if err := os.WriteFile(filepath.Join(a.Current, m.Bundle.Executable), []byte("altered"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := retry.verifyPublisherRestore(t.Context(), m, run); err == nil {
		t.Fatal("accepted a modified predecessor")
	}
	if err := flow.recordHealthyHarness(pending, m.Name, retry); err != nil {
		t.Fatal(err)
	}
	saved, err := store.Load()
	if err != nil || saved.Harnesses[m.Name] != st.VMS.Sandbox.Name || saved.HarnessBundles[m.Name].Current != b.Current || len(saved.HarnessPending) != 0 {
		t.Fatalf("retry failed to commit new receipt: %v", err)
	}
	if stable, err := prepare(stage(b)); err != nil || stable.Changed || stable.Receipt.Previous != a.Current {
		t.Fatalf("non-idempotent retry: %v", err)
	}
	if content, err := os.ReadFile(node); err != nil || string(content) != "retained" {
		t.Fatal("node state changed")
	}
}
