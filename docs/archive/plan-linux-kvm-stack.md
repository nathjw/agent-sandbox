# Plan: Linux (Ubuntu) virtualisation stack for `asb`

> Archived development record. This is not a current plan or setup guide.
> See the [current documentation](../README.md).

**Status:** Draft for review · **Date:** 2026-10-11
**Prerequisite:** `docs/plan-hypervisor-abstraction.md` (phases P0–P3 must land first; this plan delivers the first second backend: **KVM + libvirt on stock Ubuntu 22.04/24.04 LTS**).

---

## 1. Goals & constraints

- Same product on a Linux developer workstation: VM-pair sandbox with **hypervisor-enforced deny-by-default egress**, gateway MITM proxy + header injection, disposable compute, persistent workspace disk.
- Target: **stock Ubuntu** (server or desktop, 22.04/24.04 LTS), no custom kernels, no out-of-repo binaries.
- Preserve all security invariants (§7). Reuse the existing guest stack — the VMs are already Ubuntu Noble; most of the system is untouched (§6).
- YAGNI: shell out to stable CLIs (`virsh`, `qemu-img`); no cgo; no second Linux backend.

## 2. Recommended stack

| Layer | Choice | Version (Ubuntu) | Hyper-V analog |
|---|---|---|---|
| Hypervisor | **KVM + QEMU** (`qemu-kvm`) | 22.04: QEMU 6.2 · 24.04: QEMU 8.2 | Hyper-V hypervisor |
| Control plane | **libvirt** (`libvirt-daemon-system`, `virsh`) via `qemu:///system` | 22.04: 8.0 · 24.04: 10.0 (modular daemons) | Hyper-V WMI/PowerShell |
| Go integration | **Shell out to `virsh`/`qemu-img`** + author domain/net/filter XML with pure-Go `libvirt.org/go/libvirtxml` (no cgo) | — | pwsh `Runner` |
| Egress enforcement | **libvirt nwfilter** per-interface filters (`virtnwfilterd`) + `clean-traffic` anti-spoof | in libvirt | `Add-VMNetworkAdapterExtendedAcl` |
| Networks | `asb-mgmt` (NAT, DHCP — like Default Switch), per-sandbox `asb-priv-<id>` (isolated), shared `asb-egress` (NAT, no DHCP) | in libvirt (`virtnetworkd`) | vSwitches + NetNat |
| Images | Immutable Noble **qcow2 base** + per-VM **qcow2 overlay** (`qemu-img create -b`) | qemu-utils | VHDX differencing disks |
| Guest first boot | **cloud-init NoCloud seed ISO** — reuse existing `internal/iso9660` + templates unchanged | cloud-init in cloud image | DVD seed ISO |
| Guest agent | **`qemu-guest-agent`** + the existing SSH/SFTP channel | stock | hv-kvp-daemon / ICs |
| Host↔guest files | **Keep the persistent workspace qcow2 disk** (exact VHDX parity). virtiofs deferred (§8) | — | workspace VHDX / SMB |
| Host secrets | **`age`** via Go lib `filippo.io/age`, keyfile `~/.asb/keys/age.key` (0600) | in Ubuntu repos | DPAPI |
| Boot firmware | **BIOS/SeaBIOS** (cloud images boot fine; no Secure Boot to disable) | — | Gen2 + SB off |
| Image tooling (debug only) | `virt-customize`/`virt-sysprep`/`virt-resize` — *not* required by the product flow | libguestfs-tools | — |

**Control-plane choice rationale.** ~20 provider operations map 1:1 onto stable `virsh` subcommands; the existing codebase pattern is exactly this (embedded scripts + positional args → embedded shell/Go + args). The official cgo binding (`libvirt.org/go/libvirt`) is complete but drags in `libvirt-dev`, version pinning and cgo builds for no benefit here. `digitalocean/go-libvirt` (pure-Go RPC) is the fallback if we later need an event loop; `go/libvirtxml` is pure Go and only *authors XML strings*, which is all we need. Firecracker/cloud-hypervisor rejected: not in Ubuntu repos, no managed networking/nwfilter, purpose-built kernels; the 5–15 s Ubuntu boot is fine for a workstation tool. LXD/Incus rejected: snap distribution, heavier abstraction. Raw QEMU rejected: re-implements tap plumbing, DHCP/DNS and per-VM filtering by hand — precisely what libvirt manages.

## 3. Network topology (mirrors Hyper-V exactly)

