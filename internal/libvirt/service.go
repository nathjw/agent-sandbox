// Package libvirt is the Linux (KVM) backend: virt.Provider over virsh +
// qemu-img shell-outs ("Go integration" — no cgo; the pure-Go
// libvirt.org/go/libvirtxml only authors XML strings). Every virsh call
// carries -c qemu:///system (nwfilter and managed networks live only
// in the system daemon — Probe fails loudly without it, and the runner
// prepends the URI so no call site can forget it). NICs get DETERMINISTIC
// MACs (52:54:00:<hash(name, NIC role)> — create.go) assigned at define
// time: the stable name→MAC mapping is what lets
// SnapshotVMs resolve management IPs spawn-free — one `virsh list --all`
// plus the asb-mgmt dnsmasq lease file (defensive parse, missing file
// tolerated) — instead of a query per VM.
//
// This file set covers the whole provider map: lifecycle + CreateVM
// (service.go/create.go), disk + sizing (disks.go), the
// network/IP/MAC rows (network.go), and the egress enforcement
// (egress.go) - nwfilter IS the egress mechanism there: the role
// filters are defined through virtnwfilterd and instantiated in the host
// kernel at VM start, with libvirt owning its own chains (no global
// iptables mutation). Every method exists, so the virt.Provider
// assertion holds (service-level: the Service is the compile-time proof the
// map is fully covered).
package libvirt

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"asb/internal/qcow2"
	"asb/internal/virt"
	"libvirt.org/go/libvirtxml"
)

// Budgets (hyperv script parity): StartVM waits Running within
// 300 s; StopVM's graceful leg gets 110 s before the forced destroy.
const (
	defaultStartBudget = 300 * time.Second
	defaultStopGrace   = 110 * time.Second
	defaultPollEvery   = 500 * time.Millisecond
)

// mgmtNetworkName is the management NAT network with DHCP (the
// Default Switch analog; it is the IP-discovery channel). It reaches the
// clone wiring through virt.Provider.MgmtNetworkName() (the interface
// carries the fact, app holds no per-provider vocabulary).
const mgmtNetworkName = "asb-mgmt"

// PoolRoot is the libvirt DIR-POOL ROOT hosting asb's disk artefacts on
// Linux (the storage root). The pool simply carries asb's existing
// substructure — base/ (the verified cloud image), sandboxes/.templates/
// (template disks + seed ISOs), sandboxes/<id>/ (clone disks) and
// workspaces/ (workspace disks) — i.e. the SAME layout the Hyper-V backend
// keeps under the state root, redirected here to dodge the classic
// virt-aa-helper AppArmor "Cannot access storage file" failure for home-dir
// paths. ~/.asb remains the state/secrets/CA root; build-info and
// every state record stay there — only DISK bytes live in the pool.
//
// DISK CONTENT NOTE: disks keep their .vhdx NAMES on this backend
// while their content is qcow2 — content-driven tools (qemu-img, virsh)
// read the image header,
// not the extension, and keeping the names leaves SweepTemplates /
// referencedTemplateVhdxs / the build-info vocabulary byte-identical across
// backends.
const PoolRoot = "/var/lib/libvirt/asb"

// kvmDevice is the accelerator check target (Probe). Var: tests point it at
// a readable temp file — a real /dev/kvm cannot exist on the Windows dev
// host and the daemon stubs cannot fake an open(2).
var kvmDevice = "/dev/kvm"

// leaseDir is where libvirt's dnsmasq records DHCP leases. TWO on-disk
// formats exist, keyed differently:
//
//   - MODERN libvirt (the leasehelper model — every release since ~1.3,
//     incl. Ubuntu 22.04's 8.0 and 24.04's 10.0): dnsmasq runs with
//     --leasefile-ro --dhcp-script=libvirt_leaseshelper and the helper
//     writes a JSON ARRAY of lease objects to
//     /var/lib/libvirt/dnsmasq/<bridge>.status — keyed by the network's
//     BRIDGE name, not the network name (leaseshelper.c:
//     LOCALSTATEDIR "/lib/libvirt/dnsmasq/%s.status", %s = VIR_BRIDGE_NAME;
//     verified against libvirt v10.0.0 source AND on a live 24.04 host:
//     no <net>.leases file is ever created). See statusPath/parseStatusLeases.
//   - LEGACY: the classic dnsmasq text leasefile <net>.leases (see
//     leasePath/parseLeases) — kept as the fallback reader.
//
// Var: tests repoint it at a temp dir.
var leaseDir = "/var/lib/libvirt/dnsmasq"

// virsh state vocabulary — domstate/list output, exact lowercase (mapVMState
// is case-sensitive on purpose, hyperv parity: the daemon emits fixed text).
const (
	stateRunning = "running"
	stateShutOff = "shut off"
	statePaused  = "paused"
	stateSaved   = "saved"
)

