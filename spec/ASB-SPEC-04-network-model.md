# ASB-SPEC-04: Network Model

## Topology

```
                    ┌────────────────────────┐
   10.42.N.0/24     │  gateway VM            │  egress NIC (NAT: 192.168.63.N/24)
 ┌─Internal vSwitch─┤  privnet=10.42.N.2     ├─asb-egress──→ host vNIC 192.168.63.1
 │  asb-net-<id>    │  squid :3128 (privnet) │              └→ New-NetNat → internet
 │                  │  dnsmasq :53           │
 │ 10.42.N.10       │  mgmt NIC: Default Sw. │  (management-only)
 └─sandbox VM───────┴────────────────────────┘
   privnet NIC (10.42.N.10, gw=10.42.N.2, dns=10.42.N.2)
   mgmt NIC: Default Switch (DHCP; .mshome.net hostname; host↔guest SSH/SMB/RDP)
```

The sandbox has TWO NICs; the gateway has three (NAT topology) or four (external topology).
All sandbox egress not destined for the gateway is dropped at the hypervisor (§hyperv-firewall).

## Topologies (`vm new --network {nat|external}`, default nat; recorded in state; switch only
via `--recreate`)

- **nat** (default): gateway egress NIC on shared Internal vSwitch `asb-egress`; host vNIC
  `192.168.63.1` static (CLI-owned); `New-NetNat asb-egress-nat` bound to `192.168.63.0/24`;
  gateway egress IP `192.168.63.<N>` (N = sandbox octet). Drift-proof (host IP never changes).
