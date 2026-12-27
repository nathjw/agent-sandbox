package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"asb/internal/config"
	"asb/internal/create"
	"asb/internal/gateway"
	"asb/internal/network"
	"asb/internal/state"
	"asb/internal/virt"
	"asb/internal/vmfactory"
)

// ---- adapters between app and the create package's interfaces ----

// stateStoreAdapter maps state.Store to create.StateStore, owning the live
// *state.State: checkpoints serialize the current record (the first save has
// no prior file — the early checkpoint after `ca`).
type stateStoreAdapter struct {
	store *state.Store
	live  *state.State
}

func (a *stateStoreAdapter) Load() (*create.StateRecord, error) {
	if a.live == nil {
		return nil, os.ErrNotExist
	}
	return &create.StateRecord{ID: a.live.ID, Status: a.live.Status}, nil
}
func (a *stateStoreAdapter) Save(r *create.StateRecord) error {
	if a.live == nil {
		return os.ErrNotExist
	}
	if r != nil {
		a.live.Status = r.Status
		if r.PublisherHostKey != "" && a.live.VMS != nil {
			a.live.VMS.PublisherHostKey = r.PublisherHostKey
		}
		if r.SandboxTemplateHash != "" {
			// refresh.templateImageHash = the sandbox template content
			// hash at clone time (warm-run drift gate)
			a.live.Refresh.TemplateImageHash = r.SandboxTemplateHash
		}
		if r.GlobalAgentsHash != "" {
			// refresh.globalAgentsHash = the profile global-agent seed gate
			// stamped after the workspace step's push.
			a.live.Refresh.GlobalAgentsHash = r.GlobalAgentsHash
		}
	}
	return a.store.Save(a.live)
}
func (a *stateStoreAdapter) Exists() bool { return a.store.Exists() || a.live != nil }

// createHyperv implements create.HypervDeps concretely.
type createHyperv struct {
	o  *CreateOrchestrator
	cx *cloneCtx
}

func (h *createHyperv) EnsureNetwork(ctx context.Context, privateSw, egressSw, hostIP, cidr string) error {
	// The NAT-network name is NOT an argument: it is provider-owned
	// (hyperv.natNetworkName) — the interface carries only names/IPs/ports.
	policy := h.egressSpec(nil, nil)
	return h.o.hyperv.EnsureNetwork(ctx, virt.NetworkPlan{
		InitialPolicy:  &policy,
		PrivateNetwork: privateSw,
		EgressNetwork:  egressSw,
		EgressCIDR:     cidr,
		HostIP:         hostIP,
	})
}
func (h *createHyperv) ReconcileHostNAT(ctx context.Context, egressSw, hostIP, cidr string) error {
	return h.o.hyperv.ReconcileHostNetwork(ctx, virt.NetworkPlan{
		EgressNetwork: egressSw,
		EgressCIDR:    cidr,
		HostIP:        hostIP,
	})
}
func (h *createHyperv) CloneSandbox(ctx context.Context) error { return h.cx.cloneSandbox(ctx) }
func (h *createHyperv) CloneGateway(ctx context.Context) error { return h.cx.cloneGateway(ctx) }
func (h *createHyperv) ApplyFirewall(ctx context.Context, ports []int, direct []create.DirectRuleRef) error {
	return h.o.hyperv.ApplyEgressPolicy(ctx, h.egressSpec(ports, direct))
}

