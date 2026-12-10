# ASB-SPEC-07: Gateway (Squid, allowlist, secrets, CA, DNS, readiness)

> Archived development record. This is not a current plan or setup guide.
> See the [current documentation](../../README.md).

## Scope: HTTP(S) only

The proxy is a forward HTTP/HTTPS proxy — it carries no SOCKS, no raw TCP, and no
`CONNECT`-to-non-HTTP (every connection is `ssl_bump bump all`; a spliced SSH tunnel would
reopen the byte channel the allowlist exists to close). Non-HTTP egress (SSH, SMB, a
database protocol) is therefore NOT a gateway feature: it is `directAllow` in the profile,
enforced by the hypervisor ACL on the sandbox private NIC (§hyperv-firewall), with the
gateway forwarding the flow. The two surfaces are independent — a direct target does not
widen the proxy allowlist, and the DNS gate is untouched (direct targets are IP literals).

WebSocket is an HTTP Upgrade, not a second proxy: it is an OPT-IN exception to the
HTTP(S)-only scope (§WebSocket grants). The default is deny — Squid drops the `Upgrade`
header unless a profile grants a specific exact host:port/path. After `101` the gateway is
an opaque byte tunnel to the granted endpoint. HTTP/2 and gRPC remain out of scope:
Squid 6.6/7.x has no h2 on `http_port`, and a `ssl_bump splice` would be the blind-tunnel
model this spec excludes.

## Squid (baked by the gateway template; §cloud-init-templates)

Contract-critical bits (all in the template):
- `ssl_bump peek step1` (SNI) + `ssl_bump bump all` — NO splice anywhere; the allowlist is
  enforced at BOTH the CONNECT stage (SNI) and the decrypted inner request (blocks domain fronting).
- `http_port 3128 ssl-bump cert=/etc/squid/ssl_cert/asb-ca.pem generate-host-certificates=on
  dynamic_cert_mem_cache_size=32MB` — rebound to `<gatewayPrivnetIp>:3128` post-clone by
  apply-egress-masquerade.sh.
- The pushed include OWNS the entire access policy (ACLs + http_access + trailing
  `http_access deny all`); squid.conf carries only the include lines — policy changes hot-push
  without a template rebuild.
- Header-EXCLUDING access log (`asbnohdr`): no `%>h/%<h>` — injected secrets never reach the log.
- Caching: immutable archives only (`\.(nupkg|tgz|whl|zip|jar)$`), 1.5 GB aufs, 64 MB max object,
  30-day override-expire; sizing contract 1500 MB + 2500 MB headroom ≤ 8 GiB disk.

## Include deployment pattern (allowlist AND secret includes)

1. Render body.
2. Push to `<final>.candidate` via staged push (§guest-channel) — allowlist mode 0644; secret
   mode **0600 root:proxy**, host temp file perms RESTRICTED (secret bytes inline).
3. `sudo squid -k parse` — validate; failure leaves the LIVE file untouched, surfaces parser
   stderr.
4. `sudo mv <candidate> <final>`.
5. `sudo squid -k reconfigure`.

## Allowlist render (deterministic; byte-identical output = the warm-run hash input)

Merged entries = defaults (§config-and-agents) ∪ the sandbox profile `networkAllow` ∪ gateway-path host-service
entries (`host.agent-sbx.internal:<port>`) → trim → distinct (ordinal)
→ sort (ordinal). Parse `host` / `*.host` / `host:port` (reject URLs, bare `*`, mid-pattern `*`,
spaces, >1 colon, port range 1-65535 — loud errors naming the entry). Bare entry → ports
80+443; `host:port` → that port only.

Per port group (default group always rendered first, then explicit ports ascending):
- Dedup within the group (Squid FATALs on redundant dstdomain entries in ONE ACL):
  wildcard-vs-wildcard pass then wildcard-vs-exact pass; overlap test on Squid-shape
  (`.host.com`) suffix, case-insensitive; apex-exclusion SUPPRESSED when the operator lists the
  apex exactly.
- Emit `acl <name> dstdomain <host>` lines (`*.h.com` → `.h.com`, plus apex into
  `wildcard_apex_excluded` ACL when not suppressed); declare the ACL even when empty;
  `acl <name>_ports port 80 443` (or the single port).
- Rules: `http_access deny wildcard_apex_excluded <portsAcl>` (only when apex ACL emitted),
  `http_access allow <hostsAcl> <portsAcl>` per group; trailing `http_access deny all` +
  both-stages comment.
- ACL names: default group `allowlist`/`wildcard_apex_excluded`/`allowlist_ports`;
  port groups `allowlist_p<port>` etc.
- **dstdomain args are UNQUOTED** (quoted tokens match literally incl. quote chars — silently
  deny everything). Hardware-validated.
