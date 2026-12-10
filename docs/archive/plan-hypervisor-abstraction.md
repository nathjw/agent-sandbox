# Plan: Hypervisor abstraction layer for `asb`

> Archived development record. This is not a current plan or setup guide.
> See the [current documentation](../README.md).

**Status:** Draft for review · **Date:** 2026-10-11
**Scope:** Refactor `asb` so the virtualisation stack is a swappable component, without changing behaviour on Windows/Hyper-V. A follow-up plan (`docs/plan-linux-kvm-stack.md`) builds on this to add a Linux/KVM backend.

---

## 1. Goals & non-goals

**Goals**

1. Identify precisely where the code is coupled to Hyper-V vs. virtualisation-agnostic (§2 survey).
2. Introduce the **minimum** abstraction that lets a second backend (KVM/libvirt) be added without touching orchestration logic.
3. Keep Windows/Hyper-V behaviour and every test green at the end of each phase.
4. Preserve the security invariants (hypervisor-enforced deny-by-default egress, credentials never in guest, disposable compute / persistent workspace) as *contract* properties, not implementation details.

**Non-goals (YAGNI)**

- No plugin/registry system, no user-configurable provider choice beyond an env override.
- No multi-provider on one host (a host has exactly one VM runtime).
- No macOS backend yet (see §8 of the Linux plan) — but the abstraction must not assume x86 Windows host specifics.
- No interface micro-splitting (role interfaces) until a second backend proves the need.
- No state-schema migration: `state.vms.vSwitch` keeps its name for now (cosmetic).

---

## 2. Current architecture survey

### 2.1 Layering

```
cmd/asb (cobra verbs, gating, exit codes; also imports internal/hyperv directly —
         newFactory wiring + status `hyperv.VMState` — folded into P2)
   └─> internal/app           ← wiring hub: Env, flows, adapters
         ├─> internal/create      12-step pipeline, consumes ITS OWN dep interfaces (already inverted)
         ├─> internal/vmfactory   build/clone/sweep orchestration
         ├─> internal/guest       SSH/SFTP guest channel (hypervisor-agnostic)
         ├─> internal/gateway     Squid/dnsmasq/CA renderers + readiness (agnostic)
         ├─> internal/sandbox     sandbox configurator (agnostic)
         └─> internal/hyperv    ★ pwsh runner + Service — THE port surface
               └─ spec/artifacts/scripts/hyperv/*.ps1 (10 embedded scripts)

agnostic, no hyperv import: create*, guest, gateway, sandbox, iso9660, state, secrets,
config, configrepo, agents, artifacts, network, cli, firstrun   (*create is interface-only)

other Windows couplings (build-tagged, host-OS axis, not hypervisor axis):
  secrets/dpapi_windows.go, smbmount/mpr_windows.go, app/elevation_windows.go,
  state/lock_windows.go, app/hostgit.go (windows-only, no fallback), app/launch.go (ssh.exe)
```

**Key fact that shrinks the port enormously:** both VMs (sandbox and gateway) already run **Ubuntu 24.04 "Noble" server cloud images as guests**. Guest-side provisioning (cloud-init seed ISOs via the in-house `internal/iso9660` writer, netplan, SSH channel, `scripts/guest/*.sh`) is hypervisor-neutral. Only the *host control plane* is Hyper-V-bound.

### 2.2 The Hyper-V surface (complete inventory)

`internal/hyperv.Service` public methods (all host-side, all via embedded PowerShell):

| Group | Methods |
|---|---|
| Inventory / state | `ProbeHyperV`, `VMExists`, `GetVMState`, `VMsRunning`, `SnapshotVMs` (batch: state + KVP mgmt IP in one spawn) |
| Lifecycle | `StartVM` (start + bounded wait), `StopVM` (graceful → `-TurnOff -Force`), `TeardownSandbox` (VM pair + private vSwitch) |
| Create | *(indirect)* `create-vm.ps1` / `build-template.ps1` driven by `vmfactory` via `Runner()` |
| Network | `EnsureNetwork` (2 vSwitches + host vNIC IP + NetNat), `ReconcileHostNAT`, `ApplyFirewall` (extended port ACLs, 8 positional args) |
| Disks | `EnsureWorkspaceDisk`, `ApplySizing` (cpu/mem/`Resize-VHD`), `ResizeVHD` (grow-only) |
| Discovery | `GetVMIP` (KVP via `hv-kvp-daemon`), `GetNicMacAddress`, `GetDefaultSwitchHostIP`*, `ConnectNic`* (*no callers found outside `internal/hyperv` — candidates for deletion) |

