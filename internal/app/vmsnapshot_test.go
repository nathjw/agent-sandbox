//go:build windows

package app

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"

	"asb/internal/hyperv"
	"asb/internal/virt"
)

// The snapshot is the §15 hot-path spawn-budget surface: ONE pwsh spawn
// serves state+IP for both VMs, later lookups hit the cache, and a miss
// (stopped VM → no adapter IP yet) takes exactly one live query and caches
// it. Tests run against the stub-pwsh seam (hyperv.SetRunnerBinaryForTests).
const snapshotStubGo = `package main

import (
	"os"
	"strings"
)

func main() {
	body := strings.Join(os.Args[1:], " ")
	if p := os.Getenv("ASB_STUB_TRACE"); p != "" {
		os.WriteFile(p, []byte(body+"\\n"), 0o644)
	}
	// The SNAPSHOT script also mentions Get-VMNetworkAdapter (it queries
	// IPs inside the loop) - match the snapshot loop signature FIRST.
	if strings.Contains(body, "foreach ($n in") {
		if p, ok := os.LookupEnv("ASB_TEST_SNAP"); ok {
			if b, err := os.ReadFile(p); err == nil {
				os.Stdout.Write(b)
			}
		}
		return
	}
	if strings.Contains(body, "Get-VMNetworkAdapter") {
		if p, ok := os.LookupEnv("ASB_TEST_IP"); ok {
			if b, err := os.ReadFile(p); err == nil {
				os.Stdout.Write(b)
			}
		}
		return
	}
	if strings.Contains(body, "Get-VM -Name") {
		// state-only query (GetVMState): served from ASB_TEST_STATE
		if p, ok := os.LookupEnv("ASB_TEST_STATE"); ok {
			if b, err := os.ReadFile(p); err == nil {
				os.Stdout.Write(b)
			}
		}
	}
}
`

// stubOnce builds the Go stub binary once per test-binary run (cmd.exe batch
// cannot carry the multi-line -Command argv; the sh stub is not a Win32
// executable - the Go stub runs everywhere Go runs).
var stubOnce struct {
	sync.Once
	path string
	err  error
}

func stubBinary(t *testing.T) string {
	t.Helper()
	stubOnce.Do(func() {
		// NOT t.TempDir(): the first test's cleanup would delete the binary
		// while later tests in the same run still need it (shared once).
		dir, err := os.MkdirTemp("", "asb-stub")
		if err != nil {
			stubOnce.err = err
			return
		}
		src := filepath.Join(dir, "stub_main.go")
		if err := os.WriteFile(src, []byte(snapshotStubGo), 0o644); err != nil {
			stubOnce.err = err
			return
		}
		out := filepath.Join(dir, "stub.exe")
		cmd := exec.Command("go", "build", "-o", out, src)
		if b, err := cmd.CombinedOutput(); err != nil {
			stubOnce.err = fmt.Errorf("go build stub: %w: %s", err, b)
			return
		}
		stubOnce.path = out
	})
	if stubOnce.err != nil {
		t.Fatalf("stub build: %v", stubOnce.err)
	}
	return stubOnce.path
}

func newSnapshotFixture(t *testing.T, snapOut, ipOut string) (*VMSnapshot, *Env) {
	t.Helper()
	stub := stubBinary(t)
	reset := hyperv.SetRunnerBinaryForTests(stub)
	t.Cleanup(reset)
	snapFile := t.TempDir() + "/snap"
	ipFile := t.TempDir() + "/ip"
	if err := writeFile664(snapFile, []byte(snapOut)); err != nil {
		t.Fatal(err)
	}
	if err := writeFile664(ipFile, []byte(ipOut)); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ASB_TEST_SNAP", snapFile)
	t.Setenv("ASB_TEST_IP", ipFile)
	env := &Env{StateRoot: t.TempDir(), Debug: false}
	return NewVMSnapshot(t.Context(), env.VMRuntime(), "asb-gw-x-aaa", "asb-sbx-x-aaa"), env
}

func writeFile664(p string, b []byte) error {
	return os.WriteFile(p, b, 0o644)
}

func TestSnapshotServesStateAndIPFromOneSpawn(t *testing.T) {
	snap, _ := newSnapshotFixture(t,
		"asb-gw-x-aaa|Running|10.42.2.4\nasb-sbx-x-aaa|Off|\n",
		"")
	ip, err := snap.IP(t.Context(), "asb-gw-x-aaa")
	if err != nil || ip != "10.42.2.4" {
		t.Fatalf("ip=%q err=%v, want 10.42.2.4/nil", ip, err)
	}
	st, err := snap.State(t.Context(), "asb-sbx-x-aaa")
	if err != nil || st != virt.StateStopped {
		t.Fatalf("state=%v err=%v, want Off/nil", st, err)
	}
	// Running() through the cache
	running, err := snap.Running(t.Context(), "asb-gw-x-aaa")
	if err != nil || !running {
		t.Fatalf("running=%v err=%v, want true/nil", running, err)
	}
}

