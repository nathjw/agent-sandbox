// Package libvirt is the Linux (KVM) backend: virt.Provider over virsh +
// qemu-img shell-outs (plan §2 "Go integration" row — no cgo; the pure-Go
// libvirt.org/go/libvirtxml only authors XML strings). Every virsh call
// carries -c qemu:///system (§9.1: nwfilter and managed networks live only
// in the system daemon — Probe fails loudly without it, and the runner
// prepends the URI so no call site can forget it). NICs get DETERMINISTIC
// MACs (52:54:00:<hash(name, NIC role)> — create.go) assigned at define
// time (§4 GetNicMAC row): the stable name→MAC mapping is what lets
// SnapshotVMs resolve management IPs spawn-free — one `virsh list --all`
// plus the asb-mgmt dnsmasq lease file (§9.8 defensive parse, missing file
// tolerated) — instead of a query per VM.
//
// This file set is milestone M1 (§10): the lifecycle + CreateVM rows of the
// §4 map. The network/nwfilter and disk/sizing rows are loud
// errNotImplemented stubs until tasks T2/T3 land (no `var _ virt.Provider`
// assertion yet — it arrives with T2 when every method exists).
package libvirt

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"asb/internal/virt"
)

// Budgets (§constants + hyperv script parity): StartVM waits Running within
// 300 s; StopVM's graceful leg gets 110 s before the forced destroy.
const (
	defaultStartBudget = 300 * time.Second
	defaultStopGrace   = 110 * time.Second
	defaultPollEvery   = 500 * time.Millisecond
)

// mgmtNetworkName is the management NAT network with DHCP (plan §3 — the
// Default Switch analog; it is the IP-discovery channel).
const mgmtNetworkName = "asb-mgmt"

// kvmDevice is the accelerator check target (Probe). Var: tests point it at
// a readable temp file — a real /dev/kvm cannot exist on the Windows dev
// host and the daemon stubs cannot fake an open(2).
var kvmDevice = "/dev/kvm"

// leaseDir is where libvirt's dnsmasq writes per-network lease files (§4
// GetVMIP row). Var: tests repoint it at a temp dir.
var leaseDir = "/var/lib/libvirt/dnsmasq"

// virsh state vocabulary — domstate/list output, exact lowercase (mapVMState
// is case-sensitive on purpose, hyperv parity: the daemon emits fixed text).
const (
	stateRunning = "running"
	stateShutOff = "shut off"
	statePaused  = "paused"
	stateSaved   = "saved"
)

// Service is the libvirt implementation of the virt.Provider surface (the
// M1 rows; T2/T3 complete it). Methods shell out via the runner; nothing
// here requires elevation at this layer (the libvirt group membership is
// the access model, §6 elevation_linux.go comes with T3).
type Service struct {
	runner *Runner

	// Poll/budget knobs: production defaults are pinned by NewService;
	// tests shrink them in-package so the poll loops stay hermetic (the
	// hyperv backend hides its loops inside the scripts — there is no
	// script here, so the loops must be testable).
	startBudget  time.Duration
	stopGrace    time.Duration
	pollInterval time.Duration
}

// NewService wires the runner (virsh, §2 control-plane row).
func NewService(r *Runner) *Service {
	return &Service{
		runner:       r,
		startBudget:  defaultStartBudget,
		stopGrace:    defaultStopGrace,
		pollInterval: defaultPollEvery,
	}
}

// ID is the provider identifier (virt.Provider contract): the value
// substituted for {{ASB_PROVIDER}} before template include expansion (P4)
// and the §3.4 provider name. Static — no spawn.
func (s *Service) ID() string { return "libvirt" }

// GuestAgentPackage is the guest agent the finalize assertion requires
// (virt.Provider contract): plan §5 — the libvirt fragments install
// qemu-guest-agent; the existing SSH/SFTP channel is the real transport.
func (s *Service) GuestAgentPackage() string { return "qemu-guest-agent" }

