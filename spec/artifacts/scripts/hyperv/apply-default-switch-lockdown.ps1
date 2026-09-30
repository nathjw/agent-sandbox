param(
    [string]$VmName,
    [string]$SwitchName,
    [string]$HostIp,
    [string]$AllowedPortsCsv,
    [string]$AllowedUdpPortsCsv,
    [int]$AllowWeightBase,
    [int]$DenyWeight,
    [int]$DhcpServerPort,
    [string]$DhcpBroadcastAddress,
    [int]$StatefulUdpWeightOffset,
    [int]$StatefulTcpWeightOffset,
    [int]$IdleSessionTimeout
)
# Locks down the SANDBOX VM's NIC attached to the Hyper-V Default Switch.
#
# HOST-ADDRESS INDEPENDENCE (the point of this design). An earlier version pinned the outbound reply
# rules to 172.16.0.0/12 on the assumption that the Default Switch host vNIC always sits in that
# supernet. It does not: Windows re-rolls the Default Switch subnet on boot, on conflict with a
# network the host joins (VPN connect, docking, tethering), and on switch recreation by servicing.
# When it lands outside the assumed range every reply rule misses, the catch-all deny swallows the
# traffic, and the sandbox is unreachable. Widening the supernet only moves the guess. Instead the
# management rules are now STATEFUL INBOUND allows, which carry no address at all and therefore
# survive every drift mode -- including the ICS-failed-to-start case (host vNIC on 169.254.x.x) that
# no supernet could ever cover.
#
# Rule set (NON-stateful except where marked; Hyper-V evaluates by weight, HIGHEST first, independent
# of emission order; weights are independent per direction -- an Inbound and an Outbound rule may
# share one):
#
#   INBOUND
#   1. Allow Inbound ANY                 @ base        — catch-all so non-TCP/UDP host->sandbox traffic
#                                                        (ICMP, diagnostics) still arrives. Lowest of
#                                                        the three inbound rules so the stateful pair
#                                                        below wins for TCP/UDP and gets to create the
#                                                        flow state.
#   2. Allow Inbound UDP  -Stateful      @ base+$StatefulUdpWeightOffset
#   3. Allow Inbound TCP  -Stateful      @ base+$StatefulTcpWeightOffset
#                                                      — host-initiated sessions AND their replies, with
#                                                        no destination address anywhere in the rule.
#                                                        Covers ssh mgmt tool's SSH control channel (22),
#                                                        `vm mount` SMB (445) and `vm desktop` RDP
#                                                        (3389) in one pair.
#
#   OUTBOUND
#   4. Deny  Outbound catch-all          @ $DenyWeight — drops every sandbox-INITIATED outbound packet
#                                                        (closes the proxy-bypass path).
#   5. Allow Outbound UDP/67 -> 255.255.255.255 @ base — DHCP. Address-free: the limited broadcast
#                                                        address is a constant, not a host address.
#   6. Allow Outbound TCP/<port> -> $HostIp @ base+1.. — one rule per DIRECT, TCP host service.
#                                                        THE ONLY ADDRESS-DEPENDENT RULES LEFT.
#   7. Allow Outbound UDP/<port> -> $HostIp @ base+n.. — same, for a DIRECT host service declared
#                                                        `"protocol": "udp"`. Also address-dependent.
#
# A host service declared `"via": "gateway"` gets NO rule here at all: the guest reaches it only by
# CONNECTing through the proxy, which is what keeps the service's credential on the host.
#
# WHY THIS IS TIGHTER, NOT JUST MORE AVAILABLE. The old reply rules were unconditional outbound allows
# keyed on the LOCAL (source) port: TCP sourced from 22/445/3389 to the supernet. Under a
# root-compromised guest that is an egress path -- root kills sshd, binds port 22, and connect()s out
# sourced from it. A stateful inbound rule cannot be abused that way: the guest-initiated flow has no
# corresponding inbound session, so no state entry exists and the catch-all deny drops it. The
# conversion closes that class of bypass outright.
#
# WHY THE UNICAST DHCP RENEWAL RULE IS GONE. It was the second reason this script needed the host
# address (the DHCP server IS the host vNIC). Per RFC 2131 s4.4.5 a client whose unicast RENEWING
# request goes unanswered from T1 falls through to REBINDING at T2 and BROADCASTS its DHCPREQUEST,
# which rule 5 permits. The lease is preserved; renewal simply happens at T2 instead of T1.
#
# IdleSessionTimeout: Hyper-V defaults a stateful entry to 255 seconds of idle. A host-initiated
# session that idles longer loses its state entry, after which a guest-originated packet on that
# session hits the catch-all deny. The host re-initiating recreates the state, so the failure is
# self-healing in the common direction, but the timeout is set explicitly here rather than left at the
# default.
$ErrorActionPreference = 'Stop'
# Per-NIC scoping (SECURITY CONTRACT): scope to the SINGLE NIC attached to the named Default Switch.
# Selecting every NIC on the VM (by VM name alone) would also rewrite the per-sandbox Internal vSwitch
# NIC's rules. The cmdlet receives the NIC via the pipeline so the rules cannot fan out across NICs.
$nic = Get-VMNetworkAdapter -VMName $VmName | Where-Object { $_.SwitchName -eq $SwitchName } | Select-Object -First 1
if (-not $nic) {
    throw "No NIC on VM '$VmName' is attached to vSwitch '$SwitchName'."
}
# Idempotency: clear any pre-existing extended ACLs on this NIC before re-adding. Re-applying
# any rule at a weight that already exists fails with 0x800700B7 (ERROR_ALREADY_EXISTS). The
# host-access-port reconcile re-invokes this script, so a non-idempotent apply would crash the second
# time. This script owns the full rule set for the sandbox's Default-Switch NIC end-to-end (no other
# script writes to this NIC), so clearing here is safe.
$nic | Get-VMNetworkAdapterExtendedAcl -ErrorAction SilentlyContinue | Remove-VMNetworkAdapterExtendedAcl
# --- Inbound -----------------------------------------------------------------------------------
# Catch-all inbound allow at the LOWEST inbound weight: keeps host -> sandbox open for protocols the
# stateful pair does not cover (ICMP and anything else). Must stay below the stateful rules — Hyper-V
# stops at the first (highest-weight) matching rule, so if this outranked them a TCP packet would match
# here and no flow state would ever be created.
$nic | Add-VMNetworkAdapterExtendedAcl -Action Allow -Direction Inbound -Weight $AllowWeightBase | Out-Null
# Stateful UDP: host-initiated UDP sessions and their replies. -Protocol is REQUIRED for a stateful
# rule (Hyper-V rejects a protocol-less stateful ACL with 0x80070057, "The parameter is incorrect"), but
# a PORT is not, so one rule per protocol covers every managed port.
$nic |
    Add-VMNetworkAdapterExtendedAcl -Action Allow -Direction Inbound -Protocol UDP -Stateful $true -IdleSessionTimeout $IdleSessionTimeout -Weight ($AllowWeightBase + $StatefulUdpWeightOffset) |
    Out-Null
