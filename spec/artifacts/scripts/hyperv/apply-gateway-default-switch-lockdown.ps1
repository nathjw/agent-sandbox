param(
    [string]$VmName,
    [string]$SwitchName,
    [int]$AllowWeightBase,
    [int]$DenyWeight,
    [int]$DhcpServerPort,
    [string]$DhcpBroadcastAddress,
    [int]$StatefulUdpWeightOffset,
    [int]$StatefulTcpWeightOffset,
    [int]$IdleSessionTimeout
)
# Locks down the GATEWAY VM's NIC attached to the Hyper-V Default Switch. Mirrors
# apply-default-switch-lockdown.ps1 in structure and discipline (per-NIC scoping, fail-fast under
# $ErrorActionPreference = 'Stop', distinct per-direction weights). The gateway EGRESSES and RESOLVES
# DNS exclusively via the CLI-owned egress NIC (default route via 192.168.63.1, forwarding to PUBLIC
# resolvers over the NAT), so this NIC is MANAGEMENT-ONLY — exactly like the sandbox's. There is no
# internet-egress allow and no upstream DNS-query allow here; forcing the single NAT path is
# intentional (the Default-Switch/WinNAT egress was the flaky path this design removes).
#
# FULLY HOST-ADDRESS-FREE. Unlike the sandbox lockdown — which still needs the host vNIC IP when
# host-access ports are configured — this script now takes NO host address at all. Four address-scoped
# rules were removed in the stateful conversion:
#
#   * SSH-reply  (TCP LocalPort=22 -> supernet)  -> replaced by the stateful inbound TCP allow.
#   * DNS-reply  (UDP LocalPort=53 -> supernet)  -> replaced by the stateful inbound UDP allow.
#   * DHCP renewal (UDP RemotePort=67 -> supernet) -> dropped; RFC 2131 s4.4.5 degrades an unanswered
#     unicast RENEWING to a BROADCAST REBINDING at T2, which the broadcast rule below permits.
#   * Deny-outbound-to-host (-> supernet) -> dropped as REDUNDANT. It existed to block the
#     gateway->host pivot while narrow host-scoped outbound allows were punched through above it. With
#     every one of those allows gone, the only remaining outbound allow is link-local DHCP broadcast,
#     and the catch-all deny already drops everything else — including all host-directed traffic. A
#     supernet-scoped deny would add nothing except another range to keep guessing right.
#
# The whole file therefore survives a Default Switch subnet re-roll, a mid-session re-address on VPN
# connect, and an ICS failure that leaves the host vNIC on 169.254.x.x, with no re-apply.
#
# Rule set (Hyper-V evaluates by weight, HIGHEST first; weights are independent per direction):
#
#   INBOUND
#   1. Allow Inbound ANY            @ base                            — host -> gateway management stays
#                                                                       open for non-TCP/UDP too. Lowest
#                                                                       inbound weight so the stateful
#                                                                       pair wins for TCP/UDP.
#   2. Allow Inbound UDP -Stateful  @ base+$StatefulUdpWeightOffset    — host -> gateway dnsmasq queries
#                                                                       and their replies.
#   3. Allow Inbound TCP -Stateful  @ base+$StatefulTcpWeightOffset    — host-initiated SSH (ssh mgmt tool
#                                                                       exec / vm shell / vm ssh) and
#                                                                       its replies.
#
#   OUTBOUND
#   4. Deny  Outbound catch-all     @ $DenyWeight                      — every gateway-initiated
#                                                                       outbound is dropped.
#   5. Allow Outbound UDP/67 -> 255.255.255.255 @ base                 — DHCP, link-local broadcast only.
#
# SECURITY NOTE: the stateful pair is strictly tighter than the LocalPort reply rules it replaces. A
# root-compromised gateway could previously bind port 22 or 53 and connect() out sourced from it; with
# stateful rules a guest-initiated flow has no matching inbound session, so no state entry exists and
# the catch-all deny drops it.
$ErrorActionPreference = 'Stop'
# Per-NIC scoping (SECURITY CONTRACT): scope to the SINGLE NIC attached to the named Default Switch.
# Selecting every NIC on the gateway VM (by VM name alone) would also rewrite the Internal vSwitch NIC,
# which carries the proxy/DNS path the sandbox depends on, and the egress NIC. The cmdlet receives the
# NIC via the pipeline.
$nic = Get-VMNetworkAdapter -VMName $VmName | Where-Object { $_.SwitchName -eq $SwitchName } | Select-Object -First 1
if (-not $nic) {
    throw "No NIC on VM '$VmName' is attached to vSwitch '$SwitchName'."
}
# Idempotency: clear any pre-existing extended ACLs on this NIC before re-adding. Re-applying any rule
# at a weight that already exists fails with 0x800700B7 (ERROR_ALREADY_EXISTS). This script owns the
# full rule set for the gateway's Default-Switch NIC end-to-end (no other script writes to this NIC),
# so clearing here is safe.
$nic | Get-VMNetworkAdapterExtendedAcl -ErrorAction SilentlyContinue | Remove-VMNetworkAdapterExtendedAcl
# --- Inbound -----------------------------------------------------------------------------------
# Catch-all inbound allow at the LOWEST inbound weight so host-initiated ssh exec / vm shell /
# vm ssh keep working for protocols the stateful pair does not cover. Must stay below the stateful
# rules: Hyper-V stops at the first (highest-weight) match, so if this outranked them a TCP packet
# would match here and no flow state would ever be created.
$nic | Add-VMNetworkAdapterExtendedAcl -Action Allow -Direction Inbound -Weight $AllowWeightBase | Out-Null
# Stateful UDP: host -> gateway dnsmasq resolver queries and their replies. -Protocol is REQUIRED for a
# stateful rule (a protocol-less stateful ACL is rejected with 0x80070057, "The parameter is
# incorrect"); a port is not, so one rule per protocol suffices.
$nic |
    Add-VMNetworkAdapterExtendedAcl -Action Allow -Direction Inbound -Protocol UDP -Stateful $true -IdleSessionTimeout $IdleSessionTimeout -Weight ($AllowWeightBase + $StatefulUdpWeightOffset) |
    Out-Null
