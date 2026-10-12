// Package hyperv: the VM service + network service over the runner
// (ASB-SPEC §vm-factory lifecycle + §network-model host scripts). Every
// script invocation is one contract: artifacts.Script + Run with §constants
// values.
package hyperv

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"asb/internal/artifacts"
)

// Service wraps the runner with Hyper-V verb implementations. All methods
// require elevation at the CLI layer (§cli); this layer trusts the caller.
type Service struct {
	runner *Runner
}

// NewService wires the runner (pwsh, §cli).
func NewService(r *Runner) *Service { return &Service{runner: r} }

// VMState is the mapped display state (§vm-factory: Running/Stopped/Paused/Saved).
type VMState string

const (
	VMRunning VMState = "Running"
	VMStopped VMState = "Stopped"
	VMPaused  VMState = "Paused"
	VMSaved   VMState = "Saved"
	VMUnknown VMState = "Unknown"
)

// mapVMState maps Get-VM State (Running/Off/Paused/Saved) → display.
func mapVMState(raw string) VMState {
	switch strings.TrimSpace(raw) {
	case "Running":
		return VMRunning
	case "Off":
		return VMStopped
	case "Paused":
		return VMPaused
	case "Saved":
		return VMSaved
	default:
		return VMUnknown
	}
}

// GetVMState returns the live VM state (30 s probe budget, §constants).
func (s *Service) GetVMState(ctx context.Context, name string) (VMState, error) {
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

// VMExists reports VM presence (availability probe shape, §vm-factory).
func (s *Service) VMExists(ctx context.Context, name string) (bool, error) {
	script := fmt.Sprintf("if (Get-VM -Name %s -ErrorAction SilentlyContinue) { 'yes' } else { 'no' }", psSingleQuote(name))
	out, err := s.runner.Run(ctx, script)
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(out) == "yes", nil
}

// VMsRunning reports each named VM's presence+Running in ONE pwsh spawn
// (thin wrapper over SnapshotVMs — the hot-path snapshot shares the spawn).
// Returns name→running; a missing VM is absent from the map (caller treats
// absence as not-found).
func (s *Service) VMsRunning(ctx context.Context, names []string) (map[string]bool, error) {
	snap, err := s.SnapshotVMs(ctx, names)
	if err != nil {
		return nil, err
	}
	res := map[string]bool{}
	for name, info := range snap {
		res[name] = info.State == VMRunning
	}
	return res, nil
}

// VMInfo is one VM's hot-path facts from a single snapshot: presence, state,
// and the KVP-reported management IPv4 (§04).
type VMInfo struct {
	Found bool
	State VMState
	IP    string
	// IPChecked marks "the IP was queried and the adapter reported none"
	// (negative-cache flag; a stopped VM will not grow an IP mid-verb).
	IPChecked bool
}

// SnapshotVMs returns state + mgmt IPv4 for the named VMs in ONE pwsh spawn
// (hot-path §15: every SSH dial used to re-resolve the IP through its own
// Get-VMNetworkAdapter spawn ≈ 3 s and state checks were separate spawns;
// one snapshot per verb entry collapses 2N spawns to 1). Output lines are
// "name|state|ip" (ip may be empty; a VM that does not exist reports
// NotFound and Found=false). Hyper-V module cmdlets on purpose — the same
// IP source the per-dial resolver used (KVP-reported adapter addresses).
//
// The IP is taken ONLY from the adapter on the Default Switch (2026-10-09
// stop/start incident, §04): the mgmt NIC is the only host-reachable path;
// the privnet NIC reports 10.42.N.x which the host cannot route. Adapter
// enumeration order is not stable across a stop/start cycle and a dead guest
// KVP daemon empties the mgmt adapter first — an unfiltered first-IPv4 grab
// then silently yields the UNREACHABLE privnet IP (the run-11 e2e lesson:
// internal/e2e SandboxMgmtIP filters the same way).
func (s *Service) SnapshotVMs(ctx context.Context, names []string) (map[string]VMInfo, error) {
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
	res := map[string]VMInfo{}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "|", 3)
		if len(parts) != 3 {
			continue
		}
		info := VMInfo{IP: strings.TrimSpace(parts[2])}
		if parts[1] != "NotFound" {
			info.Found = true
			info.State = mapVMState(parts[1])
		}
		res[parts[0]] = info
	}
	return res, nil
}

// ProbeHyperV is the availability probe (§vm-factory): Get-VM presence on a
// probe query; a failed probe → exit 4 at the CLI layer.
func (s *Service) ProbeHyperV(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	script := "if (Get-Command Get-VM -ErrorAction SilentlyContinue) { 'ok' } else { throw 'Get-VM not available' }"
	if _, err := s.runner.Run(ctx, script); err != nil {
		return fmt.Errorf("Hyper-V is not available: %w", err)
	}
	return nil
}

