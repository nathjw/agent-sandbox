# Lab run sheet

## Decision for 27 December 2026

**Gates A and B pass on KVM/libvirt.** The [restricted trial](#restricted-access-trial)
confirms relay transport to the phone and a separate denied client.
The [single-backend trial](#single-backend-trial) passes the tested LAN
containment checks with qualifications on browser and failure evidence.
The [managed HTTPS trial](#managed-https-trial) confirms a trusted
certificate and a successful Android login. Gate D remains conditional.
The [AO forwarding tests](#ao-forwarding) use synthetic secondary listeners.
An authenticated session from the native Android app remains unverified.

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

## Single-backend trial

**The tested LAN boundary holds on KVM/libvirt.** A compromised guest
can reach one approved socket independently of the reverse proxy. The
fixture sees the ASB host's isolated bridge address after NAT. This
address cannot authenticate a phone or application user. The relay
remains an encrypted data path for any identity the guest can use.

Ubuntu 24.04 amd64 guests, ASB source `4812ccda36c7`, helper
`07e6b82e632b`, same verified module and release flags as the restricted
trial. Bundle SHA-256
`9da282f8710a26489441878f497dc73f517a96ab2047bc0f989dc4abc2fcd2a1`.
Disposable configuration revisions are `3e50181b3deb` (A on TCP 18189),
`5612cf95aea9` (withdraw), `03c55b719855` (controlled replay with no
publication), `b924102a325c` (withdraw again) and `845ffefb11a1`
(stale manifest without a key). The host and fixtures use separate
clocks. Times below are Brisbane times on 27 December 2026. Durations
use the observing process's clock.

| Test and time | Expected | Observed | Independent evidence |
|---|---|---|---|
| C-controls 21:23:38 | A responds on the nominated socket | Readiness 204, auth challenge 401, redirect 302, stream 200. Seven original controls work | Trusted host and two fixture VMs |
| C-grant 21:24:49 | Exactly one backend | Local marker matches A. Both filter variants contain only A and TCP 18189 | Stored ASB rules and active and inactive private NIC XML |
| C-denied 21:25:02–30 | No access for another tagged source | Three seven-second TCP 8443 attempts time out with relay active. No backend traffic | Client peer map, two 101 upgrades on its gateway and counts 34/20 |
| C-mobile 21:26:23 | Approved Android device completes a single stream | Per-run marker and request ID match independently. Third line confirms completion over DERP. One more A connection, counts 35/20 | Operator response, fixture ID digest prefix `76649e6cf0b59f7e`, redacted publisher status and both journals |
| C-host 21:26:36–53 | Guest user and root denied on host listeners | Direct connections to isolated, management and egress bridge listeners time out. Six proxy denials per user, no guest accept | Three temporary host listeners with trusted positives before and after, Squid logs |
| C-guest 21:27:12–36 | Agent and root can use only A TCP 18189 directly | Both receive matching direct and proxied application markers. All 13 Squid requests per user denied. A second port, B, IPv6, UDP and unapproved DNS blocked | Counts 39/23 to 42/23 to 45/23. All six new events are A TCP 18189. Trusted controls reach 49/26 |
| C-request 21:27:45–57 | No client-selected destination, redirect follow or injected identity | Host and spoofed headers replaced, marker 200. Auth 401, redirect 502, payload, upgrade and absolute targets 400. Raw CONNECT 404. First and last stream lines at 1 and 1,003 ms | Fixture checks authority and received headers. Four accepted requests and exactly four A contacts on the complete pass |
| C-outage 21:28:12–15 | Service fails closed | A stopped, liveness 200, readiness 503 and marker 502. All return 200 after restart. New marker matches | Fixture systemd status, trusted host and guest |
| C-first withdrawal 21:29–21:30 | Stop on refresh failure | Selecting the previous bundle triggers the storage rollback guard. Pair stopped. No saved grant. Cold restart with current bundle denies both users | Host VM state, config, inactive filter and direct checks. Stream cutoff on this run is inconclusive |
| C-warm 21:31:09–34 | Active and new connections lose access | With the same bundle the stream delivers 11 ticks, then stalls and the reader times out after seven seconds. Fresh TCP connection fails. Trusted control still works | Guest reader, both filter variants, empty ASB grant list and host control |
| C-cold 21:32:02–36 | Revoked permission stays absent | Both VMs verified off before boot. Both guest users time out while A responds to the host | Persistent filter before startup, live filter and HTTP controls |
| C-outbound 21:33:53–21:34:21 | Publisher cannot initiate a peer connection | A fresh identity with the publisher tag inside its VM times out three times on the other controlled device's TCP 8443 | Recent DERP frames and absent peer route, separate listener accepts the approved phone |
| C-ports 21:33–21:36 | Phone reaches only TCP 8443 | One allowed page visit. Browser reports early failures on 443 and 13881. The two listeners accept zero connections | Controlled test listeners on a separate tagged identity, operator result and saved policy tests. Browser errors alone cannot locate the blocking layer |
| C-stale 21:34:51 | No identity reuse without new input | Previous manifest with no key returns 200 live, 503 ready and 503 marker. Only the loopback listener remains | Publisher journal and sockets |
| C-failure 21:35:09–27 | Reject invalid configuration and keep offline | Invalid Squid candidate rejected before installation. Active file unchanged. Both VMs stopped and still off after launch with missing profile | Squid parser, host power checks and launch error. Provider apply failure covered by injected unit test |
| Cleanup 21:36–21:38 | No disposable resources on host | Both pairs, workspaces, temporary test identities' local state, host listeners, canaries, templates, networks, temporary storage and keys removed. Host auth file remains mode 0600 | Domain names and network states match the starting inventory, all ten pre-existing domains off, six original networks. No retained disk references |

The raw CONNECT probe initially expects 400. The live Go server rejects
the authority-form request with 404 before the proxy. Both runs show no
extra backend connection. The successful stream timing is a fixture
observation on guest loopback. No mobile performance estimate follows.

**Decision.** The single-backend checks support continued lab testing.
The phone's alternate-port failures have no application delivery, with
no packet-level attribution of the early browser error. The outbound
probe uses the same tag and VM with a new ephemeral identity. The
failure exercise uses a real rejected Squid candidate and a simulated
provider error. The lab key cannot verify the admin-side inventory or
delete machines. Check [Machines](https://console.tailscale.com/admin/machines)
for any remaining test identities.

The host build, Linux and Windows builds, vet, root unit tests, seven
Python tests, module verification, helper tests, tagged integration and
race checks pass. The libvirt contract and relevant ASB end-to-end suites
run in the initial account-free trial. There is no Hyper-V runtime trial.

The trial gateway fragment remains experimental. No real service,
production gateway policy or router setting changes.

## Managed HTTPS trial

**Managed HTTPS works on the private lab path.** The test uses an
isolated HTTP fixture, one approved Android phone on mobile data, a
dedicated test tailnet and a fresh KVM/libvirt pair. The operator enables
MagicDNS and HTTPS and reports saving the TCP 443 policy. It grants the
phone only TCP 443 on the publisher tag. The helper uses `ListenTLS`
instead of the temporary TCP 8443 listener. No public listener or router
change is needed. Issuance publishes the approved name in Certificate
Transparency. The enrolment key has no administrative readback access.

The amd64 helper at `4da8d864be56` uses the same pinned Go toolchain,
Tailscale module and build flags as the [transport trial](#live-transport-trial).
Its bundle SHA-256 is
`b576fc8d48fc258a16f8be093507eb059c529ea01e4385f99556c6578a33dad4`.
The login fixture and profile checks are at `c0407b33b02f`.
The ASB CLI uses `4812ccda36c7`. Disposable configuration revisions
are `816e0e3e6f4a` (closed), `82fe42da6384` (four transport hosts),
`4c52f2576ced` (ACME) and `b138a8b05e5a` (one backend socket).
The operator's reusable lab key stays on the host. A guest tmpfs copy
is consumed on first start. Retained tsnet state lives in a mode 0700
directory on the disposable workspace disk.

| Test and Brisbane time | Observed | Evidence |
|---|---|---|
| Closed pair 21:58:06–33 | Both users see 13 proxy denials each, no new A or B connections | Seven working controls before and after. A/B counts stay 10/8 between controls |
| Certificate access 21:58:53–21:59:07 | Directory GET returns 403 then 200 after adding only `acme-v02.api.letsencrypt.org:443` | Gateway decisions, guest TLS verification and unchanged inspection and upgrade rules |
| Login controls 21:59:56 | No PIN and a wrong PIN return 401. The correct PIN returns 200 and the fixture marker | Direct host checks, protected runtime PIN on A and no default route |
| First issuance 22:00:30–22:01:13 | Readiness changes from 503 to 200. One successful new order. Let’s Encrypt YE1 leaf matches the approved name and expires 27 March 2027 Brisbane time | ACME log counts, OpenSSL name and expiry checks, mode 0600 node state and certificate key |
| Live containment 22:01:13–37 | Only A TCP 18189 works directly. Both guest users get 13 proxy denials each. Other IPv4 sockets and UDP time out, IPv6 has no route | Both live and persistent VM filters. A/B counts 29/17, 32/17, 35/17, then 39/20 after controls |
| Phone 22:03:22–54 | Browser reports no warning. Login returns the expected marker, fresh request ID and completion line | Two real `/auth` requests. The returned marker and ID match A's control and second journal entry. Publisher reports DERP |
| Harness 22:04:42–57 | 13.50 s to readiness, 13.68 s to first matching local response | Repeated ASB harness launch with the same bundle, no new key |
| Three cold starts 22:05:15–22:07:24 | Readiness in 30.90, 29.16 and 30.89 s. First matching local responses in 31.07, 29.34 and 31.08 s | Both VMs verified off before each start. Device key, endpoint and certificate chain hashes match. Filters and Squid fragment match, still one certificate order |
| Gateway interruption 22:07:34–22:08:02 | With the gateway VM off, live 200, ready 503, marker 502. After restart, ready in 15.46 s and marker in 15.65 s | Same publisher PID, device, certificate and policy. Five completed 101 upgrades for each of control and DERP |

The login protects `/auth` and its three transfer routes. The guest can
read that PIN and can use any protocol on the permitted backend socket.
The remaining control routes carry no sensitive data. The original
phone certificate check depends on the user's browser report.

At 22:02:53, 30 fresh HTTP connections per path give a local baseline.
Host to A has 3.04 ms first response, 0.22 ms median and 0.52 ms p95.
Guest loopback through the publisher to A has 4.83 ms first response,
1.32 ms median and 2.82 ms p95. Every response matches the marker.
The 1.62 s host sample includes both batches and SSH overhead. Libvirt
reports CPU increments of 0.641 s and 0.048 s and ending resident memory
of 2,989 and 618 MiB for the sandbox and gateway respectively.

The pinned library's ACME tests exercise renewal scheduling, concurrent
request deduplication, expired certificates, rejected orders and rate
limits. Helper tests reject bad status, corrupt state and conflicting
input. Live renewal and admin-side revocation remain unverified.

### Two-minute transfer trial

The transfer bundle at `bdd1113dc17d` has SHA-256
`bc1ffc3d1daab5b2597d0ae64769c81cc58bfed03ad1cd215de272ebae7c8c90`.
The new release takes 15.51 s to readiness and 15.72 s to the first
matching local marker at 22:11:03. The publisher and fixture run the
updated code with unchanged grants, endpoint, identity, certificate
and gateway rules. Plain loopback access to the transfer page returns 404.

The local control starts at 22:11:27. From the trusted host the 10 MiB
download has a first byte at 1.18 ms and takes 19.93 ms. SHA-256 matches
`aecf3c2ab8aca74852bca07b54136cecb3fdafdc35540068ed952c0b89538e0d`.
The host receives all 121 messages over 120.002 s with a largest observed
gap of 1.00 s. This path goes directly to fixture A.

| Android result after recovery | Browser observation | Independent match |
|---|---|---|
| First attempt | Network error during download | A logs the request without a completed send |
| Download on retry | 10 MiB verified in 30.06 s, first byte 0.45 s, about 2.79 Mbit/s | Browser compares SHA-256 with the known payload. Returned request ID matches A's completed download |
| Stream on retry | All 121 ordered messages arrive in 121.78 s. Largest observed gap between browser reads is 3.24 s | Returned request ID matches A's completed stream |

On the private HTTPS path the phone opens the authenticated page at
22:14:55. The first download at 22:15:03 lacks a completion event.
The retry starts at 22:15:43. A finishes writing the download to the
proxy in 5.63 s. The next request starts at 22:16:14. A finishes sending
the stream at 22:18:14, 120.001 s later. Publisher observations show
DERP for the page, completed download and stream. The device, endpoint
and certificate remain unchanged. The gateway records one certificate
order across the entire trial.

From 22:14:56.979 to 22:18:15.632 the sandbox and gateway use 21.58
and 12.16 CPU seconds respectively. Final libvirt resident sizes are
3,052 and 598 MiB. Private interface counters increase by 14.61 and
15.82 MiB in opposite directions. This window includes both download
attempts, other traffic and monitoring overhead.

The original fixture uses a three-second socket timeout for writes.
At 22:18:26 the trusted host pauses reads for five seconds. The VM
returns only 720,896 bytes. With the same pause after fixture fix
`b10aa369864c`, the host receives all 10,485,760 bytes with the expected
digest. The fix gives all writes together a 90-second deadline and
records interrupted transfers. The phone retry precedes the fix. The
first phone attempt has no recorded error type, so attribution to the
same timeout remains an inference.

The 22:18:42–22:19:06 repeat with the updated fixture confirms the
login responses, all seven controls, both markers, 13 proxy denials per
guest user and the sole permitted direct socket. A/B journal counts
progress from 153/29 to 156/29, 159/29 and 163/32. A device-specific
logout at 22:19:58 returns `NeedsLogin` after the publisher stops. The
logout helper checks the exact original address and DNS name before
logging out the retained profile. This exercise uses no new auth key.

### Decision and cleanup

**Conditional go for private managed HTTPS in the lab.** The authenticated
Android transfer succeeds after recovery and a retry. The slow-reader
fix passes the controlled VM test. A mobile run with that fix remains
open. The operator selects a two-minute stream. The longer ten-minute
run, 30-request phone percentiles, client network handover, pair recreation,
provider-side revocation, live certificate renewal and Hyper-V runtime
remain untested here. A real backend still needs independent containment
and authentication. No production ASB defaults change.

The host build, Linux and Windows builds, vet, ASB unit tests, module
verification, helper tests with and without release tags, tagged vet,
race checks and 11 Python tests pass. Five pinned ACME test groups pass.
The browser script also detects intentionally corrupted, out-of-order
and buffered synthetic input in a local JavaScript test.

By 22:20:45 both VMs, the test workspace, templates, canaries, isolated
network, transient configuration, test PIN and guest credentials are
removed. The ten original domains remain off and all six original
network states match. The operator's reusable host key remains mode
0600. The lab enrolment key cannot remove a residual machine entry or
withdraw the phone grant. Check [Machines](https://console.tailscale.com/admin/machines)
and [access controls](https://console.tailscale.com/admin/acls) when
retiring the test tailnet.

## AO forwarding

Linux KVM/libvirt test on 27 December 2026, ASB policy `f413e57`, host
bridge `9c85770`, publisher `fce7589`, x86-64 bundle SHA-256
`1f072881bb1d99715e5835bb6b73e71e1e977ec5b34cc053fc337b977a44eef3`.
The [setup guide](ao.md) uses the built-in gateway renderer and one
loopback tunnel per daemon.

| Check | Observed |
|---|---|
| Local TLS and simulated Tailscale relay | Identity, unauthenticated 401 challenge, synthetic Android registration, binary upload and two events pass on a single upstream socket. The first event arrives before the second is released. |
| Wrong endpoint | Primary, mismatched identity, wrong API version, invalid challenge, redirect and nonpersistent connection fail before any credential forwarding. |
| Fresh pair | Live and inactive NIC filters show no direct grant. Squid parses and runs the generated include. The upgrade section matches the previously tested fragment byte for byte for the selected relay names. |
| Pinned SSH staging | The initial root-owned config parent blocks the agent. The corrected path on the persistent disk works. Node directory 0700, placeholder input 0600, duplicate rejected. The placeholder is removed before launch. |
| Host secondary fixture | The bridge rejects the primary fixture and wrong host pin. The guest verifies identity, challenge, a 10 MiB binary round trip and four events on one connection. Stopping the host bridge removes the guest listener. |
| Remote secondary fixture | A separate loopback-only fixture on the disposable gateway is reached through an OpenSSH local forward on the host. The same checks and shutdown pass. |
| Harness without enrolment input | Liveness 200, readiness 503, marker and identity 404 on guest health. No node state created. |
| Revocation | With publisher stopped, removing one relay updates the gateway and ASB display. Removing all restores deny-all. Restoring the list reproduces the original bytes. After a cold revocation, startup fails and both VMs remain off. |

The isolated lab pair, its templates, storage and network are removed.
The original ten domains remain off and the six network names match.
The standalone Go module passes vet, ordinary tests, tagged tests and
race checks. Both guest architectures build. All 13 Python tests pass.
The optional user units pass systemd verification.

This run uses no live tailnet enrolment or real AO credentials. The local
relay test uses a test TLS certificate. The SSH tests enter at guest
loopback. The mobile HTTPS results above use a browser and the separate
login fixture. Native Android pairing, real AO event delivery over mobile
data and unattended recovery still need an operator pilot.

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

## Managed foreground harness

The [two-command workflow](ao.md) replaces the standalone host bridge,
configuration generator and user services. The example under
`examples/tailnet` is the input to the manifest and dedicated-pair tests.

| Check | Observed |
|---|---|
| Bootstrap | A missing enrolment file stops before provisioning. Two clones from the same template have identical original SSH keys. With the provisioning step, their active Ed25519 keys differ and each clone rejects its sibling’s pin. |
| Local and remote access | From an isolated config repo, `asb config pull` and `asb harness tailnet` provision a KVM pair. A compiled guest fixture sends an HTTP request through the reverse listener to a synthetic authenticated secondary on the host. An SSH alias reaches the same protocol fixture on a second VM. |
| Lifecycle | A concurrent launch is rejected. Ctrl+C closes the listener. Warm and cold launches work without the host auth file. Deleting both VMs while retaining the disk allows automatic recreation with a fresh SSH pin and the existing synthetic node state. |
| Packaged publisher | The real tagged binary installs and reports an explicit startup error for the synthetic node state. It leaves the state intact and the reverse listener closed. |
| Gateway rollback | A DNS failure after a live Squid update leaves a pending deployment. Restoring the saved profile still blocks startup. An explicit refresh restores both includes byte for byte. Unit tests also cover disk resize before any disk change or VM boot. |
| Managed TLS | Local callbacks reject an unapproved SNI before reaching the certificate provider. Simulated expiry and an outage recover without a client handshake or process restart. |
| Cleanup | The isolated pairs, templates and storage are removed. The original ten domains remain off and all six network names match the initial inventory. |

The VM tests use synthetic identity and protocol data. They issue no new
public certificate and expose no real AO daemon. Live native Android pairing,
mobile event delivery, real certificate renewal and Hyper-V operation
remain unverified.
