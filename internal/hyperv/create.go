// VM creation + force-removal + listing (P1 of the hypervisor-abstraction
// plan): the inline-PowerShell sites vmfactory (build-template, create-vm,
// sweep VM listing) and app (orphan teardown) used to own moved here so no
// production code outside internal/hyperv touches PowerShell.
package hyperv

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"asb/internal/artifacts"
	"asb/internal/virt"
)

// CreateVM materialises ONE VM per spec (§vm-factory): differencing disk
// from spec.SourceDisk + Gen-2 VM + fixed memory/cpus + Secure Boot off +
// cold NICs [+ seed ISO] + start. Dispatch (the two scripts stay separate —
// chosen by SeedISO, plan §P1):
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
// budget; the scripts' internal waits keep their §constants values
// (byte-identical P1).
//
// Called ONCE per VM — the scripts deliberately carry NO existence guard
// (a name collision means the caller's state is wrong; fail loudly).
func (s *Service) CreateVM(ctx context.Context, spec virt.VMSpec) error {
	if spec.SeedISO != "" {
		return s.createTemplateVM(ctx, spec)
	}
	return s.createCloneVM(ctx, spec)
}

// createTemplateVM runs build-template.ps1 (§vm-factory 3a-c): differencing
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

// createCloneVM runs create-vm.ps1 (10-arg contract): differencing VHDX
// (size ≥ parent max enforced by the script), Time Sync on, Start + bounded
// wait-Running.
func (s *Service) createCloneVM(ctx context.Context, spec virt.VMSpec) error {
	if len(spec.NICs) < 2 {
		return fmt.Errorf("create-vm %s: spec needs at least [management, private] NICs, got %d", spec.Name, len(spec.NICs))
	}
	script, err := artifacts.Script("scripts/hyperv/create-vm.ps1")
	if err != nil {
		return err
	}
	_, err = s.runner.Run(ctx, script,
		spec.Name,
		"true", // Differencing: always (the full-copy fallback is dead, §vm-factory)
		spec.SourceDisk,
		spec.DiskPath,
		strconv.FormatInt(spec.SourceDiskSize, 10),
		strconv.FormatInt(spec.MemoryBytes, 10),
		strconv.FormatInt(spec.CPUs, 10),
		spec.NICs[0].Network,
		spec.NICs[1].Network,
		networksCSV(spec.NICs[2:]),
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

// DestroyVM force-stops and removes a VM. This exact script body was shared
// by vmfactory.failTemplate, vmfactory.deleteTemplateVM and (per-VM) the §15
// orphan cleanup — moved verbatim. Errors: the body is
// SilentlyContinue-everywhere, so a vanished VM is a clean no-op; a runner
// failure is returned and the caller decides (failTemplate ignores it, the
// sweep logs and continues).
func (s *Service) DestroyVM(ctx context.Context, name string) error {
	_, err := s.runner.Run(ctx, fmt.Sprintf(
		"Stop-VM -Name %s -TurnOff -Force -ErrorAction SilentlyContinue; Remove-VM -Name %s -Force -ErrorAction SilentlyContinue",
		psSingleQuote(name), psSingleQuote(name)))
	return err
}

// ListVMs returns the VM names matching a name PREFIX (§15 sweeps/orphans).
// prefix "" lists every VM (the template sweep's exact script — one spawn);
// otherwise Get-VM's wildcard pattern '<prefix>*' is queried (the §15
// --force orphan scan's shape). Blank lines are skipped.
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
