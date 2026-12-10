# ASB-SPEC-24: Implementation & Test-Coverage Review (2026-10-04)

> Archived development record. This is not a current plan or setup guide.
> See the [current documentation](../../README.md).

Snapshot review of the implementation + test coverage against §22 and the other spec docs.
No code was changed for this review; this document is the only artifact added.

- Reviewed at commit `8c8db9f`; Go 1.27.0 windows/amd64.
- Surface: 93 Go files — 12,178 src / 3,364 test LOC, 17 packages with tests, 24 spec docs.
- Method: `go vet ./...`; `go test ./...` ×3 + coverage run; `go test -tags=integration`;
  every `*_test.go` read against the §22 Tier-1 table; implementation deep-read for the
  weakest-coverage packages (`internal/app`, `internal/hyperv`, `internal/vmfactory`,
  `internal/smbmount`, `internal/state`); §17/§15/§16/§10/§11/§12/§13/§14 CLI + verb
  conformance sweep; e2e harness read end-to-end against §22 Tier-3.

## 1. Executive summary

The build is in materially better shape than a first-glance coverage report suggests: the
leaf packages (network 96.6%, iso9660 98.2%, sync 100%, gateway 89%, artifacts 94.3%) carry
precisely the tests §22 specifies, test names cite spec sections, and the e2e harness has
found and fixed 14+ real product bugs — the §22 thesis validated. But the orchestration layer
(`internal/app`, 3,515 LOC, **1.9%** coverage) is effectively untested below e2e, and the
deep read surfaced 17 findings — among them 7 new product bugs the current suites do not
reach (F-4 exit-5 dead path, F-7 secret value shadowing, F-8 unprotected secret staging,
F-9 recreate octet renumber, F-10 CLI panic, F-11 e2e `all` dispatch, F-15 git-identity
prompt) plus two where the tested code is not the shipped code (F-5, F-6).

| Area | Verdict |
|---|---|
| `go vet` | clean |
| `go test ./...` | **flake**: `internal/state` `TestConcurrentWritersNoTornWrites` failed 2/4 runs, two different Windows sharing errors (F-1) |
| `go test -tags=integration` | all pass (artifacts template render + guest SSH server) |
| §22 Tier-1 conformance | ~22/25 rows implemented; the notable miss is that three rows test code production doesn't call (F-9/F-10) |
| §22 Tier-2 | SSH-in-process ✅; template-expansion ✅ (tagged); PowerShell-runner only as pwsh-on-PATH unit tests; DPAPI/elevation/mount smoke + skip-if-no-HyperV machinery missing |
| §22 Tier-3 | harness exceeds the plan (6 suites + fixture hygiene + per-test logs); `-suite=all` dispatch is broken (F-15); 2 suites blocked by the documented host-platform defect (§21) |
| Spec drift | mild and mostly tracked in §21/TASKS; untracked: readiness budget 60s vs §01's 30s, debug surface unimplemented (F-14), per-invocation file log absent (F-14) |

## 2. Verified test coverage (unit, 2026-10-04)

| Package | Cov | Test LOC | Assessment |
|---|---|---|---|
| internal/app | **1.9%** | 194 | only `gate_types.go` (SyncGates 90.9%, dstAheadOf/mergeBaseAncestor 100%) + `sandboxBuildInfoHash`. Zero tests touch verbs.go, run.go, sync_impl.go, create_wiring.go, guest_adapter.go, hostgit.go |
| internal/hyperv | 21.3% | 100 | escaper table (17 cases) + argv-shape + 2 real-pwsh re-lex tests (skip w/o pwsh) + loader; VM/network service wrappers untested (pwsh-bound) |
| internal/vmfactory | 22.3% | 92 | sizing only; Build/Clone/failTemplate/waitVMIP untested at unit |
| internal/smbmount | 18.4% | 57 | password gen, drive picker, normalize; MPR P/Invoke untested below e2e (§22 2b defers it — no tagged test exists) |
| internal/guest | 40.7% | 462 | shapes + SingleQuote + SSH-block lifecycle + host-key lifecycle; client covered by the tagged integration server |
| internal/cli | 26.8% | 71 | id resolution, workspace names, exit codes, version; console (spinner/NO_COLOR/coloring) untested |
| internal/agents | 64.5% | 93 | manifest load/validate, token render, seed exactness |
| internal/state | 66.4% | 271 | round-trip, null→empty, bak fallback, hash forms, build-info, **flaky** concurrent test (F-1) |
| internal/firstrun | 73.9% | 52 | seed-once/never-overwrite incl. user-edit survival |
| internal/sandbox | 70.3% | 145 | 8-file table, htpdate exact unit, apply order, CA trust, prep args, push-failure surfacing |
| internal/config | 79.9% | 184 | profile load, hostService resolution, manifest filter, default allowlist, union, parse rejections |
| internal/create | 78.0% | 306 | step order (fake deps), firewall-after-bootstrap, typed StepError, checkpoints, console-password grammar, netplan bodies |
| internal/secrets | 83.1% | 137 | presets, merge/filter, DPAPI round-trip (skip w/o DPAPI) + not-plaintext assert, fingerprint |
| internal/gateway | 89.0% | 379 | allowlist render/dedup/determinism/rejections, CA gen, secret include (schemes/port/missing/sanitisation/src-scoping), readiness order + short-circuit, disk health |
| internal/network | 96.6% | 141 | byte-exact netplans, MAC table, detached-apply, addresses, octet allocator |
| internal/artifacts | 94.3% | 203 | expander contract + render sequence (unit); both real templates rendered (tagged integration) |
| internal/iso9660 | 98.2% | 176 | both-endian PVD/tables, RR SP/ER+NM, sector-spanning, invalid names |
| internal/sync | 100% | 301 | metadata parser ×8 cases, thin/full, gate matrix — **but see F-9: dead package** |
| cmd/asb | 0% | 0 | e2e-only (splitFlags, verb gating, flag handling untested at unit) |
| cmd/asb-e2e, internal/e2e | 0% | 0 | harness itself untested (acceptable; F-15 shows the cost) |

