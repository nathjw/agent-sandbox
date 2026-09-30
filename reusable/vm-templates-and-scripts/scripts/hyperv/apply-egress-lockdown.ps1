param(
    [string]$VmName,
    [string]$SwitchName,
    [string]$EgressPrefix,
    [int]$AllowWeightBase,
    [int]$DenyWeight,
    [int]$AllowInternetWeightOffset,
    [int]$DenyEgressPrefixWeightOffset,
    [string]$HostIp,
    [string]$HostServicePortsCsv
)
# Lock down the GATEWAY VM's NIC attached to the CLI-owned EGRESS Internal vSwitch (claude-egress).
# Mirrors apply-gateway-default-switch-lockdown.ps1 in structure and discipline (per-NIC scoping,
# fail-fast under $ErrorActionPreference = 'Stop', distinct per-direction weights, non-stateful rules)
# but for the gateway's INTERNET-EGRESS role on the shared egress switch: the gateway must forward
# filtered traffic out the host NAT, but must NOT be able to reach anything ELSE on the shared /24 —
# neither the host vNIC (192.168.63.1) nor a PEER gateway (192.168.63.<N>), since concurrent sandboxes
# all share this switch and would otherwise be a lateral-movement surface.
#
# CRITICAL NAT SUBTLETY (identical to the Default-Switch gateway lockdown): Hyper-V extended ACLs filter
# on RemoteIPAddress = the packet's DESTINATION IP, NOT the next-hop. The gateway's default route points
# at 192.168.63.1 as the L2 NEXT-HOP, but every NAT'd internet packet carries a PUBLIC destination IP
# (never inside the egress /24). Upstream DNS goes to PUBLIC resolvers (1.1.1.1 / 8.8.8.8), also public.
# So a -RemoteIPAddress <egress /24> deny matches ONLY traffic actually destined for an address INSIDE
# the /24 — never NAT'd internet traffic, which stays permitted by the allow-any-destination rule below.
# There is no intra-/24 L3 dependency in the data path (the .1 use is pure L2 next-hop), so denying the
# whole /24 is safe and needs no narrowing.
#
# This script pins ONLY to STATIC constants (the egress /24 + the egress switch name). The host vNIC IP
# on this switch is fixed by the CLI (New-NetIPAddress at 192.168.63.1), NOT DHCP-assigned, so — unlike
# the Default-Switch lockdown — there is NO host-IP read and NO drift guard: the /24 covers .1 and every
# peer by construction and can never drift.
#
# Rule order (Hyper-V evaluates by weight, highest wins; rules are EMITTED top-down below but precedence
# is by weight):
#   1. Allow Inbound                       @ base       — return/inbound traffic from the internet.
#   2. Deny  Outbound to $EgressPrefix     @ base+20    — isolates the gateway from the host vNIC AND
#                                                         peer gateways on the shared /24 (lateral pivot).
#   3. Allow Outbound any-destination      @ base+10    — internet egress (NAT'd via the host vNIC). The
#                                                         higher-weight /24 deny above carves out the /24,
#                                                         so this is effectively allow-all-except-the-/24.
#   4. Deny  Outbound catch-all            @ $DenyWeight — defensive fallthrough.
#   5. Allow Outbound TCP/<port> -> $HostIp @ base+21.. — one rule per GATEWAY-mediated host service,
#                                                         carving that single port on the host vNIC out
#                                                         of the /24 deny above. Emitted ONLY when a
#                                                         gateway-path host service is declared.
#
# THE HOST-SERVICE ALLOW RE-OPENS A GATEWAY->HOST PATH THIS LOCKDOWN DELIBERATELY CLOSED. It is
# therefore emitted per DECLARED PORT, scoped to the exact host vNIC IP, never as a range, and never at
# all when no gateway-path service is declared. The address it targets is the STATIC, CLI-owned
# 192.168.63.1 (New-NetIPAddress, not DHCP), so unlike the sandbox's Default-Switch rules it cannot
# drift.
$ErrorActionPreference = 'Stop'
# Per-NIC scoping (SECURITY CONTRACT): scope to the SINGLE NIC attached to the named egress vSwitch.
# Selecting every NIC on the gateway VM (by VM name alone) would also rewrite the Default Switch NIC
# (management) and the Internal vSwitch NIC (the proxy/DNS path the sandbox depends on). The cmdlet
# receives the NIC via the pipeline.
$nic = Get-VMNetworkAdapter -VMName $VmName | Where-Object { $_.SwitchName -eq $SwitchName } | Select-Object -First 1
if (-not $nic) {
    throw "No NIC on VM '$VmName' is attached to vSwitch '$SwitchName'."
}
# Idempotency: clear any pre-existing extended ACLs on this NIC before re-adding. Re-applying any rule at
# a weight that already exists fails with 0x800700B7 (ERROR_ALREADY_EXISTS). The lockdown is re-applied
# on create / attach / warm-run, so a non-idempotent apply would crash the second time. This script owns
# the full rule set for the gateway's egress NIC end-to-end (no other script writes to this NIC), so
# clearing here is safe.
$nic | Get-VMNetworkAdapterExtendedAcl -ErrorAction SilentlyContinue | Remove-VMNetworkAdapterExtendedAcl
# Inbound stays open so return traffic from the internet gets back in on this NON-stateful NIC.
$nic | Add-VMNetworkAdapterExtendedAcl -Action Allow -Direction Inbound -Weight $AllowWeightBase | Out-Null
# Deny outbound to the ENTIRE egress /24 (host vNIC + every peer gateway). Higher weight than the
# internet allow below so it wins for any packet whose DESTINATION IP is inside the /24. Hyper-V matches
# on RemoteIPAddress = destination IP, NOT next-hop, so NAT'd internet traffic (public destination) is
# NOT matched by this rule and stays allowed by the +10 below.
$nic | Add-VMNetworkAdapterExtendedAcl -Action Deny -Direction Outbound -RemoteIPAddress $EgressPrefix -Weight ($AllowWeightBase + $DenyEgressPrefixWeightOffset) | Out-Null
# Internet egress: allow outbound to any destination IP. The higher-weight /24 deny above carves out the
# egress /24, so this is effectively allow-all-except-the-/24.
$nic | Add-VMNetworkAdapterExtendedAcl -Action Allow -Direction Outbound -Weight ($AllowWeightBase + $AllowInternetWeightOffset) | Out-Null
# Defensive catch-all deny at the lowest weight — should match nothing in practice because the allow-any
# at +10 already dominates every unmatched packet. Mirrors the other lockdowns' belt-and-braces weight-1
# deny.
$nic | Add-VMNetworkAdapterExtendedAcl -Action Deny -Direction Outbound -Weight $DenyWeight | Out-Null
# Gateway-mediated host services: one narrow allow per declared port to the host vNIC on this switch.
# Each MUST outrank the /24 deny above, so the weights start one above that deny's own weight. Weights are per-direction and must be
# unique within Outbound, so each port takes the next weight up.
if ($HostServicePortsCsv -ne '') {
    if ($HostIp -eq '') {
        throw 'Gateway host-service ports were requested but no host IP was supplied; refusing to emit an unscoped outbound allow.'
    }
    $hostServiceWeight = $AllowWeightBase + $DenyEgressPrefixWeightOffset
    foreach ($portToken in $HostServicePortsCsv.Split(',')) {
        $hostServiceWeight = $hostServiceWeight + 1
        $port = [int]$portToken
        $nic | Add-VMNetworkAdapterExtendedAcl -Action Allow -Direction Outbound -Protocol TCP -RemotePort $port -RemoteIPAddress $HostIp -Weight $hostServiceWeight | Out-Null
    }
}