// egressSpec builds the egress contract input from the clone context. The
// gateway's EGRESS IP rides GatewayEgressIP (network.EgressIP of the
// allocated CIDR octet - the same constant the egress netplan push renders):
// the libvirt backend pins clean-traffic to it; Hyper-V ignores the field.
func (h *createHyperv) egressSpec(ports []int, direct []create.DirectRuleRef) virt.EgressSpec {
	return virt.EgressSpec{
		SandboxVM:        h.cx.names.SandboxVM,
		GatewayVM:        h.cx.names.GatewayVM,
		PrivateNetwork:   h.cx.names.PrivateSw,
		GatewayPrivIP:    h.cx.gatewayIP,
		EgressNetwork:    h.cx.names.EgressSw,
		EgressCIDR:       "192.168.64.0/24",
		HostIP:           "192.168.64.1",
		HostServicePorts: ports,
		DirectRules:      directRulesFromRefs(direct),
		GatewayEgressIP:  network.EgressIP(h.cx.octet),
	}
}
func (h *createHyperv) WaitVMRunning(ctx context.Context, vm string) error {
	// step clone: "wait Running" — state-gated (an idempotent rerun
	// must not re-run Start-VM on a LIVE clone; wait on its state instead).
	if state, err := h.o.hyperv.GetVMState(ctx, vm); err == nil && state == virt.StateRunning {
		return nil
	}
	return h.o.hyperv.StartVM(ctx, vm) // Start-VM + bounded wait-Running
}
func (h *createHyperv) GetNicMac(ctx context.Context, vm, sw string) (string, error) {
	return h.o.hyperv.GetNicMAC(ctx, vm, sw)
}
func (h *createHyperv) GetVMIP(ctx context.Context, vm string) (string, error) {
	return h.o.hyperv.GetVMIP(ctx, vm)
}
func (h *createHyperv) StopVM(ctx context.Context, vm string) error {
	return h.o.hyperv.StopVM(ctx, vm)
}
func (h *createHyperv) Teardown(ctx context.Context) error {
	return h.o.hyperv.TeardownSandbox(ctx, h.cx.names.SandboxVM, h.cx.names.GatewayVM, h.cx.names.PrivateSw, 120)
}

// cloneCtx carries what the clone step needs.
type cloneCtx struct {
	sandboxTemplate, gatewayTemplate string

	o         *CreateOrchestrator
	names     create.VMNames
	octet     int
	sizing    vmfactory.Sizing
	input     *CreateInput
	gatewayIP string
	sandboxIP string
}

func c2(o *CreateOrchestrator, names create.VMNames, octet int, sizing vmfactory.Sizing, in *CreateInput) *cloneCtx {
	return &cloneCtx{
		o:     o,
		names: names, octet: octet, sizing: sizing, input: in,
		gatewayIP: network.GatewayIP(octet), sandboxIP: network.SandboxIP(octet),
	}
}

// cloneSandbox clones + starts the sandbox VM (sandbox
// attaches the workspace VHDX).
func (cx *cloneCtx) cloneSandbox(ctx context.Context) error {
	if cx == nil || cx.o == nil || cx.o.Env == nil || cx.o.factory == nil {
		return fmt.Errorf("cloneSandbox: orchestrator wiring incomplete (cx=%v o=%v env=%v factory=%v)",
			cx == nil, cx != nil && cx.o == nil, cx != nil && cx.o != nil && cx.o.Env == nil, cx != nil && cx.o != nil && cx.o.factory == nil)
	}
	diskPath := cx.o.Env.WorkspaceVHDX(cx.input.ID)
	if err := os.MkdirAll(filepath.Dir(diskPath), 0o755); err != nil {
		return err
	}
	if err := reserveDiskRole(diskPath, cx.input.Tailnet != nil); err != nil {
		return fmt.Errorf("reserve workspace disk: %w", err)
	}
	// clone disks are DISK artefacts: the pool's sandboxes/<id>/ on Linux,
	// the sandbox dir itself on Windows (DiskRoot ==
	// StateRoot there — ResolveEnv declares both).
	vhdx := filepath.Join(cx.o.Env.SandboxDiskDir(cx.input.ID), "sandbox.vhdx")
	_ = os.MkdirAll(filepath.Dir(vhdx), 0o755)
	_ = cx.o.factory.DeleteCloneVhdx(ctx, vhdx)
	return cx.o.factory.Clone(ctx, vmfactory.CloneSpec{
		VmName:       cx.names.SandboxVM,
		TemplateVhdx: cx.sandboxTemplate,
		CloneVhdx:    vhdx,
		SizeBytes:    cx.sizing.DiskBytes,
		MemoryBytes:  cx.sizing.MemoryBytes,
		CPUs:         cx.sizing.CPUs,
		PrivateSw:    cx.names.PrivateSw,
		Nested:       cx.input.Nested,
	}, vmfactory.CreateVMOptions{
		DefaultSwitch:     cx.o.Hyperv.MgmtNetworkName(),
		WorkspaceDiskPath: diskPath,
		WorkspaceDiskSize: cx.sizing.WorkspaceDiskBytes,
	})
}

