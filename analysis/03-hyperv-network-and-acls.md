# 03 — Hyper-V Network Layer (switches, ACLs, NAT) — scripts reusable as-is

Source: `Vm/scripts/hyperv/*.ps1` (796 lines, copied to `reusable/vm-templates-and-scripts/scripts/hyperv/`),
`HyperVNetworkService.cs` (550), `IHyperVNetworkService.cs` (AclWeights), `ThreeNicLockdown.cs`,
`HyperVNetworkBackend.cs`, `apply-egress-masquerade.sh`.

These scripts are the crown jewels for the Go port: parameterized, idempotent, and heavily
commented with the hard-won Hyper-V gotchas. **Copy them verbatim into the Go repo** (go:embed)
and drive them the same way (positional args). They never touch multipass.

## Core discipline (applies to every ACL script)

- **Per-NIC scoping (security contract)**: always `Get-VMNetworkAdapter -VMName X | Where SwitchName -eq Y | Select -First 1` — never address all NICs of a VM. A VM has 2–4 NICs; targeting all would break management.
- **Idempotency**: clear-then-add on each script's OWN NIC (re-applying at an existing weight fails `0x800700B7`). Each script owns its NIC end-to-end; allow rules never re-clear (they'd wipe the deny-all foundation).
- **Weights**: per-direction, unique within direction, highest wins. `DenyAll=1`, `AllowGateway=100` base; offsets +1/+2 etc.
- **Stateful rules**: require `-Protocol` (UDP or TCP); `-IdleSessionTimeout` set to 3600 (Hyper-V default 255s is too short for management channels).

## Sandbox Internal vSwitch NIC (`claude-net-<id>`, 10.42.N.0/24)

1. `apply-deny-all-acl.ps1 <Vm> <Switch> <Weight=1>` — deny all in+out (foundation).
2. `apply-allow-acl.ps1` — layered allows:
   - Outbound TCP → remotePort 3128 (proxy), remoteIP gateway 10.42.N.2, **Stateful**, weight 100
   - Outbound UDP → remotePort 53 (DNS), remoteIP gateway, **Stateful**, weight 101
   - Params: `VmName Switch Direction Weight Protocol LocalPort RemotePort RemoteIPAddress Stateful` ('' = omit; 'true' → -Stateful).

## Sandbox Default Switch NIC (`Default Switch`)

`apply-default-switch-lockdown.ps1 <Vm> <Switch=Default Switch> <HostIp> <AllowedTcpPortsCsv> <AllowedUdpPortsCsv> <AllowWeightBase=100> <DenyWeight=1> <DhcpServerPort=67> <DhcpBroadcast=255.255.255.255> <StatefulUdpOffset=1> <StatefulTcpOffset=2> <IdleSessionTimeout=3600>`

Rule set (host-address INDEPENDENT since the stateful conversion — survives Default-Switch subnet re-rolls / VPN flaps / ICS 169.254 failure):
- IN: Allow ANY @100 (lowest inbound, for ICMP etc.); IN UDP -Stateful @101; IN TCP -Stateful @102 (covers SSH 22, SMB 445, RDP 3389 in one address-free pair)
- OUT: Deny catch-all @1 (closes proxy-bypass); Allow UDP/67→255.255.255.255 @100 (DHCP broadcast only; RENEWING unicast deliberately dropped — RFC 2131 §4.4.5 degrades to REBINDING broadcast at T2)
- OUT: per direct-TCP/UDP host service: `Allow <proto>/<port> -> <HostIp>` @100+1.. — THE ONLY address-dependent rules; re-applied on drift. Errors if ports requested with no HostIp.
- Host-address independence note: pinned rules use the EXACT host vNIC IP, not a supernet.

## Gateway Default Switch NIC

`apply-gateway-default-switch-lockdown.ps1 <Vm> <Switch> <AllowWeightBase=100> <DenyWeight=1> <67> <255.255.255.255> <1> <2> <3600>` — fully host-address-FREE (no host IP parameter at all):
- IN: Allow ANY @100; IN UDP -Stateful @101 (dnsmasq queries); IN TCP -Stateful @102 (SSH mgmt)
- OUT: Deny catch-all @1; Allow UDP/67→broadcast @100 (DHCP)
- Egress/DNS deliberately NOT allowed here — mgmt-only NIC.