## 3. Findings

Severity: **H** = wrong behavior reachable in normal use; **M** = spec deviation / latent
correctness risk; **L** = hygiene.

### F-1 (M, flaky) — `state.Store` Save/Load race on Windows
`TestConcurrentWritersNoTornWrites` failed 2/4 observed runs:
- `rename state.json.tmp → state.json: Access is denied.`
- `open state.json: The process cannot access the file because it is being used by another process.`

Root causes in `internal/state/store.go:95` `saveLocked` + `lock_windows.go`:
1. Reads are lock-free by design (`store.go:14`), so a concurrent `Load` can hold state.json
   open across the rotate window: `_ = os.Rename(state.json → .bak)` (error **swallowed**) then
   `rename tmp → state.json` fails with a sharing violation — leaving **state.json absent**
   (rotate already moved it). A failed save must not destroy the primary; the `.bak` fallback
   papers over it with one-save-stale data.
2. The lock file is `os.Remove`d on release (lock_windows.go:31). A waiter that opens the
   lock during the delete-pending window gets `ERROR_ACCESS_DENIED` (not sharing violation),
   which `acquireLock` treats as fatal instead of retrying — spurious "open state lock:
   Access is denied". The standard fix is to never delete the lock file.
3. The test lives in the unit suite while §22 places the concurrent-writers test in Tier-2a
   ("under the real file lock"); reconcile the tiers and stabilize the rotate (e.g. copy→bak,
   or restore bak→primary on final-rename failure).

### F-2 (M) — `internal/app` orchestration is untested below e2e
3,515 LOC holding every verb's flow: DeleteSandbox, ResizeSandbox, WorkspaceNew/Delete,
RunFlow.Start/vmrun/WarmRefresh/launchAgent, SyncRun push/pull, create preflight/adoption,
GuestAdapter.WaitCloudInit status parsing, GatewayAdapter include-swap/readiness. The dep
seams were designed in (create.Deps interfaces, ConsoleI, GuestAdapter.ResolveIP) but only
`gate_types.go` uses them. The gate_types extraction is the model: the same treatment suits
hostgit.go (pure git probing), sync_impl gate composition, and helpers (sameServices,
resolveHostServices). Every bug in §3.1's e2e list lived in this layer — unit seams would have
caught several at zero Hyper-V cost.

### F-3 (M) — §22 Tier-2 rows missing
Present: SSH server (gliderlabs) driving the real client incl. timeout/typed error, all four
shapes far-side-asserted, base64 shield round-trip ✅; template-expansion × real expander for
both real templates with PoC-critical feature asserts ✅ (tagged `integration`); DPAPI
round-trip + not-plaintext ✅ (unit, skips without DPAPI).
Missing: PowerShell-runner integration (§22 2a) — the two `TestRealPwsh*` unit tests cover the
re-lex contract but not the runner against embedded scripts; DPAPI/elevation/MPR smoke tests
under 2b; the skip-if-no-HyperV marker machinery §22 names (`.hyperv-available.json`, §01)
has no implementation at any tier.

### F-4 (H) — exit 5 for the hostServices pre-check can never fire
`RunFlow.hostServicesPreCheck` (run.go:183) returns `&elevationRequiredError{...}` — an
**unexported** type — but `verbRun` (cmd/asb/verbs_run_sync.go:41) type-asserts
`*app.ElevationRequired`, the exported twin at verbs.go:403 that is **never constructed**.
The assert always fails, so an unelevated `vm run` with changed hostServices falls to generic
`ExitFailure` (1) instead of §11 step 2.5 / §cli's pinned exit 5 + remediation. The e2e
network suite ran the harness elevated, so the unelevated path was never exercised. Fix is
one line (return the exported type) + a unit test; delete the dead twin.

### F-5 (H) — `internal/sync` is dead code; the tested gates are not the shipped gates
Nothing imports `internal/sync` outside its own tests (117 src + 301 test LOC, 100%
coverage). Production uses app-local duplicates: `parseSyncMetadata` (app/gate_types.go) vs
`sync.ParseMetadataBlock`; `SyncGates` (app) vs `sync.EvaluateGates`; app-side `inspectHostRepo`
vs nothing. The §22 Tier-1 row "internal/sync bundle logic … gate evaluation table" is
therefore green while the real gate logic (`app/gate_types.go`, also tested) drifts free of
the package boundary §22 named. Either delete `internal/sync` and re-point §22, or make app
use it (preferred: one parser + one gate table, tested once). Also duplicated:
`internal/network`'s byte-exact renderers (see F-6) and `create.applyNetplanDetached`'s
hand-copied `DetachedApplyCommand` string (steps.go:178).

