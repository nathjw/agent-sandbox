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
	"asb/internal/libvirt"
	"asb/internal/network"
	"asb/internal/secrets"
	"asb/internal/state"
	"asb/internal/virt"
	"asb/internal/vmfactory"
)

// ---- adapters between app and the create package's interfaces ----

// stateStoreAdapter maps state.Store to create.StateStore, owning the live
// *state.State: checkpoints serialize the current record (first save has no
// prior file, §10 early checkpoint after `ca`).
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
		if r.SandboxTemplateHash != "" {
			// §10: refresh.templateImageHash = the sandbox template content
			// hash at clone time (warm-run drift gate)
			a.live.Refresh.TemplateImageHash = r.SandboxTemplateHash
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

func (h *createHyperv) EnsureNetwork(ctx context.Context, privateSw, egressSw, hostIP, cidr, _ string) error {
	// natName left the provider contract (P1): it was the constant
	// "asb-egress-nat" at every call site and is now provider-owned
	// (hyperv.natNetworkName) — create.HypervDeps keeps its shape as the
	// pipeline's vocabulary (P2: the adapter below is the ONLY place create
	// touches provider specifics; it compiles against virt.Provider).
	return h.o.hyperv.EnsureNetwork(ctx, virt.NetworkPlan{
		PrivateNetwork: privateSw,
		EgressNetwork:  egressSw,
		EgressCIDR:     cidr,
		HostIP:         hostIP,
	})
}
func (h *createHyperv) ReconcileHostNAT(ctx context.Context, egressSw, hostIP, cidr, _ string) error {
	return h.o.hyperv.ReconcileHostNetwork(ctx, virt.NetworkPlan{
		EgressNetwork: egressSw,
		EgressCIDR:    cidr,
		HostIP:        hostIP,
	})
}
func (h *createHyperv) CloneSandbox(ctx context.Context) error { return h.cx.cloneSandbox(ctx) }
func (h *createHyperv) CloneGateway(ctx context.Context) error { return h.cx.cloneGateway(ctx) }
func (h *createHyperv) ApplyFirewall(ctx context.Context, ports []int) error {
	return h.o.hyperv.ApplyEgressPolicy(ctx, h.egressSpec(ports))
}

// egressSpec builds the §3.3 contract input from the clone context. The
// gateway's EGRESS IP rides GatewayEgressIP (network.EgressIP of the
// allocated CIDR octet - the same constant the egress netplan push renders):
// the libvirt backend pins clean-traffic to it; Hyper-V ignores the field.
func (h *createHyperv) egressSpec(ports []int) virt.EgressSpec {
	return virt.EgressSpec{
		SandboxVM:        h.cx.names.SandboxVM,
		GatewayVM:        h.cx.names.GatewayVM,
		PrivateNetwork:   h.cx.names.PrivateSw,
		GatewayPrivIP:    h.cx.gatewayIP,
		EgressNetwork:    h.cx.names.EgressSw,
		EgressCIDR:       "192.168.64.0/24",
		HostIP:           "192.168.64.1",
		HostServicePorts: ports,
		GatewayEgressIP:  network.EgressIP(h.cx.octet),
	}
}
func (h *createHyperv) WaitVMRunning(ctx context.Context, vm string) error {
	// §10 step clone: "wait Running" — state-gated (F-38: an idempotent rerun
	// re-ran Start-VM on a LIVE clone instead of waiting on its state).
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

// mgmtNetworkNameFor resolves the management-network name the clone's NIC[0]
// attaches to (linux-kvm plan §3): Hyper-V keeps the host's Default Switch;
// libvirt clones attach to the asb-mgmt NAT network (the mgmtNetworkName
// constant's exported twin). Unresolved providers keep the historical name.
func mgmtNetworkNameFor(providerID string) string {
	if providerID == providerLibvirt {
		return libvirt.MgmtNetworkName
	}
	return "Default Switch"
}

// cloneSandbox clones + starts the sandbox VM (§vm-factory clone; sandbox
// attaches the workspace VHDX).
func (cx *cloneCtx) cloneSandbox(ctx context.Context) error {
	if cx == nil || cx.o == nil || cx.o.Env == nil || cx.o.factory == nil {
		return fmt.Errorf("cloneSandbox: orchestrator wiring incomplete (cx=%v o=%v env=%v factory=%v)",
			cx == nil, cx != nil && cx.o == nil, cx != nil && cx.o != nil && cx.o.Env == nil, cx != nil && cx.o != nil && cx.o.factory == nil)
	}
	bi, err := vmfactory.LoadBuildInfo(cx.o.Env.StateRoot)
	if err != nil {
		return err
	}
	tpl, err := cx.o.factory.TemplatePathFor(bi, state.ImageKeySandbox)
	if err != nil {
		return err
	}
	// clone disks are DISK artefacts: the pool's sandboxes/<id>/ on Linux
	// (linux-kvm plan §4), the sandbox dir itself on Windows (DiskRoot "").
	vhdx := filepath.Join(cx.o.Env.SandboxDiskDir(cx.input.ID), "sandbox.vhdx")
	_ = os.MkdirAll(filepath.Dir(vhdx), 0o755)
	_ = cx.o.factory.DeleteCloneVhdx(ctx, vhdx)
	diskPath := cx.o.Env.WorkspaceVHDX(cx.input.ID)
	_ = os.MkdirAll(filepath.Dir(diskPath), 0o755)
	return cx.o.factory.Clone(ctx, vmfactory.CloneSpec{
		VmName:       cx.names.SandboxVM,
		TemplateVhdx: tpl,
		CloneVhdx:    vhdx,
		SizeBytes:    cx.sizing.DiskBytes,
		MemoryBytes:  cx.sizing.MemoryBytes,
		CPUs:         cx.sizing.CPUs,
		PrivateSw:    cx.names.PrivateSw,
	}, vmfactory.CreateVMOptions{
		DefaultSwitch:     mgmtNetworkNameFor(providerIDOf(cx.o.Hyperv)),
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
	bi, err := vmfactory.LoadBuildInfo(cx.o.Env.StateRoot)
	if err != nil {
		return err
	}
	tpl, err := cx.o.factory.TemplatePathFor(bi, state.ImageKeyGateway)
	if err != nil {
		return err
	}
	vhdx := filepath.Join(cx.o.Env.SandboxDiskDir(cx.input.ID), "gateway.vhdx")
	_ = os.MkdirAll(filepath.Dir(vhdx), 0o755)
	// a prior interrupted create may have left a clone VHDX for a DIFFERENT
	// VM suffix; the fresh-suffix name owns the path now (§10 idempotent rerun)
	_ = cx.o.factory.DeleteCloneVhdx(ctx, vhdx)
	sizeBytes, memoryBytes, cpus := int64(vmfactory.TemplateGatewayDiskBytes), int64(vmfactory.TemplateGatewayMemoryBytes), int64(vmfactory.TemplateGatewayCPUs)
	return cx.o.factory.Clone(ctx, vmfactory.CloneSpec{
		VmName:       cx.names.GatewayVM,
		TemplateVhdx: tpl,
		CloneVhdx:    vhdx,
		SizeBytes:    sizeBytes,
		MemoryBytes:  memoryBytes,
		CPUs:         cpus,
		PrivateSw:    cx.names.PrivateSw,
		ExtraSwitch:  []string{cx.names.EgressSw},
	}, vmfactory.CreateVMOptions{DefaultSwitch: mgmtNetworkNameFor(providerIDOf(cx.o.Hyperv))})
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

// allocateOctet scans existing sandbox states (§10 step network; §03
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
		return o.adoptingOctet, nil // adoption keeps its octet (§10 preflight 9)
	}
	return network.AllocateOctet(used)
}

// mergedSecrets computes the merged binding set + canonical hash (§14).
func (o *CreateOrchestrator) mergedSecrets(in *CreateInput, st *state.State, sandboxIP string) ([]create.SecretBindingSource, string, error) {
	store := secrets.NewStore(o.Env.StateRoot)
	globalList, _ := store.List(secrets.GlobalScope)
	sandboxList, _ := store.List(in.ID)
	merged := secrets.MergeBindings(sandboxList, globalList)
	filtered, warns := secrets.FilterForProfile(merged, in.Profile.InjectGitCredentials)
	for _, w := range warns {
		o.Console.Warn("%s", w)
	}
	values := map[string]string{}
	var src []create.SecretBindingSource
	for _, b := range filtered {
		// sandbox-scope value FIRST, global fallback (§14: per-sandbox
		// bindings override global on the triple — the merged BINDING already
		// prefers sandbox; the VALUE lookup must match, or a per-sandbox
		// override of a globally-known logical name renders the global value
		// (F-7)).
		sec, err := store.Get(in.ID, b.LogicalName)
		if err != nil {
			return nil, "", err
		}
		if sec == nil {
			sec, err = store.Get(secrets.GlobalScope, b.LogicalName)
			if err != nil {
				return nil, "", err
			}
		}
		missing := sec == nil
		v := ""
		if !missing {
			v = sec.Reveal()
		}
		// omit the key for a MISSING value (M8): SecretCanonicalHash renders
		// the "<missing>" marker for absent keys, and the warm path
		// (RunFlow.mergedSecrets) uses this same omit convention — the two
		// hash forms must be byte-identical, or every fresh create pays one
		// spurious secret re-push on its first warm run.
		if v != "" {
			values[b.LogicalName] = v
		}
		src = append(src, create.SecretBindingSource{
			LogicalName: b.LogicalName, HeaderName: b.HeaderName,
			TargetHostPattern: b.TargetHostPattern, TargetPort: b.TargetPort,
			Scheme: b.Scheme, BasicUsername: b.BasicUsername,
			Value: v, Missing: missing,
		})
	}
	hash := state.SecretCanonicalHash(filtered, values)
	return src, hash, nil
}

// consolePassword reuses the persisted one on adopt (§10 post-pipeline).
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
		// PRESERVE config/workspaces/workspaceDisk/security; replace vms (§10 pf 9).
		// EXPLICIT sizing flags override the persisted config on adopt too
		// (§21: "explicit flags override" is not adoption-conditional).
		if in.CPUsFlag > 0 || in.MemoryFlag != "" || in.DiskFlag != "" || in.WorkspaceDiskFlag != "" {
			adopted.Config.Sizing.CPUs = sizing.CPUs
			adopted.Config.Sizing.MemoryBytes = sizing.MemoryBytes
			adopted.Config.Sizing.DiskBytes = sizing.DiskBytes
			adopted.Config.Sizing.WorkspaceDiskBytes = sizing.WorkspaceDiskBytes
		}
		// the workspace-disk record must exist for delete --delete-disk + list
		// (§10 clone step stamps it; older adopted states may lack it)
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
		adopted.Status = state.StatusProvisioning
		adopted.CreatedAt = now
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
			ProfileName: in.Profile.Name,
			Sizing: state.Sizing{
				CPUs:               sizing.CPUs,
				MemoryBytes:        sizing.MemoryBytes,
				DiskBytes:          sizing.DiskBytes,
				WorkspaceDiskBytes: sizing.WorkspaceDiskBytes,
			},
			ConsolePassword: consolePassword,
		},
		Security: state.Security{
			CAFingerprint:  ca.Fingerprint(),
			CAMaterialHash: ca.MaterialHash(),
		},
		// §10 step network/bootstrap stamps: the warm-run pre-check (§11 2.5)
		// compares the profile-resolved set against this baseline — an empty
		// stamp made every first `vm run` see a delta (F-18); the identity
		// hash gates the warm-run git-identity re-push (F-20: an empty stamp
		// forced the re-apply on first run).
		HostServices: hostServicesSnapshot(in.Profile.HostServices),
		Workspaces: []state.Workspace{{
			Name:      "default",
			InVmPath:  "/data/workspace/default",
			HostPath:  hostPath,
			Agent:     in.Agent,
			CreatedAt: now,
		}},
	}
	if in.Profile.InjectGitCredentials && in.GitIdentity.Name != "" {
		// §10 step bootstrap: stamp the identity hash the warm-run gate
		// compares (the step itself applies the config; an empty stamp made
		// the first `vm run` re-apply unconditionally — F-20)
		st.Refresh.GitIdentityHash = state.GitIdentityHash(in.GitIdentity.Name, in.GitIdentity.Email)
	}
	return st
}

// hostServicesSnapshot maps the profile's services to the state snapshot
// shape (§10 step network: stamp the hostServices baseline the §11 step 2.5
// pre-check compares; an empty stamp made every first `vm run` see a delta —
// F-18).
func hostServicesSnapshot(refs []config.HostService) []state.HostService {
	out := make([]state.HostService, 0, len(refs))
	for _, r := range refs {
		out = append(out, state.HostService{Name: r.Name, Port: r.Port})
	}
	return out
}

// sortIDs is a helper for deterministic listings.
func sortIDs(ids []string) { sort.Strings(ids) }

var _ = fmt.Sprintf
var _ = gateway.HostServicesHostname
var _ = create.StepOrder
