# ASB-SPEC-04: Network Model

## Topology

```
                    ┌────────────────────────┐
   10.42.N.0/24     │  gateway VM            │  egress NIC (192.168.63.N/24)
 ┌─Internal vSwitch─┤  privnet=10.42.N.2     ├─asb-egress──→ host vNIC 192.168.63.1
 │  asb-net-<id>    │  squid :3128 (privnet) │              └→ New-NetNat → internet
 │                  │  dnsmasq :53           │
 │ 10.42.N.10       │  mgmt NIC: Default Sw. │  (management-only)
 └─sandbox VM───────┴────────────────────────┘
   privnet NIC (10.42.N.10, gw=10.42.N.2, dns=10.42.N.2)
   mgmt NIC: Default Switch (DHCP; .mshome.net hostname; host↔guest SSH/SMB)
```

The sandbox has TWO NICs; the gateway has THREE. All sandbox egress not destined for the gateway
is dropped at the hypervisor (§hyperv-firewall). The gateway's egress NIC rides the CLI-owned
Internal vSwitch `asb-egress` + `New-NetNat` path, whose static host vNIC IP (`192.168.63.1`)
never drifts. Gateway egress IP `192.168.63.<N>` (N = the sandbox's octet).

## Guest interfaces (netplan)

All netplan files 0600; pushed by stage→mv→chmod (§guest-channel). Applies are DETACHED:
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
- **egress** (gateway): `dhcp4: false`, `mtu: 1360`, `addresses: [192.168.63.N/24]`,
  `routes: [{to: 0.0.0.0/0, via: 192.168.63.1, metric: 50}]`, `nameservers: [1.1.1.1, 8.8.8.8]`.
- **eth0 deprio** — BAKED into the template at build time
  (`/etc/netplan/91-eth0-deprio.yaml`: `dhcp4-overrides: {use-routes: false, use-dns: false}` on
  the mgmt NIC name). [POC: the mgmt NIC keeps the name `eth0` on clones — first-NIC naming.]
  The egress NIC's metric-50 default route (above) then beats eth0's routeless DHCP without any
  post-clone netplan work: no sentinel protocol, no detached apply at create, no route polling
  for the deprio itself (the egress route-settle poll after the egress push remains).

MAC normalisation: Hyper-V reports 12 unseparated hex chars (`00155D012345`); normalise to
colon-lowercase (`00:15:5d:01:23:45`) for netplan match and guest scripts.

## Guest routing after boot (apply-egress-masquerade.sh — gateway, root, positional args
`<egressMAC> <gatewayPrivnetIp?>`)

1. Resolve the egress interface by MAC (its name may not have settled).
2. iptables: flush POSTROUTING; `-t nat -A POSTROUTING -o <egress> -j MASQUERADE`; FORWARD
   privnet→egress ACCEPT + egress→privnet ESTABLISHED,RELATED ACCEPT.
3. INPUT lockdown on the egress NIC (defense-in-depth for the host-only /24): accept DHCP
   client replies (udp 67→68) + ESTABLISHED,RELATED, then DROP; FORWARD drop
   non-established packets into the gateway.
4. MSS clamp: `-t mangle -A FORWARD -o <egress> -p tcp --tcp-flags SYN,RST SYN -j TCPMSS --clamp-mss-to-pmtu`.
5. `netfilter-persistent save` (runcmd never fires on clone boots; rules must persist).
6. Rebind Squid off 0.0.0.0 — DROPPED as redundant: the egress-NIC INPUT DROP (step 3) makes a
   0.0.0.0-bound proxy unreachable from outside the privnet plane; the template's
   `http_port 3128` bind stays as baked.

Template bakes: the privnet INPUT ACCEPTs (3128/tcp, 53/udp), `netfilter-persistent save`, the
eth0-deprio netplan, and the gateway's `/etc/hosts` entry (below). MASQUERADE is deliberately
NOT baked (the egress NIC doesn't exist at template-build time).

## Host-services addressing

- `host.agent-sbx.internal` is a CONSTANT: the template bakes it into the gateway's
  `/etc/hosts` → `192.168.63.1` (glibc/Squid consult hosts before DNS, so Squid's gateway→host
  hop uses the static, never-drifting egress address). The sandbox resolves the same name via
  the gateway's dnsmasq, which — with `no-hosts` ABSENT now that /etc/hosts is a constant —
  simply serves that one baked entry upstream-free. There is NO per-sandbox dnsmasq include,
  NO /etc/hosts rewrite dance, and NO dnsmasq/squid restarts for name records.
- All host services are gateway-path (§config-and-agents): sandbox→Squid (privnet)→host
  (192.168.63.1). The `direct.` hostname does not exist; NO_PROXY is the fixed
  `localhost,127.0.0.1`.

## Host-side network scripts (artifacts/scripts/hyperv/, all positional-args, idempotent)

| Script | Purpose |
|---|---|
| `ensure-internal-switch.ps1 <name>` | create-if-absent Internal vSwitch |
| `remove-switch.ps1 <name>` | remove-if-present |
| `ensure-host-nat.ps1 <switch> <hostIp> <cidr> <natName>` | ensure switch + static IP on `vEthernet (<switch>)` (clear-then-add when missing/wrong; 30 s bounded vNIC wait) + `New-NetNat` (create-if-absent) |
| `reconcile-host-nat.ps1 <same>` | repair: re-assert IP; remove orphan/duplicate NetNats whose prefix OVERLAPS (network-address compare at the shorter prefix length) with a different name; recreate our NAT if missing/wrong prefix |
| `connect-nic-to-switch.ps1 <vm> <switch>` | add ONE new NIC (no idempotency — single-use) |
| `ensure-workspace-disk.ps1 <vm> <vhdx> <sizeBytes>` | New-VHD dynamic if absent + SCSI attach if not attached |
| `get-default-switch-host-ip.ps1` | echo IPv4 of `vEthernet (Default Switch)` |
| `get-nic-mac-address.ps1 <vm> <switch>` | echo MAC ('' if none) |
| `create-vm.ps1` / `remove-vm.ps1` | §vm-factory |

`get-default-switch-host-ip.ps1` is used by the Default-Switch lockdown (§hyperv-firewall) only.
REMOVED with the complexity pass: `ensure-external-switch.ps1`, `reconcile-external-switch.ps1`,
`apply-external-egress-lockdown.ps1`, `apply-host-services-lockdown.ps1` (no direct services);
`apply-default-switch-lockdown.ps1` loses its per-port host-service allows and its HostIp
parameter (fully address-free — see §hyperv-firewall).

Run pattern (§cli): `pwsh -NoProfile -NonInteractive -ExecutionPolicy Bypass -Command "& { <script> }" -- <escaped args…>`.

## Egress uplink (single strategy)

```
EnsureHostUplink:     ensure-host-nat.ps1
ReconcileHostUplink:  reconcile-host-nat.ps1
EgressNetplan:        static shape above
EgressLockdown:       apply-egress-lockdown.ps1 (incl. host-service per-port allows to 192.168.63.1)
EgressVSwitchName:    asb-egress
```
