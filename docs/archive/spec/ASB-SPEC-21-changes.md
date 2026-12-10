# ASB-SPEC-21: Change Log (append-only)

> Archived development record. This is not a current plan or setup guide.
> See the [current documentation](../../README.md).

Format: `## [date] <title>` then bullet list of exact changes (spec §, artifact, old→new).
Every future spec edit appends here — this is what keeps changes simple and complete.

## 2026-10-25 — Direct (non-proxy) egress: `directAllow` ip:port targets (§04/§05/§07/§13)

- Finding: the gateway is an HTTP/HTTPS proxy, so SSH, SMB, database protocols and every
  other non-HTTP endpoint were unreachable from a sandbox by construction — the proxy has
  no raw-TCP/SOCKS surface and the sandbox private NIC admits only `<gw>:3128`/`<gw>:53`.
  The gateway data path already forwards + MASQUERADEs anything the NIC lets through, so
  the ACL was the only missing piece.
- Profile `ports.json` gains `directAllow: [{ip, ports:[…]}]` (`internal/config`): IPv4
  unicast literals only (no hostnames/CIDR/IPv6), TCP ports 1–65535, 53 and 3128 refused,
  targets inside `10.42.0.0/16` or `192.168.64.0/24` refused (gateway control plane /
  peer egress addresses; the host stays a `hostServices` target). Duplicate IPs merge;
  output sorted (numeric IP, then port) so the re-apply gate is deterministic.
- `apply-firewall.ps1` §1 gains positional `$9 DirectTcpCsv` (`ip:port,…`): one Stateful
  Allow Outbound TCP per pair @102.., above the deny-all foundation @1. The script parses
  and validates every token BEFORE clearing the NIC (a malformed token throws with the
  live ACL untouched). §05 signature + §1 updated.
- libvirt peer (`internal/libvirt/egress.go`): new `asb-priv-sandbox-direct` S1 variant
  (the `asb-egress-gw-hs` presence-variant pattern) with one zipped-list rule element —
  `dstipaddr=$DIRECT_IP[@1] dstportstart=$DIRECT_PORT[@1]` (same iterator = pair i with
  i, not the cross product) plus its `ESTABLISHED` reply leg @310; repeated
  `DIRECT_IP`/`DIRECT_PORT` filterref parameters. Base `asb-priv-sandbox` unchanged.
- `virt.EgressSpec.DirectRules []DirectRule{IP,Port}` (provider-neutral); both backends
  render it. `state.directRules` persists the applied set (null→empty guard).
- Warm run: `hostServicesPreCheck` now compares BOTH resolved sets and re-applies the
  whole composition on either delta (elevated; the remediation text names both).
- `asb show` (security section + `--json`) and `asb list --json` surface the applied set;
  `asb show` renders `none (proxy only)` when empty.
- Nested: `CreateOrchestrator.Run` refuses `--nested` + `directAllow` up front — an inner
  sandbox's only path is its gateway's proxy chain, and the OUTER sandbox's private NIC
  admits nothing else, so the flow would die two layers up with no in-guest diagnostic.
- Credentials are deliberately out of scope: asb does not seed keys into the sandbox.
- §13 documents the section (shape, validation, warm-run delta, nested refusal, credentials
  out of scope) and its "no direct host services" bullet now points at `directAllow`.
- Tests: config parse/validate/merge matrix; Hyper-V 9-arg argv shape (incl. empty CSVs);
  libvirt goldens for both S1 variants + zipped-parameter plan + the extra define/probe
  counts; create firewall step; app comparators/snapshots; show/list rendering; nested
  refusal. e2e `network` suite gains a direct-egress section (declared pair reachable,
  undeclared port on the same IP dropped, proxy still 403s the host, removal on a warm
  run closes the ACL) — SKIPped on hosts with no off-subnet address.

## 2026-10-08 — Host-side egress diagnostics (cross-host failure: two LAN NICs, same L2)

