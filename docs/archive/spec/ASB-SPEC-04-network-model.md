# ASB-SPEC-04: Network Model

> Archived development record. This is not a current plan or setup guide.
> See the [current documentation](../../README.md).

## Topology

```
                    ┌────────────────────────┐
   10.42.N.0/24     │  gateway VM            │  egress NIC (192.168.64.N/24)
 ┌─Internal vSwitch─┤  privnet=10.42.N.2     ├─asb-egress──→ host vNIC 192.168.64.1
 │  asb-net-<id>    │  squid :3128 (privnet) │              └→ New-NetNat → internet
 │                  │  dnsmasq :53           │
 │ 10.42.N.10       │  mgmt NIC: Default Sw. │  (management-only)
 └─sandbox VM───────┴────────────────────────┘
   privnet NIC (10.42.N.10, gw=10.42.N.2, dns=10.42.N.2)
   mgmt NIC: Default Switch (DHCP; .mshome.net hostname; host↔guest SSH/SMB)
```

The sandbox has TWO NICs; the gateway has THREE. All sandbox egress not destined for the gateway
is dropped at the hypervisor (§hyperv-firewall) — except the profile's `directAllow` targets,
which the sandbox private NIC admits as per-(ip, port) TCP allows. Those flows ride the same
gateway FORWARD/MASQUERADE path as the proxy's own upstream traffic (the gateway sees them as
ordinary forwarded packets; the DNS REJECT for forwarded port 53 stays). The gateway's egress NIC rides the CLI-owned
Internal vSwitch `asb-egress` + `New-NetNat` path, whose static host vNIC IP (`192.168.64.1`)
never drifts. Gateway egress IP `192.168.64.<N>` (N = the sandbox's octet).

## Guest interfaces (netplan)

All netplan files 0600; pushed by stage→mv→chmod (§guest-channel). Applies are DETACHED:
`sudo systemd-run --collect --quiet --no-block --unit=<transient> netplan apply` — a synchronous
apply restarts systemd-networkd and tears down the control channel NIC mid-exec. After a detached
apply, re-resolve the management IPv4 from `Get-VMNetworkAdapter` before every SSH attempt (the
Default-Switch DHCP lease changed during the PoC), then poll in-guest for the expected route/IP
(bounded ~60 s). Never reuse the pre-apply management address.

Byte-exact YAML shapes (interface name, then `match: macaddress: <colon-lowercase-mac>`,
`set-name: <name>`):

- **privnet** (sandbox AND gateway):
  ```yaml
  network: {version: 2, ethernets: {privnet: {match: {macaddress: M}, set-name: privnet,
    dhcp4: false, addresses: [<ip>/24], routes: [{to: default, via: <gw>}],      # sandbox only
    nameservers: {addresses: [<gw>]}}}}                                          # sandbox only (gateway: none)
  ```
- **egress** (gateway): same preamble (`match: {macaddress: M}`, `set-name: egress`),
  `dhcp4: false`, `mtu: 1360`, `addresses: [192.168.64.N/24]`,
  `routes: [{to: 0.0.0.0/0, via: 192.168.64.1, metric: 50}]`,
  `nameservers: {addresses: [1.1.1.1, 8.8.8.8]}` (MAP form — netplan's schema requires it).
- **management NIC** — BAKED into each template as a clone-stable name match: sandbox
  `/etc/netplan/01-asb-sandbox.yaml`; gateway `/etc/netplan/01-asb-gateway.yaml`. Both match
  only `eth0`, use DHCP, and are optional. The gateway file additionally carries
  `dhcp4-overrides: {use-routes: false, use-dns: false}`. Do not match `e*`: that overlaps the
  post-clone MAC-pinned private/egress definitions. [POC: the first NIC stays `eth0` on clones.]
  The egress NIC's metric-50 default route (above) then beats eth0's routeless DHCP without any
  post-clone netplan work: no sentinel protocol, no detached apply at create, no route polling
  for the deprio itself (the egress route-settle poll after the egress push remains).

MAC normalisation: Hyper-V reports 12 unseparated hex chars (`00155D012345`); normalise to
colon-lowercase (`00:15:5d:01:23:45`) for netplan match and guest scripts.

## Management-IP resolution (host → guest dial contract, 2026-10-09 incident)

The host-reachable mgmt IPv4 comes from `Get-VMNetworkAdapter.IPAddresses` — populated by the
GUEST's `hv-kvp-daemon` over the vmbus KVP channel (both templates bake the daemon + a
restart-policy drop-in, §21 2026-10-09). Resolution rules (normative):

- **Default Switch ONLY**: every resolver (`hyperv.SnapshotVMs`, `hyperv.GetVMIP`) filters
  `SwitchName -eq 'Default Switch'`. Adapter enumeration order is NOT stable across a
  stop/start cycle; an unfiltered first-IPv4 can return the privnet `10.42.N.x`, which the
  host cannot route (run-11 e2e lesson; `internal/e2e.SandboxMgmtIP` filters the same way).
- **NO privnet dial fallback**: the state-recorded `VMRef.IP` is the privnet address (the
  squid/secret-include ACL target) — NEVER a dial target. A KVP miss (dead daemon, IP not
  yet reported) ERRORS with the remediation instead of falling back: a fallback turns a
  resolution failure into a silent ~75 s connect timeout (2026-10-09: `ssh: connect to host
  10.42.3.10 port 22: Connection timed out`).
- **Dead-daemon signature**: `hv vm show` shows Key-Value Pair Exchange "No Contact" + empty
  `Ips` on BOTH adapters. A stop/start does NOT revive it (the unit's failure races repeat on
  the fresh boot); recovery = fix the daemon in-guest or delete→new recreate.

## Guest routing after boot (apply-egress-masquerade.sh — gateway, root, positional arg
`<egressMAC>`)

