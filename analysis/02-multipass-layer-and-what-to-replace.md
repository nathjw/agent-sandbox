# 02 — The Multipass Layer (what it does today, what Go must replicate)

Source: `Claude.Sbx.Cli/Services/Vm/MultipassService.cs` (885 lines), `MultipassTimeoutPolicy.cs`,
`Steps/Vm/Create/CloneVmsStep.cs`, `SandboxConstants.cs`, `VmNames.cs`, `CidrAllocator.cs`.

## Role today

Multipass is used as (a) an Ubuntu 24.04 image factory + VM lifecycle engine on Windows, and
(b) the in-guest command/file channel. Everything else (NICs, disks, switches, ACLs) is Hyper-V
cmdlets via PowerShell. Key insight for the port: **Hyper-V services never touch multipass** —
`HyperVNetworkService`/`HyperVVmService` are pure PowerShell. The coupling is:

1. VM creation: `multipass launch --name <golden> --cloud-init <yaml> --cpus --memory --disk --image noble`
2. Clone: `multipass clone <golden> --name <new>` (source must be Stopped)
3. Sizing: `multipass set local.<vm>.cpus=N|memory=N|disk=N` (target must be Stopped; disk grow-only)
4. Config get: `multipass get local.<vm>.cpus` (works Running or Stopped)
5. Lifecycle: `start/stop/delete/purge/list --format json/info <vm> --format json`
6. Exec: `multipass exec <vm> -- <cmd>` (also streaming variant for log tails)
7. Transfer: `multipass transfer <host> <vm>:<path>` and reverse (with size-verify on pull)
8. Cloud-init wait: `IMultipassCloudInitWaiter` polls `cloud-init status --wait` in-guest
9. Availability probe + not-installed exit code 4.

## The exact multipass command surface used

| Operation | Invocation |
|---|---|
| launch golden | `multipass launch noble --name <golden> --cpus <n> --memory <m> --disk <d> --cloud-init <tmpfile>` (cloud-init file is written to temp, deleted after) |
| clone | `multipass clone <golden> --name <new>` |
| set cpu/mem/disk | `multipass set local.<vm>.cpus=N` etc. (Stopped required) |
| get config | `multipass get local.<vm>.cpus` |
| list | `multipass list --format json` → `{"list":[{name,state,ipv4,...}]}` |
| info | `multipass info <vm> --format json` → `{"info":{"<vm>":{state,ipv4[],image_release}}}` (different envelope!) |
| start/stop/delete | `multipass <verb> <vm>` |
| purge | `multipass purge` |
| exec | `multipass exec <vm> -- <args...>` |
| transfer | `multipass transfer <hostPath> <vm>:<guestPath>` (both directions) |
| utilisation | `multipass info` memory/disk usage fields (`VmResourceUtilisationParser`) |

Timeout policy per verb exists (`MultipassTimeoutPolicy`) — Go should keep a per-verb timeout map.

## Names & addressing (must match exactly — state on disk uses them)

- Sandbox VM: `claude-sbx-<id>` (with per-create random suffix: `claude-sbx-<id>-<6hex>` to avoid
  stale `.mshome.net` DNS records)
- Gateway VM: `claude-gw-<id>` / `claude-gw-<id>-<suffix>`
- Goldens: `claude-sbx-golden` (2 GiB mem / 15G disk), `claude-gw-golden` (2 GiB / 8G / 2 cpus —
  gateway sizing inherited by clones; orchestrator never resizes the gateway)
- Per-sandbox Internal vSwitch: `claude-net-<id>`
- Per-sandbox subnet: `10.42.<N>.0/24` where N = allocated octet [2..254] (1 reserved; see below)
  - sandbox VM static IP `10.42.N.10`, gateway `10.42.N.2`
- Shared egress NAT net: `192.168.63.0/24`, host vNIC `192.168.63.1` (fixed, CLI-owned),
  gateway's egress IP `192.168.63.<N>` (reuses the sandbox's octet; range [2,254] enforced)
- vSwitch names: `claude-egress` (NAT topology), `egress-ext` (external topology)
- Host NAT name: `claude-sbx-egress-nat`
- Defaults: sandbox 8 cpu / 16G mem / 50G disk / 50G workspace disk; gateway 2 cpu / 2G mem / 8G disk
- Gateway disk contract: 8G disk − 2500 MB headroom ⇒ 1.5 GB squid cache fits (see 01)

## State store

`VmStateStore` persists per-sandbox state JSON under `~/.claude-sbx/vm-sandboxes/<id>/` — fields
include sandbox/gateway VM names (with suffix), workspace disk path, CIDR octet, NetworkType,
golden hash, provisioning status, SQL auto-start, chosen workspace. CidrAllocator delegates
"what's used" to the state store.

## What Go must build to replace multipass

The chosen strategy (to be refined): replicate the needed capabilities directly on Hyper-V —
no multipass at all:

1. **Golden image factory** — a one-time Ubuntu 24.04 VM created, cloud-init'd, generalized
   (stop), then used as a clone source. Options for Go:
   - (a) keep multipass ONLY as the image factory at build time (retire at runtime) — cheapest
     but user said remove multipass;
   - (b) drive Hyper-V directly: `New-VHD -ParentPath` differencing disk from a prepared base
     VHDX + `New-VM -Generation 2` + cloud-init NoCloud seed ISO (cidata), `Enable-VMIntegrationService`.
     This is the multipass-free path: **a base Ubuntu cloud image VHDX + per-VM NoCloud seed ISO +
     differencing disks replace launch+clone entirely.**
   - Clone = create a differencing VHD whose parent is the golden VHDX (seconds, no copy), or a
     full copy of the golden VHDX (`Copy-Item`) — differencing is what multipass's clone achieves.
2. **Guest exec/file channel** — multipass exec/transfer go over its own SSH; the CLI already has
   `SshGuestCommandRunner` and `SftpGuestFileTransfer` (used for `vm shell`/`vm code` paths) —
   the Go port should use SSH/SFTP directly for everything, dropping multipass exec/transfer.
3. **Sizing** — Hyper-V: `Set-VMProcessor -Count`, `Set-VMMemory`, `Resize-VHD` (grow-only) —
   replaces `multipass set`. Must be applied while Stopped (same constraint, so no flow change).
4. **list/info** — `Get-VM`, `Get-VMNetworkAdapter` (already partially what HyperVScripts do).
5. **cloud-init wait** — keep polling in-guest `cloud-init status --wait` via SSH.

Go port consequence: the whole `IMultipassService` surface becomes (a) Hyper-V VM management
(Go wraps PowerShell or uses Hyper-V WMI/CIM via PowerShell remoting-free local calls —
practically: emit PowerShell like today's HyperVScripts pattern) and (b) SSH/SFTP channel.

## Notes

- The golden VM is Stopped at the end of every build (clone precondition) — keep that invariant.
- Cloud-init on the golden runs during `multipass launch` (built-in cloud-init path). On the
  Hyper-V clone, the clone boots WITHOUT cloud-init (NoCloud seed only exists on the golden
  creation) — post-clone config is entirely orchestrator-pushed over SSH (netplan by MAC, CA,
  proxy config, etc.). That's already true today, so no behavioral change.
- macOS has a parallel PF-based backend (`MacOsPfNetworkBackend`) — excluded from port.
- `VmPlatformGuard` refuses non-Windows hosts early; port keeps that.