# Stateful TCP: the ssh mgmt tool SSH control channel. Losing this makes the gateway unreachable, which
# takes the whole sandbox with it.
$nic |
    Add-VMNetworkAdapterExtendedAcl -Action Allow -Direction Inbound -Protocol TCP -Stateful $true -IdleSessionTimeout $IdleSessionTimeout -Weight ($AllowWeightBase + $StatefulTcpWeightOffset) |
    Out-Null
# --- Outbound ----------------------------------------------------------------------------------
# Catch-all deny — the Default-Switch NIC is management-only, so every gateway-initiated outbound that
# is not the DHCP broadcast below is dropped. Internet egress + upstream DNS live EXCLUSIVELY on the
# locked-down egress NIC.
$nic | Add-VMNetworkAdapterExtendedAcl -Action Deny -Direction Outbound -Weight $DenyWeight | Out-Null
# DHCP, all states, in one rule. Without it a gateway whose Default-Switch lease lapsed over a host
# Stop/sleep/reboot boots with no Default-Switch IP and is unreachable over the ssh mgmt tool control
# channel (<vm>.mshome.net) — killing the whole sandbox. Broadcast UDP/67 is link-local (255.255.255.255
# never leaves the host vSwitch) so it carries no egress risk. Reusing the inbound base weight here is
# deliberate and safe: weights are scoped per direction.
$nic | Add-VMNetworkAdapterExtendedAcl -Action Allow -Direction Outbound -Protocol UDP -RemotePort $DhcpServerPort -RemoteIPAddress $DhcpBroadcastAddress -Weight $AllowWeightBase | Out-Null