// cloneGateway clones + starts the gateway VM (template sizing; egress NIC).
func (cx *cloneCtx) cloneGateway(ctx context.Context) error {
	if cx == nil || cx.o == nil || cx.o.Env == nil || cx.o.factory == nil {
		return fmt.Errorf("cloneGateway: orchestrator wiring incomplete (cx=%v o=%v env=%v factory=%v)",
			cx == nil, cx != nil && cx.o == nil, cx != nil && cx.o != nil && cx.o.Env == nil, cx != nil && cx.o != nil && cx.o.factory == nil)
	}
	vhdx := filepath.Join(cx.o.Env.SandboxDiskDir(cx.input.ID), "gateway.vhdx")
	_ = os.MkdirAll(filepath.Dir(vhdx), 0o755)
	// a prior interrupted create may have left a clone VHDX for a DIFFERENT
	// VM suffix; the fresh-suffix name owns the path now (idempotent rerun)
	_ = cx.o.factory.DeleteCloneVhdx(ctx, vhdx)
	sizeBytes, memoryBytes, cpus := int64(vmfactory.TemplateGatewayDiskBytes), int64(vmfactory.TemplateGatewayMemoryBytes), int64(vmfactory.TemplateGatewayCPUs)
	return cx.o.factory.Clone(ctx, vmfactory.CloneSpec{
		VmName:       cx.names.GatewayVM,
		TemplateVhdx: cx.gatewayTemplate,
		CloneVhdx:    vhdx,
		SizeBytes:    sizeBytes,
		MemoryBytes:  memoryBytes,
		CPUs:         cpus,
		PrivateSw:    cx.names.PrivateSw,
		ExtraSwitch:  []string{cx.names.EgressSw},
	}, vmfactory.CreateVMOptions{DefaultSwitch: cx.o.Hyperv.MgmtNetworkName()})
}

// ---- orchestration deps (wired lazily; nil until the full wiring lands) ----

func (o *CreateOrchestrator) guestDeps(names create.VMNames) create.GuestDeps { return o.guestDepsVal }
func (o *CreateOrchestrator) gatewayDeps(names create.VMNames, ca *gateway.CA) create.GatewayDeps {
	return o.gatewayDepsVal
}
func (o *CreateOrchestrator) sandboxDeps(names create.VMNames, ca *gateway.CA) create.SandboxDeps {
	return o.sandboxDepsVal
}
func (o *CreateOrchestrator) syncDeps(in *CreateInput) create.SyncDeps { return o.syncDepsVal }
func (o *CreateOrchestrator) agentDeps(in *CreateInput) create.AgentDeps {
	return o.agentDepsVal
}

// allocateOctet scans existing sandbox states (step network;
// concurrency note: serialize via "don't run two creates" in v1).
func (o *CreateOrchestrator) allocateOctet(excludeID string) (int, error) {
	ids, err := o.Env.ListSandboxIDs()
	if err != nil {
		return 0, err
	}
	var used []int
	for _, id := range ids {
		if id == excludeID && o.adoptingOctet < 0 {
			continue
		}
		st, err := state.NewStore(o.Env.SandboxDir(id)).Load()
		if err != nil || st.VMS == nil {
			continue
		}
		used = append(used, st.VMS.CIDROctet)
	}
	if o.adoptingOctet >= 0 {
		return o.adoptingOctet, nil // adoption keeps its octet (preflight 9)
	}
	// Reserve the subnet THIS HOST is already using.
	//
	// Why: the allocator otherwise only knows about sandboxes in its own state
	// root, so a NESTED host (a sandbox running `asb`) can hand out an octet
	// whose 10.42.<N>.0/24 is identical to the host's OWN privnet. The inner
	// gateway then comes up on the host's gateway address — the same address
	// the host uses to reach its parent proxy — and every chained request
	// routes to itself: the readiness probe fails, egress dies, and the cause
	// is invisible (the addresses look valid).
	//
	// The host's own subnet is discovered from the interfaces that carry one
	// (privnet/ethX on Linux; the Default-Switch subnet on Windows has a
	// different range, so this is a no-op there).
	if hostOctet := network.HostSubnetOctet(); hostOctet > 0 {
		used = append(used, hostOctet)
	}
	return network.AllocateOctet(used)
}