## Gateway egress NIC — NAT topology (`claude-egress`, 192.168.63.0/24)

`apply-egress-lockdown.ps1 <Vm> <Switch=claude-egress> <EgressPrefix=192.168.63.0/24> <AllowBase=100> <Deny=1> <AllowInternetOffset=10> <DenyEgressPrefixOffset=20> <HostIp=192.168.63.1> <HostServicePortsCsv>`
- IN: Allow @100 (return traffic; non-stateful)
- OUT: Deny → 192.168.63.0/24 @120 (isolates host vNIC + PEER GATEWAYS — lateral-pivot surface)
- OUT: Allow any-destination @110 (internet egress; NAT'd packets have public destination so /24-deny doesn't touch them — ACLs match destination IP, NOT next-hop)
- OUT: Deny catch-all @1
- OUT: per gateway-mediated host service: Allow TCP/<port>→192.168.63.1 @121.. (carves the host-service port out of the /24 deny; re-opens the deliberately-closed gateway→host path, so per-port only, exact IP)

## Gateway egress NIC — external topology (`egress-ext`)

`apply-external-egress-lockdown.ps1 <Vm> <Switch=egress-ext> <AllowBase=100> <Deny=1> <AllowInternetOffset=10>`
- IN Allow @100 (DHCP replies + return traffic); OUT Allow any @110; OUT Deny @1.
- NO prefix-deny possible: the LAN subnet is the operator's own, unknown to the CLI. Guest-side iptables (see below) provides the LAN-facing hardening instead.

## Gateway host-services NIC (external topology only, 4th NIC on claude-egress)

`apply-host-services-lockdown.ps1 <Vm> <Switch=claude-egress> <HostIp=192.168.63.1> <PortsCsv> <AllowBase=100> <Deny=1>`
- OUT Deny catch-all @1; OUT Allow TCP/<port>→host @101.. per declared port.
- NO inbound allow (flows are gateway-initiated; absence of allow = deny closes lateral movement).
- With empty PortsCsv the NIC is inert (deny-only). Missing-NIC + empty ports = silent return (pre-feature gateways); missing-NIC + ports declared = throw naming recreate remedy.

## Host-side NAT/switch scripts

