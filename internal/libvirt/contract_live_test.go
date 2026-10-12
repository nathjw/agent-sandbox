//go:build linux

// The LIVE provider-contract wiring (linux-kvm-stack plan §4, the M1/M2
// gate "contract suite green against local libvirt"): the real libvirt
// Service over virsh + qemu-img, driven through the backend-agnostic
// virttest contract suite against THIS host's hypervisor.
//
// Gating (skip silently unless ALL hold):
//   - ASB_CONTRACT_TEST=1  — arms the suite (the default hermetic
//     `go test ./...` never touches libvirt);
//   - the base image — ASB_CONTRACT_SOURCE_DISK overrides the standard
//     ~/.asb/base/noble-server-cloudimg-amd64.img (plan §5: the libvirt
//     base is the .img QCOW2 used AS-IS — NOT the .vhdx); when absent the
//     test SKIPS (a host without the image is not a contract failure);
//   - a passing Probe — a host without a usable qemu:///system daemon,
//     /dev/kvm, or virtnwfilterd is an environment gap, not a contract
//     violation: the wiring SKIPS with the probe's actionable message
//     (plan §9.9: CI runners without KVM are the normal case) BEFORE
//     virttest.Run would Fatal on the same probe.
//
// NETWORKS ARE THE WIRING'S JOB (virttest.Config.Networks): the provider
// contract has no "create scratch network" verb — EnsureNetwork builds the
// whole production NAT stack (§3: asb-mgmt + asb-egress + per-sandbox
// priv), far more than a conformance run wants — so both roles ride
// SCRATCH libvirt networks defined + started here via the Service's own
// netDefine machinery and removed in t.Cleanup on every path:
//   - mgmt (Networks[0]): asb-ct-<6rand>-nat — NAT + DHCP (the Default
//     Switch analog, plan §3), pinned to 192.168.66.0/24 (host .1, DHCP
//     .128–.254): distinct from the production planes (asb-mgmt
//     192.168.65.0/24, asb-egress 192.168.64.0/24) and from libvirt's
//     stock default network (192.168.122.0/24), so a conformance run can
//     never collide with a deployed stack;
//   - private (Networks[1]): asb-ct-<6rand>-priv — the ISOLATED
//     production shape (buildPrivNetworkXML: no <forward>, no <ip>, no
//     DHCP — the Hyper-V Internal-switch analog).
//
// Neither is autostarted (they are transient). The scratch VM's mgmt IP
// resolves through the SCRATCH net's own lease records (leasesForNetwork:
// net-dumpxml → the net's bridge → <bridge>.status, then the domifaddr
// fallback — never asb-mgmt's records) — though a bare cloud image with no
// seed ISO never DHCPs at all (ds-identify finds no datasource, so
// cloud-init writes no netplan), which is virttest's accepted-unresolved
// shape: provider-level IP resolution is best-effort, not a gate.
// (Verified live on the dev VM: bare noble + no seed → no DHCP on enp1s0,
// systemd-networkd-wait-online hangs, no lease in the net's .status.)
//
// APPARMOR CAVEAT (plan §9.2): virt-aa-helper denies disk paths outside
// libvirt-managed dirs at VM start — the classic "Cannot access storage
// file" failure hits BOTH the clone (written under the work dir) and the
// source backing file (read from ~/.asb/base). ASB_CONTRACT_DISK_DIR
// (default: a suite-owned t.TempDir()) moves the clone; on a stock dev VM
// point it at the dir pool — ASB_CONTRACT_DISK_DIR=/var/lib/libvirt/asb/ct
// — and the source at
// ASB_CONTRACT_SOURCE_DISK=/var/lib/libvirt/asb/base/noble-server-cloudimg-amd64.img
// (install.sh's pool layout, plan §4). Debug pattern: `dmesg | grep
// DENIED`.
//
// NO ARTIFACT FS: unlike the Hyper-V wiring, artifacts.SetFS is NOT
// needed — the libvirt backend is "Go + args" (plan §2: no embedded
// scripts; every call is a direct argv) and virttest never opens a guest
// channel, so nothing here reads the embedded FS.
//
// PRE-SWEEP + CLEANUP: stale asb-ct-* domains are destroyed + undefined
// and stale asb-ct-* networks net-destroyed + net-undefined BEFORE the
// run — the two litter classes a HARD-killed run leaves behind (the
// prefix is reserved for this suite; production names are asb-sbx-/
// asb-gw-/asb-priv-/asb-mgmt/asb-egress, §9.10). The network cleanup is
// registered BEFORE anything exists (Go runs t.Cleanup on every exit path
// INCLUDING t.Fatal, and net-destroy/net-undefine on missing names are
// no-ops), and Go's LIFO order makes the SUITE's own sweep destroy the
// VM + clone disk first, the nets die last.
//
// TIMEOUT HEADROOM: arm with `go test -timeout 20m` when running live —
// the dev VM is KVM-in-Hyper-V (nested virt), so every leg runs slower;
// the worst-case legs (start wait 300 s + the force-stop grace 110 s +
// the restart wait 300 s, each spawn capped at 5 min) can exceed go
// test's 10 m default — and a binary-level timeout kill bypasses
// t.Cleanup (the pre-sweep then recovers on the next run).
package libvirt

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"asb/internal/virt/virttest"
	"libvirt.org/go/libvirtxml"
)