// DNSDomain is the management-network DNS suffix (virt.Provider contract):
// plan §3/§4 — libvirt is IP-ONLY (no .mshome.net equivalent; dial by IP,
// which is the primary path anyway). "" is the CONTRACT for "no name
// fallback": callers must treat it as such, never append an empty suffix.
func (s *Service) DNSDomain() string { return "" }

// Probe is the availability probe (§4 Probe row / §vm-factory: a failed
// probe → exit 4 at the CLI layer). THREE checks, each failing loudly with
// an actionable message naming qemu:///system + the failed check:
//
//  1. the system daemon answers (`virsh uri` through the pinned URI) —
//     a session URI is also rejected (§9.1: guard against the
//     auto-spawning session daemon confusing diagnostics);
//  2. /dev/kvm is accessible read/write (QEMU opens it O_RDWR — a
//     readable-only device would pass a read-only check and fail later,
//     mid-create);
//  3. virtnwfilterd is responsive (`virsh nwfilter-list`) — plan §9.3: on
//     Ubuntu 24.04 the modular daemons are socket-activated, so a missing
//     virtnwfilterd must fail HERE, not mid-create.
func (s *Service) Probe(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	out, err := s.runner.Run(ctx, "uri")
	if err != nil {
		return fmt.Errorf("libvirt unavailable: virsh -c %s uri failed: %s — is libvirtd/virtqemud running and are you in the libvirt group? (%s is required: session mode has no nwfilter or managed networks, plan §9.1)",
			uriSystem, err, uriSystem)
	}
	if uri := strings.TrimSpace(out); strings.Contains(uri, "session") {
		return fmt.Errorf("libvirt connected to a session URI (%s) — %s is required (plan §9.1): join the libvirt group or start the system daemon",
			uri, uriSystem)
	}

	f, err := os.OpenFile(kvmDevice, os.O_RDWR, 0)
	if err != nil {
		return fmt.Errorf("/dev/kvm is not accessible: %v — is qemu-kvm installed and KVM enabled (nested virt on VM hosts)?",
			err)
	}
	_ = f.Close()

	if _, err := s.runner.Run(ctx, "nwfilter-list"); err != nil {
		return fmt.Errorf("libvirt nwfilter unavailable: virsh nwfilter-list failed: %s — is virtnwfilterd running? (modular daemons on Ubuntu 24.04, plan §9.3: this must fail at probe, not mid-create; connection %s)",
			err, uriSystem)
	}
	return nil
}

// mapVMState maps the virsh state vocabulary → display states; anything
// else is Unknown (never a panic). "shut off" is the two-word spelling
// virsh emits for inactive domains (both domstate and list --all).
func mapVMState(raw string) virt.VMState {
	switch strings.TrimSpace(raw) {
	case stateRunning:
		return virt.StateRunning
	case stateShutOff:
		return virt.StateStopped
	case statePaused:
		return virt.StatePaused
	case stateSaved:
		return virt.StateSaved
	default:
		return virt.StateUnknown
	}
}