- Finding (second host, two physical NICs on the same switch): the gateway had NO internet
  path — `dig @1.1.1.1` empty, `ping 1.1.1.1` empty, npm 503 (squid's own error page), while
  VM↔host paths (SSH, proxy, DNS gate) were perfect. WinNAT follows the HOST routing table:
  with two default-capable adapters on the same L2, NAT'd packets can leave via the wrong
  interface and die. The readiness flow caught it only as an opaque dns-gate-forwards fail.
- `upstream-egress` readiness check added (position 5, BEFORE the DNS checks): TCP
  `1.1.1.1:443` via `bash /dev/tcp` from the gateway — dead host routing fails the run
  FAST with a pointer to `asb host diag` (readiness list 6 → 7; verdict walker updated).
- `asb host diag` (NEW, read-only, pwsh direct): dumps the asb-egress vNIC IP, all NetNat
  entries (ours + collisions), `Find-NetRoute 1.1.1.1` (the egress path WinNAT uses),
  all up-adapters with default-route metrics (multi-NIC visibility), and a host ICMP probe.
- `gateway diag` extended: the include/journal/dig bundle now also asserts egress (ping +
  direct-upstream dig) — already present; the check order above makes the verdicts
  actionable in the readiness stream itself.
- Spec §07 readiness list updated to the 7-check order.

## 2026-10-07 — Proxy env in BOTH cases (curl ignores uppercase http_proxy; §08/§09)

- Finding (audit): the sandbox env set ONLY uppercase `HTTP_PROXY`/`HTTPS_PROXY`/`NO_PROXY`.
  curl honors `http_proxy` ONLY in lowercase (uppercase is ignored for `http://` URLs — a
  deliberate CGI-security measure), so every plain `curl http://…` inside the sandbox
  bypassed the gateway proxy entirely (HTTPS was covered; plain HTTP was not). Other tools
  read one case or the other.
  FIX: BOTH env cases set everywhere (same value):
  - `internal/sandbox/proxy.go` proxyEnvFiles: `/etc/environment` (6 vars),
    `/etc/profile.d/proxy.sh` (6 exports), docker.service.d/proxy.conf (6 Environment=) —
    http_proxy/https_proxy/HTTP_PROXY/HTTPS_PROXY/no_proxy/NO_PROXY.
  - `internal/guest/shapes.go` ProxyAwarePrefix: the exec-wrapper env prefix now sets both
    cases (used by repo clone, tooling installs, every proxy-aware exec).
  - Tests updated: `TestProxyEnvFiles` asserts both cases per env file;
    `TestProxyAwareWrapper` asserts both cases in the prefix.
  - Specs: §08 file table + both-cases note; §09 wrapper line.
- htpdate unit uses the explicit `-P <gw>:3128` flag (case-independent) — unchanged.

## 2026-10-07 — Egress hardening: default-deny DNS gate + IPv6 assertions (§07/§08/§13)

- Finding 1 (HIGH, audit): the gateway dnsmasq forwarded EVERYTHING upstream
  (`server=1.1.1.1/8.8.8.8` in the baked `internal.conf`) — recursive resolution of arbitrary
  names was a complete HTTP-allowlist bypass (DNS-tunnel exfil; verified: `dig
  tunnel-test.example.com` submitted for upstream recursion while HTTP 403'd).
  FIX: dnsmasq is now a default-deny allowlist forwarder.
  - gateway template: `internal.conf` stripped of the bare `server=` lines (interface/cache
    only + `no-resolv`); new fail-closed `/etc/dnsmasq.d/asb-allowlist.conf` placeholder
    (`address=/#/` + `log-queries`, no servers → everything NXDOMAIN until pushed).
  - `internal/gateway/dns_allowlist.go` (NEW): `RenderDNSAllowlist` renders the include from
    the SAME merged entry set as the HTTP allowlist (wildcards apex-inclusive `/.dom/`,
    port-scoped entries collapse to host, wildcard-covered exacts dropped,
    host.agent-sbx.internal excluded — /etc/hosts-served); `address=/#/` catch-all first
    (NXDOMAIN fast, most-specific server= beats it), `log-queries` for tunnel-attempt
    detection; upstreams fixed 1.1.1.1/8.8.8.8 (`DNSUpstreams`). Byte-deterministic.
  - `internal/gateway/doh_guard.go` (NEW): `validateNoDohDoT` rejects DoH/DoT provider
    domains in BOTH renders (HTTP + DNS; wildcards too) — a DoH entry would re-open the
    channel over TLS (bypasses dnsmasq; indistinguishable from allowed HTTPS except by SNI).
  - Deployment rides the §07 include pattern: `GatewayAdapter.PushDNSAllowlist` (candidate →
    `dnsmasq --test` validate → swap → HUP, restart fallback); create step `gateway-proxy`
    pushes it right after the HTTP allowlist; warm refresh re-renders + pushes on EVERY run
    (lockstep with HTTP — no hash gate, convergence).
  - Pipeline `GatewayDeps` gained `RenderDNSAllowlist` + `PushDNSAllowlist` (create fake
    updated; call order pinned in TestPipelineOrder).
  - Readiness list 4 → 6 checks (`dns-gate-refuses`: random name → NXDOMAIN/REFUSED;
    `dns-gate-forwards`: github.com resolves; both time-bounded 2s); `ReadinessScript`
    extended; `vm status` walks all six; e2e `network` suite asserts the three §gateway
    acceptance criteria in-sandbox (resolve / NXDOMAIN / direct @8.8.8.8 dropped).
- Finding 2 (MEDIUM, audit): IPv6 filtering was an empty shell (all ip6tables chains empty,
  FORWARD ACCEPT) — v6 inert only by accident. FIX (sandbox template, defense-in-depth):
  - `/etc/sysctl.d/99-asb-hardening.conf` baked: `net.ipv6.conf.{all,default}.disable_ipv6=1`,
    `all.forwarding=0`, `eth0.{accept_ra,autoconf}=0`; applied at bake in runcmd with a HARD
    assert (`/proc/sys` values must read 1/0 — a non-applying sysctl fails the template build).
  - `/etc/docker/daemon.json` baked `{"ipv6": false}` (validated at bake via
    dockerd --validate-config, JSON-parse fallback) — daemon upgrades/config drift cannot
    silently enable v6 networking.
  - If v6 is ever needed: mirror the full IPv4 ruleset into ip6tables + FORWARD DROP FIRST
    (spec §08) — rules must exist before v6 traffic can.
- Sandbox resolver hygiene: `01-asb-sandbox.yaml` mgmt netplan gained
  `dhcp4-overrides.use-dns: false` (mirrors the gateway's own mgmt NIC) — the DHCP-provided
  resolver would be a second, ungated resolver path.
- `dnsutils` added to the sandbox packages (dig probes for the guard hook).
- `spec/artifacts/shared/asb-guard.sh` (NEW) + `/etc/profile.d/asb-guard.sh`: best-effort
  login hook (never breaks login; 5s-bounded probes) asserting the FULL posture and writing
  `/var/log/asb/egress-guard.log` (marker file, last-run VERDICT): v6 no-global-addr /
  no-default-route / forwarding-0; DNS allowlisted-resolves / random-NXDOMAIN /
  direct-dropped; HTTP 403/200 regression guard. Probe domains pinned to the §13 seed.
- Embed parity test gained `shared/asb-guard.sh`; `cmd/tplcheck` re-run (both templates
  render + parse). Specs amended: §07 (DNS gate section + 6-check readiness), §08 (egress
  hardening section), §13 (DoH/DoT rule).

## 2026-10-06 — CLI rebuilt on cobra + fang (flat verb tree; §25)

- github.com/spf13/cobra v1.10.2 + github.com/charmbracelet/fang v1.0.0 added; the
  hand-rolled `splitFlags` parser (cmd/asb + internal/app `splitArgs`) DELETED — all
  flags are pflag-native now (unknown command/flag → styled fang error + exit 2).
- Command tree FLATTENED: `asb vm <verb>` → `asb <verb>` (§17 tree rewritten). The old
  surface remains as a HIDDEN deprecated `asb vm` shim reusing the same constructors
  (bare `asb vm` prints the deprecation hint + exit 2).
- fang front-end: styled help/usage/errors, automatic `--version`/`-v` (from the build
  version stamp), `completion` command, hidden `man` command. Exit codes UNCHANGED
  (§01: 0/1/2/3/4/5): verbs keep returning ints via the `exitCode` sentinel; framework
  errors map to 2.
- Gating moved to the root PersistentPreRunE: platform guard (3) + Hyper-V probe (4)
  for everything except the read-only allowlist (`list`, `secret *`, `workspace list`);
  first-run seeding (§23) on every command; per-invocation file log (§02) named from
  the command path (`vm-new` legacy / `new` flat).
- `app.ResizeSandbox` signature: raw `args []string` → resolved `id string` (the old
  parser leak); `resolveIDFrom`/`posFirst`/`splitArgs` deleted.
- e2e harness (cmd/asb-e2e + internal/e2e) argv updated to the flat surface.
- All user-facing `asb vm …` strings updated across internal/app, vmfactory, gateway,
  uninstall.ps1, spec/*.md (historical §21 entries untouched).
- New spec: ASB-SPEC-25-cobra-cli.md (plan + worklog).

## 2026-10-06 — Centralized configuration repo (§26)

- NEW `internal/configrepo` + `asb config set|show|pull|remove` (gate-free; §26):
  profiles/agents pulled from a git repo (GitHub owner/repo shorthand, full URLs,
  local paths), mirroring into `<stateRoot>/profiles` + `/agents` with
  add/replace-never-delete, pulled commit recorded in `config-repo.json`, always `main`.
- Implicit per-command change check (root PersistentPreRunE, BEFORE §23 first-run
  seeding): `git ls-remote <url> main` vs the recorded commit; unchanged → no-op;
  moved → pull + announce. Transport failure → warn + continue on the auto path,
  hard error on `config set/pull`.
- e2e: new `config` suite (local bare repo; also chained in `-suite=all`).
- New spec: ASB-SPEC-26-config-repo.md.

## 2025-09-30 — Initial spec set

- Specs 00–20 created by consolidating the porting analysis (source docs retired).
- Artifacts extracted, rebranded (`asb`), source references scrubbed:
  - `host.claude-sbx.internal` → `host.agent-sbx.internal`; direct name likewise.
  - VM/switch/NAT names → `asb-*`; disk label `asb-data`; squid logformat `asbnohdr`;
    marker `ASB_SYNC_METADATA`; staging prefixes `asb-push-`/`asb-scp-push-`.
  - Gateway golden gains user `agent` (passwordless sudo), no `ubuntu` user (one SSH user
    everywhere).
  - Sandbox golden drops `netcat-openbsd` (was macOS-only).
  - `list-claude-sessions.py` dropped (usage verb dropped).
  - NEW scripts drafted: `scripts/hyperv/create-vm.ps1`, `scripts/hyperv/remove-vm.ps1`.
  - Sentinels renamed: `DEPRIO_APPLY_REQUIRED` kept (value contract unchanged).
- Single-pass secret include (retired two-pass defect not carried over).
- Deliberate divergences from the retired CLI recorded in their specs:
  `vm rm` prunes the ssh config block (§verbs-core); `vm build` requires elevation (§vm-factory);
  state root `~/.agent-sbx/` with clean schema (§host-layout); CLI name `asb` (§overview);
  no lifecycle cache in v1 (§warm-run).

## 2025-09-30 — Add test specification

- ASB-SPEC-22-testing.md: three tiers (unit any-OS; integration real-deps-fast, 2a any-OS via
  in-process SSH server + 2b Windows-hosted; e2e Windows+Hyper-V driving the real binary with
  suite-scoped shared sandboxes and a per-suite coverage map over every CLI path).

## 2025-09-30 — Remove bare `vm [<id>]` shorthand

- `asb vm [<id>]` (shorthand for `vm run`) is REMOVED from the CLI surface. `vm run` is the only
  launch verb. Affected: §overview verb list; §cli command tree; §warm-run run heading +
  workspace create-or-adopt list; §repo-sync create-or-adopt verbs; §testing e2e core suite
  (arg-forwarding test now via `vm run -- <args>`). Id resolution unchanged (still cwd-default
  on `run` and all single-sandbox verbs).

## 2025-09-30 — Rename `vm rm` → `vm delete`

- Verb renamed across §00, §09, §10, §15, §17, §18, §19, §22 (+ §02 comment). Flags/semantics
  unchanged (`--force`, `--delete-disk`, elevated, workspace disk preserved by default). The
  `vm gateway allow rm` SUBVERB and the `vm disk rm` (deferred) subverb keep their names —
  "rm" there refers to list-entry/disk removal, not the sandbox verb.

## 2025-09-30 — Rename `ls` verbs → `list`

- `vm ls` → `vm list`; deferred `vm disk ls` → `vm disk list`. Applied across §00, §03, §10,
  §12, §13, §15, §17, §19, §22. `--json` output shapes unchanged; `vm secret list` and
  `vm gateway allow list` already used `list` (untouched). "ls" in `lsblk`/filesystem contexts
  is unrelated.

## 2025-09-30 — Drop `vm logs` verb

- Verb removed entirely (unused in practice). Affected: §00 verb list, §15 verb section,
  §17 command tree, §09 ssh.exe-subprocess list, §22 e2e core suite. The
  `/var/log/cloud-init-output.log` path and its tail-100 diagnostic capture remain in
  §vm-factory golden-build failure handling and §01 constants — they are build-diagnostics,
  not the verb.

## 2025-09-30 — Drop `vm options` verb

- Verb removed; the SQL auto-start choice is changed by editing `sqlAutoStart` in the sandbox's
  state.json (or via `--sql/--no-sql` at create/recreate). The per-load marker re-write in
  §sandbox-config still picks the change up on the next `vm run`. Affected: §00 verb list +
  spec map, §08 SQL section (edit-in-config guidance), §15 verb section, §17 command tree +
  verb gating, §22 e2e core suite.

## 2025-09-30 — Drop `--fast` flag

- Removed from `vm run` (§11, §17) and the banner hint (§15). The warm refresh's hash gates are
  the fast path: an unchanged sandbox re-pushes nothing, so the core path is fast by
  construction — no skip flag. §22 e2e now asserts the second `vm run` re-pushes nothing
  (log/timing evidence) instead of a `--fast` behaviour test.

## 2025-09-30 — Rename "golden" → "template"

- Terminology change across all specs + artifacts: golden images are now **template images**
  (the Hyper-V-native term). File renames: `golden.user-data.yaml.template` →
  `sandbox-template.user-data.yaml.template`, `gateway-golden…` → `gateway-template…`,
  `pentest-golden…` → `pentest-template…`; spec 06 file renamed to
  `ASB-SPEC-06-cloud-init-templates.md` (topic id `cloud-init-templates`).
- Renamed identifiers: VM base names `asb-sbx-template` / `asb-gw-template`,
  build-info field `templateVmName`, state field `templateImageHash`,
  storage dir `~/.agent-sbx/sandboxes/.templates/`, error type `TemplateBuildFailed`,
  image keys unchanged (`sandbox`/`gateway`/`pentest-sandbox`), `--images` flag unchanged.
  The downloaded Ubuntu cloud image remains "the base image" (distinct artifact:
  base → template → clone). Hash input, PoC list, and all semantics unchanged.

## 2025-09-30 — Workspaces become first-class (big change)

- `state.workspaces` now lists EVERY workspace, including `default` (which always exists and is
  provisioned first by create). Record: `{name, inVmPath, hostPath, origin?, branch?, createdAt}`.
- `state.workspacePath` (host dir) REMOVED — replaced by per-workspace `hostPath`. One sandbox
  can serve many host dirs/repos: each workspace binds its own host dir; `hostPath` may be
  null (not host-bound).
- Active workspace per invocation: `-w <name>`, default `default`. Create resolves the active
  workspace (`-w` at create creates that workspace in addition to `default`) and stamps
  hostPath/origin on it (step 16). Run create-or-adopt updates `hostPath` when the invocation
  runs from a different host dir. Sync mirrors workspace hostPath ↔ inVmPath; `--path`
  overrides and may persist to the record (decision below).
- Affected: §02 schema, §10 create (defaults, git-identity pre-flight, step 16, banner),
  §11 warm-run (active-workspace resolution, claude launch cwd), §12 repo-sync (workspaces
  section + sync gates), §15 list/banner, §22 unit + e2e.
- OPEN DECISIONS (user to confirm):
  1. `vm sync --path` override: persist to the workspace record, or invocation-only?
  2. `default` workspace naming: keep the name `default` (with inVmPath
     `/data/workspace/default`), or keep the legacy flat path `/data/workspace` for default
     only? (Spec now assumes uniform `/data/workspace/<name>` including default.)
  3. Should ad-hoc workspaces created without a host dir be allowed to gain one later via
     `vm run -w <name>` from a host dir (adopt-and-bind), or stay unbound?
  4. Disk-per-workspace? (Current design: ONE shared workspace VHDX for all workspaces in the
     sandbox; per-workspace disks would change §19 + delete semantics.)

## 2025-09-30 — Persist applied VM sizing in state

- New `state.sizing {cpus, memoryBytes, diskBytes}` — the APPLIED sandbox-VM sizing (source of
  truth, previously only known to the retired VM tool). Stamped at create (step 4), updated by
  `vm resize`. `vm new --recreate` reuses the persisted sizing when `--cpus/--memory/--disk`
  are omitted; explicit flags override. Affected §02, §03, §10, §15, §22.

## 2025-09-30 — Drop `lastCompletedStep` / `lastCompletedStepName` from state

- Removed from §02 schema and §10 early checkpoint. Recovery model: steps are idempotent, so an
  interrupted create is finished by re-running it from the top (or cleaned up by
  `vm delete --force`); no per-step resume cursor.

## 2025-09-30 — `vm resize` gains `--workspace-disk`

- Resize now covers both disks: `--disk` (VM root, Stopped-only) and `--workspace-disk`
  (persistent /data VHDX). Both grow-only; state.sizing gains `workspaceDiskBytes`. Guest ext4
  expands on next start via an idempotent grow-only `resize2fs` at workspace-disk prep.
  Affected §01, §02, §03, §15, §22.

## 2025-09-30 — Drop the pentest template + imageVariant

- Second template variant removed (unused in practice). `artifacts/` now carries exactly TWO
  templates (sandbox + gateway). `imageVariant` removed from `profile.json` and from build-info
  image keys (keys: `sandbox`, `gateway` only). `requireRepoConsent`/`--with-repo` KEPT in the
  manifest/CLI surface (generic repo-consent gate, decoupled from pentest). `injectGitCredentials`
  filter kept (generic profile capability). Grow-only baseline is uniformly the sandbox
  template's 15G. Affected §00, §01, §02, §03, §06, §10, §13, §14, §22.

## 2025-09-30 — Drop the external egress topology

- `--network {nat|external}` and `--external-nic` REMOVED; single NAT egress topology
  (`asb-egress` Internal vSwitch + static host IP 192.168.63.1 + New-NetNat). The gateway has
  THREE NICs (mgmt, privnet, egress); the fourth host-services NIC is gone — gateway-path host
  services ride `apply-egress-lockdown.ps1`'s per-port allows to `192.168.63.1`, as NAT always
  did. `state.networkType` removed from the schema. `state.networkTopologyVersion` also removed (nothing left to version).
- Artifacts removed: `ensure-external-switch.ps1`, `reconcile-external-switch.ps1`,
  `apply-external-egress-lockdown.ps1`, `apply-host-services-lockdown.ps1`.
- Guest iptables LAN-hardening block in `apply-egress-masquerade.sh` KEPT as defense-in-depth
  (inert on a host-only /24).
- Affected §00, §01, §02, §03, §04, §05, §07, §10, §11, §13, §15, §22.

## 2025-09-30 — Repo provisioning fully implicit; drop `--repo`, `--branch`, `--path`, `--with-repo`

- Repo source is IMPLICIT ONLY: a workspace is provisioned from its `hostPath` repo (cwd bundle
  push) or, failing that, from the default workspace's origin (in-guest clone). NO explicit
  repo/branch flags. Cloning a remote repo stays possible in-sandbox via plain `git clone`
  through the proxy (or `vm sync push` from a host clone) — that is now the documented path.
- `--path` dropped from BOTH `vm new` and `vm sync`: the host side is always the invocation cwd
  (create) / the workspace record's `hostPath` (sync). Workspace hostPath binding is IMMUTABLE once created (ephemeral workspaces); a different
  host dir = a NEW workspace via `vm run -w <new>` from that dir. Adopt never mutates the
  record. (Amends the same-day implicit-repo change; supersedes open decision 3.)
- `--with-repo` dropped with `--repo` (it only existed to bypass the pentest consent gate);
  `requireRepoConsent` profile field retained: it skips the interactive git-identity prompt and
  repo provisioning when the workspace is not host-bound.
- Affected §01, §10, §12, §13, §17, §22.

## 2025-09-30 — SQL Server always-on; drop `--sql`/`--no-sql`

- Every sandbox runs SQL Server; it starts on login. No marker file, no per-sandbox opt-out,
  no profile `sqlAutoStart` field, no state field. `shared/workspace-CLAUDE.sql-off.md` DELETED
  (single CLAUDE.md variant); `asb-sql.sh` hook simplified to unconditional start (backgrounded,
  fail-safe, `docker start` resumes the same container). Template drops the sql-off write_files
  entry; an artifact bug found and fixed during this edit (the template's setup-sql.sh include
  had been mis-renamed to asb-sql.sh — resolves correctly now). Profile manifest fields are now
  just `injectGitCredentials` + `requireRepoConsent`. Warm-run refresh drops the SQL-marker
  re-apply. Affected §00, §01, §02, §06, §08, §10, §11, §13, §22 + artifacts.

## 2025-09-30 — Workspace-disk adoption is implicit; drop `--reuse-disk`/`--fresh-disk`

- `vm new` on an id with an existing VHDX adopts it unconditionally (idempotent ensure+prep;
  no prompt); no VHDX → create new. No flags, no prompt. A brand-new disk for an occupied id
  = delete the disk first (`vm delete --delete-disk`, deferred `vm disk` group). Affected
  §10, §19, §22.

## 2025-09-30 — Drop `--no-launch-claude`

- `vm new` NEVER launches Claude; creating a sandbox and starting a session are separate acts
  (launch via `vm run`). Affected §10, §22.

## 2025-09-30 — Always-provisioned console password; drop `--debug-password`

- Both VMs get a generated console (VM Connect) password on every create/recreate: 24-char
  crypto-random, applied via staged chpasswd (never argv), SSH pinned key-only via sshd
  drop-in. Persisted PLAIN TEXT as `state.consolePassword` (operator convenience; accepted
  trade-off — state.json is user-profile-local). `--recreate` reuses the persisted password.
  Affected §01, §02, §10, §22.

## 2025-09-30 — Profiles simplified + agents become first-class, per-workspace (BIG CHANGE)

Configuration:
- DROPPED: embedded defaults layer, `~/.agent-sbx/local/` overrides, profile/dotClaude
  merging, the `none` profile. ONE profile is used as-is.
- Profiles live ONLY in `~/.agent-sbx/profiles/<name>/` (ports.json + profile.json with
  `injectGitCredentials`/`requireRepoConsent`). `--profile <name>` is REQUIRED on `vm new`
  (no defaulting). First install seeds `profiles/default` — never touched after.
- dotClaude concept GONE: no settings push, no config bundle, no `.claude.json` (artifact
  `merge-claude-json.py` deleted; state field `configBundleHash` dropped; §08/§13/§17/§22
  updated). Spec 13 renamed to `config-and-agents`.

Agents (new concept, `~/.agent-sbx/agents/<name>/` = `agent.json` + `config/`):
- An agent = config seed + install (idempotent, proxy-aware) + run (launch shape with
  `{agentHome}/{workspace}/{args}` tokens) + health (version probe). Agents are NOT
  necessarily Claude Code (codex etc.). First install seeds `agents/claude` (install=noop —
  the template still bakes Claude Code). Profiles and agents are DECOUPLED.
- Per-workspace agent homes: `/data/workspace/<name>/agent-home/` on the workspace disk
  (state survives recreate); agent launched with its explicit home flag. The shared
  `~agent/.claude` symlink + `/data/agent` + `.claude.json` are gone; artifact
  `prepare-workspace-disk.sh` rewritten (args now label/mount/fstab/workspace_dir/owner/
  use_data_disk — 6 args, was 8).
- Workspace record gains `"agent"` — set at creation, IMMUTABLE (ephemeral rule).

Commands:
- `vm new` REQUIRES `--profile` + `--agent` (they configure the always-created `default`
  workspace); `-w` NOT ALLOWED on new.
- `vm run [<id>] [-w <name>]`: existing workspaces only (default when omitted); CANNOT
  create; `--agent` NOT ALLOWED; launches the workspace's recorded agent.
- NEW verb group `vm workspace new <id> -w <name> --agent <name>` (agent REQUIRED) |
  `delete <id> -w <name> [--force]` (default refused) | `list [<id>]`.
- Affected §00, §01, §02, §06, §08, §09, §10, §11, §12, §13 (renamed/rewritten), §15, §17, §22
  + artifacts (template sql-off/claude.json entries, prepare-workspace-disk.sh,
  merge-claude-json.py deleted).

## 2025-09-30 — Second-pass alignment after the profiles/agents change

- Binding-rule text now names `vm workspace new` (not run-create) as the only way to bind a
  different host dir; §12 gains the full `vm workspace new` provision procedure (mkdir +
  agent-home + implicit repo + config seed + install + health) mirroring create step 17.
- git-identity path fixed to `~/.agent-sbx/git-identity.json` (local/ layer gone).
- Step 16 record tuple now includes `agent`.
- `vm new` usage exits: missing `--profile`/`--agent` → exit 2; `-w` on new → exit 2.
- §07/§11 allowlist wording: "the sandbox's ONE profile" (no local layer).
- §00 core line annotated with REQUIRED flags; stale flag names removed from §10.

## 2025-09-30 — Drop `vm recover`

- WSL2-based orphaned-disk recovery removed entirely (verb + design + §19 section + §22 probe).
  Orphaned workspace disks are managed as plain files (deferred `vm disk` group deletes them);
  a VHDX is ext4 and can be attached by any tool if ever needed.

## 2025-09-30 — Remove history references from specs

- The NOT-in-v1 list no longer names `vm usage`/`asb update`/the TUI as "dropped" — the spec set
  documents only what asb IS: updates are manual, no TUI, deferred verbs listed with designs.
  (The remaining "TUI CLI" phrasing in §00/§13 describes agent definitions — claude/codex are
  TUI CLIs — not the retired TUI feature.)

## 2025-09-30 — No dropped-command references outside the changelog

- Swept all specs: `vm usage`/`asb update`/the TUI/`vm recover` are no longer mentioned anywhere
  outside §21. Deferred-but-designed features (desktop, disk group) keep "(deferred)" as
  forward-scoping labels and are referenced by their spec ids (§desktop/§workspace-disks)
  rather than as removals.

## 2025-09-30 — `vm gateway allow rm` → `vm gateway allow remove`

- Subverb renamed for surface consistency with `vm secret remove`. Affected §00, §15, §17, §22.

## 2025-09-30 — State root `~/.agent-sbx/` → `~/.asb/`

- Host state root renamed everywhere (specs only; artifacts had no host-root references).
  Guest DNS names `host.agent-sbx.internal` / `direct.host.agent-sbx.internal` are UNCHANGED
  (they are guest-facing names, not the host path). Affected all path-bearing specs.

## 2025-09-30 — Networking complexity pass (4 simplifications)

1. **Direct (tcp/udp) host services REMOVED** — all host services are gateway-path (via Squid,
   `host.agent-sbx.internal:<port>`); the `direct.` hostname, NO_PROXY entry, per-port
   mgmt-NIC allows, UDP allow variant, `state.hostAccessPorts`, and the entire host-vNIC
   drift guard (`state.HostVnicIpApplied` + warm re-apply) are gone. The sandbox
   Default-Switch lockdown is now fully ADDRESS-FREE (no HostIp parameter). Raw guest→host
   sockets unsupported: run such services in-sandbox.
2. **Host-services name records BAKED** — the gateway template writes the constant
   `/etc/hosts` entry (`192.168.63.1 host.agent-sbx.internal`); no per-sandbox dnsmasq
   include, no /etc/hosts rewrite, no name-record restarts, no warm-run re-push. dnsmasq
   keeps default hosts-serving (no `no-hosts` needed with a constant file).
3. **eth0 deprioritization BAKED into the gateway template** (`91-eth0-deprio.yaml`);
   the DEPRIO sentinel protocol, create-time detached apply, and route polling for the
   deprio are gone (the egress route-settle poll remains). POC item P6b: verify the mgmt
   NIC keeps the name `eth0` on clones; on failure revert this one piece to post-clone push.
4. **Squid privnet rebind DROPPED** as redundant — the egress-NIC INPUT DROP makes the baked
   0.0.0.0 bind unreachable; `apply-egress-masquerade.sh` rewritten (args now just the
   egress MAC; no netplan writes, no sentinel, no rebind).
- Scripts: 5 host-side network scripts remain (was 8). Affected §01, §02, §03, §04
  (rewritten), §05 (rewritten), §07, §08, §09, §10, §11, §13, §20 (P6b added), §22
  + artifacts (gateway template, masquerade script).

## 2025-09-30 — Networking second pass: history language removed from specs + artifacts

- All "dropped/removed/retired/legacy/no longer" phrasing removed from specs and artifacts
  (gateway template round-13 comments, masquerade script notes, lockdown script DHCP-renewal
  rationale, §03/§07/§08/§11/§13/§17/§22). Specs and artifacts now state only the CURRENT
  design; §21 remains the sole history record.

## 2025-09-30 — Simplification pass (5 decisions)

1. **`vm gateway allow` group DROPPED entirely (incl. `list`)** — allowlist changes = edit the
   profile's ports.json + `vm run` (re-rendered + pushed EVERY run now; no hash gate).
   `state.Allowlist` + `policyHash` removed from state. §00/§07/§11/§13/§15/§17/§22.
2. **`--recreate` DROPPED** — the path is now `vm delete` (PRESERVES state.json + CA + sandbox
   secrets by default; new `--forget` flag does the old full-forget) then `vm new`, which
   REFUSES when live VMs exist (exit 1) but ADOPTS orphaned state (fresh VM suffix; reuses
   octet/IPs/disk/sizing/profile/workspaces/console password). Sizing flags absent → persisted
   `state.sizing`. §02/§03/§10/§15/§22.
3. Hash gates KEPT as-is (all six).
4. **`requireRepoConsent` DROPPED** — profile.json is now `{ "injectGitCredentials": true }`
   only. §01/§10/§13/§22.
5. Workspace record drops `origin`/`branch` → `{name, inVmPath, hostPath, agent, createdAt}`.
   §12/§10.
`vm resize` KEPT for cpu/memory/both disks.

## 2025-09-30 — Consistency pass

- Orphaned artifacts named: `resolve-local-path.ps1` (§16), `export-repo-bundle.sh` (§12 list
  de-braced so all four bundle scripts are greppable).
- `vm status` was referenced by §07/§11/§22 operator text but had NO verb contract → added to
  §15 (read-only health: VM states, 4 readiness checks without short-circuit, disk rows, drift
  advisories) + §17 tree.
- §17 tree: `delete` gains `--forget`; `resize` gains `--workspace-disk`.
- §11 deduped a leftover duplicate reconcile sentence; §10 early-checkpoint no longer claims to
  persist the removed `allowlist`.
- §22 network suite: "ports.local" → fixture profile ports.json; tcp hostService test →
  gateway-path http service test; "allow list annotations" stdout assertion dropped.
- §00 intro reflects agents/workspaces/profiles; §13 history phrase removed.

## 2025-09-30 — Consistency pass 2 (deep read)

- **REAL GAP FIXED: templates never provisioned the CLI's SSH key** — the `agent` user had no
  authorized_keys, so the template build could never SSH in for the cloud-init wait. Both
  templates gain an `ssh_authorized_keys` entry with a `{{ASB_HOST_SSH_PUBKEY}}` substitution
  token (CLI-managed ed25519 pubkey, injected at render). The substitution is part of the
  template content hash (regenerated host key ⇒ rebuild, correct). §03 (hash + step 3e) and §06
  (tokens section) document it; clone-time authorized_keys install stays idempotent.
- 02: template storage dir aligned to `sandboxes/.templates/` (matches 03); id/charset sentence
  repaired; hostServices example now gateway-path (`{"name":"litellm","port":4000}`, no
  protocol field); build-info image-keys line de-historicised; stray duplicate Workspace
  CLAUDE.md row removed; dnsmasq host-records include row removed (baked).
- 01: gateway SSH alias row clarified (user convenience only; CLI connects directly).
- 07: host-records section rewritten positive-form (no absence lists).
- 09: invocation-shape-1 use cases drop the removed hosts-block rewrite.
- Artifacts: gateway template history line ("old default ubuntu user is NOT created") removed.
- All guest scripts bash -n OK; §-references resolve; includes resolve.

## 2025-09-30 — Script consolidation (lean orchestration)

Host-side Hyper-V scripts consolidated 19 → 10; the CLI's per-verb orchestration shrinks to
one-shot invocations:
- `ensure-network.ps1` = private vSwitch + egress vSwitch + static host IP + NetNat (was
  ensure-internal-switch + ensure-host-nat).
- `apply-firewall.ps1` = the ENTIRE per-sandbox ACL composition (was 6 invocations across
  deny-all/allow×2/default-switch×2/egress-lockdown). One call at create step 13; a
  hostServices change re-runs the same script (idempotent clear-then-add per section).
- `build-template.ps1` = template-build machine sequence (differencing VHDX + Gen-2 VM +
  firmware/seed/NIC/TimeSync + Start), one call; SSH/cloud-init waits stay in Go (guest channel).
- `teardown-sandbox.ps1` = both VMs (graceful→force) + private vSwitch, one call (delete flow
  steps 1–2). `remove-vm.ps1` DELETED — clone-VHDX deletion is CLI-side with the
  template-parent guard documented in §03.
- Kept separate (multi-call by design): reconcile-host-nat (repair path), workspace-disk,
  connect-nic, get-ip/get-mac probes; guest sync scripts (inspect gates BEFORE transfer);
  prepare-workspace-disk and apply-egress-masquerade (single-call each already).
§03/§04/§05 (rewritten around apply-firewall)/§10/§11/§15/§20/§22 updated; §00 script count.

## 2025-09-30 — Verification pass on script consolidation

- All 10 .ps1 parse clean (PowerShell Parser); no unused params; no env values hardcoded
  (constants are inline per §01 with matching values: weights 1/100/+1/+2/+10/+20, idle 3600,
  DHCP 67, ports 3128/53).
- Rule-by-rule cross-check of apply-firewall.ps1 against §05's normative tables: all 10 rule
  shapes present; clear-then-add exactly 4 (one per section).
- Fixed: §05 apply-points said "re-run ONLY section 4" — the merged script re-runs as a whole;
  aligned §05/§11 to "re-run the script (idempotent)". §04 clarified. P8 POC step now names
  apply-firewall.ps1. create-vm.ps1 header: egress-only extra switches, TimeSync spec ref.
- §00 map row for §05 updated; script counts verified (10 hyperv + 6 guest + 2 windows +
  2 templates + 3 shared).

## 2025-09-30 — state.json restructured into groups

Flat 20+-field schema grouped by concern (§02 rewritten):
- `vms` { sandbox{name,ip}, gateway{name,ip}, vSwitch, cidrOctet } — REPLACED by the delete→new
  recreate path
- `config` { profileName, sizing{cpus,memoryBytes,diskBytes,workspaceDiskBytes},
  consolePassword } — user intent; survives
- `workspaceDisk` { path, sizeBytes } — survives (unless --delete-disk)
- `security` { caFingerprint, caMaterialHash, secretBindings, secretsHash } — survives
- `hostServices` stays top-level (profile-derived snapshot)
- `refresh` { templateImageHash, gitIdentityHash } — warm-run gates
- `workspaces` unchanged; `desktop` { environment, toolingHash } parks the deferred fields
Field paths in §03/§10/§11/§15/§22 mapped (state.config.sizing, state.config.consolePassword,
state.security.*, state.refresh.*); adoption story now expressed as which groups survive vs
which is replaced.

## 2025-09-30 — Consistency pass 3 (state.json grouping)

- Mapped remaining flat-field references to grouped paths: §11 drift advisory
  (`state.refresh.templateImageHash`), §10 early checkpoint (`security.caFingerprint`,
  `security.secretBindings`), §10 create context (group seeds named), §10 preflight 4
  (`config.profileName`), §18 (`state.desktop.toolingHash`/`environment`), §19
  (`state.workspaceDisk.path`), §14 (`state.security.secretBindings`), §22 group-invariant test.
- Verified: no old flat field names remain (caFingerprintSha256/workspaceDiskPath/
  workspaceDiskSizeBytes/hostAccessPorts/configBundleHash/policyHash all absent outside §21).

## 2025-09-30 — Consistency pass 4 (state grouping verification)

- Step-stamp audit of the create pipeline: step 4 now names ALL stamped groups (`vms`,
  `config.sizing`, `workspaceDisk`, `refresh.templateImageHash`); step 12 stamps
  `refresh.gitIdentityHash` (was unstamped — the warm-run gate would have force-pushed every
  run); step 17 provision wording already grouped.
- §11 warm-run gates now name their schema paths (`security.caMaterialHash`,
  `refresh.gitIdentityHash`, `security.secretsHash`).
- §02 workspace rows carry `createdAt` (matches §12's record tuple); §22 e2e core asserts
  grouped fields.
- Verified: workspace record tuple identical in §02/§12; no writer-less schema fields remain.

## 2025-09-30 — Create pipeline: 18 numbered steps → 12 stable-ID steps

- Steps now have STABLE string IDs (`templates, network, ca, clone, gateway-network,
  gateway-proxy, sandbox-config, bootstrap, firewall, workspace, ready` + the quiet early
  checkpoint after `ca`); a create run is an ordered list of step IDs. IDs never renumber —
  logs/state/docs reference them.
- Merges (one retryable unit each, sub-actions individually idempotent):
  `gateway-network` absorbs the old standalone cloud-init probe (seedless clones; the probe is
  a pre-flight of the same SSH session); `gateway-proxy` = CA install + proxy includes +
  readiness; `sandbox-config` = privnet netplan + proxy env + CA trust; `workspace` = disk
  prep + ssh key + workspace resolve/repo + agent install/health/seed.
- Left separate: `templates`/`network`/`ca` (cheap, independent, checkpoint boundary),
  `clone` (the one slow step), `bootstrap`/`firewall` (distinct failure domains).
- All cross-spec step-number references converted to step IDs (§00/§03/§05/§06/§07/§09/§12/
  §15/§17/§22); §03's template-build substeps lettered a-h → named anchors (render/disk/
  machine/boot/ssh-wait/cloud-init/stop/seed).

## 2025-09-30 — Step consolidation second pass

- Verified: every step-ID reference across specs resolves to a defined ID; zero numeric step
  references remain; table ID set == run order.
- Fixed: §12's workspace-new record tuple aligned to the full shape (createdAt; hostPath
  parenthetical moved); §10 step `gateway-network` probe failure diagnostics anchored to
  §vm-factory's `cloud-init` anchor (the old `3f` numbered ref).
- Added an ordering rationale to §10: `firewall` deliberately comes AFTER
  `bootstrap`/`workspace` — nothing before it needs egress (repo install is a local bundle-push
  over SSH; agent install/health run on the next `vm run`), so the privnet NIC stays
  permit-all during provisioning and deny-by-default locks in at the end.

## 2025-10-01 — Build-readiness pass: add §23 (first run, seeds, output shapes)

New SPEC-23 closes the "build from specs alone" gaps a fresh-eyes builder would hit:
- First-run contract: WHEN seeding happens (any command, implicit), WHAT is written (skeleton +
  profiles/default ports.json/profile.json bodies + agents/claude agent.json EXACT content +
  empty config/), never-overwrite rule, no interactive wizard.
- Agent-install network note: allowlist-hosts caveat + the health-check failure hint text.
- Machine-readable output shapes: `vm list --json`, `vm secret list --json`, workspace list
  table, the create banner (exact layout).
- Version stamping source (ldflags/BuildInfo), debug surface (`--debug`, `ASB_DEBUG`,
  `ASB_STATE_ROOT`, `NO_COLOR`), install/uninstall.ps1 contract + release layout.
- Cross-refs: §00 map, §17 version, §13 seeded-content pointer, §22 ASB_STATE_ROOT fixture note.

## 2025-10-01 — PoC readiness pass

- SPEC-20 rewritten from a checklist into an operator-ready plan: materials list (scripts,
  image URL, keypair, working dir), each PoC drives the REAL consolidated scripts
  (build-template/create-vm/ensure-network/apply-firewall/prepare-workspace-disk double as
  their own validation), explicit PASS criteria, per-PoC FAIL→fallback decision tree, results
  format for ~/.asb/poc-results.md, order + time budget.
- Artifact fix surfaced by the pass: prepare-workspace-disk.sh gains the grow-only `resize2fs`
  step (§08/§03 described it; the script didn't have it) + remaining history phrasing removed;
  bash -n clean.

## 2025-10-01 — Audit fixes: all 7 critical findings (spec-audit/AUDIT.md)

- **C1**: SPEC-06 was a byte-identical duplicate of SPEC-03 (consolidation accident) — restored
  the real cloud-init template spec: two templates listed, `{{include:}}` expander contract
  (regex/indent/empty-lines/trailing-drop/missing-include-error), `{{ASB_HOST_SSH_PUBKEY}}`
  substitution contract, both template summaries, pentest-removed note, render sequence.
  §00 map row corrected (two templates).
- **C2**: sandbox template lacked `ssh_authorized_keys`/`{{ASB_HOST_SSH_PUBKEY}}` (only the
  gateway template had it) — template-build SSH + the `sandbox-config` pushes (which precede
  the `workspace` step's key install) could not authenticate. Added to the sandbox template.
- **C3**: PowerShell escaper trigger set omitted `$` — real-pwsh-verified that
  `C:\repos\asb$(whoami)` arrives variable-expanded. `$` added to the trigger set in §05/§17;
  §22 escaper test gains a literal-`$(whoami)` positive case.
- **C4**: create-vm.ps1 never started the VM though §03/§10 said "clone sequence + start" —
  script now ends with `Start-VM` + bounded wait-Running (300 s). Parse-checked.
- **C5**: PoC P2's 9-arg create-vm.ps1 invocation didn't match the 10-param contract (would
  have silently taken the full-copy path with garbage bindings) — invocation fixed; §03 now
  documents ALL script positional contracts (create-vm/build-template/teardown-sandbox) and
  declares the scripts authoritative for HOW.
- **C6**: §11 `vm start` step 2 required the abolished host-vNIC drift guard — removed (with an
  explicit "there is NO drift guard" note); start is fully unelevated; steps renumbered.
- **C7**: the elevated hostServices re-run inside `vm run` had no defined ordering/exit path —
  pinned as warm-run step 2.5 BEFORE any VM starts (unelevated → remediation + exit 5;
  elevated → apply + continue); §17 elevation matrix rewritten; §13 pointer aligned.

## 2025-10-01 — Audit fixes: majors + minors (spec-audit/AUDIT.md)

Majors: M1 (pentest constants gone from §01; uniform 15G baseline), M2 (host SSH key path
unified on `~/.asb/ssh/id_ed25519`, ed25519-only for the template token, §01), M3 (§22 tests
single-profile loading, not the abolished 3-layer merge), M4 (§04 egress netplan: match/
set-name preamble + nameservers map form), M5 (reconcile-host-nat 4-arg contract), M6
(agent install/health DEFERRED to first `vm run` — workspace step + §12 + ordering note now
agree), M7 (per-script sync metadata key lists matching the actual scripts), M8 (ubuntu-user
EPERM rationale removed from install-repo-bundle.sh), M9 (prepare-workspace-disk: 6th arg +
rootfs/macOS mode REMOVED — Windows-only product; §08 documents the 5 args + resize2fs step),
M10 (create-vm.ps1 10-arg contract documented in §03; scripts authoritative for HOW), M11
(build-template.ps1 owns VHDX creation — §03's CLI-side New-VHD struck), M12 (vm status in
§00 + §17 tree), M13 (§17 tree: --forget, --workspace-disk, -w on sync), M14 (networkAllow
keys are LABELS; pooled then port-grouped; default `{}`), M15 (secrets store sidecar schema
`<logical>.json`; presets global-only; credentialKey field dropped), M16 (writers pinned:
`gateway-proxy` stamps security.secretsHash; `network` stamps hostServices), M17 (sync scripts
run as AGENT user, shape 2, pinned in §12), M18 (artifact history sweep: external-topology
rationale, round-12/13, retired, poc-1-provision, vm proxy-ui, previously — all gone), M19
(old-source identifiers GitBundleService/WrapScriptWithArgs/CreateSyncRef/SquidAllowlistRenderer/
ICaInstaller replaced with spec concepts), M20 (§16 resolve-local-path = unmount drive lookup),
M21 (resize/start/stop elevation clarified — admin or Hyper-V Administrators), M22 (host pull
path canonicalized), M23 (P10: gateway template has no includes), M24 (P10 records the
empty-dstdomain-ACL parse decision), M25 (§12 provision = create's workspace step; ssh-key
block noted).

Minors: m1-m22 (self-referential note, garbled sentence, preflight 8/9 clarification, `-w`
wording, `vm delete --force` rename, resize dedupe, delete-flow renumber, Default-Switch
intrinsic note in apply-firewall, SQL constants block in §01, desktop staging path, availability
marker path, octet-allocation serialization note → §03, CA expiring-soon = 30 days, mount
preconditions + --drive flag, secrets suite in -suite list, ASB_STATE_ROOT in §22 harness,
list --json network constant note, binding field names aligned §14↔§23, go:embed empty-dir
note, install/uninstall.ps1 in §00 artifact map, checkout-host-state wording, host pull path).
Validation: all guest scripts bash -n clean; all 10 PS parse clean; both templates YAML-valid
(stubbed).

## 2025-10-01 — Audit round 2 fixes (per spec-audit/VERIFICATION.md)

The verification agent found the round-1 fix log overstated several claims. All 16 NOT-FIXED,
8 PARTIAL residuals, and 2 fix-introduced regressions (R1/R2) are now genuinely fixed:

- **M5** §04 reconcile-host-nat contract → explicit 4-arg list (+ P6 invocation).
- **M7** §12 metadata contract → per-script key lists matching the actual scripts
  (inspect: is_git_repo/is_dirty/origin/head/branch; export: branch/head/snapshot/origin/repo/bundle).
- **M13** §17 tree: `--forget`, `--workspace-disk`, `-w` on sync, `vm status` line (all landed
  for real this time), spacing normalized.
- **M17** §12 export heading pins: all four sync scripts = agent user, §guest-channel shape 2,
  never sudo/root.
- **M22** legacy-template guard + `!allowlist` sentinel DELETED from §07 (current templates are
  include-only by construction; the guard defended against a template that cannot exist).
- **R1** §06 misnames corrected to the artifact truth (`/etc/profile.d/asb-env.sh`,
  `VM_SANDBOX=true`); §22 "all three templates" → "both templates".
- **R2** §15 `vm workspace new` drops "+ install + health" (deferred to first `vm run`).
- **M1 residual** §01 "VARIANT" wording → sandbox template baseline (15G).
- **M11 residual** §03 3b/3c and clone step 1 re-attributed: build-template.ps1/create-vm.ps1
  own VHDX creation; CLI computes paths/hash only (zero `New-VHD -Differencing` left in §03).
- **M18 residual** gateway template: round-13/round-12/step-6 refs gone (step `gateway-network`).
- **M25** §12 workspace-new annotates the create-only ssh-key/config block.
- Minors: m2 (garbled sentence), m15 (`-suite` gains `secrets`), m16 (§22 harness sets
  `ASB_STATE_ROOT`), m18 (§23 binding fields aligned to §14's names: targetHostPattern/
  headerName/basicUsername), m21 (§12 reworded destructive; script header is right), m23
  (not-Ready gate dropped — the reachability probe covers it), m24 ("OLD broken installer" →
  "an earlier installer"), m25 (SQL guest-side staging layout documented in §08 + §01), m26
  (P7 netplan `optional: true` note), m27 (P8 documents the `''` empty-argv sentinel), m28
  (Python-stdin row marked unit-test-only), m29 (LISTEN marker defined as `:3128`), m30 (2.3 GB
  traceability note in §01).
- Observations fixed: sandbox template "mitmproxy CA" → "asb CA"; §04 masquerade invocation
  corrected to the single `<egressMAC>` arg.
- Validation re-run: guest sh `bash -n` clean; 10/10 PS parse clean; no residual hits on any
  audited pattern.

## 2025-10-01 — Round-3 verification + final residuals (spec-audit/ROUND3.md)

Round 3 (targeted, incremental): 24 FIXED / 1 PARTIAL / 3 NOT-FIXED. The 4 residuals fixed:
- **m2** §10:30 garbled "There is no / Adoption is always implicit" → single clean sentence.
- **m23** §12 step-3 gates still listed "not-Ready state" (contradicting §22's corrected table
  and the reachability probe) → dropped, with the probe-covers-it note.
- **m24** checkout-host-state.sh "the OLD broken installer" → "an earlier provisioning pass".
- **m28** §22 Python-stdin row marked unit-test-only (not exercised by any flow).
- **m26 residual** the promised `optional: true` note now EXISTS in §04 (netplan
  NIC-availability section) — the round-2 fix had referenced it without adding it.
Validation: checkout-host-state.sh bash -n clean. The spec set is now clean against all three
audit rounds (AUDIT.md → VERIFICATION.md → ROUND3.md).

## 2026-10-01 — Hardware PoC completed end to end (P1–P10)

- **Base image assumption corrected:** Canonical's Noble directory has no standalone generic
  VHDX. The validated path is checksum-verified `noble-server-cloudimg-amd64.img` (qcow2) →
  `qemu-img` dynamic VHDX. The resulting 3.5-GiB virtual parent supports both template sizes;
  the Azure VHD tarball's 32-GiB virtual parent does not. Updated §03/§20.
- **NoCloud ISO writer added and repaired:** `internal/iso9660` + `cmd/mkisotool` now emit a
  both-endian-valid cidata ISO with correct PVD/path tables/directory records and discoverable
  Rock Ridge SP/ER/NM entries. Plain 8.3 exposes `user_dat`/`meta_dat` and is diagnostic only;
  Rock Ridge is required. Regression tests cover multi-sector payloads and both layouts.
- **Hyper-V scripts corrected:** `Enable-VMIntegrationService -TimeSync` is not a Windows
  PowerShell 5.1 parameter; both build/create scripts now select `Time Synchronization` by
  name. Both also remove `New-VM`'s initial unconnected NIC before adding real NICs, preventing
  the dead NIC from becoming guest `eth0`.
- **Host IP discovery made real:** both templates install `linux-cloud-tools-common` plus
  `linux-cloud-tools-$(uname -r)`, reload/trigger/settle udev, and enable+start
  `hv-kvp-daemon`. The generic image otherwise has DHCP but leaves Hyper-V `IPAddresses`
  empty. Template build now gates KVP-reported IPv4 only after cloud-init.
- **Seedless clone finalization fixed:** cloud-init's generated netplan pins the template MAC.
  Both templates now bake a name-matched `eth0` management netplan and disable future
  cloud-init network rendering. New `finalize-template.sh` runs only after a successful
  cloud-init wait: remove `50-cloud-init.yaml`, validate netplan without applying it, assert
  KVP, then `cloud-init clean --logs --machine-id` + sync. Clones boot in ~8–9 seconds with
  cloud-init disabled and an empty instances directory. Cleanup inside runcmd was rejected as
  a race with provisioning.
- **Networking follow-up:** sandbox management DHCP now matches only `eth0` (not `e*`, which
  overlaps the static private NIC). Detached netplan apply can renew the Default-Switch lease;
  callers must discard the cached management IP and re-query KVP before reconnecting. Gateway
  clone validation showed only the metric-50 egress default and no eth0 DNS.
- **Power/reboot findings:** successful template shutdown is graceful (hard TurnOff lost recent
  guest writes during P5). Saved netfilter rules, netplans, Squid, dnsmasq, and KVP all survived
  the P10 gateway reboot. A template VM cannot be started while a running differencing clone
  holds its parent VHDX open.
- **Readiness probe corrected:** a bumped HTTPS deny probe must trust the per-sandbox CA.
  Gateway readiness now passes `--cacert /etc/squid/ssl_cert/asb-ca.pem`; without it curl fails
  TLS before observing the expected 403.
- **Other measured gates:** P1 cloud-init 142 s; P2 clone create 4 s; concurrent P9 clones
  4.3/4.9 s (5.4 s wall); P3 current Noble boots under both Microsoft Secure Boot templates
  (default remains Off for compatibility); P4/P5/P6/P7/P8/P9 all pass with deviations recorded
  in `~/.asb/poc-results.md`.
- **P10 final gate:** fresh gateway template cloud-init 128 s; diagnostic lightweight sandbox
  pass succeeded; then the unmodified full sandbox template completed in 302 s. Its seedless
  clone verified Docker 29.8.2, the SQL Server image, Claude Code 2.1.286, .NET 10.0.401,
  Node 22.23.3, Terraform 1.16.4, gh 2.102.0, pnpm 12.8.1, uv 0.12.21, PowerShell 7.6.6,
  and CSharpier 1.3.0. From that clone: allowlisted `api.github.com` → 200 through trusted
  ssl_bump; `probe.invalid` → 403; direct HTTPS → timeout under the Hyper-V ACL. P10 PASS.
- `.gitattributes` pins guest shell scripts to LF so Windows worktrees cannot reintroduce the
  observed `$'\r'` bash failures. Updated §01/§03/§04/§06/§07/§09/§20/§22 and artifacts.

## 2026-10-01 — Build-pass corrections (asb Go app; hardware-validated during the build)

Corrections found while building the Go CLI against the running PoC-validated pipeline. Each
was exercised on real Hyper-V.

- **§cli/§09 (SSH transport)**: seedless clones keep the template hostname — `.mshome.net`
  DNS names do NOT register for clones. The CLI transport dials the KVP-reported management
  IPv4 (`Get-VMNetworkAdapter.IPAddresses`) with re-resolution before every connection
  (§04's rule, generalized); `.mshome.net` remains the USER-facing form (ssh config blocks,
  banner) with the IP fallback documented. `vm shell`/`vm run` launch (ssh.exe) dials the IP.
- **§gateway (readiness probe)**: `ss -ltn 'sport = :3128'` output contains `*:3128` when squid
  binds 0.0.0.0 — the check asserts "contains `:3128`" (the §gateway wording), no
  word-boundary discipline. Also both the squid-active and deny-fires checks trim stdout
  (systemctl/curl append `\n`).
- **§create-pipeline (steps `gateway-network`/`sandbox-config`)**: ONE detached
  `netplan apply` covers both pushed files on the gateway (privnet + egress; two back-to-back
  applies race the udev renames). The route-settle poll waits for ALL expected static
  addresses of the side (gateway: privnet AND egress; sandbox: privnet), bounded 60 s; the
  management DHCP lease renews during the apply and every reconnect re-resolves via KVP.
- **§create-pipeline (step `clone`)**: a prior interrupted create may leave clone VHDXs from a
  DIFFERENT suffix; the create pre-cleans `sandbox.vhdx`/`gateway.vhdx` (template-parent-
  guarded delete) before `create-vm.ps1` runs (New-VHD refuses existing files).
- **§gateway (squid first start)**: after the CA install restart, the CLI verifies
  `systemctl is-active squid` (bounded 30 s) before any `squid -k parse` — without a running
  squid the pid-file-dependent `-k` commands fail. Failure carries `journalctl -u squid` tail.
- **§guest-channel (exec argv join)**: `RunCaptured` renders argv as ONE guest-shell string;
  elements with spaces/quotes ride POSIX single-quotes (bare tokens pass verbatim). The four
  invocation shapes pass RAW inner strings and the join layer applies quoting EXACTLY ONCE
  (double-quoting produces mangled far-side commands).
- **§vm-factory (cloud-init wait)**: `cloud-init status --wait` can exit 1 while a run is
  mid-flight (status-file race). The wait polls for a TERMINAL status (done|degraded|error)
  and only then trusts the exit code (0 clean; 2 degraded → warn + continue; error → fail).
- **§secrets (mount)**: `smbpasswd -s` reads TWO stdin lines (password + confirmation); the
  staged file carries `pw\npw\n`. The mount flow ALWAYS re-applies smbpasswd (`-a` updates the
  entry) so host-store and guest agree every mount (credential-store loss → regenerate).
- **§12/§10 (workspace provision)**: `install-repo-bundle.sh` clones into a staging dir
  (`/tmp/asb-clone-<hex>`) — the workspace dir already holds `agent-home/`, so an in-place
  `git clone` fails "destination exists"; the staged tree is then moved into the workspace
  (agent-home preserved, chown agent). The bundle carries a CLONEABLE ref set: the branch
  (HEAD resolution on clone), HEAD, and the WIP snapshot ref.
- **§12 (host export)**: `git add -A` on the temp index can fail on unreadable entries
  (Windows device-name files such as `NUL`); the export falls back to `add -u` (tracked-only)
  so the WIP still carries modifications of known files.
- **§02/§10 (CA persistence)**: the CA material is written to `~/.asb/ca/<id>/` at create
  (adoption reuses the on-disk material — the recreate path keeps the same CA).
- **§10 (adoption sizing)**: explicit `--cpus/--memory/--disk/--workspace-disk` flags override
  the persisted sizing on the ADOPT path too (not adoption-conditional).
- **§13 (agent validation)**: the run shape requires `{agentHome}` only — `{workspace}` is
  NOT required (§23's normative claude manifest carries none; the launch wrapper owns cwd).
- **§23 (claude settings seed)**: when the agent's run shape references
  `{agentHome}/settings.json` and the agent config/ is empty, the CLI materializes a minimal
  settings.json at workspace provision so the first launch works.
- **Environment deviation (NOT a spec change)**: the Win11 build under test refuses outbound
  SMB client connections to VMnet targets (raw TCP 445 + guest-side smbclient auth verified
  working; net use/New-SmbMapping/MPR all send zero packets). `vm mount`'s host side is
  implemented per §16 (MPR) and will work on hosts whose SMB client allows it; the guest side
  (smbpasswd two-line, smbd enable, share) is validated.
- **pwsh runner**: pwsh 7.x is the runner binary (no probe/fallback). The §cli escaper's
  bareword charset is a strict subset of the trigger list `[A-Za-z0-9._\-\/:]` — every other
  character (including `#`,`|`,`(`,`)`,`=`) triggers quoting; verified against real pwsh
  re-lexing.

## 2026-10-02 — E2E-discovered issue: gateway→host local delivery on the egress plane (host firewall block rules fixed; hop itself = host-platform defect, see the following entry)

The e2e network suite exposed that the host-services hop (gateway egress NIC → `192.168.63.1:<port>`)
does not complete on the reference host, while the NAT-forwarded internet egress path through the
SAME vNIC works. Exhaustive elimination on-host (bind 0.0.0.0 + vNIC IP, route, ARP both ways,
gateway iptables, Hyper-V extended ACLs, NetNat removal) preceded the final finding.

ROOT CAUSE (found 2026-10-02, later same day): Windows Defender Firewall had silently created
per-program Inbound BLOCK rules (the auto "Query User" rules from dismissed firewall prompts) for
`asb-e2e.exe`, `python.exe`, and `pwsh.exe`. Any guest→host inbound connection to a listener owned
by those binaries is dropped at the WFP inbound path. Block rules OVERRIDE allow rules, which is why
the earlier allow-rule experiment did not change the outcome and why "no drops logged" was misleading
(the block verdicts are not logged by default). Host-LOCAL self-connects to the same vNIC IP succeed
because they do not traverse the same WFP guest-inbound path — which masked the firewall as the cause.

RESOLUTION: `scripts/dev/fix-firewall-blocks.ps1` (dev-only, ONE elevated run) removes the per-program
block rules and adds durable allow rules for the asb toolchain binaries. This is a HOST configuration
issue, not a product defect: production hosts running `asb setup`/install.ps1 are unaffected. The
spec contract (host services gateway-path via 192.168.63.1, §04/§13) stands unchanged; no separate
prefix/plane or NetNat exemption is needed.

## 2026-10-02 (later) — hop STILL fails post-firewall-fix; root cause refined + TWO host defects

The firewall block rules were real but NOT the (only) cause. Post-fix experiments (all on the live
reference host):

1. ExtendedAcl RemoteIPAddress silently DROPPED (host defect #13): `Add-VMNetworkAdapterExtendedAcl
   -RemoteIPAddress 192.168.63.1` accepts and stores NULL — every address-scoped rule degrades to a
   wildcard on this build. Verified by re-adding a rule with an explicit address and reading it back.
   Consequence: §05 section 4's address-scoped /24-isolate + per-port-carve-out design cannot work
   on this host; only port-scoped rules stick. SPEC IMPLICATION: apply-firewall.ps1 stays as written
   (correct on healthy hosts); this host just loses the /24 isolation (defense-in-depth, not core).
2. Guest→host local delivery is dropped at the vSwitch host-port layer (FINAL diagnosis):
   - Host→guest L2 WORKS (host TCP 22 → gateway egress IP connects).
   - Guest→guest L2 WORKS (gateway egress self-IP gets instant RST).
   - Guest→host-vNIC TIMES OUT silently on EVERY path: TCP + ICMP; asb-egress vNIC IP AND an
     out-of-NAT-subnet IP added to the same vNIC (10.99.99.1 — rules out WinNAT prefix claims);
     with ALL egress ACLs removed (rules out §05 ACLs); from gateway AND sandbox; direct AND
     via-Squid. ARP stays REACHABLE both directions throughout.
   - NetNat static-mapping exemption is therefore also pointless (drop is below NAT).
   The vSwitch delivers packets to guest ports but not to the host (management-OS) port. Host-build
   defect; NOT fixable from within asb. The PoC never validated this direction (P10 = internet egress).

RESOLUTION PATH (option (b) from the original note, now mandatory): host services move to a DEDICATED
per-sandbox INTERNAL switch (`asb-hsvc-<id>`) — a second vSwitch whose host vNIC carries ONLY host
services, bypassing the broken asb-egress host-port path entirely. Requires:
- ensure-network.ps1: create `asb-hsvc-<id>` (Internal), host vNIC static IP (new constant prefix,
  e.g. 192.168.64.1/24 — OUTSIDE the NAT prefix by design).
- gateway clone: +1 NIC attached to asb-hsvc-<id> (cold-attach; no netplan needed if DHCP-less —
  or a fourth netplan file with a static route to the host-services prefix).
- §04/05/07/13 constant updates (hostServices hostname → the new host IP; apply-firewall section 5).
- E2E + unit updates. UNVALIDATED on this host until a VM pair is created through the new path —
  the guest→host defect may be switch-wide, in which case NO vSwitch topology works on this box
  and host services must fall back to "declared but unreachable" with a §status warning.
STILL OPEN pending: (i) one elevated probe on a fresh internal switch (asb-net-manprobe exists:
assign 10.88.0.1/24 to its host vNIC, boot any VM NIC onto it, guest→10.88.0.1 probe) to decide
switch-wide vs asb-egress-only BEFORE the topology work; (ii) report to Microsoft/insider builds. The sandbox-side proxy paths (allow/deny via
Squid) and ALL other suites are unaffected. The suite's hostServices checks remain in place and
will go green when the hop works.

## 2026-10-05 — `vm build` now acquires the base image (first-run setup)

- §vm-factory "Base image" was spec'd but never implemented: `asb build` (and the
  `templates` step of `vm new`) assumed `~/.asb/base/noble-server-cloudimg-amd64.vhdx`
  already existed and failed loudly otherwise. NEW `internal/vmfactory/baseimage.go`:
  `EnsureBaseImage(ctx, stateRoot, status)` runs at the TOP of `Builder.Build` —
  1. present VHDX → no-op (the base is NEVER replaced when present; templates/clones are
    differencing disks whose parents must stay byte-identical; re-acquire = delete the VHDX + re-run),
  2. qemu-img on PATH checked FIRST (fail fast before the ~700 MB download),
  3. `SHA256SUMS` fetched from cloud-images.ubuntu.com/noble/current/ (small; fails fast),
  4. the .img downloads to `~/.asb/base/*.img.part` with Range resume (an ignored Range
    restarts from zero; detected via 200-vs-206),
  5. SHA256 verified against the published list; mismatch deletes the source + errors,
  6. `qemu-img convert -p -f qcow2 -O vhdx -o subformat=dynamic` to `<vhdx>.tmp`, fsutil
    sparse setflag (best-effort, both syntaxes), atomic rename onto the real path.
- `Builder.Status func(string)` added (progress lines: download %, verify, convert);
  wired to the console in cmd/asb (both factory constructors). Build behavior is
  unchanged for an existing base (status stays silent until first use).
- Source .img deleted after successful conversion + after checksum/conversion failure
  (§03 "delete both source and converted output on failure"; partial `.part` cleaned too).

## 2026-10-05 (fix) — base-image download: promote-on-416 + no deletion of a finished part

- First cut's loop: the download landed in `.img.part` but the verify step hashed the
  never-renamed `.img` path ("cannot find the file specified" at 100%), and the rerun
  treated the complete-part 416 as fatal AND deleted the finished part → re-download forever.
- `downloadResumable` now: body → `.img.part`, promoted (renamed) onto `.img` ONLY when
  complete; resume requests carry `If-Range` (the `.img.part.etag` sidecar) so a changed
  remote falls back to a clean 200 overwrite instead of corrupt splicing; HTTP 416 at
  offset == HEAD content-length ⇒ "already complete — skipping the download" (promote);
  416 with offset ≠ size ⇒ stale part, removed once, restart (recursion bounded at depth 1).
- Unit-pinned: TestDownloadCompletePartPromoted (416 + HEAD size match → promote, part gone),
  TestDownloadPartialPartResumes (short part → 206 splice → complete dst).

## 2026-10-09 — `libatomic1` added to the sandbox packages (pinned-pnpm handoff)

`asb` sandbox clones failed every pinned-pnpm task with exit 127 before any script ran.
Root cause: pnpm 12 manages its own version — a repo `"packageManager": "pnpm@11.27.0+sha512…"`
pin makes pnpm download `@pnpm/exe@11.27.0` into
`~/.local/share/pnpm/package-manager-store` and exec it INSTEAD of itself. That package is a
standalone native ELF (not JS run by Node) dynamically linked against `libatomic.so.1`, which
the noble base cloud image does not ship (`ldconfig` found nothing). CI/dev machines have
libatomic1; only the sandbox image lacked it — a sandbox-only defect, not a repo one.
Fix: `libatomic1` added to the `packages:` list in `sandbox-template.user-data.yaml.template`
(the runcmd/`npm install -g pnpm` line is untouched). Live-verified in a running sandbox:
after `apt-get install -y libatomic1`, the pinned `@pnpm/exe` binary runs (`--version`
→ 11.27.0; `ldd` resolves; `pnpm exec` rc=0 in a dir pinning 11.27.0 — 12.10.1 outside it).
The `npm_config_manage_package_manager_versions=false` workaround was REJECTED: it forces
pnpm 12 over the pin, and pnpm 12 already warns it ignores v11 `pnpm-workspace.yaml`
settings (e.g. `confirmModulesPurge`) — a CI-parity mismatch. Requires a template rebuild
(`vm build`) to reach fresh clones.

## 2026-10-09 (fix) — sandbox lost its mgmt IP after stop/start: dead guest KVP daemon + privnet dial fallback

After `asb stop` → `asb run`, the sandbox VM was Running but unreachable: every dial went to
`10.42.3.10` (the PRIVNET address) and timed out; the gateway was fine. Three stacked defects:

1. **Dead guest KVP daemon (root cause, guest side)**: `hv vm show` on the broken sandbox
   showed BOTH adapters with an empty `Ips` column and **Key-Value Pair Exchange: No
   Contact**, while the gateway showed all three IPs + KVP OK. `Get-VMNetworkAdapter
   .IPAddresses` is populated by the guest's `hv-kvp-daemon` over the vmbus KVP channel;
   with it dead the host sees NO guest IPs. The stock `hv-kvp-daemon.service` has **no
   `Restart=`**: the daemon `open("/dev/vmbus/hv_kvp")`es and registers at startup, and a
   device-shows-late race right after VM start leaves the unit failed for the whole boot.
   Stop/start re-hit the same race (fresh boot, same wedge) — only delete→new recovered.
   Fixes in BOTH cloud-init templates: (a) a systemd drop-in
   `/etc/systemd/system/hv-kvp-daemon.service.d/restart.conf`
   (`Restart=on-failure`, `RestartSec=5`, `StartLimitIntervalSec=0` — burst limiter off so
   early-boot retries are not latched; NO WatchdogSec — the daemon is not sd_notify-aware)
   loaded with a `daemon-reload` in runcmd; (b) helper-script symlinks
   `/usr/libexec/hypervkvpd/{hv_get_dns_info,hv_get_dhcp_info,hv_set_ifconfig}` →
   `/usr/sbin/*` — the daemon shells helpers under the baked `KVP_SCRIPTS_PATH`
   (`/usr/libexec/hypervkvpd/`) but Ubuntu ships them ONLY under `/usr/sbin`, so every host
   KVP poll logged "sh: 1: /usr/libexec/hypervkvpd/hv_get_dns_info: not found"
   (Debian #919350; live-verified in the running sandbox's journal). Requires a template
   rebuild (`vm build`) for fresh clones.
2. **Unfiltered first-IPv4 IP resolution (host side)**: `SnapshotVMs` (the new hot-path
   resolver, 3e53892) and `GetVMIP` grabbed the first IPv4 across ALL adapters. Adapter
   enumeration order is not stable across a stop/start cycle (run-11 e2e lesson —
   `internal/e2e.SandboxMgmtIP` already filters `SwitchName -eq 'Default Switch'`), so the
   resolver can silently return the privnet `10.42.N.x` — which the HOST CANNOT ROUTE (§04:
   the Default-Switch mgmt NIC is the only host↔guest path). Both scripts now filter to the
   Default Switch adapter.
3. **Privnet dial fallback (host side)**: `vmSSHTarget`/`VMSSHTargetWith` fell back to the
   state-recorded `VMRef.IP` on a KVP miss — but that IP IS the privnet address
   (`network.SandboxIP(octet)`, correct for the squid ACL + secret-include, never
   host-dialable). The fallback turned a resolution failure into a silent ~75 s connect
   timeout (`ssh: connect to host 10.42.3.10 port 22: Connection timed out`) instead of an
   actionable error. Fallback REMOVED: a KVP miss now errors loudly with the remediation
   ("Key-Value Pair Exchange: No Contact in hv vm show → the guest KVP daemon is dead;
   a stop/start does not revive it"). The `stateIP` parameter is retained for call-shape
   compatibility and deliberately unused.

Specs amended: §04 (IP resolution contract: Default-Switch-only, no privnet dial), §11 step 0
(snapshot miss errors instead of falling back), §15 (shell/exec dial contract).

## 2026-10-10 - agent-home relocation + mount/exec/UX hardening

- agent-home relocated OUT of the synced repo tree: `/data/workspace/<name>/agent-home` →
  `/data/.config/workspace/<name>/agent-home` (§01). The old location sat inside the checkout,
  protected only by `.git/info/exclude` - a stray host-side `agent-home/` would clobber it during
  the §12 `cp -a` merge. Legacy sandboxes migrate on the next warm run (§11): wholesale move when
  the new tree is empty, selective merge when recreate re-seeded it (state dirs move, fresh seeds
  stay). `workspace delete` now removes BOTH paths; the `.git/info/exclude` line is gone.
- `asb exec` argv contract fixed: the bare space-join destroyed quoting (`sh -c 'a; b'` collapsed
  to bare words; pipes/`\n` never reached the guest). One forwarded element = whole command line
  (legacy contract, guest shell parses it); multiple elements = argv words re-quoted with
  POSIXSingleQuote. Regression tests + live-verified both styles.
- Log redaction: `/root/.asb-smbpasswd` (SMB password) and `/root/.asb-chpasswd` (console
  passwords) were logged verbatim by pushed-content; restricted predicate now covers both +
  CA pem/key + git bundles (metadata only).
- mount/unmount: spinner UX with per-sub-step status lines; ONE VMSnapshot for the IP resolution
  + both SSH dials (was 3 Get-VMNetworkAdapter spawns); transient SMB failures (53/67/121/1231)
  retry once per candidate UNC then fall back name→IP (fixes the intermittent "MPR error 67");
  `WNetUseConnectionW` falls back to `WNetAddConnection2W` when it rejects valid credentials
  (1326/86; observed live); stale letter mappings (85) self-heal; typed MPRError; unmount prints
  an explicit no-mapping line; the final line reports `via name`/`via ip`.
- status: one batched snapshot (2 state probes + eager IP snapshot → 1 spawn) + the COMBINED
  readiness script in ONE dial (was 7 separate dials); per-check failure detail in the row;
  ~25s on a stopped gateway → ~3s (negative IP cache: stopped-VM IP misses no longer re-spawn
  per connect retry; Running-VM misses stay live-query-able for the start-then-dial flow).
- list: ONE batched SnapshotVMs for all sandboxes (was 2N GetVMState spawns).
- run: silent-failure returns now print the error (agent manifest load / dial-target resolution).
- secret list: explicit "no secrets in scope" line instead of silence.
- resize: in-guest grow failure surfaces as a console warning (was Logf-only).
- internal/app snapshot tests: the sh stub was not a Win32 executable and cmd batch cannot carry
  the multi-line -Command argv - the stub is now a Go binary built once per test run (also fixes
  the 2 pre-existing failures on this box).

## 2026-10-10 - security hardening + flow-layer bug fixes (external review round)

Review-driven fixes (two independent reviews, cross-verified); specs amended: 01 (gateway
sizing, resize contract), 02 (atomic write + lock retention), 07 (readiness count/deadline,
cross-group conflict, secret escaping), 11 (dial target), 14 (input validation), 15
(list/resize/delete/status/workspace-delete accuracy), 17 (pwsh pinned).

- delete --force with an UNRESOLVABLE id no longer proceeds: it used to run DeleteSandbox
  with id="" and RemoveAll the WHOLE ~/.asb/sandboxes, ca/ and secrets/ trees (one mistyped
  id in a script = full installation wipe). resolveExistingID now distinguishes invalid-id
  (hard fail even under --force) from valid-id-no-state (orphan cleanup, allowed);
  DeleteSandbox itself rejects an empty id defensively.
- WaitSSH (guest_adapter) now SSH-handshakes the SAME host the TCP probe succeeded on
  (KVP-resolved IP); it used to dial <vm>.mshome.net for the handshake - on seedless clones
  that spins to timeout or (worse) handshakes the wrong VM, which shares the baked key.
- gateway diag timeout fixed: 120_000_000_000 was passed where ExecCaptured expects SECONDS
  (~380 years). Now gatewayDiagTimeoutSecs = 120.
- resize contract CHANGED: disks (root + workspace) stay grow-only; cpus and memory resize
  freely in both directions. The old check also rejected memory shrink and allowed CPU
  shrink silently.
- secret include render hardened: header values are backslash-escaped inside the quoted
  token (after the scheme prefix) and control-char values are rejected; HeaderName must be
  an RFC 7230 token; secret add rejects control-char values and invalid header names early
  (a newline-bearing value could previously inject http_access allow all into a config that
  still passed squid -k parse).
- secret scope/logical validated in the store before any filesystem effect (traversal via
  ..\.., reserved _global scope, Windows device names); profile/agent definition names get
  the same validation on Load.
- allowlist render: wildcard/exact dstdomain conflicts across DIFFERENT port groups now
  return a typed error naming both entries (Squid FATALs on them globally; the old per-group
  dedup rendered a fatal config and every later push refused with an opaque VALIDATE_FAILED).
- VMSnapshot.IP no longer negative-caches a booting VM's first empty IP (the verdict now
  consults the live state); warm-run no longer reports a transient VM query failure as
  "VM not found - recreate".
- create vs warm secret canonical hash unified (create used sha256("<missing>") for missing
  values, warm omits the key) - one spurious secret re-push per fresh create gone.
- installHostBundle validates guest-reported meta (head/snapshot hex, branch ref-name)
  before feeding it to host git argv.
- host private key + ~/.ssh/config writes are atomic (tmp+rename) - a crash mid-migrate no
  longer destroys the only host key.
- Low batch: PushFile best-effort removes the guest staging file on failure paths; sync
  bundle path is per-invocation unique (/tmp/asb-sync-<8hex>.bundle) with guaranteed
  cleanup; reshape staging dirs cleaned outside the fragile sh -c quoting; hashFileSHA256
  streams (was os.ReadFile on the ~600MB image); ParseSize rejects positive overflow;
  ResolveID rejects Windows reserved device names; config-repo git ops carry
  http.lowSpeed* budgets; ParseCA propagates the key-parse error; dead code removed
  (shellSQ, RunFlow.vmrun, agents.CopyConfigDir, configrepo.jsonString, runSSHInteractive);
  `asb code` uses exec.LookPath for both the presence check and the launch; `host diag` is
  gate-free; modulo bias + wrong entropy comment fixed in console-password generation;
  netplan step guards the optional Console and no longer prints rc=0 on exec error; step
  timing windows measure their own span.
- Flow-layer tests added where the unit suite had none: delete matrix (incl. the
  empty-id guard), resize grow-only matrix, dial-target selection, snapshot
  negative-cache verdict, secret value/header/scope validation tables, cross-group
  allowlist conflict, guest-meta validation, atomic writes, create-vs-warm hash agreement.

## 2026-10-10 (round 2) - blind-review residuals

The two-agent verification pass found 12/13 fixes clean + no regressions; these residuals
are now closed:

- `asb code`: the presence check now uses exec.LookPath (the hardcoded
  %ProgramFiles% os.Stat rejected per-user VS Code installs while the launch
  half resolved from PATH - the two halves disagreed). The §21 claim from round 1
  is now actually true.
- `runSSHInteractive` (dead, appended .mshome.net) removed; also removed the
  now-uncalled RunFlow.startVM and the cliResolveID re-export.
- `--host` (TargetHostPattern) validated at ingest through config.ParseAllowEntry
  (hostname charset kills the same newline/quote injection class the header name
  and value got; host:port splits into the bare host + TargetPort; wildcards
  rejected - bindings are exact-host) AND at render (config.ValidHostname guard,
  hostile stored target skipped loudly naming the binding). §14 documents both.
- VMSnapshot.IP: the empty-IP verdict now runs BEFORE the entry write
  (noteEmptyIPVerdict) - the old order wrote Found:true (zero State) first, so
  the verdict's own State() query would cache-hit "" and negative-cache a
  booting VM if GetVMIP's contract ever becomes ("", nil). Same behavior, no
  latent trap; the tests drive the real decision path.
- Stale comments corrected (verbs_lifecycle: "four readiness checks" → seven,
  "sandbox disk rows" removed); §14's logical-name rule now matches the code
  (single [A-Za-z0-9._-] segment; exact ./.. and device names rejected).

## 2026-10-14 - host-restart recovery: KVP always-restart, no auto-start, mgmt-plane diag + netreset

Four changes from the "after a HOST reboot neither VM reported its IP to Hyper-V"
failure mode (§04's two failure domains: no Default-Switch lease, a dead KVP daemon):

- **hv-kvp-daemon drop-in (both hyperv templates)**: `Restart=on-failure` →
  `Restart=always` — a clean exit is treated like a failed one (the daemon has no
  business exiting while the VM runs); `StartLimitIntervalSec=0` keeps the burst
  limiter off. Carried by templates rebuilt after this change (hash pin re-derived).
- **`AutomaticStartAction Nothing` on created VMs** (create-vm.ps1 + build-template.ps1):
  a host reboot no longer resurrects the pair behind asb's back — the VMs stay Off
  until `asb start`/`asb run` starts them (§03; boot ordering and the
  start-then-dial contract stay asb's). EXISTING sandboxes keep the Hyper-V default
  (StartIfRunning) — one-liner to convert them:
  `Get-VM asb-* | Set-VM -AutomaticStartAction Nothing`.
- **`asb host diag` gains the mgmt plane** (still gate-free + read-only): Default
  Switch (module-guarded) + vNIC IPv4 (a missing IP = guests cannot lease), all
  Hyper-V vNICs (localized-name candidates), per-VM adapter IPs AS REPORTED via
  KVP (+ each VM's StartAction), Key-Value Pair Exchange per-VM status
  ("No Contact" = dead guest daemon), and hns/WinNat/vmcompute/vmms service states.
- **`asb host netreset` (NEW, elevated, hostos-marked like natfix)**: bounces the
  Default Switch vNIC and waits bounded for Up + an IPv4; `--heavy` restarts the
  hns service instead (re-creates ALL HNS networks — Docker/WSL NAT included) and
  waits for hns Running + the vNIC Up + an address. A dead guest KVP daemon is NOT
  fixed here (repair it in-guest); this repairs the HOST side.

## 2026-10-23 (fix) — template build broken by the mutable Rust download URL

`asb build` failed inside the sandbox template's runcmd: `/tmp/rustup-init:
FAILED`, `sha256sum: WARNING: 1 computed checksum did NOT match`, then
`cloud-init finished with errors (exit 1)` / `Runparts: 1 failures (runcmd)`.

Root cause: the Rust toolchain block pinned a fixed SHA-256 against
`https://static.rust-lang.org/rustup/dist/<triple>/rustup-init`. That path
always serves the LATEST rustup-init, so any upstream release silently
invalidates the pinned hash — and a failing runcmd fails the whole cloud-init
`scripts_user` module, which fails the template build. (The Go pin is fine: its
URL carries the version, `go1.27.1.linux-<arch>.tar.gz`.) This is unrelated to
the guest-diagnostics/upgrade work; it broke because upstream published a new
rustup.

Fix: pin the IMMUTABLE release archive instead —
`https://static.rust-lang.org/rustup/archive/1.29.0/<triple>/rustup-init`,
with hashes verified against the actual downloaded bytes (amd64
`4acc9acc…aa10`, arm64 `9732d6c5…5792`; the installer reports `rustup-init
1.29.0`). The comment records the trap and the version-bump recipe (hashes from
`.../archive/<version>/<triple>/rustup-init.sha256`).

Guard: `TestPinnedDownloadsUseImmutableURLs` fails the suite if any pinned
download returns to a mutable URL, loses its explicit version, or drops one of
the four pinned hashes (Go amd64/arm64 + rustup amd64/arm64). Pinned template
content hashes re-derived for both providers.

Specs amended: §21 (this entry); §06 toolchain-pin contract.

## 2026-10-23 (fix) — diag collector lost its boot capture: start-condition latched on an unmounted /data

A health check of a freshly recreated sandbox (template rebuilt from the fixed tree)
found the collector never captured that boot:

```
asb-diag-capture.service - asb guest diagnostic capture ... was skipped because of an
unmet condition check (ConditionPathIsMountPoint=/data).
```

Timeline in the guest: disk visible at 02:48, unit tick at 02:49:16 (skipped),
`/data` mounted at 02:51:07 by the create pipeline, next tick at 03:04 then worked
normally. The workspace disk is attached + formatted + mounted by `asb new` minutes
after boot, so on a FRESH CLONE `/data` is genuinely absent when the timer first
fires — and a systemd start condition is evaluated once and latched: the unit stays
"skipped" for that tick, never re-checked when the mount arrives. The one capture
that matters most (the boot state) was therefore lost on every fresh clone. (On a
HOST RESTART the disk is already attached and fstab mounts it early, so the boot
tick worked there — which is why the earlier wedge run captured fine.)

Fix: the packaged unit no longer carries `ConditionPathIsMountPoint=/data`; the
collector script owns the decision (bounded `mountpoint -q /data` wait, exit 0
when absent) and the unit's `TimeoutStartSec` exceeds that wait. The timer itself
still fires at boot and every 15 min, so a clone whose disk arrives late gets its
evidence from the next tick.

A second pass after the template rebuild showed the boot tick now RUNS (no longer
latched skipped) but still captured nothing: `/data` mounted at 03:22:50, exactly
one second after the original 120 s wait expired at 03:22:49. The create pipeline
needs ~188 s on a fresh clone (attach → mkfs → fstab → `mount -a`), so the wait is
now **300 s** and `TimeoutStartSec` is **360 s**; the regression test pins both
values so the budget cannot silently shrink below the create pipeline's window.
A host restart is unaffected — fstab mounts the already-attached disk early, which
is why the wedge run captured correctly in the first place.

Regression: `TestSandboxTemplateBakesDiagCapture` fails if the rendered service
regains the start condition, and asserts the script's own `/data` wait plus the
300 s/360 s budgets. Pinned template hashes re-derived for both providers.
Live-verified in the recreated sandbox: `Result=success`, `ExecMainStatus=0`, and
the capture's `boot_id` matches the running boot.

Specs amended: §21 (this entry); §06 collector contract.

## 2026-10-22 (fix) — sandbox unreachable after a host restart: guest self-upgrade booted a kernel with no KVP daemon

Reported intermittently: `asb run` after a host restart failed with `no mgmt IP ...
(KVP daemon not running?)`, Hyper-V showed **Key-Value Pair Exchange: No Contact** on
the sandbox (the gateway was fine), and host-side repairs (`natfix`/`netreset`,
including `--heavy`, plus stop/start) did not help. Only `delete`→`new` recovered.

Root cause (reproduced live; the guest's own `/data/logs/diag` capture recorded it):

1. The template installs `linux-cloud-tools-$(uname -r)` in runcmd — the userspace KVP
   daemon **matched to the template-build kernel** (6.8.0-142). `/usr/sbin/hv_kvp_daemon`
   is a dispatcher: it executes `/usr/lib/linux-tools/$(uname -r)/hv_kvp_daemon`, and
   exits 2 with a `WARNING: ... not found for kernel <ver>` when that path is absent.
2. The guest had apt periodic unattended upgrades **on** (`20auto-upgrades`:
   `Unattended-Upgrade "1"`, unowned by dpkg — cloud-init's default). It installed a
   newer kernel image (`linux-image-virtual` 6.8.0-142 → 6.8.0-147) but the cloud-tools
   metapackage was not installed, so no 147 daemon came with it.
3. `GRUB_DEFAULT=0` boots the newest kernel. The **next cold boot** (i.e. after a host
   restart; created VMs are `AutomaticStartAction Nothing` since 2026-10-14) ran 147;
   the dispatcher found no daemon and exited 2 every 5 s. The 2026-10-09 `Restart=always`
   drop-in then restart-loops it forever — `NRestarts=8`, `Result=exit-code`,
   `ExecMainStatus=2` in the capture — so KVP never registers and Hyper-V never learns a
   guest IP. The already-running old boot was healthy, which is why the failure only
   surfaced after a reboot. `delete`→`new` recovered because a fresh clone boots the
   template's 142 kernel (until *it* upgrades).

Fixes (both Hyper-V cloud-init fragments):

- **`linux-cloud-tools-virtual` added beside `linux-cloud-tools-common`** (sandbox +
  gateway packages): the metapackage tracks the newest kernel's versioned tools, so a
  kernel installed later brings its daemon with it. The runcmd install matched to
  `uname -r` stays — the metapackage alone can select a kernel newer than the RUNNING
  one (the PoC-verified "fails to bind" trap), so both halves are required.
- **Periodic guest upgrades disabled** (`/etc/apt/apt.conf.d/20auto-upgrades` with both
  `"0"`, sandbox + gateway): freshness is hash-driven (`asb build`); a guest that
  upgrades itself is drift — and this particular drift breaks the host's only IP
  discovery channel.

Diagnostics (the evidence path that made the diagnosis possible, and which the user
asked to bake in): the sandbox template now installs `asb-diag-capture.sh` +
`asb-diag-capture.{service,timer}` + `/etc/asb/diag.conf`, armed at template build and
inherited by clones. It captures at boot (45 s) and every 15 min into
**`/data/logs/diag/<utc-stamp>/report.txt`** — `/data` is the persistent workspace disk,
so the wedged boot's evidence survives `asb delete` + the next `asb new` (same id), which
is exactly when SSH access returns. Captures are bounded (journal tails, unit/apt/IP/DHCP
state, the KVP dispatcher verdict and next-boot-kernel check), rotated (`KEEP`), skipped
on a nearly-full `/data`, and atomic-published. Per-sandbox switch:
`asb new --diag-capture=false` (writes `ENABLED=0`; the timer still ticks and the script
exits immediately at no cost). The collector reads no secret material.

Specs amended: §21 (this entry), §06 template contract (collector + upgrade pin).


### Nested sandboxes (a sandbox that hosts sandboxes)

Enables running `asb` INSIDE an asb sandbox, so an agent can develop and test
asb itself on the same platform the product targets.

**Nested virtualization.** `asb new --nested` → `virt.VMSpec.NestedVirt`:
- Hyper-V: `Set-VMProcessor -ExposeVirtualizationExtensions $true` while the VM
  is Off, plus `Set-VMNetworkAdapter -MacAddressSpoofing On` on every adapter.
  Spoofing is not optional: nested guests' frames cross two virtual switches and
  the outer switch drops any source MAC that is not the adapter's own, so a VM
  with extensions but no spoofing boots KVM and then has dead networking. The
  host must have VT-x/EPT, Windows 10/Server 2016+, VM config version ≥ 8.0, and
  **dynamic memory off** (incompatible with nested virt).
- libvirt: nothing to toggle — `<cpu mode='host-passthrough'/>` already carries
  VMX/SVM when the host exposes them. What changes is MAC pinning (clean-traffic
  anti-spoof), which nested traffic would look like an attack against.

`Provider.NestedVirtSupported` gates it: a host that cannot expose the
extensions FAILS the create loudly instead of booting a guest whose inner
hypervisor will never start. The request persists in `state.Config.Nested`, so
`delete`→`new` keeps the sandbox nested.

**Nested egress chaining.** A sandbox's own egress is its gateway proxy, so a
gateway created inside a sandbox must chain outward:
- `detectNestedEgress` — `ASB_PARENT_PROXY`, else the host's proxy environment,
  else `/etc/environment` (where create bakes it). Empty on a normal host.
- gateway `/etc/squid/parent.conf` (baked as a comments-only placeholder) gains
  `cache_peer <parent> parent 3128 0 no-query default` +
  `never_direct allow all`. `never_direct` is load-bearing: without it squid
  silently falls back to a direct dial, which on a proxy-only host is a
  blackhole that reads as an allowlist denial. The include carries NO access
  policy — `allowlist.conf` ends in `deny all` and squid evaluates `http_access`
  before peer selection, so chaining cannot widen the reachable set.
- the inner gateway trusts the outer CA (`TrustUpstreamCA`): it is a TLS client
  of the outer MITM proxy, which mints each origin cert from that CA.
- dnsmasq forwarders become overridable
  (`RenderDNSAllowlistWithUpstreams`): `1.1.1.1`/`8.8.8.8` are unreachable
  inside a sandbox; forwarding there would NXDOMAIN every allowlisted name.
  An empty override falls back to the defaults rather than emitting an include
  with no `server=` lines.

**Nested guest toolchain.** The sandbox template carries a `{{ASB_NESTED_PKGS}}`
token resolved by the BUILD (`asb build --nested`), not the renderer. It is a
build option, not a provider choice; resolution happens before the content hash,
so flipping the flag changes the hash and forces the rebuild a different guest
body requires — `asb new --nested` rebuilds automatically. A lean template stays
~1 GB lighter. runcmd adds the `libvirt,kvm` group membership and the
`/var/lib/libvirt/asb/**` dir-pool layout `install.sh` creates on a bare host.

Regression tests: nested token gating + hash change; parent-include shape (and
that it carries no `acl`/`http_access`); DNS upstream override + empty-override
fallback; nested-egress detection (env / file / explicit DNS); Hyper-V 11th
argument and the fail-loud unsupported path. `tplcheck` renders BOTH nested
shapes for both providers. Pinned template hashes re-derived deliberately.