- **Cross-group wildcard/exact conflict (2026-10-10):** Squid's dstdomain tree is global
  across ACLs — listing both `.example.com` and `example.com` ANYWHERE in the config is a
  FATAL. The per-group dedup above cannot see across port groups, so the renderer FIRST
  checks the whole merged set: a domain present in both wildcard and exact form across
  different groups → typed error naming both entries ("align the entries"); no silent
  widen/narrow. Same-group behavior is unchanged.

## WebSocket grants (opt-in wss; handshake-scoped)

The default is DENY: with no `http_upgrade_request_protocols` rule Squid drops the
`Upgrade` header. A profile opts a specific endpoint in via `webSocketAllow`:

```
"webSocketAllow": [
  {"host": "ws.example.com", "port": 443, "pathPrefix": "/v1/stream", "subprotocols": ["json"]}
]
```

Loader rules (loud errors, no silent widening):
- `host` is an EXACT bare hostname: no wildcards, IP literals, ports, URLs, or loopback
  names. `port` defaults 443; **80 is refused** (wss only); 53/3128 are reserved.
- `pathPrefix` is REQUIRED, starts with `/`, literal (letters/digits/`/ - . _`), no `..`
  or `//`; `/` is the explicit whole-host grant.
- `subprotocols` are optional tokens from the safe subset letters/digits/`. - _ +`
  (case-sensitive). When set, the handshake must offer one of the listed tokens; a grant
  with no subprotocols allows any/no `Sec-WebSocket-Protocol`. The narrower subset keeps
  `#`, `;`, quotes and backslashes out of an UNQUOTED Squid `req_header` token.
- The grant must be COVERED by `networkAllow` (host+port): a bare entry covers 443;
  `host:port` covers that port; a wildcard covers subdomains only (its apex is excluded,
  matching the HTTP render). A grant never widens HTTP/DNS policy — it only forwards the
  Upgrade on an endpoint the allowlist already reaches. Host services are not eligible in
  this version: `hostServices` entries are proxy-path services, not `networkAllow`
  entries; a cleartext host-service WebSocket is a separate follow-up.
- Grants are deduped and sorted (deterministic render = the warm-run hash input).

Render (in the hot-pushed allowlist include; no template rebuild):
- Per grant: `acl wsN_host dstdom_regex -i ^<quoted host>$`, `acl wsN_proto proto https`
  (the TLS guard: a cleartext `ws://` request to the same non-443 port has an `http://`
  URL scheme and must not Upgrade), `acl wsN_port port <port>`,
  `acl wsN_path urlpath_regex ^<quoted path>([/?].*)?$` (or `^/` for root), optional
  `acl wsN_sub req_header Sec-WebSocket-Protocol <first-or-later token>`, and
  `acl wsN_method method GET`. The host is a `dstdom_regex`, NOT `dstdomain`: a grant
  host is routinely a subdomain of an allowlisted wildcard, and Squid's `dstdomain` tree
  is global across ACLs (listing `.example.com` and `sub.example.com` anywhere is the
  "'X' is a subdomain of 'Y'" FATAL). The regex ACL is fast and lives outside that tree.
- `http_upgrade_request_protocols websocket deny ws_bad_path` FIRST: a dot-segment guard
  (`/(\.\.|%2e%2e|\.%2e|%2e\.)(/|%2f|$)`) blocks path-normalisation bypasses.
- `http_upgrade_request_protocols websocket allow <acl...>` per grant, then
  `websocket deny all` and `OTHER deny all` (never `OTHER allow`). The protocol token is
  lowercase `websocket`: RFC 6455 clients offer that token and Squid compares names
  case-sensitively.
- `acl ws_101 http_status 101` + `http_reply_access deny ws_101 !ws_all_hosts` +
  `http_reply_access allow all` (the trailing allow is load-bearing: a reply rule flips
  the default for every reply). `ws_all_hosts` is one `dstdom_regex` line per granted
  host, same reason as `wsN_host`.
- No grants → the include is byte-identical to the plain allowlist (no hash churn).

Enforcement boundary: the grant controls the HANDSHAKE only. After `101` Squid is an
opaque byte tunnel to the granted host:port — frames are not inspected, secret injection
applies to the handshake only, and there is no per-host connection/frame cap. A granted
host that relays or stores arbitrary data is an exfil path; each grant is a reviewed
exception, not a general capability. Revocation applies to new handshakes on the next warm
run; live tunnels persist until they close or Squid restarts (`client_lifetime` caps at
one day). Frame-level limits require a WebSocket-aware proxy, not Squid.

`asb show` audits the grant set (`webSocket: host:port path (subprotocols)`); the JSON view
carries `webSocketGrants`.

