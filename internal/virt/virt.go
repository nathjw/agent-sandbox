// Package virt defines the virtualisation contracts for asb backends (the
// hypervisor-abstraction plan §3.2): the Provider interface every backend
// (Hyper-V today, libvirt next) implements, plus the neutral value types
// that cross it. It is a LEAF package — stdlib only — imported by the
// backends AND by the consumers; a contracts package is required because a
// backend package cannot implement an interface defined in internal/app
// (import cycle).
//
// The egress policy enforced by ApplyEgressPolicy (the four rule sections of
// plan §3.3) is CONTRACT, not code: each backend owns its own rendering
// (Hyper-V: apply-firewall.ps1 extended ACLs; libvirt: nwfilter XML). The
// interface passes only names/IPs/ports.
package virt

import (
	"context"
	"time"
)

// VMState is the display vocabulary for a VM power state. The Hyper-V
// backend maps Get-VM's Running/Off/Paused/Saved onto these; anything
// unmapped is StateUnknown (never an error, never a panic).
type VMState string

// VM power states (display strings, §vm-factory).
const (
	StateRunning VMState = "Running"
	StateStopped VMState = "Stopped"
	StatePaused  VMState = "Paused"
	StateSaved   VMState = "Saved"
	StateUnknown VMState = "Unknown"
)

// VMInfo is one VM's hot-path facts from a single snapshot: presence, state,
// and the management-network IP.
type VMInfo struct {
	Name  string
	Found bool
	State VMState
	// IP is the management-network IPv4 (KVP-reported today, lease file on
	// libvirt); "" when unresolved.
	IP string
	// IPChecked marks "the IP was queried and the adapter reported none"
	// (negative-cache flag; a stopped VM will not grow an IP mid-verb).
	IPChecked bool
}

// NICSpec is one network interface. Network is a provider-scoped network
// name. MAC "" = let the provider generate (Hyper-V today); an explicit MAC
// is for backends that need one (libvirt).
type NICSpec struct{ Network, MAC string }

// VMSpec is one VM to materialise: differencing disk from SourceDisk + VM
// definition + cold NICs [+ seed ISO] + start (+ bounded wait). It covers
// BOTH the template build (SeedISO set) and the seedless sandbox/gateway
// clone (SeedISO "") — the backend dispatches internally.
type VMSpec struct {
	// Name is the new VM's name (DNS-label safe).
	Name string
	// DiskPath is the host path of the disk THIS call creates (the clone's
	// VHDX / the template VHDX). Parent dirs must exist.
	//
	// DEVIATION from the §3.2 sketch: the sketch has no destination field,
	// but both backend contracts take one (create-vm.ps1 $4 /
	// build-template.ps1 $3) — the caller owns the path (§host-layout), so
	// it must cross the interface. Flagged in the P1 report.
	DiskPath string
	// SourceDisk is the differencing/overlay parent (template or base
	// disk). SourceDiskSize must be >= the parent's maximum (grow-only;
	// the backend enforces, e.g. create-vm.ps1's New-VHD check).
	SourceDisk string
	// SourceDiskSize is the new disk's virtual (maximum) size in bytes.
	SourceDiskSize int64
	// SeedISO is the cidata ISO to attach; "" = seedless clone (the §10
	// invariant: clones are seedless, template finalization disabled
	// cloud-init).
	SeedISO string
	// MemoryBytes is the fixed startup memory (dynamic memory off — "what
	// you set is what the VM gets").
	MemoryBytes int64
	// CPUs is the virtual processor count.
	CPUs int64
	// NICs are cold-attached in order: [0] management, [1] private
	// (gateway: [2] egress). Order matters — the seedless-clone contract
	// maps them positionally to the scripts' switch args.
	NICs []NICSpec
	// StartTimeout bounds the start + wait-Running phase (the caller's
	// overall deadline applies on top). The Hyper-V scripts own their
	// internal waits (300 s, §constants) — P1 keeps them byte-identical
	// rather than re-parametrising, so the Hyper-V backend treats this as
	// the caller-side budget only.
	StartTimeout time.Duration
}

// NetworkPlan is the host-side network stack one sandbox needs.
// PrivateNetwork is per-sandbox (isolated); EgressNetwork is shared (NAT to
// the internet) with the host reachable at HostIP on EgressCIDR.
//
// The NAT network name is provider-owned, NOT part of the plan: it was the
// constant "asb-egress-nat" at every call site (create pipeline + natfix
// verb), so P1 folded it into the backends instead of threading it through.
type NetworkPlan struct {
	PrivateNetwork string
	EgressNetwork  string
	// EgressCIDR is the shared egress plane (192.168.64.0/24): drives the
	// host vNIC static IP + the NAT prefix.
	EgressCIDR string
	// HostIP is the host's static IP on the egress network (192.168.64.1).
	HostIP string
}