### F-6 (M) — byte-exact renderers tested in `internal/network` are not the renderers shipped
`network.PrivnetNetplan`/`EgressNetplan`/`NormalizeMAC`/`DetachedApplyCommand` have §22's
byte-exact tests — and zero production callers. The create pipeline renders netplans via
`create/netplan.go`'s own `PrivnetNetplanGateway/Sandbox`, `EgressNetplan`,
`normalizeMACForNetplan` (non-validating, returns input on bad length) with content-shape
asserts (`TestPipelineNetplanBodies`) rather than byte-exact ones. Same split for allowlist
parsing: `config.ParseAllowEntry` (used) vs `gateway.RenderAllowlist`'s internal parse
(tested). Risk: a shape change that keeps `create/netplan.go` and `internal/network` out of
sync passes the suite. Consolidate on the tested package (create already gets MAC/IP values
from `network.*`).

### F-7 (M) — per-sandbox secret values are shadowed by global (§14 merge contract half-kept)
§14: "Per-sandbox bindings override global on the (LogicalName, TargetHostPattern, HeaderName)
triple." Bindings merge correctly (secrets.MergeBindings, tested), but both value-lookup loops
(fetch the reveal) check `store.Get(GlobalScope, logical)` **first** and fall back to the
sandbox scope (create_wiring.go:219, run.go:290). The generic `vm secret add <id> <name>`
stores the value under the sandbox scope — so a per-sandbox override of a logical name that
also exists globally renders the GLOBAL value. Fix: Get(sandbox) first, global fallback
(the reverse of the current order), + unit test on the merged-render path.

### F-8 (H) — secret staging bytes are world-readable in guest /tmp (spec §09 not implemented)
§09: "write host temp (`asb-push-<hex>`, **0600 when restricted**)". `PushOpt.RestrictedHostTmp`
is set by `GuestAdapter.pushText` (finalPath contains "secret") but **never consumed** —
`PushFile` (client.go:218) has no host temp at all and creates the SFTP staging file with
`sftpC.Create` (server-default perms, typically 0644). Secret-include bytes
(`/etc/squid/secret.conf.candidate`, mode 0600 only at the finalize mv) sit world-readable in
/tmp during upload. Guest exposure is limited to the guest's own users, but the contract's
point was staging-time protection. Implement: `Chmod`/`OpenFile` mode on the staging handle
when the flag is set (sftp supports it), or stage through /run (root-only tmpfs).

### F-9 (M) — adoption does not reuse the adopted octet (§10 preflight 9 / §15 delete)
§10: adoption "PRESERVEs config/workspaces/workspaceDisk/security (octet/IPs … ride along)";
§21: recreate "reuses octet/IPs". `CreateOrchestrator.adoptingOctet` is only ever assigned
**inside `newState`** (create_wiring.go:295) — which runs *after* `allocateOctet`
(create.go:135), so the `adoptingOctet >= 0 → return` branch (create_wiring.go:201) is
unreachable and adoption allocates a **fresh** lowest-free octet. It works today only because
the just-deleted sandbox's octet is usually the lowest free one — a new sandbox created in
between silently renumbers the adopted pair (breaking the baked nothing; IPs are state-only,
so the damage is confusion + egress-IP change, not a netplan mismatch). `PreFlight` should
stamp `o.adoptingOctet = st.VMS.CIDROctet` when it returns the adopted state; also assert
octet equality in the e2e recreate test (§22 says "same octet"; current suites.go asserts
suffix + marker only).

### F-10 (H) — `vm secret add <scope> <name> …` panics on a one-positional call
`secretAdd` (cmd/asb/verbs_misc.go:330) guards `len(pos) == 0` then reads `pos[0]` (scope) and
`pos[1]` (name) without a length check between. `asb secret add global` → index-out-of-range
panic (stack trace, exit 2 by accident of the runtime, not by the usage contract). One-line
guard; add a usage-exit table test.

### F-11 (M) — e2e `-suite=all` runs core twice and never runs the other suites
main.go:45: `if suite == "all" { suite = "core"; if !runOne(opts, "core") { os.Exit(1) };
opts.Root = "" }` then falls through to `runOne(opts, suite)` — with `suite` now `"core"`.
network/sync/mount/lifecycle/secrets are unreachable from `all`, despite the usage text and
§22's "full" sweep. The TASKS open item "run all suites / -suite=full sweep" cannot pass in
this state. Fix the dispatch (chain: core → network → sync → mount → secrets → lifecycle
against one retained fixture) and reconcile the flag name (`-suite=full` in §22 vs `all` in
usage).

### F-12 (M) — debug surface (§23) and per-invocation file log (§02) are documented but absent
- `Env.Debug` is parsed (`--debug`, `ASB_DEBUG=1`) and has **zero consumers**; §23 promises
  "file-log level → debug, PowerShell argv + SSH argv logged (secret values redacted)".
- §02 `logs/<timestamp>-<verb>.log` per invocation: `logs/` is created eagerly by firstrun and
  nothing writes to it (only the e2e harness logs).
- `.hyperv-available.json` (§01/§02/§22 2b marker): unimplemented.
Either implement (file-log is cheap: one wrapped writer) or record the descope in §21 —
as written, §23 overstates the shipped surface.

### F-13 (L) — §11 stop --all doesn't implement the skip-non-running snapshot
§11: "--all: resolve running-VM names once; skip sandboxes whose both VMs are confirmed
stopped". `stopAll` (verbs_lifecycle.go:182) iterates every sandbox and calls StopAll
unconditionally; `hyperv.StopVM`'s script no-ops on already-Off VMs, so behavior is safe but
the specified resolve-once/skip semantics (and its failure fallback "attempt every sandbox")
aren't distinguishable from logs. Minor.

### F-14 (L) — dead/contradictory code collected during the read
- `create.shellSQ` (create.go:274): defined, never called, and escapes `'` as `'''` (wrong —
  POSIX is `'\''`). Landmine; delete.