## Secret include render

Bindings (from §secrets), sandbox source IP ACL once before the first surviving binding:
```
acl asb_src src <sandboxIp>
acl inject_<sanitised>_<seq> dstdomain <target>          # target UNQUOTED
acl inject_<sanitised>_<seq>_port port <port>            # when port-scoped
request_header_access <Header> deny inject_…[_port]      # strip client-supplied value
request_header_add <Header> "<rendered>" inject_…[_port] asb_src   # value QUOTED; src-scoped
```
- `<rendered>`: raw → value; bearer → `Bearer <v>`; token → `token <v>`; basic →
  `Basic base64(<user>:<v>)` (default user `x-access-token`).
- **Value escaping (2026-10-10):** `<rendered>` is escaped for the quoted token AFTER the
  scheme prefix — `\` → `\\`, `"` → `\"` (Squid backslash-escapes inside quoted tokens);
  control characters (C0/DEL) in a value → render error naming the binding. `HeaderName`
  must be an RFC 7230 token (validated at ingest AND render — a hostile name could inject
  arbitrary config lines). Validation also happens at `secret add` (§secrets), so a bad
  value never reaches a push.
- ACL name: `[A-Za-z0-9_]` only (others → `_`), prefix `inject_`, `_<seq>` suffix for
  uniqueness; deterministic order.
- Missing credential → warn + skip binding (fingerprint log only: `len=<n> sha256_8=<8hex>`).
- Single-pass: render ONE include from the FULL merged set (sandbox overrides global on the
  (LogicalName, Target, Header) triple) and deploy once.
- Source scoping: the trailing `asb_src` makes injection fire only for requests from THIS
  sandbox — defense-in-depth regardless of network posture.

## Per-sandbox CA

- Generate per sandbox (create step `ca`, persisted `~/.asb/ca/<id>/`): RSA 2048, SHA-256,
  self-signed, CN=`asb CA (<id>)`, O=agent sandbox, OU=asb; 365 days; basicConstraints
  CA:true pathlen:0 (critical); keyUsage keyCertSign|crlSign (critical); SKI. Write
  `asb-ca.crt` + unencrypted PKCS#1 `asb-ca.key`; dir ACL current-user only. SHA-256
  fingerprint recorded in state.
- Install on gateway (step `gateway-proxy`): push combined PEM (cert + "\n" + key) →
  `/etc/squid/ssl_cert/asb-ca.pem` mode 0440 root:proxy; `RestartUnit squid.service` (first start).
- Install on sandbox (step `sandbox-config`): push cert → `/usr/local/share/ca-certificates/asb-ca.crt`
  mode 0444; `sudo update-ca-certificates`.
- Warm refresh: hash-gated on `sha256(certPem + "\n" + keyPem)`.
- Drift advisories: expired/expiring-soon CA surfaced on `vm start` (never fatal).
- Go: crypto/x509 + encoding/pem.

## Host-services name records (baked)

- The gateway TEMPLATE bakes the constant into `/etc/hosts`:
  `192.168.64.1 host.agent-sbx.internal` (marker `# asb-host-services`). glibc/Squid consult
  hosts before DNS, so Squid's gateway→host hop uses the static, never-drifting egress address.
- dnsmasq serves the same name to the sandbox via its default hosts-serving (no `no-hosts`
  override; the file is a constant). Name records are entirely template-time; the runtime name
  path needs no pushes or restarts.

## DNS gate — default-deny allowlisted resolver (2026-10-07 hardening)

The sandbox's ONLY resolver is the gateway dnsmasq (:53 on privnet; the sandbox privnet netplan
sets `nameservers: [gatewayIP]`, and the mgmt NIC DHCP contributes NO resolver — `use-dns: false`
in both templates' mgmt netplan). Until 2026-10-07 dnsmasq forwarded EVERYTHING upstream
(`server=1.1.1.1/8.8.8.8`), which was a complete allowlist bypass: recursive resolution of
arbitrary attacker-chosen names (DNS-tunnel exfil, base32 labels). Now:

- `internal.conf` (baked) owns interface/listen/cache only — NO upstream servers, `no-resolv`.
- `/etc/dnsmasq.d/asb-allowlist.conf` (rendered include) owns ALL forwarding:
  `address=/#/` catch-all (NXDOMAIN, fast — never a timeout) + `server=/<dom>/<upstream>`
  per allowlisted domain per upstream + `log-queries` (tunnel attempts = NXDOMAIN bursts in
  the journal; bounded by the 200M journald cap). Rendered from the SAME merged entry set as
  the HTTP allowlist (`RenderDNSAllowlist`): trim/distinct/sort → domains (wildcards
  apex-inclusive, port-scoped entries collapse to their host, exacts covered by wildcards
  dropped, `host.agent-sbx.internal` excluded — it is /etc/hosts-served). Upstreams fixed:
  1.1.1.1, 8.8.8.8 (`DNSUpstreams`; drift-proof egress-NAT path).