// EgressSpec is the full input set for the hypervisor-enforced firewall.
// THE POLICY (4 rule sections) IS PART OF THE CONTRACT (plan §3.3); each
// backend owns its own rendering. Rule *content* stays backend-owned: the
// interface passes only names/IPs/ports.
type EgressSpec struct {
	SandboxVM      string
	GatewayVM      string
	PrivateNetwork string
	// GatewayPrivIP is the gateway's private-network IP (10.42.N.2).
	GatewayPrivIP string
	EgressNetwork string
	EgressCIDR    string
	HostIP        string
	// HostServicePorts are the host services reachable from the egress
	// network (TCP to HostIP); empty = none.
	HostServicePorts []int
	// GatewayEgressIP is the gateway's static IP ON the shared egress
	// network (192.168.64.<octet> via the pipeline's CIDROctet) - the
	// per-NIC identity for backends that pin anti-spoof to the statically
	// known address (libvirt: clean-traffic's IP parameter on the egress
	// NIC, plan §3 "new explicit requirement"). OPTIONAL: "" means the
	// caller cannot source the value - the libvirt backend then applies no
	// IP pinning on that NIC (documented residual). Hyper-V IGNORES this
	// field entirely: its ExtendedAcls are address-family rules, not
	// per-NIC anti-spoof bindings, so apply-firewall.ps1 takes no extra
	// argument (additive field, both backends compile unchanged in
	// behaviour).
	GatewayEgressIP string
}

// DiskInfo is one virtual disk's facts.
type DiskInfo struct {
	// VirtualSize is the disk's virtual (maximum) size in bytes.
	VirtualSize int64
	// Parent is the backing/parent disk path, "" when the disk has none
	// (Hyper-V: Get-VHD ParentPath; libvirt: backing store).
	Parent string
}

