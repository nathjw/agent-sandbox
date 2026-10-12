//go:build windows

// The LIVE provider-contract wiring (hypervisor-abstraction plan §3.6/P5):
// the real Hyper-V Service over the pinned pwsh runner, driven through the
// backend-agnostic virttest contract suite against THIS host's hypervisor.
//
// Gating (both required):
//   - ASB_CONTRACT_TEST=1  — arms the suite (skips silently otherwise, so
//     the default hermetic `go test ./...` never touches Hyper-V);
//   - the base image — ASB_CONTRACT_SOURCE_DISK overrides the standard
//     ~/.asb/base/noble-server-cloudimg-amd64.vhdx; when absent the test
//     SKIPS (a host without the image is not a contract failure).
//
// Host mutation is kept minimal and always cleaned up: the management NIC
// rides the existing Default Switch (create-vm.ps1's $8 is literally
// "Default Switch" in production), the private NIC rides ONE scratch
// Internal switch created here and removed on cleanup — the provider
// contract has no "create scratch network" verb (EnsureNetwork builds the
// whole production NAT stack, far more than a conformance run wants), so
// the NETWORK LIFECYCLE IS THE WIRING'S JOB (virttest.Config.Networks hook).
// The scratch VM + clone disk are destroyed by the suite's own t.Cleanup
// sweep, even on contract violations; the pre-sweep below recovers the two
// host-state litter classes a HARD-killed run leaves behind (stale asb-ct-*
// VMs and switches — the prefix is reserved for this suite; production VM
// names are asb-sbx-/asb-gw-*, template VMs asb-sbx-template-*).
//
// TIMEOUT HEADROOM: arm with `go test -timeout 20m` when running live. The
// happy path is ~1 min, but the worst-case legs (create wait 300 s + the
// force-stop grace 110 s + the restart wait 300 s, each spawn capped at
// 5 min) can exceed go test's 10 m default — and a binary-level timeout
// kill bypasses t.Cleanup (the pre-sweep then recovers on the next run).
package hyperv

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	asb "asb"
	"asb/internal/artifacts"
	"asb/internal/virt/virttest"
)

// contractBaseImageName is the standard converted cloud image (§vm-factory)
// under ~/.asb/base/ — mirrors vmfactory's layout without importing it
// (vmfactory's tests import this package; the constant is one string).
const contractBaseImageName = "noble-server-cloudimg-amd64.vhdx"

// contractSourceDiskEnv overrides the base image path.
const contractSourceDiskEnv = "ASB_CONTRACT_SOURCE_DISK"

func TestProviderContractLive(t *testing.T) {
	if os.Getenv(virttest.EnvGate) != "1" {
		t.Skipf("live provider contract suite skipped (set %s=1)", virttest.EnvGate)
	}
	src := os.Getenv(contractSourceDiskEnv)
	if src == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			t.Skipf("no home dir to resolve the base image under: %v", err)
		}
		src = filepath.Join(home, ".asb", "base", contractBaseImageName)
	}
	if _, err := os.Stat(src); err != nil {
		t.Skipf("base image absent (%s): %v — live contract suite skipped", src, err)
	}

	r := NewRunner()
	svc := NewService(r)
	ctx := context.Background()

	// Wire the production artifact tree (the bare test binary has no
	// app.Env): the root package's embed — same FS the CLI uses, so the
	// suite exercises the REAL create-vm.ps1.
	artifacts.SetFS(asb.ArtifactFS())

	// Sweep stale contract-suite VMs first: everything under the suite
	// prefix is BY DEFINITION litter from a crashed run (production VM
	// names never carry it) — DestroyVM on a missing name is a no-op.
	if stale, err := svc.ListVMs(ctx, virttest.DefaultPrefix); err != nil {
		t.Logf("stale-sweep listing failed (continuing): %v", err)
	} else if len(stale) > 0 {
		t.Logf("sweeping %d stale contract-suite VM(s): %v", len(stale), stale)
		for _, name := range stale {
			_ = svc.DestroyVM(ctx, name)
		}
	}
	// ...and stale SCRATCH SWITCHES: the one litter class the suite's own
	// sweep cannot see (a switch is not a VM) and a hard kill leaves behind.
	// Same reserved prefix — no production switch is ever named asb-ct-*.
	if _, err := r.Run(ctx,
		"Get-VMSwitch -Name 'asb-ct-*' -ErrorAction SilentlyContinue | Remove-VMSwitch -Force"); err != nil {
		t.Logf("stale-switch sweep failed (continuing): %v", err)
	}

	// Scratch private network: one Internal switch, removed on cleanup.
	sw := virttest.DefaultPrefix + randHex6()
	if _, err := r.Run(ctx, fmt.Sprintf(
		"if (-not (Get-VMSwitch -Name %s -ErrorAction SilentlyContinue)) { New-VMSwitch -Name %s -SwitchType Internal | Out-Null }",
		Escape(sw), Escape(sw))); err != nil {
		t.Fatalf("create scratch switch %s: %v", sw, err)
	}
	t.Cleanup(func() {
		// best-effort: a fresh runner (no shared state), errors only logged
		_, _ = NewRunner().Run(context.Background(), fmt.Sprintf(
			"if (Get-VMSwitch -Name %s -ErrorAction SilentlyContinue) { Remove-VMSwitch -Name %s -Force }",
			Escape(sw), Escape(sw)))
	})

	virttest.Run(t, svc, virttest.Config{
		SourceDisk: src,
		Networks:   []string{"Default Switch", sw},
	})
}

// randHex6 is the scratch discriminator (mirrors virttest's own — the
// package's randSuffix is unexported by design).
func randHex6() string {
	var b [3]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("hyperv test: crypto/rand unavailable: " + err.Error())
	}
	return hex.EncodeToString(b[:])
}
