// Package hyperv: the Hyper-V backend — virt.Provider over the pwsh runner
// (vm-factory lifecycle + host network scripts). Every
// script invocation is one contract: artifacts.Script + Run with constant
// budgets. This package is the ONLY place outside internal/artifacts that
// touches Hyper-V PowerShell.
package hyperv

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"asb/internal/artifacts"
	"asb/internal/virt"
)

// Service is the Hyper-V implementation of virt.Provider. All methods
// require elevation at the CLI layer; this layer trusts the caller.
type Service struct {
	runner *Runner

	// Status (optional) receives progress lines from long host operations
	// (base-disk conversion: throttled qemu-img percent frames, the sparse
	// flag). Nil = silent. Wired by app (env.Console.Info) so the lines
	// land in the same sink as the builder's own progress lines.
	Status func(string)
}

// NewService wires the runner (pwsh).
func NewService(r *Runner) *Service { return &Service{runner: r} }

// The service implements the provider contract (compile-time assertion).
var _ virt.Provider = (*Service)(nil)

// natNetworkName is the provider-owned NAT network name: the backend owns it
// instead of threading it through NetworkPlan (create pipeline + the natfix
// verb).
const natNetworkName = "asb-egress-nat"

// DNSDomain is the management-network DNS suffix (virt.Provider contract):
// VM names resolve as "<name>.mshome.net" through the Default Switch's host
// DNS proxy. The single source of truth — no other package hardcodes the
// suffix. Leading dot: callers compose name + suffix.
func (s *Service) DNSDomain() string { return ".mshome.net" }

// ID is the provider identifier (virt.Provider contract): the value
// substituted for {{ASB_PROVIDER}} before template include expansion and
// the provider name recorded in state. Static — no spawn.
func (s *Service) ID() string { return "hyperv" }

// GuestAgentPackage is the guest agent the finalize assertion requires
// (virt.Provider contract): the Hyper-V KVP daemon - the generic noble image
// ships the hv_kvp driver but no userspace daemon, so without it the CLI
// cannot discover guest IPs host-side.
func (s *Service) GuestAgentPackage() string { return "hv-kvp-daemon" }

// MgmtNetworkName is the clone's NIC[0] attach target (virt.Provider
// contract): the host's Default Switch - the pre-existing host-reachable
// plane. The single source of truth - no other package hardcodes it.
func (s *Service) MgmtNetworkName() string { return "Default Switch" }

// PrivateNetworkName renders the per-sandbox private-network name
// (virt.Provider contract): the Internal vSwitch per sandbox is
// asb-net-<id>. The single source of truth for the prefix.
func (s *Service) PrivateNetworkName(id string) string { return "asb-net-" + id }

// NestedVirtSupported reports whether this host can expose hardware
// virtualization to a guest (virt.Provider contract).
//
// It asks Windows itself rather than matching OS version strings: the
// ExposeVirtualizationExtensions parameter appears on Set-VMProcessor only on
// hosts that support nested virt (Windows 10/Server 2016+ on VT-x+EPT
// hardware), so its presence is the capability test. Host CPU exposure
// (vmx/svm) is implied — Hyper-V cannot run at all without it.
func (s *Service) NestedVirtSupported(ctx context.Context) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	script := "if ((Get-Command Set-VMProcessor -ErrorAction SilentlyContinue) -and " +
		"((Get-Command Set-VMProcessor).Parameters.Keys -contains 'ExposeVirtualizationExtensions')) { 'yes' } else { 'no' }"
	out, err := s.runner.Run(ctx, script)
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(out) == "yes", nil
}

// mapVMState maps Get-VM State (Running/Off/Paused/Saved) → display.
func mapVMState(raw string) virt.VMState {
	switch strings.TrimSpace(raw) {
	case "Running":
		return virt.StateRunning
	case "Off":
		return virt.StateStopped
	case "Paused":
		return virt.StatePaused
	case "Saved":
		return virt.StateSaved
	default:
		return virt.StateUnknown
	}
}

// GetVMState returns the live VM state (30 s probe budget). A
// missing VM errors — it never maps to virt.StateUnknown (callers
// distinguish "absent" from "unknown").
func (s *Service) GetVMState(ctx context.Context, name string) (virt.VMState, error) {
	script := fmt.Sprintf("$vm = Get-VM -Name %s -ErrorAction SilentlyContinue; if ($vm) { $vm.State } else { 'NotFound' }", psSingleQuote(name))
	out, err := s.runner.Run(ctx, script)
	if err != nil {
		return "", err
	}
	raw := strings.TrimSpace(out)
	if raw == "NotFound" {
		return "", fmt.Errorf("VM %q not found", name)
	}
	return mapVMState(raw), nil
}