// Provider is the hypervisor port surface: ONE interface per host VM runtime
// (Hyper-V today, libvirt next). Rule (plan §6): every method must be
// implementable by BOTH backends — if not, it is platform code, not
// provider code (GetDefaultSwitchHostIP/ConnectNic were dropped as
// precedent).
type Provider interface {
	// --- availability & inventory ---

	// ID is the provider's stable identifier ("hyperv" today, "libvirt"
	// next). It is the value the template render stage substitutes for
	// {{ASB_PROVIDER}} (plan P4: provider-selected cloud-init fragments ride
	// include PATHS, so the token must be replaced BEFORE include expansion)
	// and the name persisted in .vmruntime.json (§3.4). Static per backend;
	// no spawn. (A dedicated ID was chosen over reusing DNSDomain: the DNS
	// suffix is a network property — a backend with IP-only resolution and
	// DNSDomain "" must still have an identity for fragment selection.)
	ID() string
	// GuestAgentPackage is the guest-agent package the template-finalize
	// assertion requires (Hyper-V: hv-kvp-daemon — the KVP daemon IS the
	// Hyper-V guest agent, hosting the IP discovery the CLI dials through;
	// libvirt: qemu-guest-agent). CONTRACT: "" = the backend needs no guest
	// agent — the finalize assertion is SKIPPED, never run against a package
	// the guest cannot have. Static per backend; no spawn.
	GuestAgentPackage() string

	// Probe reports whether the backend is usable on this host (§vm-factory:
	// a failed probe → exit 4 at the CLI layer).
	Probe(ctx context.Context) error
	// VMExists reports VM presence.
	VMExists(ctx context.Context, name string) (bool, error)
	// GetVMState returns the live VM state (single-VM gate: resize,
	// WaitVMRunning, sync StopAll). A missing VM errors — it never maps to
	// StateUnknown (callers distinguish "absent" from "unknown").
	GetVMState(ctx context.Context, name string) (VMState, error)
	// ListVMs returns the VM names matching a name PREFIX (sweep/orphans;
	// "" = all names).
	ListVMs(ctx context.Context, prefix string) ([]string, error)
	// SnapshotVMs returns state + mgmt IP for the named VMs. CONTRACT: one
	// batch for all names — the hot path exists because every pwsh spawn
	// costs ~3 s (§15); a backend that loops per name must not (libvirt has
	// no spawn cost anyway). A missing VM reports Found=false, not an error.
	SnapshotVMs(ctx context.Context, names []string) (map[string]VMInfo, error)

	// --- lifecycle ---

	// StartVM starts + bounded-waits Running (300 s, §constants).
	StartVM(ctx context.Context, name string) error
	// StopVM stops gracefully, then force (-TurnOff) after the grace
	// window (120 s, §vm-factory). A VANISHED VM is a silent no-op — the
	// Hyper-V backend's shape (Get-VM -ErrorAction SilentlyContinue guards
	// every leg) — because the stop --all sweep relies on it: a state
	// record may outlive its deleted VMs, and the stop stays best-effort.
	// Every OTHER error surfaces to the caller.
	StopVM(ctx context.Context, name string) error
	// DestroyVM force-stops and removes a VM (template-failure cleanup,
	// sweep removals, §15 orphan cleanup). Best-effort semantics live at
	// the caller: the error is returned, the caller decides to ignore it.
	DestroyVM(ctx context.Context, name string) error
	// TeardownSandbox tears down the sandbox pair + the per-sandbox private
	// network (§15).
	TeardownSandbox(ctx context.Context, sandboxVM, gatewayVM, privateNetwork string, graceSeconds int) error
	// ApplySizing applies cpu/memory sizing + one disk grow (§03 sizing;
	// Stopped-only is enforced at the CLI layer).
	ApplySizing(ctx context.Context, vm string, cpus, memoryBytes int64, diskPath string, diskBytes int64) error

	// --- creation ---

	// CreateVM materialises ONE VM per spec (differencing disk + VM + NICs
	// [+ seed ISO] + start + wait). Called ONCE per VM — a name collision
	// fails loudly (no existence guard by contract).
	CreateVM(ctx context.Context, spec VMSpec) error

	// --- networking ---

	// EnsureNetwork creates-if-absent the plan's networks + the host-side
	// NAT stack (§10 network step).
	EnsureNetwork(ctx context.Context, plan NetworkPlan) error
	// ReconcileHostNetwork repairs the shared host egress stack after host
	// churn (static vNIC IP re-assert, colliding NAT removal, prefix
	// re-bind). A clean no-op on a healthy stack.
	ReconcileHostNetwork(ctx context.Context, plan NetworkPlan) error
	// ApplyEgressPolicy enforces the §3.3 egress contract (four rule
	// sections) for the sandbox pair.
	ApplyEgressPolicy(ctx context.Context, spec EgressSpec) error
	// GetVMIP returns the management-network IP (§04: KVP today / lease
	// file on libvirt). "" or error when unresolved — callers decide.
	GetVMIP(ctx context.Context, name string) (string, error)
	// GetNicMAC returns the MAC of the VM's NIC on the given network (the
	// netplan match set needs it, §04).
	GetNicMAC(ctx context.Context, vm, network string) (string, error)
	// DNSDomain is the DNS suffix under which VM names resolve on the
	// MANAGEMENT network (the host-reachable path): dial/UNC name fallbacks
	// compose "<vmname><DNSDomain>". CONTRACT: "" when the backend has no
	// such suffix (IP-only resolution) — callers must treat "" as "no name
	// fallback" rather than appending an empty suffix. Static per backend
	// (the Hyper-V Default Switch's DNS proxy suffix); no spawn.
	DNSDomain() string
	// MgmtNetworkName is the management-network attach target for the
	// clone's NIC[0] (the host-reachable plane, §3 topology): Hyper-V keeps
	// the host's Default Switch; libvirt attaches its asb-mgmt NAT network.
	// The backend owns the name — callers never hardcode either. Static per
	// backend; no spawn.
	MgmtNetworkName() string
	// PrivateNetworkName renders the per-sandbox private-network name (the
	// NIC[1] attach target AND the state record's VSwitch): libvirt
	// isolated networks are asb-priv-<id> (the prefix its roleForNetwork
	// buckets as the priv NIC role); the Hyper-V Internal vSwitch is
	// asb-net-<id>. The backend owns the prefix vocabulary. id is the BARE
	// sandbox id (the state-record id — never a VM name or suffixed form);
	// every consumer (NICs[1], the state record, teardown) passes it
	// unchanged. Static per backend; no spawn.
	PrivateNetworkName(id string) string

	// --- disks ---

	// PrepareBaseDisk converts a downloaded source image into the backend's
	// base disk format at dst (Hyper-V: qcow2 → dynamic VHDX). CONTRACT:
	// conversion ONLY — the download + SHA256 verify of the source stays
	// with the caller (network is provider-neutral, plan §3.2).
	PrepareBaseDisk(ctx context.Context, src, dst string) error
	// EnsureWorkspaceDisk ensures the workspace VHDX exists at the given
	// size and is SCSI-attached to the VM (idempotent, §vm-factory).
	EnsureWorkspaceDisk(ctx context.Context, vm, path string, sizeBytes int64) error
	// DiskInfo returns VirtualSize + Parent per queried path. Paths the
	// backend cannot resolve are absent from the map. SPAWN SHAPE (the
	// §warm-run budget): minimise spawns, but the batching is BACKEND-OWNED
	// — Hyper-V resolves ALL paths in ONE Get-VHD query, while libvirt pays
	// one qemu-img invocation per path (qemu-img takes exactly ONE image;
	// plan §4's DiskInfo row sanctions this). Callers get a MAP and must not
	// assume a spawn count: batch-friendly call sites (the §15 sweeps) pass
	// all paths at once and tolerate absent entries rather than looping per
	// path.
	DiskInfo(ctx context.Context, paths ...string) (map[string]DiskInfo, error)
	// ResizeDisk grows one disk to sizeBytes. CONTRACT: grow-only — a
	// shrink must error, never silently shrink (§15/§03).
	ResizeDisk(ctx context.Context, path string, sizeBytes int64) error
	// DeleteCloneDisk removes a clone disk under a PARENT GUARD: refuse
	// unless the disk is a differencing disk whose parent is a live
	// template disk under templateDir (§vm-factory; guards against
	// deleting a template/base/workspace disk).
	DeleteCloneDisk(ctx context.Context, clonePath, templateDir string) error
}
