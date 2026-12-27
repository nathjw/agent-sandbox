# Networking and security boundaries

Coding agents want broad network access and hold live credentials. `asb` inverts that:

1. **Deny-by-default egress.** The sandbox's only route out is the gateway;
   host filters (Hyper-V extended ACLs on Windows, libvirt nwfilter on Linux
   and a per-pair packet filter on macOS) drop everything else. The rules live on the host, outside the guest's
   reach — even root in the VM cannot disable them.
2. **Allowlist proxy.** The gateway runs Squid (ssl_bump) passing only allowlisted hosts;
   TLS is intercepted with a per-sandbox CA that the sandbox trusts. DNS is gated the same
   way (dnsmasq, default-deny), and DoH/DoT providers are never allowlistable. WebSocket
   upgrades are off by default and opt-in per profile endpoint (wss only); after the
   upgrade the tunnel is opaque, so each grant is deliberately narrow.
3. **Credential injection.** The host stores configured secrets encrypted at rest
   (DPAPI on Windows, age on Linux and macOS) and supplies the required values to the trusted
   gateway. The gateway injects auth headers into matching proxied requests,
   scoped to the sandbox source IP and bound host:port. The sandbox receives
   placeholders for this path; credentials entered directly into agents or
   stored in project files are outside it.
4. **Disposable by design.** Sandboxes are create → run → sync → delete. The workspace
   disk is a separate virtual disk (VHDX on Windows, qcow2 on Linux and macOS) that survives
   `delete` by default, so state is recoverable but the compute is throwaway.

## What the boundary does and does not protect

The host/hypervisor and gateway are trusted. The sandbox is allowed to make
authenticated requests to services you grant, even when it cannot read the
underlying credential. An allowlist restricts destinations; it does not decide
which operations or project data an allowed service may receive. Give tokens
only the permissions needed for the task.

Project files copied into the sandbox are available to its agent, including
any credentials you accidentally commit. Native agent logins and DSH settings
can also create real credentials inside the persistent workspace disk. Only
host-managed injection keeps the corresponding values out of the sandbox.

HTTPS inspection uses a per-sandbox CA trusted by the guest. Clients that pin
certificates may reject that proxy. Direct-egress grants and WebSocket tunnels
have different inspection limits, described below. VM template builds install
toolchains before the final sandbox policy is applied; the profile is the
runtime policy, not a restriction on the host's own downloads or trusted
provisioning.

## macOS network layout

```text
Mac SSH client ── 127.0.0.1:<per-VM port> ── restricted management NIC
                                             on each guest

Sandbox ── host filter ── Gateway ── host filter ── QEMU user-mode NAT
           private link   Squid, DNS               upstream network
```

Template builds have outbound access for package downloads. Runtime VMs
boot without the seed ISO. Their management adapters use restricted QEMU
user networking and only forward host loopback ports to guest SSH.
No host bridge, privileged daemon or macOS packet filter rules are needed.

A separate `asb` worker connects the pair's QEMU Unix sockets. On the
private link it checks peer addresses and permits gateway DNS (UDP 53),
the proxy (TCP 3128), explicit direct TCP destinations and matching replies.
IPv6, tagged frames and fragmented IPv4 traffic are dropped. Only the
gateway attaches to the filtered uplink. Its virtual host address
`192.168.64.1` maps to Mac loopback for configured host service ports.
Each pair has its own NAT instance.

If the worker stops, both links disconnect. The management channel stays
available. Protect the host account, its private state directory and
`keys/age.key` under that directory. Anyone controlling the account can
control the VMs and decrypt the account's secrets.

## Direct (non-HTTP) egress

The proxy is an HTTP/HTTPS proxy: it cannot carry SSH, SMB, a database protocol, or
anything else that does not speak HTTP `CONNECT`. Those destinations are reachable only
through `directAllow` — a per-profile list of host IPs and the TCP ports allowed on each:

```json
{
  "networkAllow": { "github": ["github.com"] },
  "directAllow": [
    { "ip": "203.0.113.10", "ports": [22, 23] },
    { "ip": "203.0.113.11", "ports": [22] }
  ]
}
```

The IPs above are documentation placeholders; replace them with your own targets.

The hypervisor ACL on the sandbox's private NIC admits exactly those `(ip, port)` pairs
(stateful, so replies return) and still drops everything else — root in the guest cannot
widen it. The gateway already forwards and NATs the traffic, so the target sees the
**host's** address, not the sandbox's, and DNS is untouched: targets are IP literals, so
no name ever needs to resolve in the sandbox.