// VMExists reports VM presence via domstate (one name-scoped spawn, plan
// §9.10: never a broad unfiltered query). A vanished VM is `false, nil` —
// absence is an ANSWER here, not an error.
func (s *Service) VMExists(ctx context.Context, name string) (bool, error) {
	if _, err := s.runner.Run(ctx, "domstate", name); err != nil {
		if isNotFound(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// GetVMState returns the live VM state via `virsh domstate`. A missing VM
// ERRORS (contract: absent ≠ unknown — callers distinguish them); an
// unmappable-but-present state maps to StateUnknown.
func (s *Service) GetVMState(ctx context.Context, name string) (virt.VMState, error) {
	out, err := s.runner.Run(ctx, "domstate", name)
	if err != nil {
		if isNotFound(err) {
			return "", fmt.Errorf("VM %q not found (virsh domstate): %s", name, err)
		}
		return "", err
	}
	return mapVMState(out), nil
}

// ListVMs returns the VM names matching a name PREFIX (§15 sweeps/orphans;
// "" = all names). One spawn: `virsh list --all --name` (name-per-line,
// inactive domains included), blank lines skipped, filtering in Go —
// virsh has no server-side name filter for list.
func (s *Service) ListVMs(ctx context.Context, prefix string) ([]string, error) {
	out, err := s.runner.Run(ctx, "list", "--all", "--name")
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

// SnapshotVMs returns state + management IP for the named VMs in ONE batch
// (contract: never spawn per name; libvirt has no spawn cost anyway, but
// the batch is ALSO the correctness mechanism: one `virsh list --all` gives
// every state, and the name→MAC→lease lookup resolves IPs — see
// deterministicMAC). A missing VM reports Found=false, never an error; an
// IP that no lease line matches is left "".
func (s *Service) SnapshotVMs(ctx context.Context, names []string) (map[string]virt.VMInfo, error) {
	out, err := s.runner.Run(ctx, "list", "--all")
	if err != nil {
		return nil, err
	}
	states := parseListAll(out)
	leases := loadLeases(mgmtNetworkName)

	res := make(map[string]virt.VMInfo, len(names))
	for _, n := range names {
		info := virt.VMInfo{Name: n}
		if st, ok := states[n]; ok {
			info.Found = true
			info.State = st
		}
		if info.Found {
			if ip, ok := leases[deterministicMAC(n, 0)]; ok {
				// NIC role 0 is the management NIC (virt.VMSpec.NICs doc);
				// the deterministic MAC is already lowercase.
				info.IP = ip
			}
		}
		res[n] = info
	}
	return res, nil
}

// parseListAll parses `virsh list --all` (Id/Name/State table): the header
// and dashed separator rows are skipped, the state may be two words
// ("shut off"), malformed lines are dropped (§9.8 discipline). The Id
// column is "-" for inactive domains — ignored, only name+state matter.
func parseListAll(out string) map[string]virt.VMState {
	res := map[string]virt.VMState{}
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		// The dashed separator row is a single field (handled by len<3);
		// an inactive domain's Id is ALSO "-" — do NOT dash-trim fields[0],
		// that would drop every shut-off row.
		if len(fields) < 3 || fields[0] == "Id" {
			continue
		}
		res[fields[1]] = mapVMState(strings.Join(fields[2:], " "))
	}
	return res
}

// leasePath is the dnsmasq lease file libvirt maintains for a NAT network
// with DHCP (§4 GetVMIP row): /var/lib/libvirt/dnsmasq/<net>.leases.
func leasePath(network string) string {
	return filepath.Join(leaseDir, network+".leases")
}

// loadLeases reads the mgmt network's lease file. A missing/unreadable file
// yields an empty map, never an error (§9.8: tolerate; IP resolution is
// best-effort on the hot path — an empty result is a display concern).
func loadLeases(network string) map[string]string {
	data, err := os.ReadFile(leasePath(network))
	if err != nil {
		return map[string]string{}
	}
	return parseLeases(data)
}

// parseLeases extracts mac→ip from dnsmasq leasefile lines
// "<expiry> <mac> <ip> <hostname> <clientid>". Defensive (§9.8): lines with
// fewer than 3 fields, non-colon MACs, or non-IPv4 addresses are skipped;
// the MAC is lowercased (lease files are lowercase, but do not trust it).
func parseLeases(data []byte) map[string]string {
	res := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		mac := strings.ToLower(fields[1])
		ip := net.ParseIP(fields[2])
		if !strings.Contains(mac, ":") || ip == nil || ip.To4() == nil {
			continue
		}
		res[mac] = fields[2]
	}
	return res
}

// StartVM starts + bounded-waits Running (300 s, §constants). A start
// failure on a MISSING domain fails fast (no budget burn); any other start
// failure (already active, transient) falls through to the wait, which
// either observes running or reports the last observed state — the hyperv
// script has the same shape (Start-VM then a bounded poll).
func (s *Service) StartVM(ctx context.Context, name string) error {
	if _, err := s.runner.Run(ctx, "start", name); err != nil && isNotFound(err) {
		return fmt.Errorf("VM %q not found (virsh start): %s", name, err)
	}
	return s.waitVMRunning(ctx, name, s.startBudget)
}

// waitVMRunning polls domstate until "running" or the budget lapses.
// Transient domstate failures (daemon churn mid-poll) count as
// not-yet-running and keep polling; the final error carries the last
// observation either way.
func (s *Service) waitVMRunning(ctx context.Context, name string, budget time.Duration) error {
	deadline := time.Now().Add(budget)
	last := "no observation"
	for {
		out, err := s.runner.Run(ctx, "domstate", name)
		if err == nil {
			last = strings.TrimSpace(out)
			if last == stateRunning {
				return nil
			}
		} else {
			last = err.Error()
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("VM %s did not reach running within %s (last observation: %s)", name, budget, last)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(s.pollInterval):
		}
	}
}

// StopVM stops gracefully then force (§vm-factory, 110 s grace — the
// hyperv script's value): `virsh shutdown` (ACPI/agent) → poll domstate
// within the grace → `virsh destroy`. An already-shut-off VM is a no-op; a
// failed shutdown is NOT fatal (the grace + destroy legs still run — the
// hyperv script also SilentlyContinues its Stop-VM).
func (s *Service) StopVM(ctx context.Context, name string) error {
	out, err := s.runner.Run(ctx, "domstate", name)
	if err != nil {
		return err // missing VM errors (absent ≠ unknown, GetVMState contract)
	}
	if strings.TrimSpace(out) == stateShutOff {
		return nil
	}
	_, _ = s.runner.Run(ctx, "shutdown", name) // best-effort graceful leg
	if s.waitShutOff(ctx, name, s.stopGrace) {
		return nil
	}
	if _, err := s.runner.Run(ctx, "destroy", name); err != nil {
		return fmt.Errorf("destroy %s after %s grace: %w", name, s.stopGrace, err)
	}
	return nil
}

// waitShutOff polls domstate until "shut off" or the budget lapses.
func (s *Service) waitShutOff(ctx context.Context, name string, budget time.Duration) bool {
	deadline := time.Now().Add(budget)
	for {
		out, err := s.runner.Run(ctx, "domstate", name)
		if err == nil && strings.TrimSpace(out) == stateShutOff {
			return true
		}
		if !time.Now().Before(deadline) {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(s.pollInterval):
		}
	}
}

// DestroyVM force-stops and removes a VM (template-failure cleanup, sweep
// removals, §15 orphan cleanup): destroy + undefine --nvram (§4 DestroyVM
// row). Best-effort semantics live at the caller: an ALREADY-inactive or
// vanished VM is a clean no-op (hyperv's SilentlyContinue-everywhere shape)
// while a real failure (permissions, storage) is returned for the caller to
// decide on.
func (s *Service) DestroyVM(ctx context.Context, name string) error {
	if _, err := s.runner.Run(ctx, "destroy", name); err != nil && !isNotRunning(err) && !isNotFound(err) {
		return err
	}
	if _, err := s.runner.Run(ctx, "undefine", "--nvram", name); err != nil && !isNotFound(err) {
		return err
	}
	return nil
}

// TeardownSandbox tears down the sandbox pair + the per-sandbox private
// network (§15, §4 TeardownSandbox row). Per VM this is teardown-sandbox.ps1's
// Remove-VmStrict ported: an absent VM is a no-op; a running one gets a
// graceful shutdown within graceSeconds, then a forced destroy, then
// undefine --nvram. Only privateNetwork is net-destroyed + net-undefined —
// the shared networks stay (§15: never touch asb-mgmt/asb-egress here).
func (s *Service) TeardownSandbox(ctx context.Context, sandboxVM, gatewayVM, privateNetwork string, graceSeconds int) error {
	for _, vm := range []string{sandboxVM, gatewayVM} {
		if err := s.removeWithGrace(ctx, vm, time.Duration(graceSeconds)*time.Second); err != nil {
			return err
		}
	}
	if _, err := s.runner.Run(ctx, "net-destroy", privateNetwork); err != nil && !isNotFound(err) {
		return err
	}
	if _, err := s.runner.Run(ctx, "net-undefine", privateNetwork); err != nil && !isNotFound(err) {
		return err
	}
	return nil
}

// removeWithGrace is Remove-VmStrict (teardown-sandbox.ps1): absent =
// no-op; graceful shutdown within grace, forced destroy if the grace
// lapses, then undefine --nvram.
func (s *Service) removeWithGrace(ctx context.Context, name string, grace time.Duration) error {
	out, err := s.runner.Run(ctx, "domstate", name)
	if err != nil {
		if isNotFound(err) {
			return nil
		}
		return err
	}
	if strings.TrimSpace(out) != stateShutOff {
		_, _ = s.runner.Run(ctx, "shutdown", name) // best-effort graceful leg
		if !s.waitShutOff(ctx, name, grace) {
			if _, err := s.runner.Run(ctx, "destroy", name); err != nil && !isNotRunning(err) && !isNotFound(err) {
				return err
			}
		}
	}
	if _, err := s.runner.Run(ctx, "undefine", "--nvram", name); err != nil && !isNotFound(err) {
		return err
	}
	return nil
}

// ---- T2/T3 rows (§4 map): loud stubs until they land ----

// errNotImplemented marks the §4 rows owned by tasks T2 (disks + sizing)
// and T3 (networks + nwfilter + IP/MAC resolution). Wrapped with the method
// name so a caller hitting one fails loudly and unambiguously — never a
// silent wrong answer.
var errNotImplemented = errors.New("not implemented on the libvirt backend yet (task T2/T3)")

func notImplemented(method string) error {
	return fmt.Errorf("libvirt %s: %w", method, errNotImplemented)
}

// EnsureNetwork: T3 — net-define/start asb-mgmt + asb-egress + the private net.
func (s *Service) EnsureNetwork(ctx context.Context, plan virt.NetworkPlan) error {
	return notImplemented("EnsureNetwork")
}

// ReconcileHostNetwork: T3 — re-assert net definitions (mostly a no-op, §4).
func (s *Service) ReconcileHostNetwork(ctx context.Context, plan virt.NetworkPlan) error {
	return notImplemented("ReconcileHostNetwork")
}

// ApplyEgressPolicy: T3 — nwfilter-define per NIC role (§3).
func (s *Service) ApplyEgressPolicy(ctx context.Context, spec virt.EgressSpec) error {
	return notImplemented("ApplyEgressPolicy")
}

// GetVMIP: T3 — lease file / domifaddr for the asb-mgmt NIC (§4).
func (s *Service) GetVMIP(ctx context.Context, name string) (string, error) {
	return "", notImplemented("GetVMIP")
}

// GetNicMAC: T3 — the deterministic MAC by role (§4; create.go already owns
// the derivation, this surface needs the network→role mapping).
func (s *Service) GetNicMAC(ctx context.Context, vm, network string) (string, error) {
	return "", notImplemented("GetNicMAC")
}

// PrepareBaseDisk: T2 — copy/normalize the verified noble qcow2 (§5: no
// conversion needed on this backend).
func (s *Service) PrepareBaseDisk(ctx context.Context, src, dst string) error {
	return notImplemented("PrepareBaseDisk")
}

// EnsureWorkspaceDisk: T2 — qemu-img create + attach-disk --config.
func (s *Service) EnsureWorkspaceDisk(ctx context.Context, vm, path string, sizeBytes int64) error {
	return notImplemented("EnsureWorkspaceDisk")
}

// DiskInfo: T2 — qemu-img info --output=json per path (§4 DiskInfo row).
func (s *Service) DiskInfo(ctx context.Context, paths ...string) (map[string]virt.DiskInfo, error) {
	return nil, notImplemented("DiskInfo")
}

// ResizeDisk: T2 — qemu-img resize, grow-only (§4: qemu-img refuses shrink
// natively; the guard is nearly free).
func (s *Service) ResizeDisk(ctx context.Context, path string, sizeBytes int64) error {
	return notImplemented("ResizeDisk")
}

// DeleteCloneDisk: T2 — qemu-img info parent guard under templateDir (§4).
func (s *Service) DeleteCloneDisk(ctx context.Context, clonePath, templateDir string) error {
	return notImplemented("DeleteCloneDisk")
}
