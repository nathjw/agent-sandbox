# Lab run sheet

## Decision for 27 December 2026

**Gate A passes on KVM/libvirt. Gate B is open.** Keep all publisher
egress grants empty until the test scope and clients are ready. A live
relay carries arbitrary encrypted data and the guest can use another
identity. Restrict everything available to the guest, even after an
authorised client succeeds.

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
