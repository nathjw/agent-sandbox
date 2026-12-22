package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"

	"asb/internal/cli"
	"asb/internal/contract"
	"asb/internal/guest"
	"asb/internal/state"
	"asb/internal/virt"

	"github.com/spf13/cobra"
)

//go:embed resources.py
var resourceScript string

func diskAllocation(id string, st *state.State) *contract.DiskAllocation {
	dir := env.SandboxDiskDir(id)
	workspace := env.WorkspaceVHDX(id)
	if st.WorkspaceDisk != nil && st.WorkspaceDisk.Path != "" {
		workspace = st.WorkspaceDisk.Path
	}
	return &contract.DiskAllocation{
		System:    allocatedBytes(filepath.Join(dir, "sandbox.vhdx")),
		Workspace: allocatedBytes(workspace),
		Gateway:   allocatedBytes(filepath.Join(dir, "gateway.vhdx")),
	}
}

func verbResources(_ *cobra.Command, args []string) int {
	return handleResourcesRequest(contract.ResourcesRequest{ID: idOf(args)})
}

func handleResourcesRequest(req contract.ResourcesRequest) int {
	id, err := resolveExistingID(env, req.ID)
	if err != nil {
		env.Console.WriteError("%v", err)
		return cli.ExitFailure
	}
	st, err := state.NewStore(env.SandboxDir(id)).Load()
	if err != nil {
		env.Console.WriteError("%v", err)
		return cli.ExitFailure
	}
	unknown := contract.VMResources{State: string(virt.StateUnknown), Error: "VM state unavailable"}
	result := contract.ResourcesResponse{
		ID: id, DiskRoot: env.DiskRoot, Host: hostStorage(env.DiskRoot),
		Allocated: *diskAllocation(id, st), Sandbox: unknown, Gateway: unknown,
	}
	if st.VMS != nil {
		ctx, cancel := context.WithTimeout(ctxOf(), 10*time.Second)
		defer cancel()
		provider := env.VMRuntime()
		sandbox, gateway := st.VMS.Sandbox.Name, st.VMS.Gateway.Name
		// Only dial a currently running VM at its live management address.
		if facts, err := provider.SnapshotVMs(ctx, []string{sandbox, gateway}); err == nil {
			key, _ := os.ReadFile(keyPathOf(env))
			var wg sync.WaitGroup
			wg.Go(func() { result.Sandbox = sampleVM(ctx, provider, facts[sandbox], key, "sandbox") })
			wg.Go(func() { result.Gateway = sampleVM(ctx, provider, facts[gateway], key, "gateway") })
			wg.Wait()
		}
	}
	respond(result)
	return cli.ExitOK
}

func sampleVM(ctx context.Context, provider virt.Provider, vm virt.VMInfo, key []byte, role string) contract.VMResources {
	if !vm.Found {
		return contract.VMResources{State: string(virt.StateUnknown), Error: "VM not found"}
	}
	result := contract.VMResources{State: string(vm.State)}
	if vm.State != virt.StateRunning {
		return result
	}
	address, err := virt.SSHAddress(provider, vm.Name, vm.IP)
	// A batch snapshot can miss a lease that a direct provider lookup resolves.
	if vm.IP == "" && !vm.IPChecked {
		address, err = virt.ResolveSSH(ctx, provider, vm.Name)
	}
	if err != nil || address == "" {
		result.Error = "Management address unavailable"
		return result
	}
	if len(key) == 0 {
		result.Error = "SSH key unavailable"
		return result
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	host, port := guest.SSHHostPort(address)
	client, err := guest.Dial(ctx, host, port, "agent", key)
	if err != nil {
		result.Error = "SSH connection failed"
		return result
	}
	defer client.Close()
	raw, err := client.RunProbe(ctx, []string{"/usr/bin/python3", "-I", "-S", "-c", resourceScript, role})
	if err != nil {
		result.Error = "Could not read usage over SSH"
		return result
	}
	result.Usage = parseUsage(raw)
	if result.Usage == nil {
		result.Error = "Invalid usage data"
	}
	return result
}

func parseUsage(raw []byte) *contract.GuestUsage {
	// Keep malformed guest data local to this VM, including integers outside
	// the desktop's safe range.
	const maxSafe = 1<<53 - 1
	u := contract.GuestUsage{CPUPercent: -1, Load: -1, UptimeSeconds: -1}
	valid := func(s contract.StorageUsage) bool {
		return s.Total > 0 && s.Total <= maxSafe && s.Used >= 0 &&
			s.Available >= 0 && s.Available <= s.Total-s.Used
	}
	if json.Unmarshal(raw, &u) != nil ||
		u.CPUs <= 0 || int64(u.CPUs) > maxSafe || u.CPUPercent < 0 || u.CPUPercent > 100 ||
		u.Load < 0 || u.UptimeSeconds < 0 || u.UptimeSeconds > maxSafe ||
		!valid(u.Memory) || !valid(u.System) || (u.Workspace != nil && !valid(*u.Workspace)) {
		return nil
	}
	return &u
}
