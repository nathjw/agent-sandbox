# ASB-SPEC-22: Test Specification

Three tiers, one rule at each boundary: **unit = no external systems; integration = real
dependencies but fast and hermetic; e2e = the real `asb` binary against real Hyper-V**.

Test strategy is opinionated by design (the retired project's test approach was not carried
over). Named seams below are the ONLY mocking surfaces — anything not listed is tested through
its real implementation.

## Tier 1 — Unit tests (`go test ./...`, any OS, seconds)

Pure logic and self-contained I/O. No Hyper-V, no SSH, no network, no Windows API (Windows-only
syscall wrappers are thin enough to be integration-tested instead).

| Package under test | Cases |
|---|---|
| `internal/network` netplan renderers | byte-exact YAML for all three shapes (privnet sandbox/gateway, egress, eth0-deprio) — template-string assertions; MAC normalisation (12-hex → colon-lowercase); apply-command string form |
| `internal/network` allowlist render | port grouping (bare=80+443; explicit port), wildcard→`.host` rewrite + apex exclusion/suppression rules, in-group dedup (wildcard-vs-wildcard, wildcard-vs-exact), unquoted dstdomain, trailing `deny all`, empty-group declaration, deterministic order (same input → byte-identical output) |
| `internal/network` allowlist entry parse | every rejection case (URL-shaped, bare `*`, mid-pattern `*`, space, >1 colon, port bounds) with exact error strings; bare/host:port port-set resolution |
| `internal/network` CIDR allocator | octet scan from state list, [2..254] bounds, exhaustion error, 1-reserved rationale |
| `internal/gateway` secret include render | scheme rendering (raw/bearer/token/basic base64), ACL name sanitisation + seq suffix, port-scoped `_port` ACL, sandbox_src placement, missing-credential skip, fingerprint-only logging |
| `internal/gateway` CA generation | PEM parse round-trip, subject/validity/extensions (CA:true pathlen:0, keyUsage), fingerprint stability, key stored unencrypted PKCS#1 |
| `internal/gateway` readiness check list | check ordering, first-failure short-circuit logic (unit-level: the list builder + verdict from a result struct) |
| `internal/state` schema | marshal/unmarshal round-trip; null → empty for hostAccessPorts/hostServices/workspaces; unknown fields ignored; enum names persisted; schemaVersion=1; workspaces invariant: exactly one `default`, unique names, inVmPath derivation, hostPath nullable, agent set + immutable |
| `internal/state` hash canonical forms | policy (bytes), CA (cert+`\n`+key), git identity (name+`\n`+email), secrets (sorted tab-lines + value-hash + `<missing>`) — exact expected digests for fixed inputs; config-bundle hash over an in-memory tree |
| `internal/state` atomic store | write→bak rotation on temp dir; parse-failure fallback to `.bak`; corrupt + no bak → error. (No cross-process lock test here — that's integration.) |
| `internal/state` build-info | hash input EXACTLY `imageKey+template` (add a cpus field → hash UNCHANGED); selective rebuild preserves unselected entries; suffixed-name rotation |
| `internal/config` merge | deep-merge semantics: scalar/whole-array replacement (not concat), object recursion; 3-layer precedence; local-profile-wins-over-builtin; missing base → empty |
| `internal/config` hostService resolution | protocol default http; legacy hostAccess fold + warn-once; duplicate name/port rejection; ordering by port |
| `internal/config` profile manifest | injectGitCredentials filter drops github-token from both sets; requireRepoConsent semantics (consent gate keyed on workspace host-binding) |
| `internal/agents` definitions | agent.json parse/validation (required run/health; token coverage {agentHome}/{workspace}/{args}); config/ seed copying; first-install seed specs (profiles/default, agents/claude) |
| `internal/secrets` bindings | preset builders (claude = 1 binding; gh = 3 bindings with exact hosts/schemes/username); merge (sandbox-over-global per triple); profile filter hard-block + warn |
| `internal/sync` bundle logic | metadata block parser (marker position, missing marker → is_git_repo=false, partial keys → defaults); thin vs full bundle decision; gate evaluation table (dirty/diverged/origin-mismatch/not-ready × force/full) as pure decision functions |
| `internal/vmfactory` sizing | size-string grammar (K/M/G/T/bare/≤0/invalid); workspace-size fallback to 50G; shrink detection vs variant baselines (15G/30G); grow-only arithmetic; state.sizing persistence + recreate-reuse (absent flags → persisted values) |
| `internal/hyperv` PowerShell arg builder | **the escaper table**: empty→`''`; bare passes; each of whitespace/'/"/`/,/; triggers quoting; embedded `'`→`''`; argv shape `[…,"& { script }","--",…]` (exact) |
| `internal/hyperv` script loader | embedded logical names resolve; missing name → loud error |
| `internal/guest` invocation shapes | all four shapes as pure string/argv builders: RootBashScriptInvocation argv, AgentExecArgs argv, base64 wrapper string (fixed input → fixed base64), Python-stdin form; POSIX SingleQuote table (`O'Brien` → `'O'\''Brien'`) |
| `internal/guest` proxy-aware wrapper | env prefix composition (proxy URL, NO_PROXY list, CA path) |
| `internal/guest` SSH config block | rendered block exact text; stale-block replacement diff; prune removes marker block and nothing else |
| `internal/agents` provisioning | install idempotency decision, health-check pass/fail mapping, run-shape token substitution ({agentHome}/{workspace}/{args}, args POSIX-quoted, {args} omitted when empty) |
| `internal/cli` id resolution | cwd-basename default; explicit wins; cannot-infer error; reserved `_global` rejection; charset validation |
| `internal/cli` exit codes | mapping table (0/1/2/3/4/5) for guard outcomes |
| template include expander | directive regex (own-line, indent re-applied, empty lines empty, trailing-newline dropped); missing include = error; nested indentation |

## Tier 2 — Integration tests (`go test -tags=integration ./internal/...`, no Hyper-V cluster
needed; tagged out of the default run)