Embedded scripts (`spec/artifacts/scripts/hyperv/`): `create-vm.ps1`, `build-template.ps1`, `ensure-network.ps1`, `reconcile-host-nat.ps1`, `apply-firewall.ps1`, `teardown-sandbox.ps1`, `ensure-workspace-disk.ps1`, `get-nic-mac-address.ps1`, `get-default-switch-host-ip.ps1`, `connect-nic-to-switch.ps1`.

### 2.3 Couplings outside `internal/hyperv` that must be resolved or consciously kept

| # | Coupling | Where | Resolution |
|---|---|---|---|
| C1 | `internal/app` uses `*hyperv.Service` **concretely** everywhere (CreateOrchestrator, RunFlow, VMSnapshot, Delete/ResizeSandbox, RunHostNATFix, `teardownOrphanVMs`, GuestAdapter dial target, vmSSHTarget); so does `cmd/asb` (verb wiring passes `*hyperv.Service` into the vmfactory, status renders `hyperv.VMState`) | `internal/app/*`, `cmd/asb/*` | Re-point to interface (Phase P2 — `cmd/asb` included) |
| C2 | `internal/vmfactory.Builder.Hyperv` is concrete + raw `Runner().Run(...)` with **inline PowerShell** at 7 sites: `build.go:137` (build-template), `build.go:193` (failTemplate) + `build.go:215` (deleteTemplateVM — same stop+remove body), `cleanup.go:57` (clone parent scan), `cleanup.go:153` (Get-VM name listing), `clone.go:47` (create-vm), `clone.go:107` (DeleteCloneVhdx + guard) | `internal/vmfactory/*` | Fold into provider methods (P1) |
| C3 | `internal/app/verbs.go:393` `teardownOrphanVMs` inline PS | `internal/app/verbs.go` | Fold into provider (`ListVMs` + `DestroyVM`) (P1/P2) |
| C4 | **`hyperv.LoadScript` is the general artifact loader** — guest scripts (`scripts/guest/*.sh`) are loaded through it too (`internal/app/guest_adapter.go:226,386`, `internal/sandbox/proxy.go` → `PushScript`) | `internal/hyperv/powershell.go` + `app/guest_adapter.go` | Move loader to `internal/artifacts` (P0). Without this, hyperv can never be swapped out. |
| C5 | `hyperv.SetLoader` wired from root `asb.ArtifactFS()` in `app/env.go` | `internal/app/env.go` | Same move (P0) |
| C6 | Guest cloud-init templates bake Hyper-V specifics: `hv-kvp-daemon` + `hypervkvpd` symlinks + Time-Sync integration service; `finalize-template.sh` asserts `hv-kvp-daemon` | `spec/artifacts/*-template.user-data.yaml.template`, `scripts/guest/finalize-template.sh` | Per-provider cloud-init fragments (P4) |
| C7 | `.mshome.net` DNS-suffix convention in `app/guest_adapter.go`, `smbmount`, `guest/sshconfig.go` | several | Provider supplies the suffix (or IP-only) (P2) |
| C8 | `cmd/asb/commands.go runPS` (`asb host diag`) — Windows networking diagnostics, plus `scripts/repair-egress.ps1` | `cmd/asb/commands.go` | Keep; explicitly a Windows host-OS feature (P3) |
| C9 | E2E harness calls pwsh/Hyper-V directly (`internal/e2e/e2e.go` `cleanOrphanVMs`, `SandboxMgmtIP`; `cmd/asb-e2e/*`) | `internal/e2e`, `cmd/asb-e2e` | Parametrise behind provider calls (P5) |
| C10 | Host-OS services (DPAPI secrets, SMB/MPR mount, elevation token, `CreateFile` lock, windows-tagged `hostgit.go`, ssh.exe path) | build-tagged files | These are the **host-OS axis**, not the hypervisor axis — build tags stay; add missing Linux counterparts in the Linux plan (P3 gates compilation) |

### 2.4 What is already provider-agnostic (do not touch)

