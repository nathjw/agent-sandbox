package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"

	"asb/internal/app"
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
		key, _ := os.ReadFile(keyPathOf(env))
		result.Sandbox, result.Gateway = samplePair(ctxOf(), env.VMRuntime(), st.VMS, key)
	}
	respond(result)
	return cli.ExitOK
}

func samplePair(ctx context.Context, provider virt.Provider, vms *state.VMS, key []byte) (contract.VMResources, contract.VMResources) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	sandbox, gateway := vms.Sandbox.Name, vms.Gateway.Name
	// Reserve time for independent live lookups if the batch stalls. The
	// snapshot caches successful results and falls back per VM on failure.
	batch, stop := context.WithTimeout(ctx, 5*time.Second)
	snap := app.NewVMSnapshot(batch, provider, sandbox, gateway)
	stop()

	var sb, gw contract.VMResources
	var wg sync.WaitGroup
	wg.Go(func() { sb = sampleVM(ctx, snap, sandbox, key, "sandbox") })
	wg.Go(func() { gw = sampleVM(ctx, snap, gateway, key, "gateway") })
	wg.Wait()
	return sb, gw
}

func sampleVM(ctx context.Context, snap *app.VMSnapshot, name string, key []byte, role string) contract.VMResources {
	power, err := snap.State(ctx, name)
	if err != nil {
		return contract.VMResources{State: string(virt.StateUnknown), Error: "VM state unavailable"}
	}
	result := contract.VMResources{State: string(power)}
	if power != virt.StateRunning {
		return result
	}
	address, err := snap.IP(ctx, name)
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