1. Resolve the egress interface by MAC (its name may not have settled).
2. iptables: flush POSTROUTING; `-t nat -A POSTROUTING -o <egress> -j MASQUERADE`; FORWARD
   privnet→egress ACCEPT + egress→privnet ESTABLISHED,RELATED ACCEPT.
3. INPUT lockdown on the egress NIC (defense-in-depth for the host-only /24): accept DHCP
   client replies (udp 67→68) + ESTABLISHED,RELATED, then DROP; FORWARD drop
   non-established packets into the gateway.
4. MSS clamp: `-t mangle -A FORWARD -o <egress> -p tcp --tcp-flags SYN,RST SYN -j TCPMSS --clamp-mss-to-pmtu`.
5. `netfilter-persistent save` (runcmd never fires on clone boots; rules must persist).

Template bakes: the privnet INPUT ACCEPTs (3128/tcp, 53/udp), `netfilter-persistent save`, the
clone-stable gateway management netplan, and the gateway's `/etc/hosts` entry (below). Squid binds 0.0.0.0:3128 (the
INPUT lockdown on the egress NIC confines it to the privnet plane). MASQUERADE is NOT baked (the
egress NIC doesn't exist at template-build time).

## Netplan NIC-availability note

Clones get their NICs cold-attached BEFORE first boot, so every interface exists when the first
netplan applies. If a NIC is ever found missing at apply time (unexpected boot ordering), add
`optional: true` to that interface's netplan entry — networkd will not block boot waiting for
it. The egress route-settle poll (§guest-channel) is the safety net either way.

## Host-services addressing

- `host.agent-sbx.internal` is a CONSTANT: the template bakes it into the gateway's
  `/etc/hosts` → `192.168.64.1` (glibc/Squid consult hosts before DNS, so Squid's gateway→host
  hop uses the static, never-drifting egress address). The sandbox resolves the same name via
  the gateway's dnsmasq, which — with `no-hosts` ABSENT now that /etc/hosts is a constant —
  simply serves that one baked entry upstream-free. There is NO per-sandbox dnsmasq include,
  NO /etc/hosts rewrite dance, and NO dnsmasq/squid restarts for name records.
- All host services are gateway-path (§config-and-agents): sandbox→Squid (privnet)→host
  (192.168.64.1). The `direct.` hostname does not exist; NO_PROXY is the fixed
  `localhost,127.0.0.1`.

## Host-side network scripts (artifacts/scripts/hyperv/, positional-args, idempotent)

| Script | Purpose |
|---|---|
| `ensure-network.ps1 <privateSwitch> <egressSwitch> <hostIp> <cidr> <natName>` | per-sandbox Internal vSwitch + shared egress vSwitch + static host IP + NetNat, ONE invocation (idempotent; 30 s bounded vNIC wait; clear-then-add IP) |
| `reconcile-host-nat.ps1 <egressSwitch> <hostIp> <cidr> <natName>` (4 args — egress switch only) | repair path: re-assert IP; remove orphan/duplicate NetNats whose prefix OVERLAPS with a different name; recreate our NAT if missing/wrong prefix |
| `create-vm.ps1` / `build-template.ps1` / `teardown-sandbox.ps1` | §vm-factory |
| `teardown-sandbox.ps1 <sandbox> <gateway> <privateSwitch> <grace>` | delete flow: both VMs (graceful→force) + private vSwitch, one invocation |
| `ensure-workspace-disk.ps1 <vm> <vhdx> <sizeBytes>` | New-VHD dynamic if absent + SCSI attach if not attached |
| `get-default-switch-host-ip.ps1` | echo IPv4 of `vEthernet (Default Switch)` (kept as an embedded artifact; no production caller — the Go `GetDefaultSwitchHostIP`/`ConnectNic` methods were dropped in the 2026-10 hypervisor-abstraction refactor) |
| `get-nic-mac-address.ps1 <vm> <switch>` | echo MAC ('' if none) |

## Egress uplink (single strategy)

```
EnsureHostUplink:     ensure-network.ps1 (whole stack, one invocation)
ReconcileHostUplink:  reconcile-host-nat.ps1
EgressNetplan:        static shape above
EgressLockdown:       apply-firewall.ps1 (section 4 carries the host-service per-port allows to 192.168.64.1)
EgressVSwitchName:    asb-egress
```