- **external**: gateway egress NIC on shared External vSwitch `egress-ext` (CREATE-ONCE, bound
  to one physical NIC — explicit `--external-nic` or auto-detect the single connected physical
  adapter; zero or >1 candidates → error listing them; once created the binding is NEVER
  touched). Gateway gets a real LAN address via DHCP (MTU 1500, DNS from lease). PLUS a fourth
  NIC on `asb-egress` (static `192.168.63.<N>`, no default route, no DNS) used SOLELY for the
  gateway→host services hop; attached at create time always (hardware can't change warm).
  The `New-NetNat` is still created (shared, harmless) but unused for egress.
  **Security**: external exposes the egress NIC on the LAN; hardened guest-side by
  `apply-egress-masquerade.sh` (LAN-initiated INPUT DROP, no FORWARD through) + squid bound to
  privnet only + source-IP-scoped secret injection.

## Guest interfaces (netplan)

All netplan files 0600; pushed by stage→mv→chmod (§guest-channel); applies are DETACHED:
`sudo systemd-run --collect --quiet --no-block --unit=<transient> netplan apply` — a synchronous
apply restarts systemd-networkd and tears down the control channel NIC mid-exec. After a detached
apply, poll in-guest for the expected route/IP (bounded ~60 s).

Byte-exact YAML shapes (interface name, then `match: macaddress: <colon-lowercase-mac>`,
`set-name: <name>`):

- **privnet** (sandbox AND gateway):
  ```yaml
  network: {version: 2, ethernets: {privnet: {match: {macaddress: M}, set-name: privnet,
    dhcp4: false, addresses: [<ip>/24], routes: [{to: default, via: <gw>}],      # sandbox only
    nameservers: {addresses: [<gw>]}}}}                                          # sandbox only (gateway: none)
  ```
- **egress, NAT** (gateway): `dhcp4: false`, `mtu: 1360`, `addresses: [192.168.63.N/24]`,
  `routes: [{to: 0.0.0.0/0, via: 192.168.63.1, metric: 50}]`, `nameservers: [1.1.1.1, 8.8.8.8]`.
- **egress, external** (gateway): `dhcp4: true`, `mtu: 1500`, nothing else (lease supplies
  address/route/DNS).
- **hostsvc** (gateway, external only): `dhcp4: false`, `mtu: 1360`,
  `addresses: [192.168.63.N/24]` — NO default route, NO nameservers (only needs the connected
  /24 route to reach 192.168.63.1; a default route here could hijack the gateway's internet path).
- **eth0 deprio** (written by apply-egress-masquerade.sh when eth0 owns the default route):
  `/etc/netplan/91-eth0-deprio.yaml` with `dhcp4-overrides: {use-routes: false, use-dns: false}`;
  the SCRIPT WRITES ONLY and prints `DEPRIO_APPLY_REQUIRED=1|0`; the CLI applies DETACHED when
  `=1` then polls until the default route settles on `egress`.

MAC normalisation: Hyper-V reports 12 unseparated hex chars (`00155D012345`); normalise to
colon-lowercase (`00:15:5d:01:23:45`) for netplan match and guest scripts.

## Guest routing after boot (apply-egress-masquerade.sh — gateway, root, positional args
`<egressMAC> <gatewayPrivnetIp?>`)

1. Resolve the egress interface by MAC (its name may not have settled).
2. Write the eth0 deprio netplan (above) when eth0 owns the default route; emit the sentinel.
3. iptables: flush POSTROUTING; `-t nat -A POSTROUTING -o <egress> -j MASQUERADE`; FORWARD
   privnet→egress ACCEPT + egress→privnet ESTABLISHED,RELATED ACCEPT.
4. Security (both topologies, inert under NAT): INPUT on egress — accept DHCP client replies
   (udp 67→68), ESTABLISHED,RELATED, then DROP; FORWARD drop LAN-initiated packets into the
   gateway.
5. MSS clamp: `-t mangle -A FORWARD -o <egress> -p tcp --tcp-flags SYN,RST SYN -j TCPMSS --clamp-mss-to-pmtu`.
6. `netfilter-persistent save` (runcmd never fires on clone boots; rules must persist).
7. Rebind Squid off 0.0.0.0: sed `http_port 3128 ssl-bump…` → `http_port <gatewayPrivnetIp>:3128 …`
   (proxy listens ONLY on the sandbox-facing interface; skipped when the arg is empty).

Template bakes only INPUT ACCEPTs for privnet (3128/tcp, 53/udp) + `netfilter-persistent save`;
MASQUERADE is deliberately NOT baked (the egress NIC doesn't exist at template-build time).

## Host-side network scripts (artifacts/scripts/hyperv/, all positional-args, idempotent)

| Script | Purpose |
|---|---|
| `ensure-internal-switch.ps1 <name>` | create-if-absent Internal vSwitch |
| `remove-switch.ps1 <name>` | remove-if-present |
| `ensure-host-nat.ps1 <switch> <hostIp> <cidr> <natName>` | ensure switch + static IP on `vEthernet (<switch>)` (clear-then-add when missing/wrong; 30 s bounded vNIC wait) + `New-NetNat` (create-if-absent) |
| `reconcile-host-nat.ps1 <same>` | repair: re-assert IP; remove orphan/duplicate NetNats whose prefix OVERLAPS (network-address compare at the shorter prefix length) with a different name; recreate our NAT if missing/wrong prefix |
| `ensure-external-switch.ps1 <switch> <netAdapterName?>` | create-once External switch (reuse silently; never rebind); auto-detect single connected physical NIC |
| `reconcile-external-switch.ps1 <switch>` | presence check ONLY; missing → "recreate the sandbox" error |
| `connect-nic-to-switch.ps1 <vm> <switch>` | add ONE new NIC (no idempotency — single-use) |
| `ensure-workspace-disk.ps1 <vm> <vhdx> <sizeBytes>` | New-VHD dynamic if absent + SCSI attach if not attached |
| `get-default-switch-host-ip.ps1` | echo IPv4 of `vEthernet (Default Switch)`; throw when absent |
| `get-nic-mac-address.ps1 <vm> <switch>` | echo MAC ('' if none) |
| `create-vm.ps1` / `remove-vm.ps1` | §vm-factory |

Run pattern (§cli): `pwsh -NoProfile -NonInteractive -ExecutionPolicy Bypass -Command "& { <script> }" -- <escaped args…>`.

## Egress topology strategies

```
EnsureHostUplink:     nat → ensure-host-nat.ps1
                      external → ensure-external-switch.ps1 + ensure-host-nat.ps1 (NetNat unused)
ReconcileHostUplink:  nat → reconcile-host-nat.ps1
                      external → reconcile-external-switch.ps1 + reconcile-host-nat.ps1
EgressNetplan:        nat → static shape above; external → DHCP shape
EgressLockdown:       nat → apply-egress-lockdown.ps1 (+ host-service ports)
                      external → apply-external-egress-lockdown.ps1 + apply-host-services-lockdown.ps1
                                 (ALWAYS both, even with no ports — that is what un-grants a removed port)
EgressVSwitchName:    nat → asb-egress; external → egress-ext
HostServiceVSwitch:   nat → none; external → asb-egress
```

## Host-services addressing (the two-address split)

- `host.agent-sbx.internal` / `direct.…` resolve DIFFERENTLY per consumer (§gateway):
  - dnsmasq answers the SANDBOX with the **Default-Switch host vNIC IP** (raw-socket direct
    services ride the sandbox's mgmt NIC to the host),
  - the gateway's `/etc/hosts` block (consulted by glibc/Squid before DNS) carries the
    **192.168.63.1** egress address for Squid's gateway→host hop.
- `no-hosts` in the pushed dnsmasq include keeps the two planes apart.
- Direct-path (tcp/udp) services: sandbox→host raw socket over the Default Switch NIC; holes
  punched by the Default-Switch lockdown per-port outbound allows (address-dependent — the only
  address-dependent rules; re-applied on host-IP drift).
- Gateway-path (http) services: sandbox→squid (privnet)→host (egress NAT); allowlist entry
  `host.agent-sbx.internal:<port>` auto-added; credential injection port-scoped.
- DNS for host-services names: re-pushed on every `vm run` (drift self-corrects).
