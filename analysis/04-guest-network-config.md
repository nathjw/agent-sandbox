# 04 — Guest Network Config (netplan pushers, workspace disk, network steps)

Source: `NetplanPusher.cs` (586), `NetplanYamlBuilder.cs`, `WorkspaceDiskInitializer.cs`,
`scripts/guest/prepare-workspace-disk.sh`, `ConfigureGatewayNetworkStep.cs`, `ConfigureSandboxNetworkStep.cs`,
`NatEgressStrategy.cs`, `ExternalEgressStrategy.cs`.

## Netplan interface naming (stable names via MAC match)

| NIC | set-name | netplan file | staging |
|---|---|---|---|
| Sandbox internal | `privnet` | `/etc/netplan/01-private-nic.yaml` | `/tmp/01-private-nic.yaml` |
| Gateway internal | `privnet` | same paths | |
| Gateway egress | `egress` | `/etc/netplan/10-egress-nic.yaml` | `/tmp/10-egress-nic.yaml` |
| Gateway host-services (external topology) | `hostsvc` | `/etc/netplan/20-hostsvc-nic.yaml` | `/tmp/20-hostsvc-nic.yaml` |

All files mode 0600. eth0 = DHCP management NIC (Default Switch). Netplan merges coexisting files.

## YAML shapes (byte-layout pinned by tests; explicit \n)

**Private NIC** (sandbox: static 10.42.N.10/24, gateway 10.42.N.2 as route+DNS; gateway: static 10.42.N.2/24, no route, no DNS):
```yaml
network:
  version: 2
  ethernets:
    privnet:
      match:
        macaddress: <colon-lowercase-mac>
      set-name: privnet
      dhcp4: false
      addresses:
        - <ip>/24
      routes:            # only when a gateway is supplied
        - to: default
          via: <gw>
      nameservers:       # only when list non-empty
        addresses: [<dns...>]
```

**Egress NIC, NAT topology** (static; MAC normalised to colon-lowercase from Hyper-V's 12-hex form):
```yaml
network:
  version: 2
  ethernets:
    egress:
      match:
        macaddress: <mac>
      set-name: egress
      dhcp4: false
      mtu: 1360
      addresses:
        - 192.168.63.<N>/24
      routes:
        - to: 0.0.0.0/0
          via: 192.168.63.1
          metric: 50
      nameservers:
        addresses: [<PublicDnsPrimary>, <PublicDnsSecondary>]
```
Key values: `EgressRouteMetric=50` (beats eth0's DHCP metric 100), `NatEgressMtu=1360` (upstream SASE tunnel ~1380).

**Egress NIC, external topology** (DHCP): `dhcp4: true`, `mtu: 1500` (`ExternalEgressMtu`), no addresses/routes/nameservers blocks.

**Host-services NIC** (external topology only): static `192.168.63.<N>/24`, `mtu: 1360`, NO default route, NO nameservers (only needs to reach 192.168.63.1 over the connected /24 route; a default route here could hijack the gateway's internet path).

## Push mechanics

stage host temp file → transfer to /tmp staging → `sudo mv` into /etc/netplan → `sudo chmod 0600`
→ **DETACHED apply**: `sudo systemd-run --collect --quiet --no-block --unit=<transient> netplan apply`
(synchronous apply would tear down the SSH/exec transport NIC mid-call) → poll in-guest for
route/IP settle (`WaitForDefaultRouteViaAsync`, `WaitForAnyIpAsync`, `WaitForInterfaceIpAsync`).
The MASQUERADE script may leave a pending eth0-deprio netplan: sentinel line `DEPRIO_APPLY_REQUIRED=1|0`
on stdout; on `=1` the caller dispatches the same detached apply + polls for the egress default route.

## Egress topology strategies

- **NAT** (`NatEgressStrategy`): ensure = `ensure-host-nat.ps1` (switch + static host IP + New-NetNat); reconcile = `reconcile-host-nat.ps1`; egress NIC static 192.168.63.N/24 via 192.168.63.1 metric 50 mtu 1360, public DNS; host-service vSwitch = null (egress NIC carries the host hop); lockdown = `apply-egress-lockdown.ps1` with gateway host-service ports.
- **External** (`ExternalEgressStrategy`): ensure = `ensure-external-switch.ps1` (create-once) + `ensure-host-nat.ps1` (still needed for the host-services path's static 192.168.63.1; the NetNat is created but unused); reconcile = presence-check external switch + reconcile host NAT; egress NIC DHCP mtu 1500; host-service vSwitch = `claude-egress`; lockdown = `apply-external-egress-lockdown.ps1` + `apply-host-services-lockdown.ps1` (always, even with no ports — that's what un-grants a removed port).

## Create-flow network steps (numbered pipeline)

- **Step 6 (gateway)**: privnet netplan (no route/DNS) → egress netplan (topology-resolved) → read egress NIC MAC → run `apply-egress-masquerade.sh <mac-normalised> <gatewayPrivnetIp>` (60s deadline) → handle DEPRIO sentinel → host-services NIC netplan (external only).
- **Step 9 (sandbox)**: privnet netplan: static `10.42.N.10/24`, default route via gateway `10.42.N.2`, nameserver = gateway (dnsmasq on 53).
- MAC lookup via `get-nic-mac-address.ps1`; Hyper-V MAC arrives unseparated 12-hex — normalise to colon-lowercase before pushing/arg-passing (`NetplanYamlBuilder.NormalizeMacAddress`).

## Workspace disk (persistent /data)

`ensure-workspace-disk.ps1` (host): New-VHD dynamic + SCSI attach (see 03).
`prepare-workspace-disk.sh <disk_label=claude-data> <mount=/data> <fstab=/etc/fstab> <workspace_dir=/data/workspace> <claude_data_dir=/data/claude> <agent_claude_path=/home/agent/.claude> <owner=agent:agent> [use_data_disk=disk|rootfs]` (guest, root):
1. Detect unformatted data disk: `lsblk -drno NAME,TYPE,FSTYPE`, pick TYPE=disk, empty FSTYPE, not the root disk (skips the sr0 cidata CD-ROM); `mkfs.ext4 -q -L claude-data`.
2. fstab `LABEL=claude-data /data ext4 defaults,nofail 0 2` (LABEL mount survives reboots/resizes); `mount -a`.
3. mkdir `/data/workspace` + `/data/claude`.
4. Relocate `~agent/.claude` → symlink to `/data/claude` (cp -a contents across once; ln -sfn).
5. chown agent:agent on all paths.
`~/.claude` on the persistent disk is why conversation history/memory survives `vm new --recreate` while the OS disk resets.

## Go port notes

- Netplan YAML builders: trivial string templates in Go; keep byte-identical shapes.
- Keep the detached-apply + sentinel + poll discipline; it exists because a sync netplan apply kills the control channel.
- prepare-workspace-disk.sh is reusable verbatim (positional args, macOS `rootfs` mode can be dropped for Hyper-V-only, keeping `disk` default).