// mergedSecrets computes the merged binding set + canonical hash.
func (o *CreateOrchestrator) mergedSecrets(in *CreateInput, st *state.State, sandboxIP string) ([]create.SecretBindingSource, string, error) {
	resolved, warns, hash, err := resolveGatewaySecrets(o.Env.StateRoot, st, in.Profile.InjectGitCredentials, nil)
	for _, w := range warns {
		o.Console.Warn("%s", w)
	}
	if err != nil {
		return nil, "", err
	}
	var src []create.SecretBindingSource
	for _, rb := range resolved {
		src = append(src, create.SecretBindingSource{
			LogicalName: rb.Binding.LogicalName, HeaderName: rb.Binding.HeaderName,
			TargetHostPattern: rb.Binding.TargetHostPattern, TargetPort: rb.Binding.TargetPort,
			Scheme: rb.Binding.Scheme, BasicUsername: rb.Binding.BasicUsername,
			GitHubOwner: rb.Binding.GitHubOwner,
			Value:       rb.Value, Missing: rb.Missing,
		})
	}
	return src, hash, nil
}

// consolePassword reuses the persisted one on adopt (applied post-pipeline).
func (o *CreateOrchestrator) consolePassword(adopted *state.State) string {
	if adopted != nil && adopted.Config.ConsolePassword != "" {
		return adopted.Config.ConsolePassword
	}
	pw, err := create.NewConsolePassword()
	if err != nil {
		return ""
	}
	return pw
}