const (
	// contractBaseImageName is the standard cloud image (§5): the QCOW2
	// .img rides as-is on libvirt (no conversion).
	contractBaseImageName = "noble-server-cloudimg-amd64.img"

	// contractSourceDiskEnv overrides the base image path (the AppArmor
	// escape hatch for the READ-ONLY parent).
	contractSourceDiskEnv = "ASB_CONTRACT_SOURCE_DISK"

	// contractDiskDirEnv overrides the scratch CLONE disk directory (the
	// AppArmor escape hatch for the WRITTEN overlay; default t.TempDir()).
	contractDiskDirEnv = "ASB_CONTRACT_DISK_DIR"
)

// The scratch management plane's pinned subnet — the contractScratchNAT*
// constants are to buildMgmtNetworkXML what the test's scratch name is to
// mgmtNetworkName: the same NAT+DHCP policy, a throwaway identity that
// cannot collide with the production planes or libvirt's stock default
// (a real collision would fail net-start loudly, never overlap silently).
const (
	contractScratchNATCIDR   = "192.168.66.0/24"
	contractScratchNATHostIP = "192.168.66.1"
	contractScratchNATDHCPLo = "192.168.66.128"
	contractScratchNATDHCPhi = "192.168.66.254"
)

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

	svc := NewService(NewRunner())
	ctx := context.Background()

	// Probe BEFORE any mutation: an unusable libvirt (no qemu:///system,
	// no /dev/kvm, no virtnwfilterd) is an environment gap — skip with the
	// probe's actionable message, never fail (virttest.Run would Fatal on
	// the same probe; the wiring decides it is a skip first).
	if err := svc.Probe(ctx); err != nil {
		t.Skipf("libvirt probe failed — live contract suite skipped: %v", err)
	}

	// Pre-sweep, stale DOMAINS first: everything under the suite prefix is
	// BY DEFINITION litter from a crashed run (production VM names never
	// carry it) — DestroyVM on a missing name is a no-op.
	if stale, err := svc.ListVMs(ctx, virttest.DefaultPrefix); err != nil {
		t.Logf("stale-sweep listing failed (continuing): %v", err)
	} else if len(stale) > 0 {
		t.Logf("sweeping %d stale contract-suite VM(s): %v", len(stale), stale)
		for _, name := range stale {
			_ = svc.DestroyVM(ctx, name)
		}
	}
	// ...then stale SCRATCH NETWORKS: the other litter class the suite's
	// own sweep cannot see (a network is not a VM) and a hard kill leaves
	// behind — possibly still attached to the stale domains above, hence
	// the ordering. Same reserved prefix; no production network is ever
	// named asb-ct-*.
	if staleNets, err := listNetworks(ctx, svc, virttest.DefaultPrefix); err != nil {
		t.Logf("stale-network sweep listing failed (continuing): %v", err)
	} else if len(staleNets) > 0 {
		t.Logf("sweeping %d stale contract-suite network(s): %v", len(staleNets), staleNets)
		for _, name := range staleNets {
			if _, err := svc.runner.Run(ctx, "net-destroy", name); err != nil && !isNotFound(err) && !isNetInactive(err) {
				t.Logf("stale-sweep: net-destroy %s (continuing): %v", name, err)
			}
			if _, err := svc.runner.Run(ctx, "net-undefine", name); err != nil && !isNotFound(err) {
				t.Logf("stale-sweep: net-undefine %s (continuing): %v", name, err)
			}
		}
	}

	// Scratch network names (one 6-hex discriminator, role suffixes). Both
	// carry the reserved prefix, so the pre-sweep recovers them from a
	// hard-killed run too.
	suffix := randHex6()
	natNet := virttest.DefaultPrefix + suffix + "-nat"
	privNet := virttest.DefaultPrefix + suffix + "-priv"

	// Register the network cleanup BEFORE anything exists — no-orphans on
	// ALL paths including t.Fatal (define-fail mid-way still unwinds).
	// LIFO vs virttest.Run's own sweep: the VM dies first, the nets last.
	t.Cleanup(func() {
		// best-effort: a fresh runner (no shared state), errors only
		// logged — mirrors the hyperv wiring's discipline.
		r := NewRunner()
		for _, name := range []string{privNet, natNet} {
			if _, err := r.Run(context.Background(), "net-destroy", name); err != nil && !isNotFound(err) && !isNetInactive(err) {
				t.Logf("cleanup: net-destroy %s: %v", name, err)
			}
			if _, err := r.Run(context.Background(), "net-undefine", name); err != nil && !isNotFound(err) {
				t.Logf("cleanup: net-undefine %s: %v", name, err)
			}
		}
	})

	// Scratch mgmt plane: NAT + DHCP in the production shape
	// (buildMgmtNetworkXML's fields — forward mode, ipv4 family, host .1
	// via the definition, DHCP .128–.254) under a scratch name + subnet.
	// Defined + started via the Service's own netDefine machinery, NOT
	// autostarted (transient). Deliberately NOT EnsureNetwork: that builds
	// the whole production stack (asb-mgmt + asb-egress + priv), which a
	// conformance run must not require of its host.
	natPrefix, err := cidrPrefixLen(contractScratchNATCIDR)
	if err != nil {
		t.Fatalf("scratch NAT CIDR %s: %v", contractScratchNATCIDR, err)
	}
	natXML, err := marshalNetwork(&libvirtxml.Network{
		Name:    natNet,
		Forward: &libvirtxml.NetworkForward{Mode: "nat"},
		IPs: []libvirtxml.NetworkIP{{
			Family:  "ipv4",
			Address: contractScratchNATHostIP,
			Prefix:  natPrefix,
			DHCP: &libvirtxml.NetworkDHCP{Ranges: []libvirtxml.NetworkDHCPRange{{
				Start: contractScratchNATDHCPLo,
				End:   contractScratchNATDHCPhi,
			}}},
		}},
	}, natNet)
	if err != nil {
		t.Fatalf("author scratch NAT network XML: %v", err)
	}
	if err := svc.netDefine(ctx, natNet, natXML); err != nil {
		t.Fatalf("define scratch NAT network %s: %v", natNet, err)
	}
	if _, err := svc.runner.Run(ctx, "net-start", natNet); err != nil && !isAlreadyActive(err) {
		t.Fatalf("start scratch NAT network %s: %v", natNet, err)
	}

	// Scratch private plane: the ISOLATED production author (no <forward>,
	// no <ip>, no DHCP). Also started — a defined-but-inactive network
	// would refuse the domain's start with "network not active".
	privXML, err := buildPrivNetworkXML(privNet)
	if err != nil {
		t.Fatalf("author scratch private network XML: %v", err)
	}
	if err := svc.netDefine(ctx, privNet, privXML); err != nil {
		t.Fatalf("define scratch private network %s: %v", privNet, err)
	}
	if _, err := svc.runner.Run(ctx, "net-start", privNet); err != nil && !isAlreadyActive(err) {
		t.Fatalf("start scratch private network %s: %v", privNet, err)
	}

	// Clone disk dir: suite-owned temp by default; ASB_CONTRACT_DISK_DIR
	// overrides (AppArmor — see the header). Parent dirs must exist per
	// the WorkDir contract; best-effort create, loud on refusal.
	diskDir := os.Getenv(contractDiskDirEnv)
	if diskDir == "" {
		diskDir = t.TempDir()
	} else if err := os.MkdirAll(diskDir, 0o755); err != nil {
		t.Fatalf("ASB_CONTRACT_DISK_DIR %s not creatable: %v — create it (or point it at the /var/lib/libvirt/asb dir pool, plan §9.2)", diskDir, err)
	}

	virttest.Run(t, svc, virttest.Config{
		SourceDisk: src,
		Prefix:     virttest.DefaultPrefix,
		Networks:   []string{natNet, privNet},
		WorkDir:    diskDir,
	})
}

// listNetworks returns the libvirt network names carrying the given
// PREFIX (`net-list --all --name`: names one per line, inactive included
// — the ListVMs shape; virsh has no server-side name filter). The
// provider contract has no list-networks verb, so the pre-sweep speaks
// virsh directly — the same in-package access the net-destroy legs need.
func listNetworks(ctx context.Context, s *Service, prefix string) ([]string, error) {
	out, err := s.runner.Run(ctx, "net-list", "--all", "--name")
	if err != nil {
		return nil, err
	}
	var names []string
	for _, line := range strings.Split(out, "\n") {
		if line = strings.TrimSpace(line); line != "" && strings.HasPrefix(line, prefix) {
			names = append(names, line)
		}
	}
	return names, nil
}

// isNetInactive is the benign net-destroy failure on an already-inactive
// network ("network is not active") — the network-plane mirror of
// isNotRunning (runner.go's wording is domain-scoped).
func isNetInactive(err error) bool {
	return strings.Contains(errText(err), "not active")
}

// randHex6 is the scratch discriminator (mirrors virttest's own — the
// package's randSuffix is unexported by design).
func randHex6() string {
	var b [3]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("libvirt test: crypto/rand unavailable: " + err.Error())
	}
	return hex.EncodeToString(b[:])
}