# Stateful TCP: the ssh mgmt tool SSH control channel (22), `vm mount` SMB (445) and `vm desktop` RDP
# (3389). Replaces three address-scoped outbound LocalPort reply rules with one address-free rule.
$nic |
    Add-VMNetworkAdapterExtendedAcl -Action Allow -Direction Inbound -Protocol TCP -Stateful $true -IdleSessionTimeout $IdleSessionTimeout -Weight ($AllowWeightBase + $StatefulTcpWeightOffset) |
    Out-Null
# --- Outbound ----------------------------------------------------------------------------------
# Catch-all: drop every sandbox-initiated outbound packet (closes the proxy-bypass path).
$nic | Add-VMNetworkAdapterExtendedAcl -Action Deny -Direction Outbound -Weight $DenyWeight | Out-Null
# Outbound allows each need a UNIQUE weight within the Outbound direction; Hyper-V rejects a
# duplicate weight with 0x800700B7 (ERROR_ALREADY_EXISTS). Start at the base and increment. Reusing
# the inbound base here is deliberate and safe: weights are scoped per direction.
$outWeight = $AllowWeightBase
# DHCP, all states, in one rule. DISCOVER / REQUEST(INIT) / REBINDING broadcast to 255.255.255.255;
# RENEWING would unicast to the server but is no longer permitted (see the header) and degrades to
# REBINDING at T2. Broadcast UDP/67 is link-local — it never leaves the host vSwitch — so this rule
# carries no egress risk despite having no host address in it.
$nic | Add-VMNetworkAdapterExtendedAcl -Action Allow -Direction Outbound -Protocol UDP -RemotePort $DhcpServerPort -RemoteIPAddress $DhcpBroadcastAddress -Weight $outWeight | Out-Null
# Whitelisted host MCP / dev-service ports. These are sandbox-INITIATED flows to a host service, so
# statefulness cannot help (there is no prior inbound session) and the rule must name a destination:
# without -RemoteIPAddress the guest could reach that port on ANY internet host through the Default
# Switch NAT, bypassing the gateway proxy. Scoped to the EXACT host vNIC IP rather than a supernet —
# tighter, and honest about the fact that these rules (alone) must be re-applied when the host vNIC
# re-addresses. Empty by default (ports.default.json hostAccess: []), in which case this script emits
# no address-dependent rule at all.
if (($AllowedPortsCsv -ne '') -or ($AllowedUdpPortsCsv -ne '')) {
    if ($HostIp -eq '') {
        throw 'Host-access ports were requested but no host vNIC IP was supplied; refusing to emit an unscoped outbound allow.'
    }
    foreach ($protocolAndPorts in @(@{ Protocol = 'TCP'; Csv = $AllowedPortsCsv }, @{ Protocol = 'UDP'; Csv = $AllowedUdpPortsCsv })) {
        if ($protocolAndPorts.Csv -eq '') {
            continue
        }
        foreach ($portToken in $protocolAndPorts.Csv.Split(',')) {
            $outWeight = $outWeight + 1
            $port = [int]$portToken
            $nic |
                Add-VMNetworkAdapterExtendedAcl -Action Allow -Direction Outbound -Protocol $protocolAndPorts.Protocol -RemotePort $port -RemoteIPAddress $HostIp -Weight $outWeight |
                Out-Null
        }
    }
}