// Service is the libvirt implementation of the virt.Provider surface.
// Methods shell out via the runner; nothing
// here requires elevation at this layer (libvirt group membership is
// the access model).
type Service struct {
	qcow2.Store
	runner *Runner

	// Poll/budget knobs: production defaults are pinned by NewService;
	// tests shrink them in-package so the poll loops stay hermetic (the
	// hyperv backend hides its loops inside the scripts — there is no
	// script here, so the loops must be testable).
	startBudget  time.Duration
	stopGrace    time.Duration
	pollInterval time.Duration
}

// NewService wires the runner (virsh).
func NewService(r *Runner) *Service {
	s := &Service{
		runner:       r,
		startBudget:  defaultStartBudget,
		stopGrace:    defaultStopGrace,
		pollInterval: defaultPollEvery,
	}
	s.Store.Run = s.qemuImg
	return s
}

// ID is the provider identifier (virt.Provider contract): the value
// substituted for {{ASB_PROVIDER}} before template include expansion and
// the provider name recorded in state. Static — no spawn.
func (s *Service) ID() string { return "libvirt" }

// GuestAgentPackage is the guest agent the finalize assertion requires
// (virt.Provider contract): the libvirt cloud-init fragments install
// qemu-guest-agent; the existing SSH/SFTP channel is the real transport.
func (s *Service) GuestAgentPackage() string { return "qemu-guest-agent" }

// DNSDomain is the management-network DNS suffix (virt.Provider contract):
// libvirt is IP-ONLY (no .mshome.net equivalent; dial by IP,
// which is the primary path anyway). "" is the CONTRACT for "no name
// fallback": callers must treat it as such, never append an empty suffix.
func (s *Service) DNSDomain() string { return "" }

// MgmtNetworkName is the clone's NIC[0] attach target (virt.Provider
// contract): the asb-mgmt NAT network (the Default Switch analog).
func (s *Service) MgmtNetworkName() string { return mgmtNetworkName }

// PrivateNetworkName renders the per-sandbox private-network name
// (virt.Provider contract): libvirt isolated networks are asb-priv-<id> -
// the same privNetworkPrefix roleForNetwork buckets as the priv NIC
// role. One constant, two uses: the prefix cannot drift from the bucketing.
func (s *Service) PrivateNetworkName(id string) string { return privNetworkPrefix + id }

// NestedVirtSupported reports whether this host can expose hardware
// virtualization to a guest (virt.Provider contract).
//
// The libvirt backend does not toggle anything to enable it: the domain XML
// already requests <cpu mode='host-passthrough'/>, so the guest sees VMX/SVM
// exactly when the host CPU exposes it, and the guest's own kvm module loads
// when the host's /dev/kvm exists. "Supported" therefore reduces to the same
// two facts Probe already checks — the host has KVM and a vendor virt flag.
// Probing it here (rather than assuming) keeps the failure message specific:
// a create with --nested on a host without nested virt says so up front
// instead of failing at the guest's first `modprobe kvm_intel`.
func (s *Service) NestedVirtSupported(ctx context.Context) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	// Probe first: a host without KVM cannot host nested guests at all, and
	// Probe's message is the actionable one (libvirt group, /dev/kvm, ...).
	if err := s.Probe(ctx); err != nil {
		return false, err
	}
	// Read the host CPU flags. Either vendor flag means the CPU itself can
	// virtualize; the guest inherits it via host-passthrough.
	raw, err := os.ReadFile("/proc/cpuinfo")
	if err != nil {
		return false, fmt.Errorf("read /proc/cpuinfo: %w", err)
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if !strings.HasPrefix(line, "flags") {
			continue
		}
		for _, f := range strings.Fields(line) {
			if f == "vmx" || f == "svm" {
				return true, nil
			}
		}
	}
	return false, nil
}