- **Guest channel** (`internal/guest`): SSH/SFTP client + invocation shapes + ssh-config rendering. The single dependency-injection point for IP resolution is `GuestAdapter.ResolveIP`.
- **Gateway/sandbox configuration** (`internal/gateway`, `internal/sandbox`): renderers (allowlist, DNS, secret include, CA), validate-before-swap push discipline, readiness checks — all execute *inside the guest* over SSH.
- **`internal/create` pipeline**: 12 checkpointed steps consuming its own interfaces (`HypervDeps`, `GuestDeps`, `GatewayDeps`, …). `HypervDeps` (pipeline.go:135) is already the de-facto provider contract for the create path.
- **Secrets/allowlist logic**, `iso9660` builder, `network` (netplan renderers + octet allocator), `state` schema/store, `config`/`agents`/`firstrun`, sync (git bundles over SSH).
- Exit-code contract (`internal/cli`): 3 platform, 4 no-VM-runtime, 5 not-elevated — keep semantics, rename meanings to "no provider".

---

## 3. The abstraction

### 3.1 Two orthogonal axes — don't conflate them

```
Host OS axis   (build tags, compile-time):  windows | linux | darwin
  └─ secrets crypto, file locking, elevation, git plumbing, ssh path, mount
Hypervisor axis (interface, run-time):      hyperv | libvirt (+ future)
  └─ VM lifecycle, networks, egress ACLs, disks, IP discovery
```

`internal/hyperv` currently mixes both axes (it is both "Hyper-V driver" *and* "artifact loader", and its scripts touch Windows networking). The refactor separates: hypervisor axis → provider interface; host-OS axis → build-tagged platform services (mostly already build-tagged).

### 3.2 Contracts package: `internal/virt`

New leaf package `internal/virt` (no deps except stdlib) — a *contracts* package is needed because `internal/hyperv` cannot implement an interface defined in `internal/app` (import cycle). `internal/hyperv` and the future `internal/libvirt` both import `internal/virt`; `internal/app`/`internal/vmfactory`/`internal/create` consume the interface.

```go
// Package virt defines the virtualisation contracts for asb backends.
package virt

type VMState string // running | stopped | paused | saved | unknown

type VMInfo struct {
    Name      string
    Found     bool
    State     VMState
    IP        string // management-network IP; "" when unresolved
    IPChecked bool
}

// NICSpec is one network interface. Network is a provider-scoped network name.
// MAC "" = let the provider generate (Hyper-V today); explicit MAC for libvirt.
type NICSpec struct{ Network, MAC string }

type VMSpec struct { // covers build-template AND sandbox/gateway clone
    Name             string
    SourceDisk       string // differencing/overlay parent (template or base disk)
    SourceDiskSize   int64  // clone disk virtual size (contract: >= parent size)
    SeedISO          string // cidata ISO to attach, "" for seedless clones
    MemoryBytes      int64
    CPUs             int64
    NICs             []NICSpec // order matters: mgmt, private, (gateway: egress)
    StartTimeout     time.Duration
}

// NetworkPlan: PrivateNetwork is per-sandbox (isolated), EgressNetwork is
// shared (NAT to internet) with the host reachable at HostIP on EgressCIDR.
type NetworkPlan struct {
    PrivateNetwork string
    EgressNetwork  string
    EgressCIDR     string // 192.168.64.0/24
    HostIP         string // 192.168.64.1
}

// EgressSpec is the full input set for the hypervisor-enforced firewall.
// THE POLICY (4 rule sections) IS PART OF THE CONTRACT, documented below;
// each backend owns its own rendering (PowerShell ACLs / nwfilter XML).
type EgressSpec struct {
    SandboxVM      string
    GatewayVM      string
    PrivateNetwork string
    GatewayPrivIP  string // 10.42.N.2
    EgressNetwork  string
    EgressCIDR     string
    HostIP         string
    HostServicePorts []int
}

type DiskInfo struct {
    VirtualSize int64
    Parent      string // backing/parent disk path, "" if none
}

type Provider interface {
    // --- availability & inventory ---
    Probe(ctx context.Context) error                       // was ProbeHyperV
    VMExists(ctx context.Context, name string) (bool, error)
    GetVMState(ctx context.Context, name string) (VMState, error) // single-VM gate: resize, WaitVMRunning, sync StopAll
    ListVMs(ctx context.Context, prefix string) ([]string, error) // sweep/orphans
    SnapshotVMs(ctx context.Context, names []string) (map[string]VMInfo, error) // batch; VMsRunning derives from this

    // --- lifecycle ---
    StartVM(ctx context.Context, name string) error        // start + bounded wait
    StopVM(ctx context.Context, name string) error         // graceful, then force
    DestroyVM(ctx context.Context, name string) error      // force stop + remove (failTemplate, orphans)
    TeardownSandbox(ctx context.Context, sandboxVM, gatewayVM, privateNetwork string, graceSeconds int) error
    ApplySizing(ctx context.Context, vm string, cpus, memoryBytes int64, diskPath string, diskBytes int64) error

    // --- creation ---
    CreateVM(ctx context.Context, spec VMSpec) error       // differencing disk + VM + NICs [+ seed ISO] + start + wait

    // --- networking ---
    EnsureNetwork(ctx context.Context, plan NetworkPlan) error
    ReconcileHostNetwork(ctx context.Context, plan NetworkPlan) error
    ApplyEgressPolicy(ctx context.Context, spec EgressSpec) error
    GetVMIP(ctx context.Context, name string) (string, error)   // management IP (KVP today / lease file on libvirt)
    GetNicMAC(ctx context.Context, vm, network string) (string, error)

    // --- disks ---
    PrepareBaseDisk(ctx context.Context, src, dst string) error  // qcow2 -> backend disk (vhdx convert / qcow2 copy)
    EnsureWorkspaceDisk(ctx context.Context, vm, path string, sizeBytes int64) error
    DiskInfo(ctx context.Context, paths ...string) (map[string]DiskInfo, error)
    ResizeDisk(ctx context.Context, path string, sizeBytes int64) error // grow-only, contract
    DeleteCloneDisk(ctx context.Context, clonePath, templateDir string) error // parent-guarded delete
}
```

