# ASB-SPEC-05: Hyper-V Firewall

> Archived development record. This is not a current plan or setup guide.
> See the [current documentation](../../README.md).

Enforcement happens at the hypervisor (host vSwitch level), outside guest reach: root inside the
guest cannot disable rules, change MACs, or route around them. ONE embedded script applies the
whole per-sandbox composition: `artifacts/scripts/hyperv/apply-firewall.ps1`.

Invocation: PowerShell runner (§cli) — argv
`-NoProfile -NonInteractive -ExecutionPolicy Bypass -Command "& { <script> }" -- <escaped args…>`,
escaper: empty→`''`; bare token (no whitespace/`$`/`'`/`"`/`` ` ``/`,`/`;`)→verbatim; else
`'…'` with `'`→`''`. `$` MUST trigger quoting — PowerShell expands `$var`/`$(…)` in bareword
arguments (verified on real pwsh).

## Rule discipline (normative)

- Weights are unique per direction; highest weight wins. Bases: Deny=1, Allow=100; offsets:
  stateful UDP +1, stateful TCP +2, egress internet +10, egress /24-deny +20, host-service
  ports +21... (§constants).
- Stateful rules require `-Protocol` (TCP or UDP) and use `-IdleSessionTimeout 3600`.
- Each NIC section CLEARs its own NIC's rules then adds (clear-then-add keeps re-apply
  idempotent; re-adding at an existing weight fails 0x800700B7).
- Every remote address in the rule set is a CLI-owned constant (gateway IP, 192.168.64.1,
  255.255.255.255) — nothing address-dependent on the drifting Default Switch.

## NIC inventory per VM

| VM | NIC | Switch | Section |
|---|---|---|---|
| sandbox | 1 | `asb-net-<id>` (privnet) | 1: deny-all + proxy/DNS allows |
| sandbox | 2 | `Default Switch` | 2: address-free mgmt lockdown |
| gateway | 1 | `asb-net-<id>` (privnet) | — (serves proxy/DNS; no lockdown) |
| gateway | 2 | `Default Switch` | 3: address-free mgmt lockdown |
| gateway | 3 | `asb-egress` | 4: egress lockdown + host-service ports |

## The four sections (`apply-firewall.ps1 <SandboxVm> <GatewayVm> <PrivateSwitch> <GatewayIp> <EgressSwitch> <EgressPrefix> <HostIp> <HostServiceTcpPortsCsv> <DirectTcpCsv>`)

1. **Sandbox privnet**: Deny In+Out @1 (foundation); Allow Outbound TCP→`<gw>:3128` Stateful
   @100 (proxy); Allow Outbound UDP→`<gw>:53` Stateful @101 (DNS); then one Stateful
   Allow Outbound TCP→`<ip>:<port>` per `DirectTcpCsv` token @102.. (`''` = proxy-only
   posture). Direct rules are the non-HTTP surface — SSH and friends — validated at profile
   load (IPv4 unicast literal, port 1–65535, not 53/3128, not inside the private or egress
   subnet); the script re-validates each token and throws before touching the NIC.
2. **Sandbox mgmt** (Default Switch): IN Allow ANY @100 (below the stateful pair so flow state
   is created); IN UDP Stateful @101; IN TCP Stateful @102 (one address-free pair covers SSH 22
   / SMB 445); OUT Deny catch-all @1 (closes the proxy-bypass path — a guest-sourced packet can
   never ride a host-initiated session); OUT Allow UDP/67→255.255.255.255 @100 (DHCP broadcast
   only — unicast RENEWING is not allowed; RFC 2131 §4.4.5 degrades it to broadcast REBINDING
   at T2).
3. **Gateway mgmt** (Default Switch): same shape as 2 (IN any @100, IN UDP/TCP Stateful
   @101/102 for dnsmasq queries + SSH; OUT Deny @1, DHCP broadcast @100). Management-only: no
   egress/DNS allows (the gateway egresses exclusively via the egress NIC).
4. **Gateway egress** (`asb-egress`): IN Allow @100 (return traffic); OUT Deny→
   `192.168.64.0/24` @120 (isolates host vNIC + PEER GATEWAYS — lateral-pivot surface; ACLs
   match DESTINATION IP, not next-hop, so NAT'd internet is unaffected); OUT Allow
   any-destination @110 (internet egress via host NAT); OUT Deny catch-all @1; OUT per
   gateway-path host service: Allow TCP/<port>→`192.168.64.1` @121.. (carves the port out of
   the /24 deny; per-port only, never a range).

## Apply points

- Create step `firewall`: the full composition, once.
- hostServices OR directAllow change in the profile: re-run the whole script (elevated;
  idempotent clear-then-add per section makes this a clean no-op apart from the new rule
  set). The warm-run pre-check compares BOTH resolved sets against the persisted
  `state.directRules` / `state.hostServices` snapshots and re-applies on either delta.
- There is NO warm-path reconcile: every address in the rule set is a CLI-owned constant;
  nothing drifts.