- Deployment: SAME candidate-validate-swap pattern as the squid includes
  (`PushDNSAllowlist`): push `.candidate` (0644 root:root) → backup the live file →
  swap the candidate in → `dnsmasq --test` (NO file argument — a positional arg is "junk
  found in command line"; it validates the default config set, which on Ubuntu INCLUDES
  /etc/dnsmasq.d via the systemd unit's `-7` argument, the stock dnsmasq.conf conf-dir being
  commented out) → ROLLBACK on failure → **restart dnsmasq** (NOT SIGHUP: HUP re-reads
  hosts/resolv but does NOT reliably re-scan the conf-dir FILE SET — the first push left the
  old config serving after HUP, e2e-verified 2026-10-07). Pushed on create step `gateway-proxy`
  AND on EVERY warm run alongside the HTTP allowlist — lockstep is the invariant.
- Fail-closed: the baked placeholder include (no `server=` lines + catch-all) NXDOMAINs
  everything until the first push lands.
- DoH/DoT guard: `validateNoDohDoT` rejects DNS-over-HTTPS/TLS provider domains in BOTH
  renders (HTTP + DNS) — a DoH entry on the allowlist would re-open the arbitrary-resolution
  channel over TLS (indistinguishable from allowed HTTPS at the MITM except by SNI). DoH
  needs resolve gateway-side, never sandbox-side.
- Protocol coverage: the config applies to UDP AND TCP/53. The sandbox NIC ACL permits only
  UDP/53 to the gateway, so sandbox TCP-DNS is dropped upstream of dnsmasq (truncated
  responses needing TCP fail — accepted; allowlisted A/AAAA fit UDP).
- Readiness + status assert the gate: `dns-gate-refuses` (random name → NXDOMAIN/REFUSED)
  and `dns-gate-forwards` (github.com resolves) joined the 7-check list.
- Sandbox-side assertion: `/etc/profile.d/asb-guard.sh` (best-effort, marker file
  `/var/log/asb/egress-guard.log`) validates DNS (resolve/NXDOMAIN/direct-drop), HTTP
  (403/200), and IPv6-off on every login.

## Gateway readiness probe (poll 1 s, deadline 60 s, first-failure short-circuit, ordered)

Run on the gateway VM via SSH (user `agent`):
1. `sudo systemctl is-active squid` → stdout == `active`
2. `sudo ss -ltn 'sport = :3128'` → stdout contains `:3128` (the LISTEN line for the proxy port)
3. `sudo squid -k parse` → exit 0
4. deny-fires: `sudo curl --cacert /etc/squid/ssl_cert/asb-ca.pem -sS -o /dev/null
   -w '%{http_code}' --max-time 5 -x http://<gatewayIp>:3128 https://probe.invalid/` → stdout
   == `403` (proves policy is live
   end-to-end)
5. upstream-egress: `timeout 5 bash -c 'echo > /dev/tcp/1.1.1.1/443'` → exit 0 (the
   gateway's own internet path — WinNAT follows the HOST routing table; on multi-NIC
   hosts (two LAN connections to the same switch) NAT'd packets can leave via the wrong
   interface and die — the 2026-10-08 cross-host failure: every forward dead while
   VM↔host paths were perfect). Remediation: `asb host diag` (host-side NAT/route/adapter
   dump) + `asb host natfix` (NEW 2026-10-09, elevated repair: re-assert the static vNIC
   IP after host churn/APIPA, remove colliding NetNats, re-bind the prefix — the same
   reconcile-host-nat.ps1 the §10 network step runs at create) + steering the egress route
   metric. The NAT reconcile no longer runs on every `vm start/run` — it is an explicit verb.
6. dns-gate-refuses: `dig +time=2 +tries=1 @127.0.0.1 asb-probe-$RANDOM.invalid A` →
   NXDOMAIN/REFUSED/SERVFAIL (the default-deny DNS include is live; §gateway DNS gate)
7. dns-gate-forwards: probe name derived from the LIVE include → `forwarded|cached` in the
   dnsmasq journal (the include's policy legitimately varies; empty include = pass).
Timeout → typed error naming the failed check. `vm status` runs all seven without
short-circuit (one row per check). `vm start` polls it for warnings only (never fails start).

## Gateway disk health (warnings on start/status)

`df -BM /` on the gateway vs the 8G contract: ≥85% full → "Gateway rootfs is N% full (M free).
Squid aborts rather than degrades when the disk fills — clear /var/spool/squid before it does."
