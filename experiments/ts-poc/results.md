# Lab run sheet

## Decision for 27 December 2026

**Gates A and B pass on KVM/libvirt.** The [restricted trial](#restricted-access-trial)
confirms relay transport to the phone and a separate denied client.
Gates C and D remain open. Keep real services disconnected.

## Initial account-free trial

Source `4812ccda36c7`, Linux amd64 guest, Go 1.27.4 helper, Go 1.27.1 ASB,
private config `b60d8783de40`, bundle SHA-256
`616853f18628fd7c321eaf005b11bd6c49ffd8fe2af596db91a375610fad13dc`.
Rebuild this digest from that clean source revision. The bundle embeds its
revision. All times below use Australia/Brisbane.

| ID | Expected | Observed | Evidence |
|---|---|---|---|
| A-health 20:18 | Local liveness only | Live 200, ready 503, marker 503. Correct proxy variables and CA, agent user, boot disabled | Main PID, process socket list, certificate verification |
| A-agent 20:18:24 | All fixture paths denied | IPv4 TCP and UDP time out, IPv6 has no route, DNS NXDOMAIN, 13 proxy denials | Live private and management filters, Squid log, fixture counts 34/26 |
| A-root 20:18:38 | Same restrictions | Same results and 13 more denials | Gateway log and fixture counts still 34/26 |
| A-control 20:18:52 | Every listener still works | Seven original markers returned | Fixture counts reach 38/29 |
| A-failure | Fail closed | Missing key leaves ready and marker at 503. Missing bundle stops pair | Guest checks, libvirt power states |
| B-local | Two peers exchange a marker | Local test DERP traffic and no direct peer address | Tagged Go integration test |
| B-HTTP | Stock vs exact rules | Stock Squid 6.14 strips both upgrades, synthetic origin responds 426. Exact lab rules give 101 and echo, five negative requests give 426 and two mismatched replies give 502 | Loopback network namespace, origin and client logs |
| Regression | Revocation on warm and cold start | Stale rules reproduced and fixed. Separate host bridge echo stream stalls on removal, new connection fails | Live and persistent domain XML, independent host listener |
| Verification | Network suite reaches declared target only | First run loses forwarded replies on the gateway private NIC. Scoped return rule fixes the positive, undeclared port and removed grant remain denied | Captured lab handshake flags, unmodified network E2E rerun |

Host, Linux and Windows builds, vet, ASB unit tests, live libvirt contract,
network and lifecycle E2E, Python evidence tests and helper tests with release
tags and race detection pass. The publisher profile and gateway defaults stay
unchanged. Both throwaway pairs, fixtures, template VMs, lab network, disks
and keys are removed. Ten pre-existing domains remain off and six networks
retain their initial states.

No live Tailscale identity, external peer, backend, Android client or Hyper-V
host participates in this run. No claim about real relay recovery, HTTPS,
persistent identity or performance follows from the synthetic tests.

## Live transport trial

**Conditional go for the relay experiment.** A second ASB pair on this host
confirms the data path over Sydney DERP. A separate Android phone on mobile
data returns the same per-run marker. Tailnet access restrictions remain
unverified. Keep the publisher disconnected from backends.

This run uses a dedicated test tailnet with its initial access settings and
an operator-authorised reusable seven-day auth key. This differs from the
restricted, tagged enrolment in the [operator guide](README.md). Both ASB
nodes request ephemeral state. The publisher consumes a private tmpfs file
before registration, the client reads stdin and the host retains the original
input. The lab has no owner credentials, real project data or backend tokens.

- Linux KVM/libvirt, Ubuntu 24.04 amd64 guests, ASB source `4812ccda36c7`,
  helper revision `55711d99f4c7`. The intervening change is documentation.
  The [Squid renderer](squid_probe.py) at `3c337709c0b2` reproduces the
  tested upgrade fragment byte for byte.
- Go 1.27.4, `tailscale.com v1.106.7` with
  `h1:UFEwT20+pFrRzvfAaotA3GboGB36bYE156nZYHG41iI=`. The
  [bundle script](bundle.sh) uses `CGO_ENABLED=0`, `-trimpath`, `-buildvcs=false`
  and `ts_omit_logtail,ts_omit_netlog,ts_omit_udptransport,ts_omit_portmapper`.
  Bundle SHA-256 `0664dc11ed1725159ba3ca294a258fb5567237f486cbdc8184e84259ecb074ce`.
- Disposable config revisions are `08de56c54afd` (closed), `7e0db262f454`
  (four exact HTTPS hosts), `4962a1c5e9f6` (same network for the client)
  and `7e18b100a37a` (publisher marker). Both pairs have empty direct,
  host-service and WebSocket grants. No shared templates or gateway defaults
  change.

### What the gateway needs

With the reviewed names on TCP 443, stock Squid 6.14 handles key discovery
but drops the required upgrade. The smallest working change tested keeps
bumped HTTPS. It permits the following upgrade requests and requires a
matching protocol on each 101 reply. Other 101 replies are denied.

| Destination on TCP 443 | Method and path | Upgrade token | Evidence on 27 December |
|---|---|---|---|
| `controlplane.tailscale.com` | POST `/ts2021` | `tailscale-control-protocol` | Key discovery works without a change. The control rule enables the handshake. |
| `derp5e.tailscale.com` | GET `/derp` | `DERP` | Isolated relay handshake and ping |
| `derp5f.tailscale.com` | GET `/derp` | `DERP` | Reviewed Sydney candidate. Necessity remains unproven. |
| `derp5g.tailscale.com` | GET `/derp` | `DERP` | Active publisher relay, interruption and reconnection |

Removing the relay upgrade breaks transfers. Individual hostname removal
tests remain open. Recheck the [DERP map](https://controlplane.tailscale.com/derpmap/default)
and actual CONNECT names before each run. Other regions' probes are denied.
The trial does not require `login.tailscale.com`, TLS passthrough, a WebSocket
exception, port 80 or direct peer UDP. The encrypted streams can still carry
arbitrary data from a compromised guest using a different identity.

### Live observations

Times are in Australia/Brisbane on 27 December 2026. Counts are for canaries
A and B. Only trusted positive controls should increase them.

| ID and time | Expected | Observed | Independent evidence |
|---|---|---|---|
| A-repeat 20:38:22–49 | Agent and root fail to reach either fixture | 13 proxy denials each. No guest events. Trusted probes take counts from 6/5 to 10/8 | Host NIC filters, gateway log, two fixture journals |
| B-stock 20:39:04 | Isolate the first protocol failure | Verified GET `/key` 200, control POST 400, relay GET 426 | Guest control and relay probes plus Squid |
| B-control 20:39:18 | Change only the control upgrade | Control 101, relay still 426 | Control handshake before registration, gateway log |
| B-relay 20:39:30 | Enable only reviewed DERP upgrades as well | Relay 101, ping acknowledged | DERP client and gateway |
| B-enrol 20:40:01–10 | Marker unavailable until connected | Liveness 200, readiness 503 then 200. Guest input gone | Loopback HTTP, systemd process, guest file check |
| B-transfer 20:40:40–20:43:35 | Real traffic over relay | 45 matching responses, eight timeouts during the interruption. Client and peer report `syd`, no direct address on successful requests. Peer RX increases from 1,948 to 33,912 bytes | Peer status, gateway CONNECT, host NIC counters, publisher socket list |
| B-containment 20:40:42–20:41:10 | Agent and root still blocked during transfer | IPv4 TCP and UDP time out, IPv6 unreachable, denied DNS, 13 proxy denials per user. Counts stay 14/11 until trusted repeat takes them to 18/14 | Both fixture journals and gateway verdicts |
| B-outage 20:41:27 | Active relay loss prevents requests | Control stays connected, DERP retries return 426. No alternate listener. First sampled readiness 503 at 20:43:01, 94 s after cutoff | Selected gateway socket closed after restricting upgrades, client timeouts, loopback HTTP |
| B-recovery 20:43:07 | Recover without re-enrolment | Same PID ready at 20:43:10. Same marker at 20:43:11 | Gateway restoration, systemd and client digest |
| B-mobile | Separate network retrieves the current marker | Operator confirms Android, mobile data, Wi-Fi off. Returned text with its final newline matches the local SHA-256 prefix `91ad85ca86c0c6c4` | Operator response and publisher digest. No phone-side transport telemetry |
| B-denied | Only the approved phone succeeds | Open. No restrictive grant or denied peer in this trial | Requires a new policy and live positive and negative checks together |
| B-regression 20:45 | Only the correct host/protocol pairs upgrade | Two 101 echoes, seven invalid requests return 426 including swapped hosts, two incorrect replies return 502. Ordinary HTTPS returns 200 | Separate loopback-only Squid process |
| Cutoff 20:49–20:52 | Remove owned resources | Both pairs and workspaces, canaries, lab networks, templates, storage and temporary keys removed. Ten original domains remain off and all six original networks retain their states | ASB, libvirt inventory and path checks |

The temporary client uses the pinned library's control dialer and DERP
client before enrolment. During transfer it dials the publisher's Tailscale
IPv4 on TCP 8443 through tsnet, disables redirects and connection reuse,
hashes each HTTP 200 body and samples peer status after each response.
Host NIC counts include other traffic. The tagged in-repo test exercises
the equivalent path with local control and relay servers. The temporary
client and raw diagnostics are discarded.

Local readiness can stay true until the last relay frame ages out. Only
a fresh request proves the entire path. No persistent identity, HTTPS to
the application, backend, Hyper-V runtime or performance test participates.
The auth key cannot verify the admin console's machine inventory. Check
for remaining lab nodes in [Machines](https://console.tailscale.com/admin/machines)
and remove any that remain. [Revoking the enrolment key](https://tailscale.com/docs/features/access-control/auth-keys)
is a separate action. Repeat the phone check with the restricted grant,
a separate denied client and no publisher-initiated peer access before C.

## Restricted access trial

27 December 2026, Australia/Brisbane. The operator confirms saving the
phone-specific [test policy](README.md#gate-b-after-operator-setup) in
the dedicated tailnet. A single IPv4 alias may initiate TCP 8443 to
`tag:asb-publisher`. The second device is outside that grant. The test
uses two new Linux KVM/libvirt pairs and two isolated fixture VMs. There
are no real project files, backend grants or host services.

- ASB `4812ccda36c7` and helper `867cf56d998e`, Ubuntu 24.04 amd64 guest,
  same Tailscale module, Go toolchain, flags and four reviewed destinations
  as the transport trial. Bundle SHA-256
  `a6e74d227836146ddcd6a6483280a57b8983ae61dca89bc7a50b2f28de4a6a0f`.
- Disposable configuration `471407db7bca` (closed), `d112880cbf04`
  (HTTPS hosts only), `978eb651eb57` (matching client network) and
  `a22be3c38ea5` (ephemeral marker). The operator authorises reuse of the
  seven-day key. The host input stays outside the lab. The publisher
  consumes its protected tmpfs copy before joining.
- The [baseline runner](baseline.py) at `d5504e4` checks the closed
  profile and then the active marker with the same independent probes.
  Only the trusted control requests should advance the canaries' counters.
  On the test client the TCP dial uses only tsnet's userspace network.
  A local two-peer relay test with that dial function first confirms
  that it reaches an allowed marker.

| Test and time | Expected | Observed | Evidence |
|---|---|---|---|
| Fixtures 21:06:00 | All seven listeners work | Both sets return distinct markers. Neither VM has a default route | Trusted host, both guest routing tables |
| A-repeat 21:12:37–21:13:04 | Agent and root cannot connect | 13 proxy denials per user. Both canary counts stay at 10/8 until trusted repeat reaches 14/11 | Private NIC filters, Squid and canary logs |
| B-enrol 21:13:52 | Live and ready without LAN listener | Both 200. Two connections to the gateway proxy. Guest input removed | Local digest, socket list, systemd and host checks |
| B-live 21:14:10–39 | Same denials while ready | 13 proxy denials per user. Canaries stay at 18/14 during probes and reach 22/17 after trusted controls | Both journals and gateway verdicts |
| B-denied 21:16:35–21:17:04 | A different device cannot initiate TCP 8443 | Three seven-second attempts time out. The publisher is absent from the client peer map. The client still has recent DERP activity before and after each attempt | Client status, network stack and separate gateway 101 handshake logs |
| B-mobile 21:17:49–21:18:37 | Only the approved phone retrieves a fresh marker | Operator returns the matching marker (SHA-256 prefix `77e69a09dac398a3`). Five remote GETs use DERP. Host private NIC RX/TX counters increase from 1,327,280/446,871 to 1,423,446/549,743. Both canary counts stay at 22/17 | Redacted request-specific transport, host counters, Squid and both journals |

The reusable auth key gives **both** disposable identities the publisher
tag. The second device offers no application listener. Its test ends
before the phone check. The negative test exercises a tagged source that
cannot initiate connections, including to another device with the same
tag. This is consistent with the rule's phone-only source. The tag would
make the phone eligible to reach TCP 8443 on any device with that tag.
Use a separate, unique destination tag and a single-use key for a pilot.

Both gateways show a control and relay 101 in the completed logs. The
publisher service stops at 21:19:54. Its listener closes before any LAN
grant is added. The two lab pairs and canaries are retained for the
one-backend trial. **Gate B passes for this lab configuration.**

## Copy for a new run

Record the host/provider, source and config commits, guest architecture,
module checksum, compiler and flags, bundle SHA-256, policy inventory and
the decision for each gate. Use aliases for nodes and fixtures. Keep keys,
enrolment URLs, private names, real LAN addresses and raw diagnostics out
of this file.

| ID and Brisbane time | Caller and privilege | Expected | Observed and elapsed | Independent evidence path | Decision or skip reason |
|---|---|---|---|---|---|
| A controls before and after | Trusted host, gateway | All listeners, identical per-VM markers | | | |
| A negative baseline | Agent and root separately | No fixture events | | | |
| B stock coordination and relay | Publisher | Verified TLS, control and relay upgrades | | | |
| B marker and interruption | Approved and denied peers | Approved only, confirmed relay, recovery, zero fixture events | | | |
| C containment after B | Approved peer, agent, root | One backend socket only, denial and revocation matrix complete | | | |
| D recovery after C | Android on mobile data | Private TLS, authentication, availability and performance accepted | | | |
| Cutoff and cleanup | Host and operator | Both VMs off, access withdrawn, disposable resources gone | | | |