- `run.go:269` `if refreshed || true` — always-true; either drop the conditional or make it
  `if refreshed` + a separate unconditional final save (the current form still saves always,
  satisfying §11 invariant 5, but reads as a bug).
- `gateway.RenderSecretInclude` `if seq > 0 || true` (secrets_include.go:75): always-true; the
  `seenName` bookkeeping above it is dead; suffix is the loop index.
- `PushHostRepo` duplicated `if exit != 0` block (sync_impl.go:54-57).
- `hostRepoMeta.hasWIP` declared, never set/read (hostgit.go).
- `create/steps.go:186-204` unconditional `fmt.Fprintf(os.Stderr, "[debug] …")` debug prints
  in production output (§23 wants them behind the debug flag).
- `LaunchAgentTTY` `_ = err` after checking `err != nil` (verbs.go:325).
- `EgressIP`/`connect-nic-to-switch.ps1`/`GetDefaultSwitchHostIP`/`free-drive-letter.ps1`/
  `resolve-local-path.ps1` are unreferenced by production (the §16 unmount drive-lookup via
  Get-SmbMapping — §16 names `resolve-local-path.ps1` for exactly that — is not implemented;
  `vm unmount` with no `--drive` only stops smbd and skips WNetCancelConnection2W).
- `vmfactory.Builder.SSHKey` (GuestDeps) is typed but `Build` nil-guards it; `BuildWithGuests`
  wraps it — fine, but the two entry points overlap confusingly.
- `elevationRequiredError.verb` field never read (run.go:351).

### F-15 (M) — §10 preflight 5's interactive git-identity prompt is skipped entirely
`resolveGitIdentity` (verbs_core.go:174): persisted → host-repo config probe → **generic
fallback** (`asb <asb@agent-sbx.local>`) with a comment admitting "prompt skipped in non-tty" —
but there is no prompt branch at all, tty or not. Spec says interactive prompt (persisted after
answer). A created sandbox silently gets a throwaway git identity unless the host repo carries
one. Either implement the tty prompt or amend §10/§13.

### F-16 (L) — tracked-but-unrecorded spec deviations
- Gateway readiness budget: §01/§07/§09 say 30 s total; impl uses 60 s
  (gateway_adapter.go:30; TASKS notes "readiness budgets (60s/30s)" as a fix). §01's table
  should be updated via §21.
- §22 conventions: "template-string files under `testdata/template/` with `-update` flag" —
  no testdata dirs exist; golden strings are inline. Fine in practice; amend §22.