// StartVM waits Running (300 s, §constants).
func (s *Service) StartVM(ctx context.Context, name string) error {
	script := fmt.Sprintf("Start-VM -Name %s; $deadline = (Get-Date).AddSeconds(300); while ((Get-VM -Name %s).State -ne 'Running' -and (Get-Date) -lt $deadline) { Start-Sleep -Milliseconds 500 }; if ((Get-VM -Name %s).State -ne 'Running') { throw 'VM did not reach Running within 300 s' }",
		psSingleQuote(name), psSingleQuote(name), psSingleQuote(name))
	_, err := s.runner.Run(ctx, script)
	return err
}

// StopVM stops gracefully then force (120 s, §vm-factory).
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
// IPAddresses (KVP). SwitchName filter per SnapshotVMs (2026-10-09 incident):
// the privnet adapter's 10.42.N.x IP is host-UNREACHABLE — the sandbox has
// two NICs and enumeration order is not stable, so an unfiltered first IPv4
// can silently yield the privnet address (run-11 e2e lesson).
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

// ---- host-side network scripts (§network-model table) ----

// EnsureNetwork runs ensure-network.ps1 (5 positional args).
func (s *Service) EnsureNetwork(ctx context.Context, privateSwitch, egressSwitch, hostIP, cidr, natName string) error {
	script, err := artifacts.Script("scripts/hyperv/ensure-network.ps1")
	if err != nil {
		return err
	}
	_, err = s.runner.Run(ctx, script, privateSwitch, egressSwitch, hostIP, cidr, natName)
	return err
}

// ReconcileHostNAT runs reconcile-host-nat.ps1 (4 args — egress switch only).
func (s *Service) ReconcileHostNAT(ctx context.Context, egressSwitch, hostIP, cidr, natName string) error {
	script, err := artifacts.Script("scripts/hyperv/reconcile-host-nat.ps1")
	if err != nil {
		return err
	}
	_, err = s.runner.Run(ctx, script, egressSwitch, hostIP, cidr, natName)
	return err
}

// ApplyFirewall runs apply-firewall.ps1 (8 args, §hyperv-firewall).
func (s *Service) ApplyFirewall(ctx context.Context, sandboxVM, gatewayVM, privateSwitch, gatewayIP, egressSwitch, egressPrefix, hostIP string, hostServicePorts []int) error {
	script, err := artifacts.Script("scripts/hyperv/apply-firewall.ps1")
	if err != nil {
		return err
	}
	csv := ""
	if len(hostServicePorts) > 0 {
		parts := make([]string, len(hostServicePorts))
		for i, p := range hostServicePorts {
			parts[i] = strconv.Itoa(p)
		}
		csv = strings.Join(parts, ",")
	}
	_, err = s.runner.Run(ctx, script, sandboxVM, gatewayVM, privateSwitch, gatewayIP, egressSwitch, egressPrefix, hostIP, csv)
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

// GetNicMacAddress runs get-nic-mac-address.ps1 (returns ” when none).
func (s *Service) GetNicMacAddress(ctx context.Context, vm, switchName string) (string, error) {
	script, err := artifacts.Script("scripts/hyperv/get-nic-mac-address.ps1")
	if err != nil {
		return "", err
	}
	out, err := s.runner.Run(ctx, script, vm, switchName)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// GetDefaultSwitchHostIP runs get-default-switch-host-ip.ps1.
func (s *Service) GetDefaultSwitchHostIP(ctx context.Context) (string, error) {
	script, err := artifacts.Script("scripts/hyperv/get-default-switch-host-ip.ps1")
	if err != nil {
		return "", err
	}
	out, err := s.runner.Run(ctx, script)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// ConnectNic runs connect-nic-to-switch.ps1 <vm> <switch> (single-use).
func (s *Service) ConnectNic(ctx context.Context, vm, switchName string) error {
	script, err := artifacts.Script("scripts/hyperv/connect-nic-to-switch.ps1")
	if err != nil {
		return err
	}
	_, err = s.runner.Run(ctx, script, vm, switchName)
	return err
}

// Runner exposes the underlying runner (for vmfactory orchestration).
func (s *Service) Runner() *Runner { return s.runner }

// ApplySizing drives Set-VMProcessor/Set-VMMemory/Resize-VHD (§03 sizing;
// Stopped-only enforced at the CLI layer).
func (s *Service) ApplySizing(ctx context.Context, vm string, cpus, memoryBytes int64, vhdxPath string, diskBytes int64) error {
	script := fmt.Sprintf(
		"Set-VMProcessor -VMName %s -Count %d; Set-VMMemory -VMName %s -DynamicMemoryEnabled $false -StartupBytes %d; Resize-VHD -Path %s -SizeBytes %d",
		psSingleQuote(vm), cpus, psSingleQuote(vm), memoryBytes, psSingleQuote(vhdxPath), diskBytes)
	_, err := s.runner.Run(ctx, script)
	return err
}

// ResizeVHD grows one VHDX (grow-only enforced by callers).
func (s *Service) ResizeVHD(ctx context.Context, vhdxPath string, sizeBytes int64) error {
	_, err := s.runner.Run(ctx, fmt.Sprintf("Resize-VHD -Path %s -SizeBytes %d", psSingleQuote(vhdxPath), sizeBytes))
	return err
}