| Hyper-V | Linux | Addressing |
|---|---|---|
| `asb-net-<id>` private **Internal vSwitch** | libvirt **isolated network** `asb-priv-<id>` (no `<forward>`, no DHCP, **no `<ip>` element** — the host gets no presence on the sandbox's private net, matching the Hyper-V Internal vSwitch; reinforces I2) | 10.42.N.0/24 — sandbox `.10`, gateway `.2`, static via existing netplan push |
| `asb-egress` shared Internal vSwitch + **NetNat** | libvirt **NAT network** `asb-egress` (`<forward mode='nat'/>`, no DHCP, `<ip address='192.168.64.1'>`) | 192.168.64.0/24 — gateway egress `192.168.64.N` (static via netplan), host = `192.168.64.1` (**constants preserved**, incl. `/etc/hosts → host.agent-sbx.internal`) |
| Hyper-V **Default Switch** (mgmt) | libvirt **NAT network** `asb-mgmt` (with DHCP — this is the IP-discovery channel) | libvirt-managed subnet, e.g. 192.168.65.0/24 |

VMs: sandbox = `asb-mgmt` + `asb-priv-<id>` NICs; gateway = `asb-mgmt` + `asb-priv-<id>` + `asb-egress` NICs — identical to today's 2/3-NIC shape. Because the netplan push flow (MAC-matched, post-clone over SSH) is unchanged, and mgmt IPs come from DHCP on `asb-mgmt`, **the entire `create` steps `gateway-network`/`sandbox-config` run unmodified**.

**IP discovery** (`GetVMIP`): read libvirt's dnsmasq lease file for `asb-mgmt` (`/var/lib/libvirt/dnsmasq/asb-mgmt.leases`) or `virsh domifaddr --source lease`. No `.mshome.net` equivalent is needed; `Provider.DNSDomain()` returns "" on libvirt (dial by IP only, which is the primary path anyway).

**Egress enforcement** — one nwfilter per NIC role (parameters: `GATEWAY_IP`, `EGRESS_CIDR`, `HOST_IP`, ports, the VM's own IP for `clean-traffic`):

| Section (contract, abstraction plan §3.3) | nwfilter realisation |
|---|---|
| S1 sandbox·priv: deny all but gw:3128/tcp + gw:53/udp stateful | custom filter `asb-priv-sandbox`: `accept out tcp dstipaddr GATEWAY_IP dstportstart 3128`; `accept out udp dst GATEWAY_IP 53`; `accept in tcp src GATEWAY_IP srcportstart 3128 state ESTABLISHED`; `accept in udp src GATEWAY_IP srcportstart 53`; `drop all inout` last |
| S2/S3 mgmt NICs: in OK, out DHCP-only | `asb-mgmt`: `accept in all`; `accept out udp dstipaddr 255.255.255.255 dstportstart 67`; `drop out all` |
| S4 gateway·egress: internet out OK, `EGRESS_CIDR` isolated except `HOST_IP:hostServices` | `asb-egress-gw`: `accept in all`; `accept out tcp dst HOST_IP dport <p>` per host service (evaluated BEFORE the /24 deny — lower nwfilter priority value is evaluated first); `drop out to EGRESS_CIDR`; `accept out all` (gateway egress is default-allow, like Hyper-V weights 121 > 120 > 110 > 1) |
| Anti-spoof (new explicit requirement) | `<filterref filter='clean-traffic'><parameter name='IP' value='...'/></filterref>` + fixed MAC in domain XML — guest root cannot ARP/IP/MAC-spoof its way around the dst-IP rules |

Sketch (sandbox private NIC):

```xml
<interface type='network'>
  <source network='asb-priv-7'/>
  <mac address='52:54:00:xx:xx:xx'/>
  <filterref filter='asb-priv-sandbox'>
    <parameter name='GATEWAY_IP' value='10.42.7.2'/>
    <parameter name='IP' value='10.42.7.10'/>
  </filterref>
</interface>
```

Notes: nwfilter attaches to `type='network'`/`bridge` interfaces (our topology only) and instantiates rules in the **host** kernel at VM start — unreachable from the guest. On Ubuntu 22.04/24.04 the nwfilter backend is **iptables/ebtables** (nftables backend is still upstream-proposed); libvirt owns its own chains, so it coexists with docker/ufw — the backend must never flush global rules. Priorities map Hyper-V weights (lower nwfilter priority = evaluated first); contract tests assert the *effective* policy, not intermediate Hyper-V rule weights (e.g. the redundant stateful inbound allows under mgmt's allow-all). Guest-side defense-in-depth (IPv6 sysctl-off, `asb-guard.sh`, FORWARD dport-53 REJECT in `apply-egress-masquerade.sh`) is unchanged — it runs *in the gateway guest* (note for the port: that script flushes the **guest's own** nat POSTROUTING chain, not the host's — no conflict with rule 4's host-side "never flush global iptables").

## 4. Provider implementation map (`internal/libvirt`)

| Provider method | libvirt implementation |
|---|---|
| `Probe` | `virsh -c qemu:///system uri` OK **and** `/dev/kvm` readable **and** `virtnwfilterd` responsive (`virsh nwfilter-list`) |
| `VMExists` / `ListVMs` | `virsh list --all --name` (filter by `asb-` prefix) |
| `GetVMState` / `SnapshotVMs` | `virsh domstate`; batch = one `virsh list --all` + lease-file parse (no spawn-per-VM problem) |
| `StartVM` | `virsh start` + poll `domstate` (300 s, as today) |
| `StopVM` | `virsh shutdown` (agent) → 110 s → `virsh destroy` |
| `DestroyVM` | `virsh destroy` + `virsh undefine --nvram` (failure cleanup/orphans) |
| `CreateVM` | `qemu-img create -f qcow2 -b <SourceDisk> -F qcow2 <disk> <size>`; author domain XML (BIOS boot, `q35`, fixed cpu/mem, `<on_reboot>restart`, **no USB redirect/spice**, NICs + nwfilter filterrefs, seed ISO as SATA cdrom if set) → `virsh define` + `start` + wait |
| `TeardownSandbox` | `destroy`+`undefine` both VMs → `virsh net-destroy`/`net-undefine asb-priv-<id>` (shared nets stay) |
| `ApplySizing` | offline: edit domain XML (`virsh setvcpus --config`, `setmemory`, regenerate XML) |
| `EnsureNetwork` | `virsh net-define` (idempotent) `asb-priv-<id>` + first-run `asb-mgmt`/`asb-egress` definitions + `net-start`; **host IP on egress bridge is set by the network definition** (192.168.64.1) — no NetNat repair needed |
| `ReconcileHostNetwork` | re-assert net definitions exist/started (libvirt persists them; mostly a no-op — keep for contract parity + drift repair of our XML) |
| `ApplyEgressPolicy` | `virsh nwfilter-define` per role with rendered XML; filterrefs already in domain XML → `virsh update-device` if ports changed |
| `GetVMIP` | lease file / `domifaddr --source lease` for the `asb-mgmt` NIC |
| `GetNicMAC` | we **assign** MACs at clone time (deterministic `52:54:00:<hash>`); return from spec/state; query XML only as fallback |
| `PrepareBaseDisk` | copy/hardlink the verified qcow2 (or `qemu-img convert -O qcow2` to normalize); mark read-only |
| `EnsureWorkspaceDisk` | `qemu-img create -f qcow2` if missing + `virsh attach-disk --config` (virtio-blk) |
| `DiskInfo` | `qemu-img info --output=json` (virtual size, backing file; `--backing-chain` for parent lookups) — one invocation per path (qemu-img takes a single image) |
| `ResizeDisk` | `qemu-img resize <path> +N` grow-only (contract; qemu-img already refuses shrink without `--shrink`, so the guard is nearly free here) |
| `DeleteCloneDisk` | `qemu-img info` → parent must be a template qcow2 under `templateDir` → `rm` (guard identical to `DeleteCloneVhdx`) |

Storage: a libvirt **dir pool** at `/var/lib/libvirt/asb/{base,templates,clones,workspaces}` created by the installer. This sidesteps the classic `virt-aa-helper` AppArmor "Cannot access storage file" failure for home-dir paths; `~/.asb` remains the state/secrets/CA root, with disk paths recorded in `state.json` exactly as today.

## 5. Base image & templates

- **No conversion**: keep the verified `noble-server-cloudimg-amd64.img` (qcow2 despite the suffix) directly (skip `qemu-img convert -O vhdx`). Download + SHA256 logic in `vmfactory.EnsureBaseImage` is reused as-is; `PrepareBaseDisk` becomes a copy.
- Template build flow is unchanged: seed ISO (cidata) + `CreateVM{SourceDisk: base, SeedISO}` + `WaitSSH` + `WaitCloudInit` + `finalize-template.sh` + `StopVM` + build-info. The seedless-clone invariant (`cloud-init clean --logs --machine-id`) carries over verbatim; qcow2 overlays give the same ms-scale clone as differencing VHDXs.
- Cloud-init fragments per provider (abstraction plan §3.5): `packages.libvirt.yaml` installs `qemu-guest-agent`; `finalize-template.sh` asserts `qemu-guest-agent` instead of `hv-kvp-daemon`. Everything else in the templates (squid-openssl + ssl_bump, dnsmasq default-deny, placeholder env, samba share, IPv6-off, toolchain, `asb-htpdate`) is unchanged.
- Clock: kvm-clock + RTC at boot; cold-start `date -u -s @epoch` push and `asb-htpdate` remain the real mechanisms (Hyper-V Time Sync was only the warm-start nicety). Optionally `virsh set-time` via guest agent on warm start.

## 6. Host platform services on Linux (build-tagged counterparts)

| Service (Windows today) | Linux counterpart |
|---|---|
| DPAPI (`secrets/dpapi_windows.go`) | `secrets/crypto_linux.go`: `filippo.io/age` encrypt-to-keyfile; key `~/.asb/keys/age.key` 0600 generated at firstrun. Trust-model note: DPAPI binds to the Windows user; the age keyfile binds to *whoever can read the file* — acceptable parity, documented; optional gnome-keyring/systemd-creds hardening later |
| `lock_windows.go` (`CreateFile`) | `lock_linux.go`: `flock(2)` on `<state>.lock` |
| `elevation_windows.go` | `elevation_linux.go`: effective-user in `libvirt` group (getgroups) → false ⇒ exit 5 |
| `hostgit.go` (`//go:build windows`; git plumbing is plain `exec git`, but the file also carries hyperv calls — `RunFlow.StopAll`) | Untag → shared, or `hostgit_linux.go` clone — after abstraction P2 has moved the hyperv calls onto the provider |
| `launch.go` ssh (`C:\Windows\...\ssh.exe`, `UserKnownHostsFile=NUL`) | PATH `ssh`; `UserKnownHostsFile=/dev/null`; keep `ServerAliveInterval 30` (stateful ACL keepalive — now serves nwfilter conntrack entries) |
| `smbmount` (MPR) | No Linux mount at first: `asb mount`/`unmount` return a clear "not supported on Linux yet" (workspace access via `sync push/pull`, which is unchanged). virtiofs/SSHFS later (§8) |
| `install.ps1` | `install.sh`: apt deps (`qemu-kvm libvirt-daemon-system virtinst qemu-utils openssh-client git age`), check `/dev/kvm`, create `/var/lib/libvirt/asb` dir pool + define it, add user to `libvirt` group, drop binary in `~/.local/bin` |
| `asb host diag` / `repair-egress.ps1` | Not ported (Windows NetNat diagnostics); verb gated to exit 3 on Linux. Linux diag = `virsh net-dumpxml`/`nwfilter-list`/`iptables -L` wrappers added when needed |

## 7. Security invariant mapping (the acceptance table)

| # | Invariant | Linux mechanics |
|---|---|---|
| I1 | Egress denied at the hypervisor, guest-unreachable | nwfilter per-NIC filters instantiated by `virtnwfilterd` in host kernel at VM start; `clean-traffic` anti-spoof + static IPs |
| I2 | Only route out = gateway :3128/:53 | S1 filter on sandbox priv NIC; isolated priv network has no forward element |
| I3 | DNS default-deny, no bypass channel | dnsmasq include (unchanged) + S1 UDP/53→gw only + gateway's own FORWARD dport-53 REJECT (unchanged) |
| I4 | TLS always bumped (anti domain-fronting) | Squid `peek step1`/`bump all` + per-sandbox CA — unchanged, runs in gateway guest |
| I5 | Credentials never in a guest | age-encrypted host store → secret include pushed only to gateway → source-IP-scoped `request_header_add` (unchanged); placeholder env in sandbox template (unchanged) |
| I6 | Fail-closed everywhere | Template ships deny-all placeholder includes; validate-before-swap; readiness gate; `DeleteCloneDisk` parent guard — all unchanged |
| I7 | Disposable compute, persistent data | qcow2 overlay clones (ms) + persistent workspace qcow2 surviving `delete` |
| I8 | Cloud-init only at template build | Same seed-ISO/finalize mechanism, provider-neutral |
| I9 | Clone-stable networking | Static MACs assigned at define + MAC-matched netplan (unchanged) |
| I10 | One policy source, two enforcement points | Unchanged (renderers + `AllowlistHash`) |
| I11 | IPv6 can't reopen the channel | Guest sysctls unchanged; priv/mgmt networks are IPv4-only by construction (`<ip family='ipv4'>`) |
| I12 | Clock without NTP egress | htpdate via proxy + cold-start push (unchanged); kvm-clock baseline |
| I13 | Secrets never logged | Unchanged (fingerprints, staged 0600 pushes, redaction) |

## 8. What stays unchanged (the ~80%)

Guest OS (already Ubuntu Noble) · both cloud-init templates' policy content · squid/dnsmasq configs and the validate-before-swap push pipeline · CA generation + trust install · the entire SSH/SFTP channel and invocation shapes · sync (git bundles) · secrets/allowlist/DNS renderers and DoH/DoT guard · readiness checks (executed in-guest) · state/config/agents/firstrun/config-repo · e2e *assertions* (only the harness plumbing changes, abstraction plan C9) · `internal/iso9660`.

**Deferred (explicit YAGNI ledger):** virtiofs file sharing / `asb mount` on Linux (workspace disk + sync covers the workflow; revisit when a real user asks) · rootless `qemu:///session` (nwfilter unavailable there — system daemon is a hard requirement) · macOS backend (§10) · nwfilter nftables backend tracking (upstream proposal, not in Ubuntu yet) · `digitalocean/go-libvirt` event-driven control plane.

## 9. Risks & gotchas (with mitigations)

1. **`qemu:///system` is required** (nwfilter + managed networks are unavailable/permission-denied in session mode). Mitigation: installer joins `libvirt` group; `Probe` fails with actionable message if only session works; guard against the auto-spawning session daemon confusing diagnostics.
2. **AppArmor (virt-aa-helper)** denies non-standard disk paths → use the `/var/lib/libvirt/asb` dir pool (libvirt manages ownership); debug pattern `dmesg | grep DENIED`. Custom nwfilter XML is fine (not path-based).
3. **Modular daemons on 24.04** (`virtqemud`/`virtnetworkd`/`virtnwfilterd` socket-activated): `Probe` must check `virsh nwfilter-list`, not just `virsh uri`, so a missing `virtnwfilterd` fails loudly at exit 4 instead of mid-create.
4. **nwfilter is iptables/ebtables-backed on Ubuntu**; never flush global iptables (docker/ufw coexistence). Keep all rules inside libvirt-managed chains.
5. **Static-IP determinism**: `clean-traffic` gets explicit `IP` parameters (no ARP-learning window) because netplan pushes static IPs anyway.
6. **Backing-chain integrity**: base qcow2 and template qcow2s must be read-only and path-stable (libvirt records backing paths); `DeleteCloneDisk`/`SweepTemplates` guards port over via `qemu-img info`.
7. **QEMU CVE exposure**: unattended-upgrades on by default; disable unused devices in domain XML (no spice/USB redirection); the default-deny filter itself massively shrinks guest attack surface.
8. **Lease-file parsing**: libvirt lease files are a stable format but parse defensively (and fall back to `domifaddr`); never trust state-recorded privnet IPs (same rule as today's "no privnet fallback").
9. **CI with KVM**: contract tests + e2e need `/dev/kvm` — self-hosted runner (bare metal or nested-virt-enabled cloud host); GitHub hosted runners don't expose KVM reliably.
10. **Two backends, one workstation**: namespaced objects (`asb-priv-<id>`, `asb-sbx-*`, `asb-gw-*`) make libvirt objects coexist with unrelated user VMs; never `list --all` unfiltered outside the `asb-` prefix.

## 10. Milestones

| Milestone | Delivers | Gate |
|---|---|---|
| **M0** (from abstraction P3) | `GOOS=linux` compiles with stubs | cross-compile CI green |
| **M1** | `internal/libvirt`: Probe/VMExists/State/Start/Stop/Destroy/CreateVM + qcow2 disk ops, driven by `virttest` contract tests | contract suite green against local libvirt |
| **M2** | Networks + nwfilter (§3) + `GetVMIP`/`GetNicMAC` + `ApplyEgressPolicy`; in-guest egress assertions (dig/curl from inside sandbox) pass | contract egress tests green |
| **M3** | `asb build` + `asb new` end-to-end on libvirt (templates, seed ISO, netplan push, CA, allowlist, readiness) | create pipeline completes, status all-green |
| **M4** | `run`/`stop`/`start`/`sync`/`exec`/`status`/`resize`/`delete`; age secrets; ssh path; e2e harness on `ASB_PROVIDER=libvirt` | Linux e2e suite green |
| **M5** | `install.sh`, docs, exit-code/error polish, release | fresh-Ubuntu install → quickstart works |

macOS outlook: a future provider on Virtualization.Framework is plausible (VZ supports bridged/snapped networking and virtiofs) but has **no nwfilter equivalent** — egress ACLs would be host-side `pf` rules keyed to the VM's interfaces, i.e. a third enforcement implementation behind the same `ApplyEgressPolicy` contract. Revisit only after the Linux backend is stable; the abstraction already keeps `VMSpec`/`EgressSpec` OS-free.