Real dependencies, fast, hermetic, parallel-safe. Two environments:

### 2a. Any-OS (runs in CI everywhere, including the dev container)

| Area | How |
|---|---|
| **SSH server in-process** | spawn `gliderlabs/ssh` (or stdlib-hosted x/crypto/ssh server) on 127.0.0.1 with an in-memory authorized key; drive the REAL guest client against it: captured exec (echo payload, exit code, stderr), timeout → GuestCommandTimeout, all four invocation shapes (assert the far side received the exact argv/commands), SFTP push staged-finalize (assert final path, mode, owner noop recording), pull + size-verify, streaming onLine callback |
| **PowerShell** | on Windows CI (or local dev): run the REAL runner against tiny inline scripts + the REAL embedded hyperv scripts with a fake-VM-free path where possible (e.g. `get-default-switch-host-ip.ps1` guarded by skip-if-no-HyperV; escaper verified against real `pwsh -Command` re-tokenisation — "Default Switch" arrives as ONE positional) |
| **DPAPI store** | (Windows-only integration) set/get/list secrets in a temp root; value round-trips; file on disk is not plaintext |
| **Template expansion** | real embedded templates × real expander → render all three templates; assert include resolution + no unresolved `{{include:` remains |
| **State store on disk** | temp dir: create/update/load/backup-fallback; concurrent writers under the real file lock (2 goroutines, 50 iterations, no torn writes) |
| **Atomic file + build-info** | real file IO incl. backup rotation and selective-rebuild merge on disk |

### 2b. Windows-hosted (needs Windows; still fast, no VMs)

| Area | How |
|---|---|
| Elevation check | real token query; assert non-elevated CI returns false (and true when run elevated manually) |
| MPR mount smoke | `WNetUseConnectionW` against a local Windows SMB share target (or defer to e2e if no share) — assert the P/Invoke signature errors are well-formed (1219 path via a conflict) |
| `wsl --version` probe | presence probe only (skip if absent) |
| Hyper-V availability probe | `Get-VM` presence → marker file written (skip-if-no-HyperV) |

## Tier 3 — E2E (`asb-e2e` binary or `go test -tags=e2e`, Windows + Hyper-V + elevation;
drives the REAL `asb` binary)

**Design goals: speed through sharing, isolation through naming, determinism through fixtures.**

### Harness

- **One shared sandbox per suite, not per test**: a suite-scoped fixture (`TestMain`) runs
  `asb vm new` ONCE (fixture profile + fixture agent) and tears down with
  `asb vm delete --force --delete-disk` after. Tests within a suite run sequentially against it
  (state-mutating tests) or in parallel where read-only (`list`, `ssh`, `logs`, `status`).
- Fixture id prefix `asb-e2e-` + short suffix; fixtures name an explicit profile + agent (a fixture-local profile/agent is written into
  `~/.agent-sbx/profiles|agents` by the harness).
- Every test that starts/stops VMs is responsible for restoring the shared fixture to Running +
  Refreshed state (or its test is ordered last in the suite).
- Suite selection flags: `-suite=core|network|sync|mount|lifecycle|full`; `-keep` to retain
  fixtures for debugging; `-vv` for streaming asb output.
- The binary under test is resolved via `-asb <path>` (default: freshly built by the harness).

### Suites & coverage map (every CLI path touched)

