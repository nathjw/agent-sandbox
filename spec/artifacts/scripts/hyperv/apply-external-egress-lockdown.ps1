param(
    [string]$VmName,
    [string]$SwitchName,
    [int]$AllowWeightBase,
    [int]$DenyWeight,
    [int]$AllowInternetWeightOffset
)
# Lock down the GATEWAY VM's NIC attached to the shared EXTERNAL vSwitch (egress-ext). Mirrors
# apply-egress-lockdown.ps1 in structure and discipline (per-NIC scoping, fail-fast under
# $ErrorActionPreference = 'Stop', clear-before-add idempotency, non-stateful rules) but for the
# `external` topology's DHCP/real-LAN uplink: unlike the CLI-owned NAT's fixed /24, the LAN subnet
# behind an External switch is UNKNOWN (it is the operator's own network), so there is no destination
# prefix this script can safely deny — denying a guessed subnet could either do nothing (wrong guess)
# or wrongly block legitimate LAN-adjacent traffic. Agent confinement does NOT rely on this NIC at all:
# it is enforced entirely on the privnet NIC's ACL (sandbox -> gateway -> Squid only), which this script
# never touches. This NIC's job is solely to let the gateway reach the internet and take DHCP.
#
# Rule order (Hyper-V evaluates by weight, highest wins; rules are EMITTED top-down below, matching
# precedence order here since there is no prefix-deny to interleave):
#   1. Allow Inbound                  @ base                             — return/inbound traffic
#                                                                          (incl. the DHCP lease) gets
#                                                                          back in on this non-stateful NIC.
#   2. Allow Outbound any-destination @ base+$AllowInternetWeightOffset  — general internet egress
#                                                                          (DHCP-assigned LAN uplink).
#   3. Deny  Outbound catch-all       @ $DenyWeight                      — defensive fallthrough; should
#                                                                          match nothing given the
#                                                                          allow-any above.
$ErrorActionPreference = 'Stop'
# Per-NIC scoping (SECURITY CONTRACT): scope to the SINGLE NIC attached to the named External switch.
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
# the full rule set for the gateway's external-egress NIC end-to-end (no other script writes to this
# NIC), so clearing here is safe.
$nic | Get-VMNetworkAdapterExtendedAcl -ErrorAction SilentlyContinue | Remove-VMNetworkAdapterExtendedAcl
# Inbound stays open so DHCP replies and return traffic from the internet get back in on this
# NON-stateful NIC.
$nic | Add-VMNetworkAdapterExtendedAcl -Action Allow -Direction Inbound -Weight $AllowWeightBase | Out-Null
# Internet egress: allow outbound to any destination IP — the operator's own LAN/router handles onward
# routing/NAT, so there is no CLI-known prefix to narrow this to.
$nic | Add-VMNetworkAdapterExtendedAcl -Action Allow -Direction Outbound -Weight ($AllowWeightBase + $AllowInternetWeightOffset) | Out-Null
# Defensive catch-all deny at the lowest weight — should match nothing in practice because the allow-any
# above already dominates every unmatched packet. Mirrors the other lockdowns' belt-and-braces weight-1
# deny.
$nic | Add-VMNetworkAdapterExtendedAcl -Action Deny -Direction Outbound -Weight $DenyWeight | Out-Null