// newState builds the state record (grouped schema) for the run.
func (o *CreateOrchestrator) newState(in *CreateInput, adopted *state.State, names create.VMNames,
	octet int, sizing vmfactory.Sizing, ca *gateway.CA, consolePassword string) *state.State {
	now := time.Now().UTC().Truncate(time.Second)
	if adopted != nil {
		// PRESERVE config/workspaces/workspaceDisk/security; replace vms (pf 9).
		// EXPLICIT sizing flags override the persisted config on adopt too
		// ("explicit flags override" is not adoption-conditional).
		if in.CPUsFlag > 0 || in.MemoryFlag != "" || in.DiskFlag != "" || in.WorkspaceDiskFlag != "" {
			adopted.Config.Sizing.CPUs = sizing.CPUs
			adopted.Config.Sizing.MemoryBytes = sizing.MemoryBytes
			adopted.Config.Sizing.DiskBytes = sizing.DiskBytes
			adopted.Config.Sizing.WorkspaceDiskBytes = sizing.WorkspaceDiskBytes
		}
		// --nested is a capability request, not a sizing value: an explicit
		// flag wins, otherwise the persisted value carries over (so a plain
		// recreate keeps a nested sandbox nested).
		adopted.Config.Nested = adopted.Config.Nested || in.Nested
		// the workspace-disk record must exist for delete --delete-disk + list
		// (the clone step stamps it; older adopted states may lack it)
		if adopted.WorkspaceDisk == nil {
			adopted.WorkspaceDisk = &state.WorkspaceDisk{
				Path:      o.Env.WorkspaceVHDX(in.ID),
				SizeBytes: sizing.WorkspaceDiskBytes,
			}
		}
		adopted.VMS = &state.VMS{
			Sandbox:   state.VMRef{Name: names.SandboxVM, IP: network.SandboxIP(octet)},
			Gateway:   state.VMRef{Name: names.GatewayVM, IP: network.GatewayIP(octet)},
			VSwitch:   names.PrivateSw,
			CIDROctet: octet,
		}
		// The previous gateway's stamps cannot describe this replacement.
		// The first warm refresh reconciles any binding changes during creation.
		adopted.Security.SecretsHash = ""
		adopted.Refresh.AllowedHosts = nil
		adopted.Refresh.PublisherPolicyPending = false
		adopted.HostServices = hostServicesSnapshot(in.Profile.HostServices)
		adopted.DirectRules = directRulesSnapshot(in.Profile.DirectAllow)
		adopted.Status = state.StatusProvisioning
		adopted.CreatedAt = now
		// The pipeline pushes THIS profile's wss grants, so the audit snapshot
		// must follow them. Keeping the adopted record's set would leave
		// `asb show` reporting stale grants indefinitely: the warm-run
		// allowlist hash matches the pushed policy, so WarmRefresh skips the
		// push that would otherwise correct it.
		adopted.WebSocketGrants = webSocketGrantsSnapshot(in.Profile.WebSocketAllow)
		adopted.TailscaleRelays = append([]string(nil), in.Profile.TailscaleRelays...)
		o.adoptingOctet = octet // already stamped above
		return adopted
	}
	hostPathNull := in.HostPath == nil
	_ = hostPathNull
	var hostPath *string
	if in.HostPath != nil {
		h := *in.HostPath
		hostPath = &h
	}
	st := &state.State{
		SchemaVersion: state.SchemaVersion,
		ID:            in.ID,
		Status:        state.StatusProvisioning,
		CreatedAt:     now,
		UpdatedAt:     now,
		VMS: &state.VMS{
			Sandbox:   state.VMRef{Name: names.SandboxVM, IP: network.SandboxIP(octet)},
			Gateway:   state.VMRef{Name: names.GatewayVM, IP: network.GatewayIP(octet)},
			VSwitch:   names.PrivateSw,
			CIDROctet: octet,
		},
		WorkspaceDisk: &state.WorkspaceDisk{
			Path:      o.Env.WorkspaceVHDX(in.ID),
			SizeBytes: sizing.WorkspaceDiskBytes,
		},
		Config: state.Config{
			Tailnet:     in.Tailnet,
			ProfileName: in.Profile.Name,
			Distro:      in.Profile.Distro.ID,
			Sizing: state.Sizing{
				CPUs:               sizing.CPUs,
				MemoryBytes:        sizing.MemoryBytes,
				DiskBytes:          sizing.DiskBytes,
				WorkspaceDiskBytes: sizing.WorkspaceDiskBytes,
			},
			ConsolePassword: consolePassword,
			Nested:          in.Nested,
		},
		Security: state.Security{
			CAFingerprint:  ca.Fingerprint(),
			CAMaterialHash: ca.MaterialHash(),
		},
		// network/bootstrap stamps: the warm-run pre-check
		// compares the profile-resolved set against this baseline (an empty
		// stamp would make every first `vm run` see a delta); the identity
		// hash gates the warm-run git-identity re-push (an empty stamp
		// would force the re-apply on first run).
		HostServices:    hostServicesSnapshot(in.Profile.HostServices),
		DirectRules:     directRulesSnapshot(in.Profile.DirectAllow),
		WebSocketGrants: webSocketGrantsSnapshot(in.Profile.WebSocketAllow),
		TailscaleRelays: append([]string(nil), in.Profile.TailscaleRelays...),
		Workspaces: []state.Workspace{{
			Name:     "default",
			InVmPath: "/data/workspace/default",
			HostPath: hostPath,
			Agent:    in.Agent,
			// the config hash is stamped by the first warm run's re-push (the
			// create-time seed pushes the files but leaves the stamp empty)
			CreatedAt: now,
			Agents:    map[string]state.AgentStamp{in.Agent: {}},
		}},
	}
	if in.Profile.InjectGitCredentials && in.GitIdentity.Name != "" {
		// step bootstrap: stamp the identity hash the warm-run gate
		// compares (the step itself applies the config; an empty stamp would
		// make the first `vm run` re-apply unconditionally)
		st.Refresh.GitIdentityHash = state.GitIdentityHash(in.GitIdentity.Name, in.GitIdentity.Email)
	}
	return st
}

// hostServicesSnapshot maps the profile's services to the state snapshot
// shape (the hostServices baseline the warm-run pre-check
// compares; an empty stamp would make every first `vm run` see a delta).
func hostServicesSnapshot(refs []config.HostService) []state.HostService {
	out := make([]state.HostService, 0, len(refs))
	for _, r := range refs {
		out = append(out, state.HostService{Name: r.Name, Port: r.Port})
	}
	return out
}

// webSocketGrantsSnapshot maps the profile's validated wss grants to the
// persisted audit shape (`asb show`). The allowlist hash, not this snapshot,
// gates the actual include re-push.
func webSocketGrantsSnapshot(in []config.WebSocketGrant) []state.WebSocketGrant {
	out := make([]state.WebSocketGrant, 0, len(in))
	for _, g := range in {
		out = append(out, state.WebSocketGrant{
			Host:         g.Host,
			Port:         g.Port,
			PathPrefix:   g.PathPrefix,
			Subprotocols: append([]string(nil), g.Subprotocols...),
		})
	}
	return out
}

// sortIDs is a helper for deterministic listings.
func sortIDs(ids []string) { sort.Strings(ids) }

var _ = fmt.Sprintf
var _ = gateway.HostServicesHostname
var _ = create.StepOrder
