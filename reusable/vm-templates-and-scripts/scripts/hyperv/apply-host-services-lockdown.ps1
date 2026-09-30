param(
    [string]$VmName,
    [string]$SwitchName,
    [string]$HostIp,
    [string]$HostServicePortsCsv,
    [int]$AllowWeightBase,
    [int]$DenyWeight
)
# Lock down the GATEWAY VM's dedicated HOST-SERVICES NIC on the CLI-owned claude-egress vSwitch. This
# NIC exists ONLY in the `external` topology, where the gateway's internet-egress NIC is bridged onto
# the physical LAN and therefore has no static host-facing address for the gateway->host hop to target.
# In the `nat` topology the egress NIC is already on claude-egress and carries that hop itself, so this
# script is never invoked there (see apply-egress-lockdown.ps1's host-service allows).
#
# This is the narrowest rule set of any lockdown in the CLI, because the NIC has exactly one job: reach
# $HostIp on the declared host-service ports. Nothing else on the shared /24 — no peer gateway, no other
# host port — and no internet (that leaves via the External NIC).
#
# Rule order (Hyper-V evaluates by weight, highest wins; emitted top-down below):
#   1. Deny  Outbound catch-all             @ $DenyWeight   — the default: this NIC reaches nothing.
#   2. Allow Outbound TCP/<port> -> $HostIp @ base+1..      — one narrow allow per declared
#                                                             gateway-mediated host service.
#
# NO INBOUND ALLOW. Every flow on this NIC is gateway-INITIATED (Squid connecting out to a host
# service), and Hyper-V's stateful-rule support is for host-initiated sessions, not this direction.
# Nothing on the /24 has any business initiating to the gateway here, so inbound stays denied by the
# absence of an allow — which also closes the peer-gateway lateral-movement surface the shared /24 would
# otherwise present.
#
# WITH NO PORTS DECLARED THIS NIC IS INERT. The NIC is attached at create time regardless (VM hardware
# cannot change on a warm run, so gating the attach on today's ports.json would make adding a host
# service later require a full recreate). The grant, not the hardware, is what varies: with an empty
# $HostServicePortsCsv only the catch-all deny is emitted and the interface can reach nothing at all.
$ErrorActionPreference = 'Stop'
# Per-NIC scoping (SECURITY CONTRACT): scope to the SINGLE NIC attached to the named vSwitch. Selecting
# every NIC on the gateway VM (by VM name alone) would also rewrite the Default Switch NIC (management),
# the Internal vSwitch NIC (the proxy/DNS path the sandbox depends on), and the External egress NIC. The
# cmdlet receives the NIC via the pipeline so the rules cannot fan out across NICs.
$nic = Get-VMNetworkAdapter -VMName $VmName | Where-Object { $_.SwitchName -eq $SwitchName } | Select-Object -First 1
if (-not $nic) {
    # A gateway created before the host-services NIC existed has none to lock down. With nothing
    # declared there is genuinely nothing to do, so a warm run on such a sandbox must NOT fail for a
    # feature it does not use. With a port declared the grant is impossible to honour, so say so and
    # name the remedy rather than silently leaving the service unreachable.
    if ($HostServicePortsCsv -eq '') {
        return
    }
    throw "Gateway VM '$VmName' has no NIC on vSwitch '$SwitchName', so gateway-mediated host services (port(s): $HostServicePortsCsv) cannot be reached. This gateway predates the host-services NIC; recreate the sandbox with ``claude-sbx vm new --recreate`` to attach it."
}
# Idempotency: clear any pre-existing extended ACLs on this NIC before re-adding. Re-applying any rule
# at a weight that already exists fails with 0x800700B7 (ERROR_ALREADY_EXISTS), and the host-service
# reconcile re-invokes this script on a warm run. This script owns the full rule set for this NIC
# end-to-end (no other script writes to it), so clearing here is safe.
$nic | Get-VMNetworkAdapterExtendedAcl -ErrorAction SilentlyContinue | Remove-VMNetworkAdapterExtendedAcl
# Default-deny outbound. Emitted first and at the lowest weight, so the per-port allows below override
# it for exactly the declared ports and nothing more.
$nic | Add-VMNetworkAdapterExtendedAcl -Action Deny -Direction Outbound -Weight $DenyWeight | Out-Null
if ($HostServicePortsCsv -ne '') {
    if ($HostIp -eq '') {
        throw 'Gateway host-service ports were requested but no host IP was supplied; refusing to emit an unscoped outbound allow.'
    }
    # Outbound allows each need a UNIQUE weight within the Outbound direction; Hyper-V rejects a
    # duplicate weight with 0x800700B7 (ERROR_ALREADY_EXISTS). Start at the base and increment.
    $outWeight = $AllowWeightBase
    foreach ($portToken in $HostServicePortsCsv.Split(',')) {
        $outWeight = $outWeight + 1
        $port = [int]$portToken
        $nic | Add-VMNetworkAdapterExtendedAcl -Action Allow -Direction Outbound -Protocol TCP -RemotePort $port -RemoteIPAddress $HostIp -Weight $outWeight | Out-Null
    }
}