| Suite | Fixture | Tests (real `asb` invocations) |
|---|---|---|
| **core** (template + create + run) | 1 sandbox, fixture profile + fixture agent, cwd repo fixture | `vm build` (idempotent: second run = "up to date"); `vm new` full pipeline (asserts banner, state file fields: names/IPs/octet/disk); `vm list` shows it; `vm new` WITHOUT --profile or --agent → exit 2; `-w` on new → exit 2; `vm run` launches the default workspace's agent (claude --version health then run; agent exits, code propagated); `vm workspace new -w feature --agent claude` + `list` + `delete` (default refused); `vm run -w missing` → clear error (run cannot create); warm `vm run` twice: second run re-pushes nothing (hash gates verified by timing/log output); `vm exec` echo + exit code + no-args exit 2; `vm ssh` block print + `--write` idempotent; `vm code` (launch + kill code CLI via stub on PATH); `vm shell` (pty via scripted stdin: echo + exit); preflight errors: unknown id exit 1, non-Windows n/a; console password: state.consolePassword set, in-guest sshd drop-in present (`PasswordAuthentication no`); implicit disk adoption: `vm delete` (keep disk) then `vm new` again re-attaches the SAME VHDX (assert state.diskPath + in-guest marker survives); `vm resize` stopped-only refusal while running, then stop→resize (vm disk + workspace disk) →verify via state + Get-VHD sizes + in-guest `df /data`; `vm delete` (own throwaway sandbox, `--delete-disk`), disk-preserved default via a second rm of a recreated sandbox |
| **network** (gateway + allowlist + hostServices) | same sandbox continues | gateway readiness via `vm status` (4 checks all pass); `vm gateway logs` streams (generate traffic in-guest via `vm exec curl`); allow `add` (new host appears in `vm gateway allow list` as Sandbox-sourced; in-guest curl to the new host succeeds through proxy; to a non-allowed host gets 403), `delete` (denied after removal), `delete` of a default host rejected; hostServices: declare a tcp service in fixture ports.local → `vm run` (elevated pre-flight) → in-guest TCP connect to `host.agent-sbx.internal:<port>` succeeds; undeclare → connect fails after next run |
| **sync** | same sandbox + a second host clone dir | `vm sync push` (clean host repo → guest tree matches incl. uncommitted file); dirty-destination refusal + `--force` stash path; `--full` bypasses in-sync no-op; `vm sync pull` back to the second clone (tree equality via git diff --exit-code); `vm workspace new` (agent required) + `workspace list`/`delete` (default refused); require-exists failure for run/shell/exec on a missing `-w`; per-workspace hostPath: `vm workspace new -w newws --agent claude` run FROM a second host dir creates a workspace bound to that dir (sync `-w newws` uses that hostPath); run-adopt does NOT mutate hostPath/agent (assert record unchanged) |
| **mount** | same sandbox | `vm mount` (drive appears; file written host→guest visible via `vm exec cat`); `vm unmount` (drive gone; smbd stopped) |
| **lifecycle** (order-sensitive, runs LAST) | same sandbox | `vm stop` (both Off; `.mshome.net` unreachable) → `vm start` (gateway first observable via readiness order; clock sane: `vm exec date` within 5 min of host) → drift warnings appear (bump template hash in build-info → `vm start` prints TemplateStale; restore) → `vm stop --all` skips non-running |
| **recreate** (own fixture, not shared) | separate sandbox | `vm new --recreate` preserves workspace disk content (marker file survives) and re-rolls VM name suffix; sizing reuse: recreate with no sizing flags re-applies `state.sizing` |

### Secrets suite (no shared fixture needed)

`vm secret add claude` (stdin-fed token) → `secret list` shows metadata only, never the value;
`vm secret add gh` → 3 bindings rendered in the gateway include (verify via in-guest curl:
`Authorization` header arrives at a probe host); custom binding with `--service`; `remove`;
`_global` rejected as sandbox id. Uses a fixture gateway `catch-all` allowlist entry so curl
probes reach a local sink (see below).

### Probing injected headers without external services

E2E provides a tiny sink: an in-guest curl to `httpbin`-style endpoint is NOT allowlisted by
default — instead the suite adds a temporary `vm gateway allow add <sink-host>` pointing at a
host-run listener (the harness starts a Go net/http server on the host, allowlists its
`<hostname>:port`, and asserts the received Authorization header value). No external network
dependency beyond the default allowlist.

### What e2e does NOT cover

- Template build failure paths / cloud-init diagnostics (exercised by PoC P1/P2 on demand, not in
  the regular suite — too slow).
- `desktop`/`recover`/`disk` verbs (deferred features — suites added with them).

### Runtime budget

- core: template build (first run only, cached) + create ≈ 10–20 min; suites after core reuse the
  sandbox: each ≈ 2–5 min. `full` ≈ 30–45 min uncached, ≈ 10–15 min warm.
- CI shape: unit+integration-anyos on every push; e2e `core` nightly or on-demand (template cache
  warmed); full e2e pre-release.

## Conventions

- Unit: table-driven, stdlib `testing` only (no assertion deps), template-string files under
  `testdata/template/` with `-update` flag.
- Integration: build tag `integration`; temp dirs via `t.TempDir()`; skip guards
  (`SkipUnlessWindows`, `SkipUnlessHyperV`) print reason.
- E2E: build tag `e2e`; every asb invocation logged (argv + exit + duration) to
  `~/.agent-sbx/e2e-logs/<suite>-<test>.log`; assertions prefer observable state (state.json
  fields, `Get-VM`, in-guest `vm exec` probes) over stdout scraping (stdout asserted only where
  it IS the contract, e.g. banner, allow list annotations, exit codes).
- No test talks to real external services beyond what the default allowlist already permits
  (curl to allowlisted CDNs only where network is unavoidable, e.g. apt in template build).