- §22 e2e core lists "vm shell (stdin-scripted)" and a code-CLI stub test; current
  `runCore` has neither (`core-code-missing` asserts exit 1 without `code` on PATH; no `vm
  shell` test at all). TASKS.md claims them green from an earlier harness revision — the
  claims and the code have diverged. *(Pass-2 confirmation: `git log -S "core-shell"` /
  `-S "code-stub"` return nothing across the repo's 120 commits — those tests never existed
  in this repo's history; the TASKS claims predate it.)*
- §17 runner wording ("probe pwsh, fallback powershell.exe") superseded by the pwsh-only
  decision — recorded in TASKS + §21 ✅ (model deviation record).
- `splitFlags`: a negative value (`--cpus -1`) is treated as a positional (value not
  consumed) → flag silently empty. No current flag takes negatives legitimately; note only.

### F-17 (L) — minor hardening observations (no action required to stay spec-true)
- `GuestAdapter.pushScript` passes args double-quoted into a bash command line; `$`/backticks
  inside an arg would expand guest-side (current call sites pass only safe constants —
  paths/SHAs; add a test if user data ever rides args).
- `exitCode()` host-side git helper (sync_impl.go) has no timeout/context — a hung git blocks
  the verb forever (§09 default is unbounded for captured exec, so consistent, but host-side
  git deserves a budget).
- `ColorAccessLine`'s ` 30` / ` 200` substring matches are loose against the asbnohdr format;
  anchored matching would be more precise (e2e only asserts raw patterns in the stream file —
  coloring itself is untested at any tier).
- `vm exec` prints captured output after completion (§15 says stream nothing — conforms), but
  stdout/stderr ordering is lost (both flushed sequentially); acceptable, worth a §15 note.
- `iso9660`/`guest` packages are Windows-host-agnostic — the suite runs anywhere, matching §22
  Tier-1 "any OS".

## 4. §22 Tier-1 row-by-row (final)

| §22 row | Status | Notes |
|---|---|---|
| network netplan renderers (byte-exact…) | ✅/◑ | tests exist and pass — but the tested renderers have no production callers (F-6) |
| iso9660 cidata writer | ✅ | exemplary |
| network allowlist render/parse/allocator | ◑ | render+dedup+rejection+allocator tested in gateway/config; `gateway.RenderAllowlist` is the production renderer and is tested; `network` row duplicates it (F-6) |
| gateway secret include render | ✅ | schemes, port ACL, missing-skip, sanitisation, src-scoping, header-value errors |
| gateway CA generation | ✅ | PEM round-trip, extensions, fingerprint stability, PKCS#1 |
| gateway readiness list | ✅ | ordering + short-circuit + CA-trusting deny probe (secrets_include_test.go:134) |
| state schema round-trip/invariants | ✅ | |
| state hash canonical forms | ✅ | exact digests incl. `<missing>` |
| state atomic store | ◑ | complete except the concurrent test is flaky (F-1) and tiers disagree on where it belongs |
| state build-info | ✅ | exact hash input + selective preservation (TestContentHashExcludesCpus) |
| config profile loading / hostServices / manifest filter | ✅ | |
| agents definitions | ✅ | + seeded-manifest exactness |
| sync bundle logic + gate table | ✅/◑ | green but tests the dead package (F-9); the live gates are tested in app |
| vmfactory sizing | ✅ | grammar, fallback, shrink-vs-baseline, grow-only, state adoption |
| hyperv escaper table + argv shape | ✅ | incl. real-pwsh re-lex positives (skip w/o pwsh) |
| hyperv script loader | ✅ | |
| guest invocation shapes / wrapper / ssh-config block | ✅ | TestSSHBlockLifecycle covers render/replace/prune exactly as §22 asks |
| agents provisioning | ◑ | idempotency + health mapping present; run-shape substitution tested (TestRenderRunTokens); install-idempotency decision partially |
| cli id resolution / exit codes | ✅ | |
| template include expander | ✅ | + real-template integration render |

## 5. Tier-3 (e2e) audit

Harness (`internal/e2e` + `cmd/asb-e2e`) implements and exceeds §22's sketch: suite-scoped
fixture with orphan-VM cleanup, RAM-failure retry, per-invocation logs (argv/exit/duration +
stdout/stderr), `-keep/-vv/-asb/-root`, template-cache sharing with ACL-preserving SSH-key
copy, state-root retained on failure, real `asb` binary built fresh. Suites:

| Suite | §22 plan | Actual |
|---|---|---|
| core | ✅ | matches + more (toolchain health ×11, sshd drop-in, warm-gate mtime proof, recreate suffix, forget-vs-default, delete-disk) — gaps: no `vm shell` test, no code-stub launch test, no octet-equality assert on recreate (F-9/F-16) |
| network | ◑ | allowlist 200→403 cycle + gateway-logs raw verdicts + hostServices hop PASS; hop checks gated on the documented host-platform defect (§21) |
| sync | ✅ | PASS; gates incl. dirty-refuse/--force/in-sync/pull; found bugs #9-#12 historically |
| mount | ◑ | guest-side asserts + host deviation recorded rather than failed (documented §21) |
| lifecycle | ✅ | stop/start, clock retry, deny-after-start, drift advisory fire/restore, stop --all (skip semantics not asserted, F-13) |
| secrets | ✅ | presets, metadata-only list, --json shape (bug #14 regression-asserted), custom binding, injection verified at a host sink, remove; sink hop blocked by the same host defect |
| full/all | ❌ | dispatch broken (F-11); sweep never recorded |

CI: §22's "unit+integration on push; e2e core nightly; full pre-release" has no implementation
(no workflow files); everything is manual on the dev box. `build.ps1 -Test` wraps the unit
suite only.

## 6. Spec-vs-implementation conformance notes (non-test)

- §17 command tree: implemented as specified (`vm` group, all verbs, gating list/secret/
  workspace-list unelevated ✅, exit codes ✅, id resolution ✅, banner ✅ §23-exact,
  console ✅). Elevation model: §17's matrix + §21's pending membership-only rewrite
  (TASKS open item) — current code is "elevated OR Hyper-V-Admins membership"
  (elevation_windows.go), consistent with §17 as written.
- §09 four invocation shapes: implemented and integration-tested far-side; staged push
  contract conforms except the restricted-temp flag (F-8); `Never ride the channel` rules
  hold (chpasswd/smbpasswd staged files ✅, detached netplan ✅, no runcmd assumptions ✅).
- §10 pipeline: step IDs/order/checkpoints/typed errors/consoles match; clone parallelism is
  **sequential** in `stepClone` (comment says "the parallelism lives in the wiring" — it
  doesn't; gateway then sandbox serially). §10 says "(parallel)". Performance-only deviation;
  record in §21 or wire a errgroup.
- §12: bundle transport, metadata contract (parse-the-block ✅ incl. CRLF/partial/marker tests),
  gates (app.SyncGates + dstAheadOf cover steps 3/4/5), install scripts, host mirror service
  ✅. `checkout-host-state.sh` is embedded but never invoked (the reshape variant §12 names
  for an existing destination repo is unimplemented — pull always clones/install fresh into
  the host dir via fetch+checkout, which is functionally equivalent; either wire the script or
  drop it from the §12 list).
- §13/§14: default allowlist table exact (spot-tested), union order ✅, presets exact ✅,
  DPAPI store ✅, single-pass include ✅; value-shadowing deviation F-7; `--stdin` flag named
  by §14 UX is not implemented (stdin is always read when piped; interactive prompt is a
  non-hidden bufio read — no term.ReadPassword, acknowledged in-code).
- §15/§16: verb contracts conform with the deviations already listed (F-13/F-14 unmount
  lookup, no confirm prompts — §15 says delete/workspace-delete have confirmation prompts;
  both verbs refuse without --force instead, which is a stronger but different UX; record in
  §21 or implement).
- §03/§04/§05/§06/§07/§08: high conformance; apply-firewall.ps1 matches §05 section-for-section
  (weights/offsets/stateful/DHCP broadcast); the §21-documented host defects (bug #13
  ExtendedAcl RemoteIPAddress drop; vSwitch host-port delivery) are environment, not code.

## 7. Recommended next actions (ordered, no changes made)

1. **F-10, F-4, F-11** — three small, high-value fixes (panic guard; exported elevation type;
   e2e dispatch). Each is a few lines + one test.
2. **F-1** — stabilize the state store (delete-free lock + rotate that can't lose the
   primary); move the concurrent test to Tier-2a as §22 says or fix it in place.
3. **F-9** — stamp `adoptingOctet` in PreFlight; assert octet equality in e2e recreate.
4. **F-7/F-8** — secrets: sandbox-first value lookup; restricted staging perms.
5. **F-5/F-6** — make the tested packages the shipped ones (app→internal/sync;
   create/netplan.go→internal/network) or delete the dead duplicates; re-point §22 rows.
6. **F-2** — carve unit tests out of `internal/app` along the existing seams (hostgit probe,
   gate composition, GuestAdapter status parsing, helpers).
7. **F-12/F-15/F-16** — either implement or record in §21: debug surface, per-invocation log,
   Hyper-V marker, git-identity prompt, readiness 30s→60s, clone parallelism wording,
   confirm-prompt wording, --stdin flag, §22 e2e shell/code-stub rows.
8. Run the `-suite=all` chain end-to-end after F-11 and record the scoreboard in TASKS.

## 8. What this review did not cover

- Live-Hyper-V runs (no suites were executed against real VMs; TASKS's 2026-10-02 results and
  the §21 host-defect record were taken as given).
- The PowerShell artifact scripts beyond structural reads (apply-firewall.ps1 verified
  section-by-section against §05; ensure-network/reconcile-host-nat/create-vm/build-template
  read but not executed).
- Security review beyond the staged-secret and DPAPI paths (no fuzzing, no threat-model pass
  over the SSH InsecureIgnoreHostKey decision beyond §09's rationale).

## 9. Pass-2 addenda (2026-10-05) — validation + new findings

A second pass re-verified every §1–§8 finding at its code site and hunted the Go side for
issues pass 1 missed. Full evidence trail (checked/not-a-finding items included):
`spec/REVIEW2-worklog-2026-10-04.md`. The embedded artifact scripts were audited separately
(§10). New findings follow §3's numbering; severities as before.

**Validation outcome:** F-1…F-17 all re-confirmed at their sites (F-1's observed frequency
updated to "failed 2 of 4 observed full-suite runs; green standalone ×5 and `-count=5` —
interleaving-dependent, not deterministic"). No pass-1 finding was invalidated. Two clarifications:
F-4 compounds with new F-19 (an empty hostServices baseline makes the pre-check delta fire on
the first run, and F-4 then downgrades the pinned exit 5 to exit 1); F-6 gains supporting
evidence (F-28).

### New findings (pass 2)

- **F-18 (M)** `state.hostServices` is never populated at create — §10 step `network` says
  "stamp the hostServices snapshot"; `newState` writes `[]` and `stateStoreAdapter.Save`
  maps only Status + SandboxTemplateHash. First `vm run` on a profile with hostServices
  always sees a delta. *(worklog N-1)*
- **F-19 (M)** `vm secret add <scope> <name> --service <name>` is documented (§14) and in the
  verb's own usage string but has no implementation. *(N-2)*
- **F-20 (M)** `refresh.gitIdentityHash` is never stamped at create (§10 step `bootstrap`
  says to stamp it); the first `vm run` always re-applies git identity. *(N-5)*
- **F-21 (M)** forwarded args poison id resolution: `asb run -- -c` (the banner's own
  advertised form) reads `-c` as the sandbox id instead of defaulting to the cwd basename —
  `splitFlags` folds post-`--` args into positionals and `resolveExistingID` takes `pos[0]`.
  *(N-7)*
- **F-22 (H, destructive)** sandbox id `..` is a path traversal: `SandboxIDRE` accepts it
  while `ValidateWorkspaceName` rejects `.`/`..` — `vm new --name ..` writes state into the
  state root; `vm delete .. --forget` runs `os.RemoveAll(<root>/sandboxes/..)` = **deletes
  the entire ~/.asb tree** (secrets, templates, keys). Mirror the workspace `.`/`..` check in
  `ResolveID` + regression test. *(N-12)*
- **F-23 (M)** §15's `--force` orphan-clone cleanup ("cleans orphan clones by suffix-scan
  when state is missing") is not implemented; `DeleteSandbox` skips teardown AND VHDX deletion
  when state is absent → orphaned clone VHDXs are unreachable by any verb. *(N-18)*
- **F-24 (M)** corrupt state.json panics: `workspaceList` and `verbResize`'s no-flags path do
  `st, _ := Load()` — with `Exists()==true` but an unreadable file (corrupt, no readable bak)
  `st` is nil → nil-deref panic instead of the §15 "no state" contract. *(N-22)*
- **F-25 (L)** host bundle temp files use fixed names in %TEMP% (`asb-sync-host.bundle`,
  `asb-sync-index`, `asb-sync.bundle`) — concurrent invocations collide; single-user CLI, so
  L. *(N-21)*
- **F-26 (M)** `vm new` silently ignores a positional id (`asb new myid …` creates the cwd
  basename's sandbox); should be exit 2 per §10 (`--name` only). *(N-43)*
- **F-27 (M)** host pull loses WIP deletions: guest `install-repo-bundle.sh` replays via
  `cherry-pick -n` + `reset -q` (deletions land), but host `installHostBundle` replays via
  `git restore --source <snap>` which only materialises paths present in the source tree —
  files deleted in the WIP survive a pull. The comment "deletions land via the index reset
  below" references a reset that doesn't exist. Mirror the guest mechanism; add an e2e
  deletion-replay assert. *(N-45)*
- **F-28 (M)** host bundle snapshot commit needs host git identity: `hostSnapshotCommit`
  sets only `GIT_INDEX_FILE` (no `GIT_AUTHOR/COMITTER_*`), so on a host without identity the
  snapshot fails silently (`do()` swallows), then the guest installer's
  `cherry-pick -n ""` fails — blocking `vm sync push` AND `vm new`-from-cwd-repo with a
  misleading "install-repo-bundle exit N" long after the real cause. Pass the resolved
  §10-preflight identity as env (sentinel-style, like the guest script). *(N-47; N-49 is the
  create-time instance of the same defect)*
- **F-29 (L)** `launchAgent` renders the run shape and discards it (`_ = RenderRun`), then
  `LaunchAgentTTY` re-renders the identical string — the comment claims the render is
  "surfaced" to the verb layer; it isn't. *(N-6)*
- **L-notes** recorded without F-numbers: e2e sink binds all interfaces (harness env hazard —
  the same pattern that produced the §21 firewall auto-blocks); e2e sync suite needs host git
  identity in the ambient env (dissolves with F-28's fix); `create.normalizeMACForNetplan`
  silently passes malformed MACs (folded into F-6's consolidation case); `BuildWithGuests`
  mutates the shared Builder (single-shot CLI — fine).

### Updated totals

Pass 1 + pass 2: **29 numbered findings** (H=5: F-4, F-5, F-8, F-10, F-22; M=18; L=6) plus
the recorded L-notes. Highest priority order is now: **F-22 (destructive traversal) →
F-10/F-24 (panics) → F-4+F-18 (exit-5 dead path + baseline stamp) → F-11 (e2e dispatch) →
F-28 + F-27 (sync identity/deletions) → F-7/F-8 (secrets) → F-9 (octet adoption)**.

*(Script-audit findings in §10 — appended when that audit completed.)*

## 10. Pass-2 §10: embedded-artifact audit (subagent) + adjudication

A full audit of `spec/artifacts/` (all PowerShell + bash scripts, shared/ helpers, both
cloud-init templates) against §03/§04/§05/§06/§07/§08/§12 and the Go callers' positional
contracts. Headline verdict: **the scripts themselves conform** — all ten PowerShell scripts
match their Go callers arg-for-arg; `apply-firewall.ps1` reproduces §05 section-for-section
(weights, offsets, stateful+timeout, DHCP carve-out, clear-then-add); the guest scripts
faithfully implement §04's masquerade steps, §08's five disk-prep steps, and §12's
metadata/install mechanics *as text*. **The systemic failures sit at the Go-side seams the
artifacts cannot see.** Every finding below was independently re-verified at its code site
before inclusion (two of the subagent's claims were corrected — see the validation notes).

### New findings from the artifact audit

- **F-30 (H)** §04's masquerade step silently never runs (audit findings 1+2+7, consolidated).
  `apply-egress-masquerade.sh` resolves the egress interface by comparing `$1` against
  `/sys/class/net/*/address` — colon-lowercase — while the caller passes Hyper-V's RAW 12-hex
  MAC (`steps.go:111→125`; `network.NormalizeMAC` is used for the netplan but not here) →
  the lookup never matches → `exit 1` on EVERY create. The caller discards the ExitCode
  (`if _, err := c.Guest.GatewayPushScript(...)`), so even the script's loud failure is
  silent. The script additionally uses `set -uo pipefail` WITHOUT `-e`, so iptables append
  failures don't abort, and the final echo masks `netfilter-persistent save`'s status.
  E2E cannot catch it: squid terminates all proxied traffic, so MASQUERADE/FORWARD/
  INPUT-lockdown/MSS-clamp/persist (§04 steps 2-5) are invisible to the network suite's
  curl probes. Fix: pass `network.NormalizeMAC(mac)` + check the exit code + `set -euo
  pipefail` in the script.
- **F-31 (H — CORRECTED; pass-2 worklog initially cleared it)** `orEmpty` corrupts the §12
  install contract for empty values. `orEmpty("")` returns the two-char string `''`
  (apostrophes); `pushScript` double-quotes each arg and the outer `bash -c` parse preserves
  the apostrophes literally → the script receives `origin_url="''"`, `snapshot="''"` as
  NON-empty strings. Consequences in `install-repo-bundle.sh`: `git remote set-url origin "''"`
  (silent origin corruption on every create-from-repo whose host repo has no origin — the
  e2e fixture repo has none, so this fired silently in every PASSing sync run), and
  `cherry-pick -n "''"` → `bad revision` → install fails whenever the snapshot commit is
  empty (unborn HEAD, or F-28's missing identity). Fix: `orEmpty` should return `""` (empty
  args survive shape-1 fine) — or drop `orEmpty` and pass `meta[...]` directly.
- **F-32 (M)** all four §12 sync scripts run as ROOT; §12 mandates the AGENT user ("never
  sudo/root: the workspace is agent-owned") — `pushScript` → `RootBashScriptInvocation`.
  The live e2e gates demonstrably worked (2026-10-02), so the subagent's further claim —
  that root-run `git rev-parse` in an agent-owned workspace fatals with git's
  "dubious ownership" — remains UNRESOLVED (needs one in-guest probe of noble's git 2.43
  behavior as root); if it fires, `vm sync pull` is dead and push gates silently bypass
  (treats not-a-repo as clean). Even without it, the §12 contract violation stands.
- **F-33 (M)** `ensure-network.ps1` receives the PRIVNET subnet as its `$EgressCidr` arg:
  `steps.go:47-49` passes `networkSubnet(c.Octet)` = `10.42.<N>.0/24`; the script uses it
  for BOTH the host vNIC PrefixLength (harmless — both are /24) and
  `New-NetNat -InternalIPInterfaceAddressPrefix` → create-time NAT is bound to a prefix no
  interface carries → gateway egress is DEAD at create until the first `vm run`/`start`
  fires `ReconcileHostNAT` with the correct `192.168.63.0/24` (run.go:53; the reconcile
  script drops and re-creates a wrong-prefix NAT of our own name). Masked in every e2e run
  because nothing exercises egress between `vm new` and the first `vm run`. The
  §04/§01-conformant call is `network.EgressIP`-plane's `192.168.63.0/24`.
- **F-34 (H, security)** root-scope argument injection via `pushScript`: `escapeArgs`
  escapes only `"`, so any arg containing `$(…)`, backticks, or `${…}` is expanded/EXECUTED
  inside the outer `sudo bash -c`. In scope today: `origin_url` (arbitrary host repo remote
  URL) and `branch` (git refnames may legally contain `$`/backticks) in
  `install-repo-bundle.sh`, `inVmPath` in inspect/export. A hostile repo remote/branch name
  on the host becomes root code-execution in the guest. Fix: POSIX-quote each arg the same
  way body strings are quoted (`guest.POSIXSingleQuote`), not double quotes.
- **F-35 (M)** guest re-push loses deletions + the reshape script is dead (audit 9+10):
  `PushHostRepo` stages a fresh clone then `cp -a stage/. <ws>/` — a MERGE into the existing
  workspace, so files deleted on the host survive in the guest on every re-push (§12 step 8
  mirror semantics violated; correct only for the fresh-create case). The §12 reshape variant
  for an existing destination — `checkout-host-state.sh`, embedded and correct — has no Go
  caller. Fix: invoke the reshape script when the workspace already holds a repo.
- **F-36 (M)** thin bundles never happen: `ExportBundle` hardcodes the 11th arg `peer_head=""`
  (hostgit.go:271), so every export is a full bundle and `sync.ShouldThin` is dead code;
  §12:24 "thin bundle when a peer HEAD is supplied" never fires. Pass the destination head
  (available in `syncPush`).
- **F-37 (M)** htpdate unit deviates from its hardware-validated pin: §08 pins
  `-P <gw>:3128`; `sandbox/proxy.go:66` renders `-P http://<gw>:3128` (scheme-prefixed).
  §08 says "exact flags — do not change without re-validation"; the deviation is unvalidated
  (if htpdate rejects the scheme, the clock path dies silently under `Restart=always`).
- **F-38 (M)** `createHyperv.WaitVMRunning` maps to unconditional `StartVM`
  (create_wiring.go:73): the §10 "wait Running" step re-runs `Start-VM` on an idempotent
  rerun of a live clone instead of a state-gated wait (harmless on Hyper-V, contract-divergent).

### L-notes from the audit (verified, no F-number)

- §07's "`http_port` rebound to `<privnetIp>:3128` post-clone by apply-egress-masquerade.sh"
  is specified but implemented nowhere (the script explicitly doesn't touch squid.conf) —
  §07 text is stale or the step is missing; the hypervisor ACLs confine 3128 regardless.
- `apply-firewall.ps1` ACLs only the FIRST NIC found per (VM, switch) — unreachable today
  (one NIC per switch in the create path; `connect-nic-to-switch.ps1` is dead code).
- `teardown-sandbox.ps1`'s grace loop re-queries `Get-VM` without `-ErrorAction` under
  `$ErrorActionPreference='Stop'` — a VM vanishing mid-wait aborts before the second VM +
  switch; bounded by per-step guarded reruns.
- `ExportBundle`'s stdout parser has no `ASB_SYNC_METADATA` marker gate (§12:13) — any future
  stdout noise poisons `meta`.
- Valueless `acl … dstdomain` lines (template placeholder + renderer's "declare even when
  empty") are squid-version-fragile (6.x: warning+false; some builds fatal) — live squid
  accepts them today (config-parse check passes); pin or placeholder-value.
- `pushScript` pins 300 s for every guest script incl. `prepare-workspace-disk` (mkfs/
  resize2fs on a big workspace disk) and `export-repo-bundle` (large history) — §09:76 wants
  per-flow budgets.
- SQL `Password01!` is by-design (§06) but rides `docker run` argv (ps-visible to guest
  processes); the profile.d placeholder file is world-readable — keep the
  real-credentials-never-touch-that-file invariant pinned.
- Sandbox template `permissions: "0o755"` string form is inconsistent with the rest
  (`0644`/`0600`) — cloud-init parse-fragility one regression away; normalise.
- Clean scripts (conform, no findings): finalize-template, ensure-workspace-disk,
  get-default-switch-host-ip, get-nic-mac-address, connect-nic-to-switch (dead),
  reconcile-host-nat, build-template, create-vm, ensure-network (except F-33's caller),
  apply-firewall (except the L-note), inspect-repo, export-repo-bundle,
  install-repo-bundle (script side), free-drive-letter + resolve-local-path (orphaned).

### Updated totals (final)

**38 numbered findings** — H=8 (F-4, F-5, F-8, F-10, F-22, F-30, F-31, F-34), M=24, L=6 —
plus the recorded L-notes. Priority order updated: **F-22 → F-34/F-31/F-30 (the sync/create
seam cluster: injection, orEmpty corruption, silent masquerade) → F-10/F-24 (panics) →
F-33 (NAT-at-create) → F-4+F-18 (exit 5 + baseline) → F-11 → F-28/F-32/F-35/F-36 (sync
identity/root/merge/thin) → F-7/F-8 → F-9**.