Notes on the shape:

- **One interface, ~20 methods.** It mirrors `hyperv.Service` 1:1 today, so Hyper-V implementation is nearly mechanical. Splitting into role interfaces is deferred until a second backend chafes (YAGNI).
- `CreateVM` **unifies** `create-vm.ps1` (clone) and `build-template.ps1` (template + seed ISO): both are "differencing disk from parent + define VM + NICs (+ ISO) + start + wait". `vmfactory.Builder` remains the orchestrator (hashes, seed ISO content, WaitSSH/WaitCloudInit/finalize, build-info) — only the mechanics move into the backend.
- `GetDefaultSwitchHostIP` and `ConnectNic` have **no callers** outside `internal/hyperv` — drop them (delete or keep as unexported test helpers).
- `Runner()` disappears from the public surface. Every `Runner().Run` call site (C2, C3) becomes a provider method. *No new inline-PowerShell sites are allowed outside `internal/hyperv`.*
- `ResizeDisk` contract: **grow-only** (error on shrink) — today enforced by callers; move into both backends so it can't regress. Cheap to enforce on libvirt (`qemu-img resize` refuses shrink without `--shrink`).
- `DeleteCloneDisk` contract: refuse unless the disk's parent is a template disk under `templateDir` (today's `Get-VHD .ParentPath` guard).
- `PrepareBaseDisk`: the *download + SHA256 verify* of the Noble qcow2 stays in `vmfactory` (network, provider-neutral); only the *conversion* becomes provider work (Hyper-V: `qemu-img convert -O vhdx` + sparse flag; libvirt: pass-through/copy as qcow2).

### 3.3 The egress policy is contract, not code

`ApplyFirewall`'s four rule sections (from `apply-firewall.ps1`) become **documented contract requirements** that every backend must enforce, verified by the contract tests (§3.5):

| Section | NIC | Required policy (weights today) |
|---|---|---|
| S1 | sandbox · private net | deny all; allow out TCP→`GatewayPrivIP`:3128 stateful; allow out UDP→`GatewayPrivIP`:53 stateful |
| S2 | sandbox · mgmt net | allow in; allow out DHCP broadcast only; **deny all other out** (closes proxy bypass) |
| S3 | gateway · mgmt net | same as S2 |
| S4 | gateway · egress net | allow in; allow out internet; **deny out to `EgressCIDR`** (isolate host vNIC + peer gateways) **except** TCP to `HostIP` on `HostServicePorts`; floor deny |

Anti-spoofing is a new requirement the Hyper-V backend gets implicitly (extended ACLs bind to the vNIC) and libvirt gets explicitly via `clean-traffic` + static IPs — see Linux plan §4.

Rule *content* stays backend-owned: Hyper-V keeps `apply-firewall.ps1`; libvirt renders nwfilter XML. The Go interface passes only names/IPs/ports.

### 3.4 Provider selection & gating