// VMExists reports VM presence (availability probe shape).
func (s *Service) VMExists(ctx context.Context, name string) (bool, error) {
	script := fmt.Sprintf("if (Get-VM -Name %s -ErrorAction SilentlyContinue) { 'yes' } else { 'no' }", psSingleQuote(name))
	out, err := s.runner.Run(ctx, script)
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(out) == "yes", nil
}

// SnapshotVMs returns state + mgmt IPv4 for the named VMs in ONE pwsh spawn
// (spawn-budget rationale: each pwsh spawn costs ≈ 3 s, so one snapshot per
// verb entry collapses N state + IP lookups into a single spawn). Output
// lines are
// "name|state|ip" (ip may be empty; a VM that does not exist reports
// NotFound and Found=false). Hyper-V module cmdlets on purpose — the
// KVP-reported adapter addresses are the IP source.
//
// The IP is taken ONLY from the adapter on the Default Switch: the mgmt NIC
// is the only host-reachable path;
// the privnet NIC reports 10.42.N.x which the host cannot route. Adapter
// enumeration order is not stable across a stop/start cycle and a dead guest
// KVP daemon empties the mgmt adapter first — an unfiltered first-IPv4 grab
// then silently yields the UNREACHABLE privnet IP (internal/e2e
// SandboxMgmtIP filters the same way).
func (s *Service) SnapshotVMs(ctx context.Context, names []string) (map[string]virt.VMInfo, error) {
	quoted := make([]string, 0, len(names))
	for _, n := range names {
		quoted = append(quoted, psSingleQuote(n))
	}
	script := fmt.Sprintf(`foreach ($n in @(%s)) {
  $vm = Get-VM -Name $n -ErrorAction SilentlyContinue
  $state = if ($vm) { $vm.State } else { 'NotFound' }
  $ip = (Get-VMNetworkAdapter -VMName $n -ErrorAction SilentlyContinue | Where-Object SwitchName -eq 'Default Switch' | ForEach-Object { $_.IPAddresses } | Where-Object { $_ -match '\d+\.\d+\.\d+\.\d+' } | Select-Object -First 1)
  "{0}|{1}|{2}" -f $n, $state, $ip
}`, strings.Join(quoted, ","))
	out, err := s.runner.Run(ctx, script)
	if err != nil {
		return nil, err
	}
	res := map[string]virt.VMInfo{}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "|", 3)
		if len(parts) != 3 {
			continue
		}
		info := virt.VMInfo{Name: parts[0], IP: strings.TrimSpace(parts[2])}
		if parts[1] != "NotFound" {
			info.Found = true
			info.State = mapVMState(parts[1])
		}
		res[parts[0]] = info
	}
	return res, nil
}

// Probe is the availability probe: Get-VM presence on a probe
// query; a failed probe → exit 4 at the CLI layer.
func (s *Service) Probe(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	script := "if (Get-Command Get-VM -ErrorAction SilentlyContinue) { 'ok' } else { throw 'Get-VM not available' }"
	if _, err := s.runner.Run(ctx, script); err != nil {
		return fmt.Errorf("Hyper-V is not available: %w", err)
	}
	return nil
}

// StartVM waits Running (300 s). A LAUNCH failure aborts immediately with
// the Start-VM error — the poll never runs, so a genuine failure is not
// hidden behind a five-minute "did not reach Running" timeout. An
// already-running VM (a concurrent start won the race) is tolerated: the
// start is a no-op and the poll that follows proves the state.
func (s *Service) StartVM(ctx context.Context, name string) error {
	script := fmt.Sprintf("$ErrorActionPreference='Stop'; $vm = Get-VM -Name %s; if ($vm.State -ne 'Running') { try { Start-VM -Name %s | Out-Null } catch { if ($_.Exception.Message -notmatch 'already (in the running state|running)') { throw } } }; $deadline = (Get-Date).AddSeconds(300); while ((Get-VM -Name %s).State -ne 'Running' -and (Get-Date) -lt $deadline) { Start-Sleep -Milliseconds 500 }; if ((Get-VM -Name %s).State -ne 'Running') { throw 'VM did not reach Running within 300 s' }",
		psSingleQuote(name), psSingleQuote(name), psSingleQuote(name), psSingleQuote(name))
	_, err := s.runner.Run(ctx, script)
	return err
}