// Probe is the availability probe (a failed
// probe → exit 4 at the CLI layer). THREE checks, each failing loudly with
// an actionable message naming qemu:///system + the failed check:
//
//  1. the system daemon answers (`virsh uri` through the pinned URI) —
//     a session URI is also rejected (guard against the
//     auto-spawning session daemon confusing diagnostics);
//  2. /dev/kvm is accessible read/write (QEMU opens it O_RDWR — a
//     readable-only device would pass a read-only check and fail later,
//     mid-create);
//  3. virtnwfilterd is responsive (`virsh nwfilter-list`) — on
//     Ubuntu 24.04 the modular daemons are socket-activated, so a missing
//     virtnwfilterd must fail HERE, not mid-create.
func (s *Service) Probe(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	out, err := s.runner.Run(ctx, "uri")
	if err != nil {
		return fmt.Errorf("libvirt unavailable: virsh -c %s uri failed: %s — is libvirtd/virtqemud running and are you in the libvirt group? (%s is required: session mode has no nwfilter or managed networks)",
			uriSystem, err, uriSystem)
	}
	if uri := strings.TrimSpace(out); strings.Contains(uri, "session") {
		return fmt.Errorf("libvirt connected to a session URI (%s) — %s is required (session mode has no nwfilter or managed networks): join the libvirt group or start the system daemon",
			uri, uriSystem)
	}

	f, err := os.OpenFile(kvmDevice, os.O_RDWR, 0)
	if err != nil {
		return fmt.Errorf("/dev/kvm is not accessible: %v — is qemu-kvm installed and KVM enabled (nested virt on VM hosts)?",
			err)
	}
	_ = f.Close()

	if _, err := s.runner.Run(ctx, "nwfilter-list"); err != nil {
		return fmt.Errorf("libvirt nwfilter unavailable: virsh nwfilter-list failed: %s — is virtnwfilterd running? (modular daemons on Ubuntu 24.04 are socket-activated: this must fail at probe, not mid-create; connection %s)",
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

// VMExists reports VM presence via domstate (one name-scoped spawn:
// never a broad unfiltered query). A vanished VM is `false, nil` —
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

// ListVMs returns the VM names matching a name PREFIX (sweep/orphan scans;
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
// every state, and ONE net-dumpxml fetches the mgmt network's lease records
// for the name→MAC→lease lookup — see deterministicMAC and leasesForNetwork).
// A missing VM reports Found=false, never an error; an IP that no lease
// record matches is left "".
func (s *Service) SnapshotVMs(ctx context.Context, names []string) (map[string]virt.VMInfo, error) {
	out, err := s.runner.Run(ctx, "list", "--all")
	if err != nil {
		return nil, err
	}
	states := parseListAll(out)
	leases := s.leasesForNetwork(ctx, mgmtNetworkName)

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
// ("shut off"), malformed lines are dropped (defensive parse). The Id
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

// leasePath is the LEGACY dnsmasq lease file for a NAT network with DHCP:
// /var/lib/libvirt/dnsmasq/<net>.leases. Modern libvirt never creates it
// (the leasehelper writes the bridge-keyed .status JSON — see leaseDir);
// this remains the fallback reader for older hosts.
func leasePath(network string) string {
	return filepath.Join(leaseDir, network+".leases")
}

// statusPath is the MODERN bridge-keyed JSON lease file libvirt_leaseshelper
// maintains for a NAT network with DHCP: the helper is
// invoked by dnsmasq with VIR_BRIDGE_NAME=<bridge> and appends the lease to
// /var/lib/libvirt/dnsmasq/<bridge>.status (leaseshelper.c). The bridge, not
// the network name, is the key — bridges are libvirt-allocated (virbrN) and
// the mapping must be resolved per network (networkBridgeName).
func statusPath(bridge string) string {
	return filepath.Join(leaseDir, bridge+".status")
}

// leasesForNetwork resolves a network's DHCP leases to mac→ip (the
// SnapshotVMs/GetVMIP hot path). Modern libvirt keeps them
// in the bridge-keyed <bridge>.status JSON (statusPath), which costs ONE
// net-dumpxml spawn per CALL — per NETWORK, never per VM (batching).
// Every resolution failure (unknown network, no bridge in the
// definition, missing/unreadable status file) falls back to the LEGACY
// <net>.leases reader, which itself tolerates a missing file — IP
// resolution is best-effort and never an error.
func (s *Service) leasesForNetwork(ctx context.Context, network string) map[string]string {
	if bridge, ok := s.networkBridgeName(ctx, network); ok {
		if data, err := os.ReadFile(statusPath(bridge)); err == nil {
			return parseStatusLeases(data)
		}
	}
	return loadLeases(network)
}

// networkBridgeName returns the bridge device of a defined+active network
// (net-dumpxml → <bridge name=…/>). ok=false when the network is unknown,
// its dump is unparseable, or the definition carries no bridge (an inactive
// network has none) — the caller falls back to the legacy lease file. A
// wedged daemon must NOT surface here: the caller's fallback is the
// domifaddr leg (GetVMIP), which fails loudly on its own.
func (s *Service) networkBridgeName(ctx context.Context, network string) (string, bool) {
	out, err := s.runner.Run(ctx, "net-dumpxml", network)
	if err != nil {
		return "", false
	}
	var n libvirtxml.Network
	if err := n.Unmarshal(out); err != nil || n.Bridge == nil || n.Bridge.Name == "" {
		return "", false
	}
	return n.Bridge.Name, true
}

// loadLeases reads the LEGACY per-network dnsmasq lease file. A
// missing/unreadable file yields an empty map, never an error (tolerated:
// IP resolution is best-effort on the hot path — an empty result
// is a display concern).
func loadLeases(network string) map[string]string {
	data, err := os.ReadFile(leasePath(network))
	if err != nil {
		return map[string]string{}
	}
	return parseLeases(data)
}

// parseLeases extracts mac→ip from dnsmasq leasefile lines
// "<expiry> <mac> <ip> <hostname> <clientid>". Defensive: lines with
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

// leaseStatusEntry is ONE object of the bridge-keyed <bridge>.status JSON
// array (leaseshelper.c → virLeaseNew). Only the fields the mac→ip mapping
// needs are declared; expiry-time is read to drop stale entries (bridges
// are recycled — virbrN is reassigned to new networks — and expired leases
// from a previous incarnation of the same bridge must not resolve); the
// remaining keys (hostname, client-id, iaid, server-duid) are ignored.
type leaseStatusEntry struct {
	ExpiryTime int64  `json:"expiry-time"`
	IPAddress  string `json:"ip-address"`
	MACAddress string `json:"mac-address"`
}

// parseStatusLeases extracts mac→ip from the libvirt_leaseshelper JSON
// format: an ARRAY of objects {"ip-address":…, "mac-address":…,
// "expiry-time":…, …} (virLeaseNew's exact keys, libvirt v10.0.0).
// Defensive: a malformed/empty document yields an empty map, never
// an error; entries without a colon-carrying MAC or an IPv4 ip-address are
// skipped (IPv6 leases ride the same file — they have no usable To4());
// expired entries are skipped (expiry-time > 0 only — a missing expiry is
// unknown, not expired); MACs are lowercased.
func parseStatusLeases(data []byte) map[string]string {
	res := map[string]string{}
	var arr []leaseStatusEntry
	if err := json.Unmarshal(data, &arr); err != nil {
		return res
	}
	now := time.Now().Unix()
	for _, e := range arr {
		mac := strings.ToLower(e.MACAddress)
		ip := net.ParseIP(e.IPAddress)
		if !strings.Contains(mac, ":") || ip == nil || ip.To4() == nil {
			continue
		}
		if e.ExpiryTime > 0 && e.ExpiryTime < now {
			continue
		}
		res[mac] = e.IPAddress
	}
	return res
}

// StartVM starts + bounded-waits Running (300 s). The LAUNCH failure is
// surfaced immediately: only "already running" (a concurrent start won the
// race) falls through to the wait. Everything else — a missing domain, a
// missing binary, a definition virsh refuses — returns the virsh error
// instead of hiding it behind the budget and a "did not reach running"
// timeout. The wait still covers a launch that succeeded but whose guest
// never reaches running.
func (s *Service) StartVM(ctx context.Context, name string) error {
	if _, err := s.runner.Run(ctx, "start", name); err != nil && !isAlreadyRunning(err) {
		if isNotFound(err) {
			return fmt.Errorf("VM %q not found (virsh start): %s", name, err)
		}
		return fmt.Errorf("start %s: %w", name, err)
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

// StopVM stops gracefully then force (110 s grace — the
// hyperv script's value): `virsh shutdown` (ACPI/agent) → poll domstate
// within the grace → `virsh destroy`. An already-shut-off VM is a no-op; a
// failed shutdown is NOT fatal (the grace + destroy legs still run — the
// hyperv script also SilentlyContinues its Stop-VM).
func (s *Service) StopVM(ctx context.Context, name string) error {
	out, err := s.runner.Run(ctx, "domstate", name)
	if err != nil {
		if isNotFound(err) {
			// vanished VM: silent no-op - the Hyper-V backend's shape
			// (Get-VM -ErrorAction SilentlyContinue guards every leg), and
			// the stop --all sweep relies on it (a state record may outlive
			// its deleted VMs; the provider-neutral contract keeps the stop
			// best-effort). Mirrors DestroyVM's vanished-is-no-op contract.
			return nil
		}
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
// removals, orphan cleanup): destroy + undefine --nvram. Best-effort
// semantics live at the caller: an ALREADY-inactive or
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
// network. Per VM this is teardown-sandbox.ps1's
// Remove-VmStrict ported: an absent VM is a no-op; a running one gets a
// graceful shutdown within graceSeconds, then a forced destroy, then
// undefine --nvram. Only privateNetwork is net-destroyed + net-undefined —
// the shared networks stay (never touch asb-mgmt/asb-egress here).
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

// virt.Provider completeness: every provider-map row has a libvirt
// implementation (lifecycle/create in service.go+create.go, disks/sizing in
// disks.go, networks/IP/MAC in network.go, egress in egress.go).
// Compile-time proof - a missing or mis-named method breaks the build, not
// a caller.
var _ virt.Provider = (*Service)(nil)
