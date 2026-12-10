# ASB-SPEC-22: Test Specification

> Archived development record. This is not a current plan or setup guide.
> See the [current documentation](../../README.md).

Three tiers, one rule at each boundary: **unit = no external systems; integration = real
dependencies but fast and hermetic; e2e = the real `asb` binary against real Hyper-V**.

Test strategy is opinionated by design. Named seams below are the ONLY mocking surfaces — anything not listed is tested through
its real implementation.

## Tier 1 — Unit tests (`go test ./...`, any OS, seconds)

Pure logic and self-contained I/O. No Hyper-V, no SSH, no network, no Windows API (Windows-only
syscall wrappers are thin enough to be integration-tested instead).

| Package under test | Cases |
|---|---|
| `internal/network` netplan renderers | byte-exact YAML for the post-clone shapes (privnet sandbox/gateway, egress) — template-string assertions; MAC normalisation (12-hex → colon-lowercase); apply-command string form; detached apply invalidates the cached management IP |
| `internal/iso9660` cidata writer | both-endian PVD/path-table/directory fields; label `cidata`; Rock Ridge SP/ER discovery + NM names; payloads spanning sectors; invalid/duplicate names; plain diagnostic form exposes 8.3 names and is never selected for NoCloud |
| `internal/network` allowlist render | port grouping (bare=80+443; explicit port), wildcard→`.host` rewrite + apex exclusion/suppression rules, in-group dedup (wildcard-vs-wildcard, wildcard-vs-exact), unquoted dstdomain, trailing `deny all`, empty-group declaration, deterministic order (same input → byte-identical output) |
| `internal/network` allowlist entry parse | every rejection case (URL-shaped, bare `*`, mid-pattern `*`, space, >1 colon, port bounds) with exact error strings; bare/host:port port-set resolution |
| `internal/network` CIDR allocator | octet scan from state list, [2..254] bounds, exhaustion error, 1-reserved rationale |
| `internal/gateway` secret include render | scheme rendering (raw/bearer/token/basic base64), ACL name sanitisation + seq suffix, port-scoped `_port` ACL, sandbox_src placement, missing-credential skip, fingerprint-only logging |
| `internal/gateway` CA generation | PEM parse round-trip, subject/validity/extensions (CA:true pathlen:0, keyUsage), fingerprint stability, key stored unencrypted PKCS#1 |
| `internal/gateway` readiness check list | check ordering, first-failure short-circuit logic (unit-level: the list builder + verdict from a result struct) |
| `internal/state` schema | marshal/unmarshal round-trip; null → empty for hostServices/workspaces; unknown fields ignored; enum names persisted; schemaVersion=1; group invariants: `vms` replaced on recreate while `config`/`workspaces`/`workspaceDisk`/`security` survive; workspaces invariant: exactly one `default`, unique names, inVmPath derivation, hostPath nullable, agent set + immutable |
| `internal/state` hash canonical forms | policy (bytes), CA (cert+`\n`+key), git identity (name+`\n`+email), secrets (sorted tab-lines + value-hash + `<missing>`) — exact expected digests for fixed inputs; config-bundle hash over an in-memory tree |
| `internal/state` atomic store | write→bak rotation on temp dir; parse-failure fallback to `.bak`; corrupt + no bak → error. (No cross-process lock test here — that's integration.) |
| `internal/state` build-info | hash input EXACTLY `imageKey+template` (add a cpus field → hash UNCHANGED); selective rebuild preserves unselected entries; suffixed-name rotation |
| `internal/config` profile loading | single-profile load/validation (no merge): ports.json + profile.json parse; `injectGitCredentials` semantics; missing profile → error listing available |
| `internal/config` hostService resolution | gateway-path-only validation (no protocol field); duplicate name/port rejection; ordering by port |
| `internal/config` profile manifest | injectGitCredentials filter drops github-token from both sets |
| `internal/agents` definitions | agent.json parse/validation (required run/health; token coverage {agentHome}/{workspace}/{args}); config/ seed copying; first-install seed specs (profiles/default, agents/claude) |
| `internal/secrets` bindings | preset builders (claude = 1 binding; gh = 3 bindings with exact hosts/schemes/username); merge (sandbox-over-global per triple); profile filter hard-block + warn |
| sync gate table (lives in `internal/app/gate_types.go` — §21 2026-10-05: the standalone `internal/sync` package was deleted as dead code; the app-local parser + `SyncGates`/`dstAheadOf`/`mergeBaseAncestor` are the single, tested implementation) | metadata block parser (marker position, missing marker → is_git_repo=false, partial keys → defaults, CRLF); gate evaluation table (dirty/diverged/origin-mismatch × force/full; in-sync no-op incl. source-WIP; Ready covered by the probe) as pure decision functions |
| `internal/vmfactory` sizing | size-string grammar (K/M/G/T/bare/≤0/invalid); workspace-size fallback to 50G; shrink detection vs template baseline (15G); grow-only arithmetic; state.config.sizing persistence + state-adoption reuse (absent flags → persisted values) |
| `internal/hyperv` PowerShell arg builder | **the escaper table**: empty→`''`; bare passes; each of whitespace/`$`/'/"/`/,/; triggers quoting; embedded `'`→`''`; argv shape `[…,"& { script }","--",…]` (exact); positive test: a bareword containing `$(whoami)` arrives LITERAL |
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
| **Template expansion** | real embedded templates × real expander → render both templates; assert include resolution + no unresolved `{{include:` remains; stable name-matched mgmt netplans + cloud-init network-disable + running-kernel KVP setup exist; no `cloud-init clean` appears in runcmd; `finalize-template.sh` resolves as an embedded artifact |
| **State store on disk** | temp dir: create/update/load/backup-fallback; concurrent writers under the real file lock (2 goroutines, 50 iterations, no torn writes) |
| **Atomic file + build-info** | real file IO incl. backup rotation and selective-rebuild merge on disk |

### 2b. Windows-hosted (needs Windows; still fast, no VMs)

| Area | How |
|---|---|
| Elevation check | real token query; assert non-elevated CI returns false (and true when run elevated manually) |
| MPR mount smoke | `WNetUseConnectionW` against a local Windows SMB share target (or defer to e2e if no share) — assert the P/Invoke signature errors are well-formed (1219 path via a conflict) |
| Hyper-V availability probe | `Get-VM` presence → marker file written (skip-if-no-HyperV) |

## Tier 3 — E2E (`asb-e2e` binary or `go test -tags=e2e`, Windows + Hyper-V + elevation;
drives the REAL `asb` binary)

**Design goals: speed through sharing, isolation through naming, determinism through fixtures.**

### Harness

- **One shared sandbox per suite, not per test**: a suite-scoped fixture (`TestMain`) runs
  `asb new` ONCE (fixture profile + fixture agent) and tears down with
  `asb delete --force --delete-disk` after. Tests within a suite run sequentially against it
  (state-mutating tests) or in parallel where read-only (`list`, `ssh`, `logs`, `status`).
- Fixture id prefix `asb-e2e-` + short suffix; fixtures name an explicit profile + agent (a fixture-local profile/agent is written into
  `~/.asb/profiles|agents` by the harness).
- Every test that starts/stops VMs is responsible for restoring the shared fixture to Running +
  Refreshed state (or its test is ordered last in the suite).
- Suite selection flags: `-suite=core|network|sync|mount|lifecycle|full`; `-keep` to retain
  fixtures for debugging; `-vv` for streaming asb output.
- The binary under test is resolved via `-asb <path>` (default: freshly built by the harness).
- The harness sets `ASB_STATE_ROOT` to a per-fixture temp state root (§first-run-and-outputs) so
  tests never touch a real `~/.asb/`. The secrets suite needs its own small sandbox fixture
  (the in-guest curl verification requires a running pair).

### Suites & coverage map (every CLI path touched)

| Suite | Fixture | Tests (real `asb` invocations) |
|---|---|---|
| **core** (template + create + run) | 1 sandbox, fixture profile + fixture agent, cwd repo fixture | `vm build` (idempotent: second run = "up to date"; template finalizer ran); `vm new` full pipeline (asserts banner + `[step-id]` progress lines, state groups: `vms` names/IPs/octet, `config.sizing`, `workspaceDisk`, `workspaces[0].agent`; both clones report cloud-init disabled with empty instances; full sandbox toolchain health includes Docker/SQL image/Claude/.NET/Node/Terraform/gh/pnpm/uv/pwsh/CSharpier); `vm list` shows it; `vm new` WITHOUT --profile or --agent → exit 2; `-w` on new → exit 2; `vm run` launches the default workspace's agent (claude --version health then run; agent exits, code propagated); `vm workspace new -w feature --agent claude` + `list` + `delete` (default refused); `vm run -w missing` → clear error (run cannot create); warm `vm run` twice: second run re-pushes nothing (hash gates verified by timing/log output); `vm exec` echo + exit code + no-args exit 2; `vm ssh` block print + `--write` idempotent; `vm code` without a `code` CLI on PATH → exit 1 (launch-with-code covered by the agent-args path); `vm shell` covered by the interactive-ssh transport smoke (not scripted in the suite — the ssh.exe TTY path is manually validated); preflight errors: unknown id exit 1, non-Windows n/a; console password: state.config.consolePassword set, in-guest sshd drop-in present (`PasswordAuthentication no`); delete→new recreate: `vm delete` (default) then `vm new` adopts the orphaned state — fresh VM suffix, same octet/IPs/disk/sizing/profile/workspaces/console password; in-guest marker on /data survives; `vm new` on a LIVE sandbox → exit 1 refuse; `vm resize` stopped-only refusal while running, then stop→resize (vm disk + workspace disk) →verify via state + Get-VHD sizes + in-guest `df /data`; `vm delete --forget` (own throwaway sandbox: state.json + CA + secrets gone) vs default delete (state preserved); `--delete-disk` removes the VHDX |
| **network** (gateway + allowlist + hostServices) | same sandbox continues | gateway readiness via `vm status` (4 checks all pass); `vm gateway logs` streams (generate traffic in-guest via `vm exec curl`); allowlist edit: add a host to the fixture profile's ports.json → `vm run` → in-guest curl succeeds through proxy; remove it → next `vm run` → 403; hostServices (gateway-path): declare an http service in the fixture profile's ports.json → `vm run` → in-guest curl to `host.agent-sbx.internal:<port>` succeeds through the proxy; undeclare → next `vm run` → proxy denies it |
| **sync** | same sandbox + a second host clone dir | `vm sync push` (clean host repo → guest tree matches incl. uncommitted file); dirty-destination refusal + `--force` stash path; `--full` bypasses in-sync no-op; `vm sync pull` back to the second clone (tree equality via git diff --exit-code); `vm workspace new` (agent required) + `workspace list`/`delete` (default refused); require-exists failure for run/shell/exec on a missing `-w`; per-workspace hostPath: `vm workspace new -w newws --agent claude` run FROM a second host dir creates a workspace bound to that dir (sync `-w newws` uses that hostPath); run-adopt does NOT mutate hostPath/agent (assert record unchanged) |
| **mount** | same sandbox | `vm mount` (drive appears; file written host→guest visible via `vm exec cat`); `vm unmount` (drive gone; smbd stopped) |
| **lifecycle** (order-sensitive, runs LAST) | same sandbox | `vm stop` (both Off; `.mshome.net` unreachable) → `vm start` (gateway first observable via readiness order; clock sane: `vm exec date` within 5 min of host; saved MASQUERADE/FORWARD rules and static netplans survive; CA-aware deny probe returns 403) → drift warnings appear (bump template hash in build-info → `vm start` prints TemplateStale; restore) → `vm stop --all` skips non-running |

### Secrets suite (no shared fixture needed)

`vm secret add claude` (stdin-fed token) → `secret list` shows metadata only, never the value;
`vm secret add gh` → 3 bindings rendered in the gateway include (verify via in-guest curl:
`Authorization` header arrives at a probe host); custom binding with `--service`; `remove`;
`_global` rejected as sandbox id. Uses a fixture gateway `catch-all` allowlist entry so curl
probes reach a local sink (see below).

### Probing injected headers without external services

E2E provides a tiny sink: the harness starts a Go net/http listener on the host, adds its
`<hostname>:port` to the fixture profile's ports.json (a `vm run` re-pushed the allowlist), and
asserts the received Authorization header value after an in-guest curl through the proxy. No
external network dependency beyond the default allowlist.

### What e2e does NOT cover

- Template build failure paths / cloud-init diagnostics (exercised by PoC P1/P2 on demand, not in
  the regular suite — too slow).
- `desktop`/`disk` verbs (designed in §desktop/§workspace-disks; suites are added with them).

### Runtime budget

- core: template build (first run only, cached) + create ≈ 10–20 min; suites after core reuse the
  sandbox: each ≈ 2–5 min. `full` ≈ 30–45 min uncached, ≈ 10–15 min warm.
- CI shape: unit+integration-anyos on every push; e2e `core` nightly or on-demand (template cache
  warmed); full e2e pre-release.

## Conventions

- Unit: table-driven, stdlib `testing` only (no assertion deps); template-string expectations
  are inline golden strings in the test files (no `testdata/` tree, no `-update` flag — the
  golden bodies are small and reviewed in place).
- Integration: build tag `integration`; temp dirs via `t.TempDir()`; skip guards
  (`SkipUnlessWindows`, `SkipUnlessHyperV`) print reason.
- E2E: build tag `e2e`; every asb invocation logged (argv + exit + duration) to
  `~/.asb/e2e-logs/<suite>-<test>.log`; assertions prefer observable state (state.json
  fields, `Get-VM`, in-guest `vm exec` probes) over stdout scraping (stdout asserted only where
  it IS the contract, e.g. banner, exit codes).
- No test talks to real external services beyond what the default allowlist already permits
  (curl to allowlisted CDNs only where network is unavoidable, e.g. apt in template build).