// StopVM stops gracefully then force (120 s).
func (s *Service) StopVM(ctx context.Context, name string) error {
	script := fmt.Sprintf("$vm = Get-VM -Name %s -ErrorAction SilentlyContinue; if ($vm -and $vm.State -ne 'Off') { Stop-VM -Name %s -ErrorAction SilentlyContinue; $deadline = (Get-Date).AddSeconds(110); while ((Get-VM -Name %s).State -ne 'Off' -and (Get-Date) -lt $deadline) { Start-Sleep -Milliseconds 500 }; if ((Get-VM -Name %s).State -ne 'Off') { Stop-VM -Name %s -TurnOff -Force } }",
		psSingleQuote(name), psSingleQuote(name), psSingleQuote(name), psSingleQuote(name), psSingleQuote(name))
	_, err := s.runner.Run(ctx, script)
	return err
}

// psSingleQuote is the PowerShell single-quote used for inline name literals
// (script-body-level; distinct from the argv escaper).
func psSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// GetVMIP returns the first IPv4 from the Default-Switch adapter's
// IPAddresses (KVP). SwitchName filter per SnapshotVMs:
// the privnet adapter's 10.42.N.x IP is host-UNREACHABLE — the sandbox has
// two NICs and enumeration order is not stable, so an unfiltered first IPv4
// can silently yield the privnet address.
func (s *Service) GetVMIP(ctx context.Context, name string) (string, error) {
	script := fmt.Sprintf("$ip = (Get-VMNetworkAdapter -VMName %s | Where-Object SwitchName -eq 'Default Switch' | ForEach-Object { $_.IPAddresses } | Where-Object { $_ -match '\\d+\\.\\d+\\.\\d+\\.\\d+' } | Select-Object -First 1); if ($ip) { $ip } else { '' }", psSingleQuote(name))
	out, err := s.runner.Run(ctx, script)
	if err != nil {
		return "", err
	}
	ip := strings.TrimSpace(out)
	if ip == "" {
		return "", fmt.Errorf("no IPv4 reported by Hyper-V for %q (KVP daemon not running?)", name)
	}
	return ip, nil
}

// ---- host-side network scripts ----

// EnsureNetwork runs ensure-network.ps1 (5 positional args): the private
// vSwitch (create-if-absent), the shared egress vSwitch, the host vNIC IP,
// the NAT prefix — and the provider-owned NAT name (natNetworkName).
func (s *Service) EnsureNetwork(ctx context.Context, plan virt.NetworkPlan) error {
	script, err := artifacts.Script("scripts/hyperv/ensure-network.ps1")
	if err != nil {
		return err
	}
	_, err = s.runner.Run(ctx, script, plan.PrivateNetwork, plan.EgressNetwork, plan.HostIP, plan.EgressCIDR, natNetworkName)
	return err
}

// EnsureNetworksActive is a no-op on Hyper-V: a vSwitch has no
// active/inactive state and persists across a host reboot, so there is
// nothing to reactivate before a start (virt.Provider contract). The
// objects EnsureNetwork left behind are the same ones a start attaches to.
func (s *Service) EnsureNetworksActive(ctx context.Context, plan virt.NetworkPlan) error {
	return nil
}

// ReconcileHostNetwork runs reconcile-host-nat.ps1 (4 args — egress switch
// only): the drift repair for the shared host NAT stack.
func (s *Service) ReconcileHostNetwork(ctx context.Context, plan virt.NetworkPlan) error {
	script, err := artifacts.Script("scripts/hyperv/reconcile-host-nat.ps1")
	if err != nil {
		return err
	}
	_, err = s.runner.Run(ctx, script, plan.EgressNetwork, plan.HostIP, plan.EgressCIDR, natNetworkName)
	return err
}

// ApplyEgressPolicy runs apply-firewall.ps1 (9 args): the
// four rule sections of the egress contract rendered
// as extended port ACLs. The policy is contract; this rendering is Hyper-V's.
func (s *Service) ApplyEgressPolicy(ctx context.Context, spec virt.EgressSpec) error {
	script, err := artifacts.Script("scripts/hyperv/apply-firewall.ps1")
	if err != nil {
		return err
	}
	csv := ""
	if len(spec.HostServicePorts) > 0 {
		parts := make([]string, len(spec.HostServicePorts))
		for i, p := range spec.HostServicePorts {
			parts[i] = strconv.Itoa(p)
		}
		csv = strings.Join(parts, ",")
	}
	// Direct (non-proxy) egress: ip:port pairs, one ACL rule each. The
	// script validates the shape and refuses a malformed token rather than
	// applying a partial policy.
	direct := make([]string, 0, len(spec.DirectRules))
	for _, r := range spec.DirectRules {
		direct = append(direct, net.JoinHostPort(r.IP, strconv.Itoa(r.Port)))
	}
	_, err = s.runner.Run(ctx, script, spec.SandboxVM, spec.GatewayVM, spec.PrivateNetwork,
		spec.GatewayPrivIP, spec.EgressNetwork, spec.EgressCIDR, spec.HostIP, csv,
		strings.Join(direct, ","))
	return err
}

