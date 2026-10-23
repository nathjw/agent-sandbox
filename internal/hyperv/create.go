// VM creation + force-removal + listing: the PowerShell sites for vmfactory
// (build-template, create-vm, sweep VM listing) and app (orphan teardown)
// live here so no production code outside internal/hyperv touches Hyper-V
// PowerShell.
package hyperv

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"asb/internal/artifacts"
	"asb/internal/virt"
)

// CreateVM materialises ONE VM per spec: differencing disk
// from spec.SourceDisk + Gen-2 VM + fixed memory/cpus + Secure Boot off +
// cold NICs [+ seed ISO] + start. Dispatch (the two scripts stay separate —
// chosen by SeedISO):
//
//   - spec.SeedISO != "" → build-template.ps1 (7-arg contract, template
//     build): starts the VM but does NOT wait — the Go caller owns the
//     ssh-wait/cloud-init/finalize sequence.
//   - spec.SeedISO == "" → create-vm.ps1 (10-arg contract, seedless clone):
//     starts AND waits Running (300 s bound inside the script).
//
// spec.NICs map positionally for the clone contract: [0] management
// (create-vm.ps1 $8 DefaultSwitchName), [1] private ($9
// InternalSwitchName), [2:] extra switches ($10 ExtraSwitchNames,
// comma-joined — the gateway's egress NIC). The build-template contract
// pins its single mgmt NIC to the Default Switch inside the script itself,
// so spec.NICs are not passed there. spec.StartTimeout is the caller-side
// budget; the scripts own their internal waits.
//
// Called ONCE per VM — the scripts deliberately carry NO existence guard
// (a name collision means the caller's state is wrong; fail loudly).
func (s *Service) CreateVM(ctx context.Context, spec virt.VMSpec) error {
	if spec.SeedISO != "" {
		return s.createTemplateVM(ctx, spec)
	}
	return s.createCloneVM(ctx, spec)
}

// createTemplateVM runs build-template.ps1: differencing
// VHDX from the base image, Gen-2 VM, seed ISO attached, STARTED.
func (s *Service) createTemplateVM(ctx context.Context, spec virt.VMSpec) error {
	script, err := artifacts.Script("scripts/hyperv/build-template.ps1")
	if err != nil {
		return err
	}
	_, err = s.runner.Run(ctx, script,
		spec.Name,
		spec.SourceDisk,
		spec.DiskPath,
		strconv.FormatInt(spec.SourceDiskSize, 10),
		strconv.FormatInt(spec.MemoryBytes, 10),
		strconv.FormatInt(spec.CPUs, 10),
		spec.SeedISO,
	)
	return err
}

// createCloneVM runs create-vm.ps1 (11-arg contract): differencing VHDX
// (size ≥ parent max enforced by the script), Time Sync on, Start + bounded
// wait-Running, optional nested virtualization.
func (s *Service) createCloneVM(ctx context.Context, spec virt.VMSpec) error {
	if len(spec.NICs) < 2 {
		return fmt.Errorf("create-vm %s: spec needs at least [management, private] NICs, got %d", spec.Name, len(spec.NICs))
	}
	if spec.NestedVirt {
		ok, err := s.NestedVirtSupported(ctx)
		if err != nil {
			return fmt.Errorf("create-vm %s: nested-virt capability probe: %w", spec.Name, err)
		}
		if !ok {
			return fmt.Errorf("create-vm %s: nested virtualization requested but this Hyper-V host cannot expose it (Set-VMProcessor -ExposeVirtualizationExtensions unavailable) — update Windows or use a host with VT-x/EPT", spec.Name)
		}
	}
	script, err := artifacts.Script("scripts/hyperv/create-vm.ps1")
	if err != nil {
		return err
	}
	_, err = s.runner.Run(ctx, script,
		spec.Name,
		"true", // Differencing: always (no full-copy fallback)
		spec.SourceDisk,
		spec.DiskPath,
		strconv.FormatInt(spec.SourceDiskSize, 10),
		strconv.FormatInt(spec.MemoryBytes, 10),
		strconv.FormatInt(spec.CPUs, 10),
		spec.NICs[0].Network,
		spec.NICs[1].Network,
		networksCSV(spec.NICs[2:]),
		strconv.FormatBool(spec.NestedVirt),
	)
	return err
}

// networksCSV renders the extra switch names (create-vm.ps1 $10; "" = none).
func networksCSV(nics []virt.NICSpec) string {
	names := make([]string, 0, len(nics))
	for _, n := range nics {
		names = append(names, n.Network)
	}
	return strings.Join(names, ",")
}

// DestroyVM force-stops and removes a VM. The body is
// SilentlyContinue-everywhere, so a vanished VM is a clean no-op; a runner
// failure is returned and the caller decides (failTemplate ignores it, the
// sweep logs and continues).
func (s *Service) DestroyVM(ctx context.Context, name string) error {
	_, err := s.runner.Run(ctx, fmt.Sprintf(
		"Stop-VM -Name %s -TurnOff -Force -ErrorAction SilentlyContinue; Remove-VM -Name %s -Force -ErrorAction SilentlyContinue",
		psSingleQuote(name), psSingleQuote(name)))
	return err
}

// ListVMs returns the VM names matching a name PREFIX (sweep/orphan scans).
// prefix "" lists every VM (the template sweep's exact script — one spawn);
// otherwise Get-VM's wildcard pattern '<prefix>*' is queried (the
// orphan scan's shape). Blank lines are skipped.
func (s *Service) ListVMs(ctx context.Context, prefix string) ([]string, error) {
	query := "Get-VM"
	if prefix != "" {
		query = fmt.Sprintf("Get-VM -Name %s -ErrorAction SilentlyContinue", psSingleQuote(prefix+"*"))
	}
	out, err := s.runner.Run(ctx, query+" | ForEach-Object { Write-Output $_.Name }")
	if err != nil {
		return nil, err
	}
	var names []string
	for _, line := range strings.Split(out, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			names = append(names, line)
		}
	}
	return names, nil
}