- `app.Env` gains provider resolution: Windows → `hyperv` (probe `Get-VM`); Linux → `libvirt` (probe system daemon + `/dev/kvm`). `ASB_PROVIDER=hyperv|libvirt` overrides (useful for tests).
- Marker file `.hyperv-available.json` → `.vmruntime.json` `{"provider": "hyperv"}` (regenerated on probe; ignore old name).
- `GuardPlatform` becomes provider availability + host-OS support per *verb*; exit codes unchanged (3 unsupported platform, 4 probe failed, 5 not elevated). Linux elevation = membership of the `libvirt` group (see Linux plan §6.2).

### 3.5 Per-provider guest provisioning fragments (C6)

The cloud-init user-data templates gain per-provider fragments selected by `vmfactory.Builder` (it knows which backend it builds for). Using the existing `{{include:...}}` expander mechanism — no new machinery:

```
spec/artifacts/cloud-init/packages.hyperv.yaml   (hv-kvp-daemon, hypervkvpd symlinks, time-sync)
spec/artifacts/cloud-init/packages.libvirt.yaml  (qemu-guest-agent)
```

`finalize-template.sh` gains a parameter (or provider-selected variant) for the guest-agent assertion; the seedless-clone invariant (`cloud-init clean --logs --machine-id`) is unchanged. Everything policy-related in the templates (squid/dnsmasq config, proxy env, placeholder env, IPv6-off sysctls, toolchain) stays shared.

### 3.6 Contract tests — the drift guard

New `internal/virt/virttest` package (or `testkit/`) with an interface-conformance suite run against a **live** backend, gated by env (`ASB_CONTRACT_TEST=1`):

- lifecycle: create from backing disk with N NICs, start/stop/state/snapshot, destroy, sizing, resize grow-only rejection, DeleteCloneDisk guard rejections;
- egress *behaviour* from **inside** the guest (the assertions the e2e network suite already uses): `dig @8.8.8.8` dropped, allowlisted DNS OK, non-allowlisted → NXDOMAIN, proxy 403/200 cycle. These reuse the existing e2e helpers over the SSH channel.

Both `hyperv` and `libvirt` must pass the same suite. This is what keeps the two backends honest over time and doubles as the Linux port's acceptance harness.

---

## 4. Refactor phases

Each phase is 1–3 small PRs, ends with the full test suite green on Windows, and leaves `go vet`/build clean. Phases P0–P2 are pure refactors (no behaviour change); P3–P5 prepare for and then prove the second backend.

**P0 — Unhook the artifact loader (C4, C5)**
- Move `LoadScript`/`ScriptLoader`/`SetLoader` from `internal/hyperv` to `internal/artifacts` (`artifacts.Script(name)`).
- Re-wire `app/env.go`; update `app/guest_adapter.go`, `sandbox/proxy.go` push paths, `vmfactory` (it also calls `hyperv.LoadScript` for `create-vm.ps1`/`build-template.ps1` — becomes provider-internal in P1).
- `internal/hyperv` keeps an internal copy for its own scripts.
- Checkpoint: `grep -r "hyperv.LoadScript"` outside `internal/hyperv` returns nothing; all tests green.

**P1 — Contracts package + backend completeness (C2, C3)**
- Add `internal/virt` (types + `Provider`).
- `hyperv.Service` implements `Provider`: mostly signature alignment; add `DestroyVM`, `ListVMs`, `PrepareBaseDisk`, `DiskInfo`, `DeleteCloneDisk`, `CreateVM` (wrap `create-vm.ps1`/`build-template.ps1` — the two scripts can stay separate internally, chosen by `SeedISO != ""` or an explicit flag on `VMSpec`).
- Move the 6 inline-PS `vmfactory` sites and `app.teardownOrphanVMs` into `hyperv.Service` methods; `vmfactory.Builder.Hyperv` becomes `virt.Provider` (still constructed as `*hyperv.Service`).
- Checkpoint: `grep -n "Runner()" internal/vmfactory internal/app` → no hits (except maybe tests); tests green.

