# ASB-SPEC-05: Hyper-V Firewall (extended ACLs)

Enforcement happens at the hypervisor (host vSwitch level), outside guest reach: root inside the
guest cannot disable rules, change MACs, or route around them. All scripts are embedded artifacts
(`artifacts/scripts/hyperv/`), positional-args, and follow two disciplines:

- **Per-NIC scoping**: every script selects the SINGLE NIC on the named switch
  (`Get-VMNetworkAdapter -VMName X | Where SwitchName -eq Y | Select -First 1`); targeting all
  NICs of a VM would break management. Missing NIC → throw (or silent return where documented).
- **Idempotency**: each script OWNS its NIC end-to-end — clear-then-add on re-apply (re-adding at
  an existing weight fails 0x800700B7). Allow rules NEVER re-clear (they'd wipe the deny
  foundation). Weights are unique per direction; highest weight wins; stateful rules require
  `-Protocol` (TCP or UDP) and use `-IdleSessionTimeout 3600`.

Invocation: PowerShell runner (§cli) — argv
`-NoProfile -NonInteractive -ExecutionPolicy Bypass -Command "& { <script> }" -- <escaped args…>`,
escaper: empty→`''`; bare token (no whitespace `'` `"` `` ` `` `,` `;`)→verbatim; else `'…'` with
`'`→`''`.

## NIC inventory per VM

| VM | NIC | Switch | Script (rules) |
|---|---|---|---|
| sandbox | 1 | `asb-net-<id>` (privnet) | deny-all + allow ACLs |
| sandbox | 2 | `Default Switch` | sandbox Default-Switch lockdown |
| gateway | 1 | `asb-net-<id>` (privnet) | — (serves proxy/DNS; no ACL lockdown script) |
| gateway | 2 | `Default Switch` | gateway Default-Switch lockdown |
| gateway | 3 | `asb-egress` | egress lockdown |

## Sandbox privnet NIC

1. `apply-deny-all-acl.ps1 <vm> <switch> <weight=1>` — Deny In+Out pair (foundation).
2. `apply-allow-acl.ps1` layered allows (params: vm, switch, Direction, Weight, Protocol,
   LocalPort, RemotePort, RemoteIPAddress, Stateful; `''` = omit; `true` = stateful):
   - Outbound TCP→`<gw>:3128` Stateful @100 (proxy)
   - Outbound UDP→`<gw>:53` Stateful @101 (DNS)

## Sandbox Default-Switch NIC — `apply-default-switch-lockdown.ps1`
params: vm, switch, AllowWeightBase=100, DenyWeight=1, DhcpServerPort=67,
DhcpBroadcast=255.255.255.255, StatefulUdpOffset=1, StatefulTcpOffset=2, IdleSessionTimeout=3600
(fully host-address-FREE)

- IN: Allow ANY @100 (ICMP etc.; must stay BELOW the stateful pair); IN UDP Stateful @101;
  IN TCP Stateful @102 (one address-free pair covers SSH 22 / SMB 445).
- OUT: Deny catch-all @1 (closes the proxy-bypass path — a guest-sourced packet can never ride a
  host-initiated session); Allow UDP/67→255.255.255.255 @100 (DHCP broadcast only; unicast
  RENEWING deliberately dropped — RFC 2131 §4.4.5 degrades to broadcast REBINDING at T2).
- NO per-port host-service allows: there are no direct (tcp/udp) host services
  (§config-and-agents). The script has NO HostIp parameter and NO address-dependent rules —
  it survives Default-Switch subnet re-rolls / VPN churn / ICS failure with no re-apply.
## Gateway Default-Switch NIC — `apply-gateway-default-switch-lockdown.ps1`
params: vm, switch, AllowWeightBase=100, DenyWeight=1, 67, 255.255.255.255, 1, 2, 3600
(fully host-address-FREE)

- IN: Allow ANY @100; IN UDP Stateful @101 (dnsmasq queries); IN TCP Stateful @102 (SSH mgmt).
- OUT: Deny catch-all @1; Allow UDP/67→broadcast @100.
- Management-only: no egress/DNS allows (gateway egresses exclusively via the egress NIC).

## Gateway egress NIC, NAT topology — `apply-egress-lockdown.ps1`
params: vm, switch=`asb-egress`, EgressPrefix=`192.168.63.0/24`, AllowBase=100, Deny=1,
AllowInternetOffset=10, DenyEgressPrefixOffset=20, HostIp=`192.168.63.1`, HostServicePortsCsv

- IN: Allow @100 (return traffic; non-stateful).
- OUT: Deny → `192.168.63.0/24` @120 (isolates host vNIC + PEER GATEWAYS — lateral pivot).
  ACLs match DESTINATION IP, not next-hop, so NAT'd internet (public dst) is unaffected.
- OUT: Allow any-destination @110 (internet egress via host NAT).
- OUT: Deny catch-all @1 (defensive fallthrough).
- OUT: per gateway-mediated host service: Allow TCP/<port>→`192.168.63.1` @121.. (carves the
  port out of the /24 deny; re-opens the deliberately-closed gateway→host path, per-port only).

## Lockdown composition order (§create-pipeline step 13)

1. deny-all → proxy allow → DNS allow (sandbox privnet).
2. Sandbox Default-Switch lockdown (address-free).
3. Gateway Default-Switch lockdown.
4. Egress lockdown `apply-egress-lockdown.ps1` (includes host-service per-port allows to
   `192.168.63.1`).
Order matters: sandbox first (primary trust boundary), egress NIC last.
## Warm-path reconcile

The lockdowns are all static (no address-dependent rules anywhere — every remote address in the
rule set is a CLI-owned constant: the gateway IP, 192.168.63.1, the broadcast address). Nothing
drifts, so there is NO warm-path re-apply: apply once at create (step 13); re-apply only when
the hostServices set changes (config edit) — that re-apply needs elevation (Hyper-V cmdlets)
and recomputes ONLY the egress lockdown's per-port allows, not the whole composition.