- `ensure-internal-switch.ps1 <Name>` — create-if-absent Internal vSwitch.
- `remove-switch.ps1 <Name>` — remove-if-present (-Force).
- `ensure-host-nat.ps1 <Switch=claude-egress> <HostIp=192.168.63.1> <Cidr=192.168.63.0/24> <NatName=claude-sbx-egress-nat>` — 3 artifacts: Internal switch; static IP on `vEthernet (<Switch>)` (clear-then-add only when missing); `New-NetNat` bound to the /24. 30s bounded wait for the host vNIC.
- `reconcile-host-nat.ps1 <same args>` — repair path: re-assert IP; remove ORPHAN/DUPLICATE NetNats whose prefix OVERLAPS (network-address comparison at shorter prefix length) but name differs; recreate our NetNat if missing/wrong prefix. Run on warm paths / heal.
- `ensure-external-switch.ps1 <Switch=egress-ext> <NetAdapterName?>` — CREATE-ONCE; auto-detect single connected physical adapter (`Get-NetAdapter -Physical`, Status Up; 0 or >1 candidates throws listing them); `-AllowManagementOS $true`; never re-binds an existing switch.
- `reconcile-external-switch.ps1 <Switch>` — presence check ONLY; missing = throw "recreate the sandbox" (warm path has no NIC arg to safely recreate).
- `get-default-switch-host-ip.ps1` — echo IPv4 of `vEthernet (Default Switch)` (intrinsic name); throw if none (Default Switch unhealthy).
- `connect-nic-to-switch.ps1 <Vm> <Switch>` — `Add-VMNetworkAdapter` (fresh NIC; NO idempotency — called once per attach).
- `get-nic-mac-address.ps1 <Vm> <Switch>` — echo single NIC's MAC ('' if none).
- `ensure-workspace-disk.ps1 <Vm> <VhdxPath> <SizeBytes>` — `New-VHD -Dynamic` if absent + `Add-VMHardDiskDrive -ControllerType SCSI` if not already attached. (C# mkdir's the parent first.)
- `windows/free-drive-letter.ps1`, `windows/resolve-local-path.ps1` — SMB mount helpers.

## In-guest gateway network script (post-clone, runs as root over SSH)

`scripts/guest/apply-egress-masquerade.sh <egressMAC> <gatewayPrivnetIp?>`:
1. Resolve egress interface by MAC (renamed `egress` by netplan; resolve by MAC for robustness).
2. Strip eth0's DHCP default route + resolver via netplan override `/etc/netplan/91-eth0-deprio.yaml` (`use-routes: false, use-dns: false`) — writes file only, prints `DEPRIO_APPLY_REQUIRED=1|0` sentinel; the CALLER applies netplan DETACHED (a sync apply would bounce eth0 = the SSH control channel, hanging the call).
3. iptables: flush POSTROUTING; MASQUERADE out egress-if; FORWARD privnet→egress ACCEPT + egress→privnet ESTABLISHED,RELATED ACCEPT.
4. Security (external topology): INPUT on egress-if: allow DHCP client replies (udp 67→68), ESTABLISHED,RELATED, then DROP everything else; FORWARD drop LAN-initiated-into-gateway packets.
5. MSS clamp: mangle FORWARD TCPMSS --clamp-mss-to-pmtu out egress-if (fixes low-MTU tunnels black-holing transfers).
6. `netfilter-persistent save` (rules must survive clone boots; runcmd never fires on clones).
7. Rebind Squid off 0.0.0.0: sed `http_port 3128 ssl-bump…` → `http_port <gatewayPrivnetIp>:3128 …` (proxy only listens sandbox-facing; skips if empty arg).

## Port/weight constant summary for Go

| Constant | Value |
|---|---|
| ProxyPort | 3128/tcp |
| DnsPort | 53/udp |
| AclWeights.DenyAll | 1 |
| AclWeights.AllowGateway | 100 |
| StatefulInboundUdpWeightOffset | 1 |
| StatefulInboundTcpWeightOffset | 2 |
| StatefulIdleSessionTimeoutSeconds | 3600 |
| EgressLockdownAllowInternetWeightOffset | 10 |
| EgressLockdownDenyEgressPrefixWeightOffset | 20 |
| ExternalEgressLockdownAllowInternetWeightOffset | 10 |
| DhcpServerPort | 67 |
| DhcpBroadcastAddress | 255.255.255.255 |

Lockdown composition order (ThreeNicLockdown + egress strategy): deny-all → proxy allow → DNS allow → sandbox Default-Switch lockdown → gateway Default-Switch lockdown → (then, in the backend) egress-NIC lockdown for the selected topology. Sandbox first so a gateway failure can't leave a half-applied sandbox.

## Go port notes

- All .ps1 files: embed with `go:embed` verbatim; drive via `powershell -NoProfile -Command <script> <args>` exactly as `PowerShellRunner.RunScriptAsync` does today (check that call pattern for arg binding).
- Keep the scripts' contract: every environment value is a positional param; the sole intrinsic literal is `vEthernet (Default Switch)`.
- The host NAT ensure/reconcile pair + external switch pair are the only host-side artifacts needed; `New-NetNat` single-NAT-per-overlapping-prefix gotcha is critical (reconcile script handles it).

## Addendum — PowerShell invocation mechanics (PowerShellRunner.cs) — CORRECTED per review

- Binary: `pwsh` probed first, fallback `powershell.exe` (Windows only). Availability probe = run
  `<binary> -NoProfile -Command $PSVersionTable.PSVersion` / equivalent; result cached.
- Full argv (each element a SEPARATE process argument, not a joined string):
  `["-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", "& { <scriptBlock> }", "--", <arg1'>, <arg2'>, ...]`
  — the script block is wrapped in `& { … }` and positionals ride after `--`.
- **Every positional arg is escaped with `EscapeForPowerShellCommand`** (per-ARG, keep verbatim in Go):
  empty string → `''` (the scripts' sentinel for "omit this parameter"); bare tokens (no
  whitespace/quote/backtick/comma/semicolon) pass through unchanged; anything else → wrapped in
  single quotes with embedded `'` doubled (`''`). Single-quoted PS strings are literal (no
  interpolation). Essential: an unescaped `Default Switch` re-tokenises into two positionals and
  shifts every downstream argument.
- Exit code non-zero → throw with script name + stderr.
- Go port: `exec.Command(binary, args...)` with the argv array above; process the same escaper.