**P2 — Consumers depend on the interface (C1, C7)**
- `app` + `cmd/asb`: replace all `*hyperv.Service` fields/params with `virt.Provider`; `Env.NewHyperVService()` → `Env.VMRuntime()`; `create.HypervDeps` stays (it's the pipeline's vocabulary) but is now backed by the provider adapter in `create_wiring.go` — or collapses onto `virt.Provider` if `HypervDeps` is expressible over it after P1 (`CloneSandbox`/`CloneGateway`/`WaitVMRunning` close over pipeline names, so a thin adapter is the likely shape; delete `HypervDeps` only if the signatures align).
- `.mshome.net` fallback strings come from the provider (e.g. `DNSDomain() string`; libvirt returns its mgmt-network domain).
- Checkpoint: `grep -rn "internal/hyperv" --include=*.go` → only `app/env.go` + the `cmd/asb` construction sites + tests + `internal/e2e`.

**P3 — Host-OS axis hard gate (C8, C10)**
- Cross-compile gate in CI: `GOOS=linux go build ./...` must succeed. Add missing `*_other.go`/`_linux.go` stubs: `hostgit` (its git plumbing is plain `exec git`, but the file also carries hyperv-axis calls — `RunFlow.StopAll` — so untag only after P2 has moved those onto the provider, else stub the remainder), lock (`flock`), elevation (returns false), secrets (stub or age — real impl comes with the Linux plan), smbmount (returns "unsupported" error).
- `asb host diag` / natfix: guarded as Windows-only verb behind the platform gate (exit 3), doc'd.
- Checkpoint: cross-compile green in CI; Windows e2e green.

**P4 — Per-provider guest fragments (C6)**
- Split cloud-init package lists + finalize assertion per provider (§3.5); Hyper-V behaviour byte-identical (verify via template hash tests).

**P5 — Contract suite + e2e parametrisation (C9)**
- Implement `virttest` contract suite; wire it for Hyper-V (env-gated, runs in the elevated e2e job).
- Parametrise `internal/e2e`/`cmd/asb-e2e` pwsh bits (`cleanOrphanVMs`, `SandboxMgmtIP`) behind the provider so the harness can later run with `ASB_PROVIDER=libvirt`.
- Checkpoint = **definition of done for this plan**: `go build ./...` on windows+linux; contract suite green on Hyper-V; no production code outside `internal/hyperv` touches PowerShell; `internal/create`, `guest`, `gateway`, `sandbox` unchanged in behaviour.

---

## 5. Deliberately NOT abstracted (YAGNI ledger)

| Concern | Decision | Revisit when |
|---|---|---|
| Guest SSH/SFTP channel, invocation shapes | Already neutral — no changes | — |
| Gateway/sandbox renderers, readiness | Already neutral | — |
| ISO generation | Already neutral (`iso9660`) | — |
| `state.vms.vSwitch` field name | Keep (cosmetic; migration cost > value) | If schema migrates for other reasons |
| SMB mount | Windows-only host-OS feature; Linux gets its own story (Linux plan §6) | Linux M4 |
| Time sync mechanics | Not in provider interface: cold-start `date -u -s` push + `htpdate` are universal; Hyper-V Time Sync / kvm-clock are warm-start niceties | If clock drift appears in practice |
| Role-interface split of `Provider` | One interface for now | Second backend feedback (Linux M2) |
| macOS | Out of scope; abstraction keeps `VMSpec`/`EgressSpec` OS-free | Linux backend stable |

---

## 6. Risks & mitigations

| Risk | Mitigation |
|---|---|
| `Provider` drifts Hyper-V-shaped (e.g. "switch" vocabulary, NetNat assumptions) | Contract docs on the interface (§3.3 policy table, §3.2 method contracts); contract tests assert *behaviour*; libvirt backend reviewed against the docs in Linux M1–M2 |
| Fat interface grows per-backend quirks (optionals that only one backend supports) | Rule: every method must be implementable by *both* backends; if not, it's platform code, not provider code. `GetDefaultSwitchHostIP`/`ConnectNic` dropped as precedent |
| Refactor breaks the hot-path spawn budget (`SnapshotVMs` exists to batch one pwsh spawn) | Keep batching semantics in the interface contract; libvirt has no spawn cost anyway |
| `create.HypervDeps` vs `virt.Provider` duplication | Collapse onto `virt.Provider` in P2 where expressible; keep the `create_wiring.go` adapter thin |
| Template fragment split changes Hyper-V template bytes | P4 verified by hash: rendered user-data for Hyper-V must be byte-identical pre/post |
| Long-lived branch / big-bang temptation | Phased PRs, each green; P0–P2 are mechanical and reviewable |
| Tests that stub the runner binary (`SetRunnerBinaryForTests`) keep passing while semantics change | Keep those tests at the `hyperv` layer; add interface-level tests in `virttest` |