func TestSnapshotMissFallsBackLiveAndCaches(t *testing.T) {
	snap, _ := newSnapshotFixture(t,
		"asb-gw-x-aaa|Running|\nasb-sbx-x-aaa|Off|\n", // gateway IP unknown at snapshot time (booting)
		"10.42.2.4")
	// first IP lookup: cache miss (snapshot had no IP) → ONE live query → cached
	ip, err := snap.IP(t.Context(), "asb-gw-x-aaa")
	if err != nil || ip != "10.42.2.4" {
		t.Fatalf("ip=%q err=%v, want 10.42.2.4/nil", ip, err)
	}
	// second lookup: cache hit (no further spawn — the stub would keep
	// returning the same line anyway; the guarantee is the cache path)
	ip2, err := snap.IP(t.Context(), "asb-gw-x-aaa")
	if err != nil || ip2 != "10.42.2.4" {
		t.Fatalf("second ip=%q err=%v", ip2, err)
	}
	// invalidate → miss again → re-resolve (the post-start flow contract)
	snap.Invalidate("asb-gw-x-aaa")
	if ip3, _ := snap.IP(t.Context(), "asb-gw-x-aaa"); ip3 != "10.42.2.4" {
		t.Fatalf("post-invalidate ip=%q", ip3)
	}
}

func TestSnapshotNegativeCachingForMissingVM(t *testing.T) {
	snap, _ := newSnapshotFixture(t,
		"asb-gw-x-aaa|NotFound|\n", "")
	stateFile := filepath.Join(t.TempDir(), "state")
	if err := os.WriteFile(stateFile, []byte("NotFound"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ASB_TEST_STATE", stateFile) // live GetVMState query also reports missing
	_, err := snap.State(t.Context(), "asb-gw-x-aaa")
	if err == nil {
		t.Fatal("not-found must error")
	}
	// negative result cached: Exists reports false without another spawn
	ok, err := snap.Exists(t.Context(), "asb-gw-x-aaa")
	if err != nil || ok {
		t.Fatalf("exists=%v err=%v, want false/nil", ok, err)
	}
}

// Audit fix 2026-10-10: the empty-IP negative cache must consult the LIVE
// state, not the (possibly zero/stale) cached entry state. A booting VM
// (state Running, adapter IP not yet grown) stays re-queryable — otherwise
// every later dial short-circuits errNoCachedIP for the whole invocation.
// The empty-verdict path is driven through noteEmptyIPVerdict (the IP()
// miss-path call); the stub-pwsh is the fake state source.
func TestSnapshotBootingVMEmptyIPNotNegativeCached(t *testing.T) {
	// the batch snapshot does NOT carry the VM (the IP() miss path)
	snap, _ := newSnapshotFixture(t, "asb-other|Off|\n", "")
	stateFile := filepath.Join(t.TempDir(), "state")
	if err := os.WriteFile(stateFile, []byte("Running"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ASB_TEST_STATE", stateFile)
	snap.noteEmptyIPVerdict(t.Context(), "asb-sbx-x-aaa")
	snap.mu.RLock()
	_, found := snap.byName["asb-sbx-x-aaa"]
	checked := found && snap.byName["asb-sbx-x-aaa"].IPChecked
	snap.mu.RUnlock()
	if checked {
		t.Fatal("booting VM negative-cached: later dials would short-circuit errNoCachedIP")
	}
}

func TestSnapshotStoppedVMEmptyIPCached(t *testing.T) {
	snap, _ := newSnapshotFixture(t, "asb-other|Off|\n", "")
	stateFile := filepath.Join(t.TempDir(), "state")
	if err := os.WriteFile(stateFile, []byte("Off"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ASB_TEST_STATE", stateFile)
	snap.noteEmptyIPVerdict(t.Context(), "asb-sbx-x-aaa")
	snap.mu.RLock()
	info, found := snap.byName["asb-sbx-x-aaa"]
	snap.mu.RUnlock()
	if !found || !info.IPChecked || !info.Found {
		t.Fatalf("stopped VM empty-IP verdict not cached: found=%v info=%+v", found, info)
	}
}