Rules the loader enforces (loud errors, no silent narrowing):

- IPv4 unicast literals only — no hostnames, no CIDR, no IPv6.
- Ports 1–65535, TCP only; `53` and `3128` are refused (the DNS gate REJECTs forwarded
  port 53, and 3128 is the proxy's own port).
- Targets inside `10.42.0.0/16` (the private sandbox network) or `192.168.64.0/24` (the
  shared egress network) are refused: the gateway's control plane and other sandboxes'
  egress addresses are not sandbox-reachable. Reach the **host** with `hostServices`.
- `asb run` and `asb harness` compare the profile with the saved firewall rules
  before starting either VM. A change requires an elevated re-apply.
  Standalone `asb start` and harness recovery also check the profile when
  the pair has saved `directAllow` or `hostServices` grants.
- Pulling a config alone does not revoke access. For immediate cutoff, stop
  the pair from the host and verify that both VMs are off. Keep it stopped
  if applying a restriction fails. A failed launch on an already running
  pair can leave the old service running, and existing connections may
  outlive a firewall update.

Two things this deliberately does not do:

- **Credentials.** asb does not seed keys into the sandbox. Generate a keypair in the
  sandbox and authorize it on the target (or add the key to the workspace disk) as a
  separate, per-sandbox step.
- **Nested sandboxes.** An inner sandbox's direct egress crosses the *outer* sandbox's
  private NIC, which only admits the outer gateway's proxy and DNS ports. Direct targets
  are a host-level feature; use the proxy path for nested work.

Note that allowing port 22 to a host also lets the agent open SSH tunnels through it
(`ssh -L`/`-D`) wherever the target itself can reach — the port lock constrains the
transport, not what the target proxies.

## WebSocket (wss)

WebSocket is off by default. Squid drops the `Upgrade` header unless a profile grants a
specific endpoint:

```json
{
  "networkAllow": { "realtime": ["ws.example.com"] },
  "webSocketAllow": [
    { "host": "ws.example.com", "pathPrefix": "/v1/stream", "subprotocols": ["json"] }
  ]
}
```

A grant is deliberately narrow: exact hostname (no wildcards or IP literals), wss only
(port defaults 443; 80 is refused; the render also requires the `https` scheme, so a
cleartext `ws://` request to the same port is refused), a required literal path prefix,
and optional subprotocols. When subprotocols are set, the handshake must offer one of
them. It must be
covered by `networkAllow` — a grant never widens the HTTP/DNS allowlist, it only forwards
the Upgrade on an endpoint that is already reachable. Host services are not eligible for
WebSocket in this version. The gateway checks the handshake (host, scheme, port, path,
subprotocol, GET, and a dot-segment guard) and denies every other Upgrade. `asb show`
lists the grants.

The boundary is the handshake: after `101` Squid is an opaque byte tunnel to that
host:port. Frames are not inspected, secret injection applies to the handshake only, and
there are no per-host frame/connection caps. Only grant endpoints you trust not to relay
or store arbitrary data — a general CDN/SaaS/relay defeats the point. Revocation applies
to new handshakes on the next `asb run`; live tunnels persist until they close or Squid
restarts.

## Private Tailscale publisher

A dedicated profile can list exact DERP names in `tailscaleRelays` in
`ports.json`. The matching `networkAllow` entries are the same names and
`controlplane.tailscale.com`, each with explicit port 443. The only optional
entry is `acme-v02.api.letsencrypt.org:443` for managed HTTPS. Leave host
services, direct access, WebSocket grants, Git injection and global agents
off. Empty or missing `tailscaleRelays` keeps the ordinary upgrade policy.

The gateway inspects HTTPS and forwards the control upgrade only for POST
`/ts2021` on the control host and DERP only for GET `/derp` on the named
relays. Ordinary HTTPS requests to these hosts remain allowed. A matching
101 opens an opaque tunnel. The gateway cannot distinguish tailnets or
enforce peer identity inside it. Review names individually and use a
restrictive tailnet policy. See the [AO Android setup](../experiments/ts-poc/ao.md).

Check the applied relays with `asb show`. Stop the host bridge and publisher
before changing grants. Refresh a running pair with `asb config refresh ID`
and verify the applied policy. A changed publisher policy blocks VM start
until the running pair receives the change or the pair is recreated. If
refresh fails or access needs immediate revocation, stop the pair on the
host. A reload alone can leave an existing tunnel open.

[Documentation index](README.md) · [Getting started](../README.md)