// TeardownSandbox runs teardown-sandbox.ps1 (4 args).
func (s *Service) TeardownSandbox(ctx context.Context, sandboxVM, gatewayVM, privateSwitch string, graceSeconds int) error {
	script, err := artifacts.Script("scripts/hyperv/teardown-sandbox.ps1")
	if err != nil {
		return err
	}
	_, err = s.runner.Run(ctx, script, sandboxVM, gatewayVM, privateSwitch, strconv.Itoa(graceSeconds))
	return err
}

// EnsureWorkspaceDisk runs ensure-workspace-disk.ps1 <vm> <vhdx> <sizeBytes>.
func (s *Service) EnsureWorkspaceDisk(ctx context.Context, vm, vhdx string, sizeBytes int64) error {
	script, err := artifacts.Script("scripts/hyperv/ensure-workspace-disk.ps1")
	if err != nil {
		return err
	}
	_, err = s.runner.Run(ctx, script, vm, vhdx, strconv.FormatInt(sizeBytes, 10))
	return err
}

// GetNicMAC runs get-nic-mac-address.ps1 (returns ” when none).
func (s *Service) GetNicMAC(ctx context.Context, vm, network string) (string, error) {
	script, err := artifacts.Script("scripts/hyperv/get-nic-mac-address.ps1")
	if err != nil {
		return "", err
	}
	out, err := s.runner.Run(ctx, script, vm, network)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// ApplySizing drives Set-VMProcessor/Set-VMMemory/Resize-VHD (sizing;
// Stopped-only enforced at the CLI layer). Memory is applied as dynamic memory
// (the only mode): startup = minimum = the requested size, maximum double it —
// matching create-vm.ps1, so a resize keeps the same overcommit shape the VM
// was created with. The disk leg rides the SAME
// grow-only guard as ResizeDisk (Resize-VHD itself
// WOULD shrink, so the DiskInfo-based guard is enforced here too — one
// extra spawn on this rare interactive verb is the price of the contract).
// Callers keep their state-level gates (vmfactory.ResolveSizing floors the
// disk baseline; app's resizeGrowOnly gates the verb).
//
// Failure semantics: cpu/mem are applied FIRST and the disk leg runs AFTER,
// so a refused shrink (or any disk-leg error) leaves the cpu/mem changes
// APPLIED while the disk stays unchanged — the caller surfaces the disk
// error and a retry of the same verb re-applies cpu/mem idempotently before
// retrying the disk leg. A size Get-VHD cannot resolve falls through to
// Resize-VHD's native loud failure.
func (s *Service) ApplySizing(ctx context.Context, vm string, cpus, memoryBytes int64, vhdxPath string, diskBytes int64) error {
	script := fmt.Sprintf(
		"Set-VMProcessor -VMName %s -Count %d; Set-VMMemory -VMName %s -DynamicMemoryEnabled $true -StartupBytes %d -MinimumBytes %d -MaximumBytes %d",
		psSingleQuote(vm), cpus, psSingleQuote(vm), memoryBytes, memoryBytes, memoryBytes*2)
	if _, err := s.runner.Run(ctx, script); err != nil {
		return err
	}
	return s.ResizeDisk(ctx, vhdxPath, diskBytes)
}

// ResizeDisk grows one disk to sizeBytes (grow-only). CONTRACT
// (virt.Provider): a shrink must error, never silently shrink — Resize-VHD
// itself WOULD shrink a VHDX (it only refuses below Get-VHD's MinimumSize),
// so the guard is enforced here via DiskInfo: one extra Get-VHD spawn on
// this rare interactive verb is the price of the contract.
// Callers keep their state-level rule too (vmfactory.ResolveSizing floors
// the disk baseline; app's resizeGrowOnly gates the verb). A path Get-VHD
// cannot resolve falls through to Resize-VHD's native loud failure.
func (s *Service) ResizeDisk(ctx context.Context, path string, sizeBytes int64) error {
	if infos, err := s.DiskInfo(ctx, path); err == nil {
		if info, ok := infos[path]; ok && sizeBytes < info.VirtualSize {
			return fmt.Errorf("refusing to shrink %s to %d bytes: current virtual size is %d — disks are grow-only",
				path, sizeBytes, info.VirtualSize)
		}
	}
	_, err := s.runner.Run(ctx, fmt.Sprintf("Resize-VHD -Path %s -SizeBytes %d", psSingleQuote(path), sizeBytes))
	return err
}
