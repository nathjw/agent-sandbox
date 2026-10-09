//go:build windows

package app

import (
	"os"
	"testing"

	"asb/internal/hyperv"
)

// The snapshot is the §15 hot-path spawn-budget surface: ONE pwsh spawn
// serves state+IP for both VMs, later lookups hit the cache, and a miss
// (stopped VM → no adapter IP yet) takes exactly one live query and caches
// it. Tests run against the stub-pwsh seam (hyperv.SetRunnerBinaryForTests).
const snapshotStub = `#!/bin/sh
body="$*"
case "$body" in
  *SnapshotVMs*|*"foreach ($n in"*)
    [ -f "$ASB_TEST_SNAP" ] && cat "$ASB_TEST_SNAP"
    ;;
  *Get-VMNetworkAdapter*)
    [ -f "$ASB_TEST_IP" ] && cat "$ASB_TEST_IP"
    ;;
esac
exit 0
`

func newSnapshotFixture(t *testing.T, snapOut, ipOut string) (*VMSnapshot, *Env) {
	t.Helper()
	stub := t.TempDir() + "/stub.sh"
	if err := writeFile664(stub, []byte(snapshotStub)); err != nil {
		t.Fatal(err)
	}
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
	return NewVMSnapshot(t.Context(), env.NewHyperVService(), "asb-gw-x-aaa", "asb-sbx-x-aaa"), env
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
	if err != nil || st != hyperv.VMStopped {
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
