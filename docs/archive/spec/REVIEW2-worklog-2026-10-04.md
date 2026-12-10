# asb Second-Pass Review Worklog (2026-10-04)

> Archived development record. This is not a current plan or setup guide.
> See the [current documentation](../../README.md).

Second pass over `spec/ASB-SPEC-24-review-2026-10-04.md`: (a) validate every existing
finding at its code site, (b) hunt for issues the first pass missed. Documented as verified.
Review is read-only; this file and any final amendments to SPEC-24 are the only outputs.

Method split:
- Subagent 1 (launched): full audit of spec/artifacts/ (1,263 lines of embedded PowerShell +
  bash + both cloud-init templates) against §03/§04/§05/§06/§07/§08/§12 positional contracts —
  the area pass 1 only structurally sampled.
- Main agent: re-verification of F-1…F-17 at each code site + new Go-side issue hunt.

## New-candidate findings from pass 2 (N-numbers; folded into SPEC-24 at the end)

### N-1 (M) — `state.hostServices` is never populated at create (VALIDATED)
- §10 step `network`: "stamp `hostServices` snapshot (resolved from the profile — the
  warm-run reconcile's baseline)". `create/steps.go:51` does `c.HostServices = c.Input.Profile.HostServices`
  (the create-context field), but the STATE record's `HostServices` is initialized empty
  (`create_wiring.go:335`) and nothing copies the context snapshot into the saved state —
  `stateStoreAdapter.Save` only carries `Status` + `SandboxTemplateHash` (create_wiring.go:24-33).
- Consequence: after create, `state.hostServices == []`. §11 step 2.5 compares resolved vs
  persisted: a profile WITH hostServices that was present at create now differs from the
  persisted empty set → first `vm run` hits the pre-check delta → unelevated exit 5 (F-4
  makes that exit 1) or an unnecessary elevated firewall re-apply. The §22 network suite
  declares a hostService and runs elevated, so it passes — masking this.
- Fix: stamp `st.HostServices = toStateServices(in.Profile.HostServices)` in `newState`
  (and on adopt, leave the persisted set untouched per §11 — baseline compare, not reset).

### N-2 (M) — `vm secret add <scope> <name> --service <name>` is not implemented (VALIDATED)
- §14 presets table and the verb's own usage string (verbs_misc.go:305) both name
  `add <scope> <name> --service <name>` (resolves the service from the sandbox profile's
  ports.json to `host.agent-sbx.internal:<port>`). `secretAdd` handles only presets +
  the `--host` form; no `--service` branch exists (grep: only the usage line mentions it).
- Consequence: documented UX dead-end; the port-scoped injection path exists in the renderer
  (tested) but has no CLI way to bind it via a service name.

(Continued below as verification proceeds.)

### N-3 — checked, not a finding
`config.Profile.HostServices` ([]HostService name+port, sorted by `sortServices`) matches the
state snapshot shape and `sameServices` comparison exactly. No shape drift.

### N-4 — checked, conforms
WarmRefresh CA path pushes cert+key combined to the gateway (0440 root:proxy) and cert-only to
the sandbox (0444 + update-ca-certificates) — matches §gateway exactly.

### N-5 (M) — `refresh.gitIdentityHash` is never stamped at create (NEW)
§10 step `bootstrap`: "stamp `refresh.gitIdentityHash`". `stepBootstrap` applies the identity
but stamps nothing; the `stateStoreAdapter` maps only Status + SandboxTemplateHash; nothing in
`create_wiring.go`/`newState` sets `Refresh.GitIdentityHash`. Consequence: the FIRST `vm run`
after create always re-applies git identity (gate treats "" as force-push — §11 says null hash
= force push, so behavior is correct-but-wasteful and the gate never gates until the first
warm run sets it). One-line fix in the bootstrap wiring (or stateStoreAdapter).

### N-6 (L) — `launchAgent` renders the run shape and discards it (NEW)
`run.go:345` `_ = manifest.RenderRun(...)` — the render is dead; `LaunchAgentTTY` re-renders
the identical string. Harmless but misleading; either drop it or hand the rendered command to
the verb layer as the comment claims ("here we surface the rendered command for it" — it
doesn't).

### N-7 (M) — forwarded args poison id resolution on `vm run -- <args>` with no explicit id (NEW)
`splitFlags` (cmd/asb/vm.go:81) folds everything after `--` into `positional`. With
`asb run -- -c` (the banner's own advertised usage!) `resolveExistingID` reads `pos[0]` =
`-c` as the sandbox ID → "-c" passes the charset regex → exit 1 "no state for sandbox '-c'"
instead of §17's cwd-basename default. `verbRun` uses the same `args` for both id resolution
and `forwardedArgs`. Fix: id resolution must exclude post-`--` positionals (e.g. resolve from
`args` up to the first `--`).

### N-8/N-9/N-10 — checked, not findings
`ParseSize` rejects ≤0 and overflow correctly; resize workspace-disk double-grow-check is
redundant but harmless; `SecretCanonicalHash` per-line value hash keyed by logical name
matches §14's canonical form exactly (gh's 3 bindings share one value hash by design).

### N-12 (H) — sandbox id `..` is a path traversal into the state root (NEW, highest priority)
`SandboxIDRE = [A-Za-z0-9._-]+` (cli.go:28) accepts `..`; `ValidateWorkspaceName` explicitly
rejects `.`/`..` (cli.go:63) but `ResolveID` does not. Consequences:
- `asb new --name .. …` → `SandboxDir = <root>/sandboxes/.. = <root>` → state.json written
  into the state root; CA written to `<root>/ca/..`; the sandbox "owns" the whole tree.
- `asb delete .. --forget` → `os.RemoveAll(<root>/sandboxes/..)` + `os.RemoveAll(<root>/ca/..)`
  = **deletes the entire ~/.asb tree** (all sandboxes, secrets, templates, SSH keys).
- Adopt/refuse preflight, `vm status ..`, `vm exec ..` all resolve against the root too.
Fix: reject `.`/`..` in `ResolveID` (mirror the workspace check) + regression test. F-10-style
guard, H severity because `--forget` makes it destructive.

### N-14 (L) — `vm gateway logs` uses the in-process channel, not ssh.exe
§09 assigns log streaming to the ssh.exe subprocess; implementation uses
`RunStreaming` (in-process x/crypto). Functionally better (colorable, structured); record the
deviation in §21 rather than change code.

### N-18 (M) — `vm delete --force` orphan-clone cleanup is not implemented (NEW)
§15 teardown step 1: "--force … cleans orphan clones by suffix-scan when state is missing".
`DeleteSandbox` (app/verbs.go:38) skips teardown AND clone-VHDX deletion entirely when
`st == nil` (state.json absent but VHDXs present — e.g. after a manual state.json deletion).
No suffix-scan exists anywhere. Orphaned clone VHDXs are then invisible to everything except
the deferred `vm disk` group (not built).

### N-21 (L) — host bundle temp files use fixed names in %TEMP% (NEW)
`tempPath("asb-sync-host.bundle")` / `("asb-sync-index")` / `("asb-sync.bundle")` — fixed
names shared by all sandboxes/invocations; two concurrent syncs (or a sync overlapping a
create's provisioning push) collide on the same file. Single-user CLI so L, but
`os.CreateTemp`-style uniqueness is one line.

### N-22 (M) — corrupt state.json panics three verbs (NEW)
`workspaceList` (verbs_lifecycle.go:392) and `verbResize` no-flags path (:349) do
`st, _ := Load()` — `Exists()` passed (resolveExistingID guard) but the file is corrupt with
no readable .bak → `st == nil` → nil deref panic on `st.Workspaces` / `st.Config`. Also
`Load()`'s corrupt-no-bak error is discarded, so the operator sees a Go stack trace instead of
the §15 "no state for sandbox" contract. verbStatus/verbRun/verbSync check the error — only
these two sites don't.

### N-27 (L) — splitFlags short-flag lookahead ambiguity
`-w -x id`: the `-`-prefixed value is not consumed as `-w`'s value; `-w` becomes a bare flag
and `-x` a short flag taking `id`. Not reachable through the documented grammar (values never
start with `-`); note only.

## Validation of pass-1 findings (F-1…F-17)

- **F-1** re-verified: 2 failures observed in 3 full-suite runs (two distinct Windows sharing
  errors), passes standalone ×5 and under `-count=5` (timing-sensitive — coverage builds slow
  the writer loop enough to change interleavings). Root-cause read of store.go:95 rotate +
  lock_windows.go:31 delete-on-release confirmed unchanged.
- **F-4** re-verified line-by-line: run.go:183 constructs `&elevationRequiredError{...}`;
  verbs.go:403 declares `ElevationRequired` (never constructed anywhere — grep confirms);
  verbRun:41 asserts `*app.ElevationRequired` → always false. Exit 5 dead path confirmed.
  N-1 (empty hostServices at create) makes the pre-check delta MORE likely on first run, and
  F-4 downgrades it to exit 1 — the two findings compound.
- **F-5** re-verified by grep across internal/ + cmd/: zero non-test imports of
  `asb/internal/sync`. Confirmed dead.
- **F-7** re-verified: both value loops (create_wiring.go:219, run.go:290) Get(global) first
  with sandbox fallback → per-sandbox value with same logical name is shadowed. Confirmed.
- **F-9** re-verified: only assignment to `adoptingOctet` is create_wiring.go:295 (inside
  newState, post-allocation); the PreFlight return path (create.go:106-118) never sets it.
  Confirmed unreachable branch.
- **F-10** re-verified: `secretAdd` guard is `len(pos) == 0` only; `pos[0]`/`pos[1]` read
  unguarded at verbs_misc.go:330-332 for the generic form. Confirmed panic on 1 positional.
- **F-11** re-verified: main.go:45-51 `suite = "core"` inside the `all` branch, then falls
  through to `runOne(opts, suite)` → runs core twice; no other suite reachable via `all`.
  Confirmed.
- **F-12** re-verified: `Env.Debug` has zero readers (grep); `logs/` written by nothing;
  `.hyperv-available.json` exists nowhere. Confirmed.
- **F-14** re-verified: shellSQ unused (grep: definition only); `seq > 0 || true` at
  secrets_include.go:75; `refreshed || true` at run.go:269; duplicate `if exit != 0` block at
  sync_impl.go:54-57; debug fprintf at steps.go:186,204 unconditional. All confirmed.
- **F-15** re-verified: resolveGitIdentity has no prompt branch (persisted → probe → generic
  fallback). Confirmed.
- **F-16/F-17** spot-rechecked: readiness 60s constant unchanged; testdata/ absent; e2e core
  has no shell/code-stub tests (suites.go read end-to-end). Confirmed.

(F-2, F-3, F-6, F-8, F-13 restated from pass 1 without new evidence — sites unchanged; F-6/F-8
are cross-cutting and the subagent's script audit may add evidence; folded into the final
document either way.)

## Second hunt batch (N-34…N-46)

### N-34 — checked, sound
`pushScript` arg quoting: `escapeArgs` double-quote-escapes args into the bash line; the SSH
join layer single-quotes the whole body element; embedded `'` survives the outer
POSIXSingleQuote; `$`/backticks stay literal. No injection path for current call sites.

### N-36 (L, harness only) — e2e sink binds all interfaces
`startSink` listens on `:0` (all interfaces) because the gateway hops to 192.168.63.1. This
is exactly the pattern that triggered Windows' per-program inbound block prompts (§21 root
cause). Harness-environment hazard, not product — worth a comment in the harness.

### N-37 — checked, guard chain sound
`DeleteCloneVhdx` refuses non-differencing disks and foreign parents; create wiring swallows
its error intentionally (best-effort rerun, §10) and a missing template fails loudly at
`create-vm.ps1`. Correct.

### N-38/N-39/N-40 — checked, conform
`TemplateVhdxFor` loud-missing; `vms` stamped by `newState` before first checkpoint; adopt
sizing follows §21 (explicit flags override, persisted values ride along).

### N-43 (M) — `vm new` silently ignores a positional id (NEW)
`verbNew` resolves the id only from `--name`; a stray positional
(`asb new myid --profile … --agent …`) is silently dropped and the cwd basename is used —
the operator creates a differently-named sandbox than typed. Should be exit 2 (§10: `--name`
is the only id form on new).

### N-45 (M) — host pull loses WIP deletions; guest push replays them (NEW)
Guest `install-repo-bundle.sh` replays WIP with `git cherry-pick -n <snapshot> && git reset -q`
— staged deletions become unstaged deletions: correct mirror (§12 "deletions land UNCOMMITTED").
Host `installHostBundle` (hostgit.go:164) replays with `git restore --source <snap> --worktree
--staged -- .` — restore only materialises paths PRESENT in the source tree; files deleted in
the WIP snapshot but present in the destination survive the pull. The code comment ("deletions
land via the index reset below") references an index reset that does not exist. Fix: mirror the
guest mechanism (temp index + cherry-pick -n + reset) or `git diff HEAD <snap> | git apply`.
Also worth an e2e assert: push a deletion guest→host and diff.

### N-46 — checked, no finding
`cherry-pick -n` creates no commit; the sentinel snapshot identity covers authorship.

## Open items in this pass

- Subagent script audit (spec/artifacts) — pending; will fold results in as F-18+ or
  confirmations.
- Remaining hunt areas after that fold: none planned (CLI, app, sync, state, e2e, harness all
  swept in this pass).

## Third hunt batch (N-47…N-50)

### N-47 (M, verified end-to-end) — host bundle snapshot needs host git identity; failure chain is confusing
`hostSnapshotCommit` (hostgit.go:125) sets only `GIT_INDEX_FILE` in the child env — no
`GIT_AUTHOR_*`/`GIT_COMMITTER_*` (grep count: 0). `git commit-tree` on a host without a
usable identity fails; `do()` swallows the error → `snapshot=""`. The guest installer then
runs `git cherry-pick -n ""` (script compares `snapshot != head`, empty ≠ head) which fails,
so the failure surfaces loudly — but as "install-repo-bundle exit N" long after the real
cause, and it blocks BOTH `vm sync push` and `vm new` from a cwd repo (create →
ProvisionWorkspaceRepo → PushHostRepo). §10 preflight 5 resolves identity only for the
GUEST's git config; the host-side snapshot commit never uses it. Fix: pass the resolved
identity as GIT_AUTHOR/COMITTER env in `hostSnapshotCommit` (matching the guest script's
sentinel approach) + warn loudly when snapshot commit fails.
Note: the guest script deliberately avoids `git fetch` and the host path deliberately never
needs the network — identity is the one host-env dependency left in the transport.

### N-48 — checked, not a bug (waste only)
A clean host still produces a snapshot commit (same tree, new SHA), so the installer
cherry-picks an empty delta — harmless no-op.

### N-49 — folded into N-47
Create-from-cwd-repo inherits the N-47 failure: first-run UX on a machine without host git
identity fails at the `workspace` step with the misleading install error.

### N-50 (L, portability) — e2e sync suite depends on host git identity
`mkRepo` sets identity env for its own commits, but the harness-spawned `asb` process
(`PushHostRepo`) uses the ambient identity. The dev box has one; a CI box without global git
config would fail the suite at the first push. Set `GIT_AUTHOR/COMITTER_*` in the harness
env (or fix N-47 with sentinel env and this dissolves).

### Misc notes (no finding)
- DPAPI store dirs use 0700/0600 unix modes; Windows ACLs ignore them — user-only protection
  comes from %USERPROFILE% inheritance, which is what §host-layout intends ("user-only ACL").
  OK as-is; worth a comment.
- e2e `hostGit` helper swallows all errors (`_ = cmd.Run()`) — a failing stash/fetch in the
  suite would produce confusing downstream diffs; assert-able improvement only.

## Fourth batch (N-51, N-52 — no new findings)

### N-51 — checked, conforms
`RenderAllowlist` group dedup matches §07 exactly: wildcard-vs-wildcard suffix domination,
exact-vs-wildcard coverage that spares the apex (Squid's `.host` ≠ apex), apex exclusion
suppressed when the apex is listed exactly, empty-ACL declaration, default group first then
ascending ports, unquoted dstdomain, trailing deny-all. The `.host`-matches-subdomains-only
assumption matches Squid ≥5 semantics and §07.

### N-52 (L) — folded into F-6
`create.normalizeMACForNetplan` returns its input unchanged on a malformed MAC (no validation,
vs `network.NormalizeMAC`'s loud error); a bad MAC would surface as a confusing "netplan apply
did not settle" instead of the normalization error. Reachability is low (Hyper-V MACs are
always 12 hex) — extra evidence for F-6's "consolidate on the tested package" recommendation.

### Panic sweep — clean
Only `internal/e2e` panics deliberately (setup-failure). The two nil-deref sites from N-22 are
the only crash paths found.

## Main-agent hunt CLOSED

Tally of new findings this pass (details above): N-1, N-2, N-5, N-6, N-7, **N-12 (H,
destructive)**, N-18, N-21, N-22, N-43, N-45, N-47 — plus L-notes N-36, N-50, N-52 and the
`BuildWithGuests` shared-Builder-mutation note (single-shot CLI; fold under §4/F-2).

Suite re-run during the pass: fully green (F-1 did not fire) — consistent with the flake
classification; the failure is interleaving-dependent, not deterministic.

Pending: subagent artifact-script audit → fold into the final amended SPEC-24.

## Amendment skeleton written (main-agent portion of SPEC-24 done)

§9 "Pass-2 addenda" appended to SPEC-24: validation outcome (all pass-1 findings confirmed,
F-1 frequency updated), F-18…F-29 (the N-findings renumbered), updated totals
(29 findings: H=5, M=18, L=6), revised priority order with F-22 first. §10 reserved for the
subagent script-audit results.

### Final micro-validations (N-53/N-54 — no findings)
- `RenderRun` empty-args strip (" {args}" then "{args}") is fine for the documented shapes.
- `config` rejects duplicate hostService name AND port (config.go:96,99, both tested).
- `BuildWithGuests` mutates/restores the shared `Builder.SSHKey` — not concurrency-safe, but
  the CLI is single-shot and §03 serializes builds; note only.

## Subagent audit received (verdict + findings 18-21); findings 1-17 re-requested

Independent verification of the four caller-side seams the verdict named, done at the sites:

### F-30 (M) — apply-egress-masquerade.sh silently never runs (VALIDATED, headline)
Three stacked defects at `internal/create/steps.go:100-127`:
1. The script requires the MAC in colon-lowercase form (its `$1` doc: `00:15:5d:01:23:45`; it
   lowercases input but never inserts colons) and resolves the egress interface by comparing
   against `/sys/class/net/*/address` — colon-form. The caller passes Hyper-V's RAW 12-hex
   form (`00155D012345` from `GetNicMacAddress`) → the match NEVER succeeds → script exits 1
   ("could not find an interface").
2. `stepGatewayNetwork` calls `GatewayPushScript` with `if _, err :=` — the ExitCode field is
   discarded, so the failure is SILENT (only transport errors surface).
3. E2E cannot catch it: squid TERMINATES all proxied traffic (no IP forwarding on the
   allowlist paths), so a missing MASQUERADE — and the skipped §04 INPUT-lockdown /
   FORWARD-drop / MSS-clamp / netfilter-persistent-save defense-in-depth — is invisible to
   the network suite's curl probes.
Net effect: §04's masquerade steps 2-5 silently never apply on any create. Fix on our side:
pass `network.NormalizeMAC(mac)` and check the exit code. Severity M (defense-in-depth loss +
spec conformance; default proxy flows unaffected).

### F-31 — `orEmpty` '' literal: verified NOT a bug (note) — **SUPERSEDED, see the adjudication below: the subagent's finding 3 proved this wrong; F-31 re-graded H**
Shape-1's body is parsed by the outer `bash -c`, so the quoted empty collapses to an empty
positional — `$4` arrives empty and the script's `[ -n "$origin_url" ]` behaves as intended.
Confusing but functionally correct. (Subagent's exact wording pending.)

### F-32 (M) — sync scripts run as ROOT; §12 says agent-only (VALIDATED)
`pushScript` = `RootBashScriptInvocation` → `inspect-repo.sh`, `export-repo-bundle.sh`,
`install-repo-bundle.sh` all execute as root. §12: "all four sync scripts run as the AGENT
user … never sudo/root: the workspace is agent-owned". Functional damage is contained (the
post-install `chown -R agent:agent` + sentinel commit identity paper over it), but it is a
direct contract violation. Related defense gap: `escapeArgs` escapes only `"` — `$`/backticks
in an interpolated arg expand guest-side inside the outer `bash -c` (M; callers today pass
operator-controlled paths/SHAs/URLs).

### Subagent tail findings (18-21), as received
- 18 (security note): `Password01!` SQL constant is by-design (§06) but rides `docker run`
  argv (ps-visible); the profile.d placeholder file is world-readable — keep the
  real-credentials-never-touch-that-file invariant pinned.
- 19 (L): sandbox-template `permissions: "0o755"` string form inconsistent with the rest
  (`0644` etc.) — cloud-init parse-fragility one regression away.
- 20 (M): `createHyperv.WaitVMRunning` maps to unconditional `StartVM` — the "wait Running"
  step re-runs Start-VM on idempotent rerun; harmless but contract-divergent (should be a
  state-gated wait like run.go's startVM).
- 21 (L): duplicate `if exit != 0` in sync_impl.go (already in F-14's list).
- Verdict: PowerShell scripts conform arg-for-arg; apply-firewall reproduces §05
  section-for-section; the systemic failures are at the Go-side seams (F-30/F-31/F-32).

## Subagent findings 1-17 received (recovered from its transcript) — adjudicated

Every finding re-verified at its site before folding into SPEC-24 §10. Corrections and
confirmations:

- **Findings 1+2 (H)** = my F-30 (MAC format + discarded exit) — independently confirmed
  BEFORE the resend; subagent's line-level detail matches. Finding 7 (script's missing `-e`
  + masked save exit) folded into F-30.
- **Finding 3 (H, orEmpty)** — **overturns my F-31 "not a bug"**: my trace was wrong. The
  outer `bash -c` parse sees `"''"` (double-quoted two apostrophes) and yields the literal
  two-char string — NOT an empty positional. So `origin_url="''"` is truthy →
  `git remote set-url origin "''"` (silent corruption), and `snapshot="''" != head` →
  `cherry-pick -n "''"` → bad revision → install fails whenever the snapshot is empty.
  Consistent with the live e2e runs (the fixture repo has no origin; nothing asserted the
  guest's origin value). F-31 re-graded H.
- **Finding 4 (H→M, root shape)** — contract violation confirmed (F-32). The further
  dubious-ownership claim (root git fatal in agent-owned repos → pull dead + push gates
  bypassed) is in tension with the 2026-10-02 live sync-suite PASS (gates demonstrably
  fired); left M with an explicit "needs one in-guest probe" note rather than H.
- **Finding 5 (M→F-33, NetNat wrong prefix)** — CONFIRMED by reading ensure-network.ps1:
  `$EgressCidr` drives both the vNIC PrefixLength (masked — both /24) and `New-NetNat`'s
  prefix (10.42.N.0/24 — wrong plane). Nothing exercises egress between `vm new` and the
  first `vm run`, which is why every e2e run passed. run-path ReconcileHostNAT repairs it.
- **Finding 6 (H, root arg injection)** — confirmed; F-34. escapeArgs escapes only `"`
  so `$()`/backticks execute at root scope; origin URLs and git refnames are the in-scope
  attacker-controlled inputs.
- **Findings 9+10 (M)** — confirmed; F-35 (cp-merge loses deletions on re-push; the §12
  reshape script `checkout-host-state.sh` is embedded and correct but has no caller).
- **Finding 11 (M)** — confirmed; F-36 (`ExportBundle` hardcodes `peer_head=""`;
  `sync.ShouldThin` dead).
- **Finding 12 (M)** — confirmed; F-37 (htpdate `-P http://<gw>:3128` vs the §08 pinned
  `-P <gw>:3128`).
- **Finding 20 (M)** — confirmed; F-38 (`WaitVMRunning` → unconditional `StartVM`).
- **Findings 8, 13, 14, 15, 16, 17, 18, 19, 21** — confirmed as L-notes (no F-number):
  §07 http_port rebind stale; first-NIC-per-switch ACL gap (unreachable today); teardown
  bare Get-VM in the grace loop; ExportBundle parser without the marker gate; empty-ACL
  squid version fragility (live squid accepts); pushScript flat 300 s; SQL constant on argv
  + world-readable placeholder file; `permissions: "0o755"` string form; duplicate
  `if exit != 0` (already F-14).
- **Finding 21** merged into F-14's existing entry.

## Pass 2 CLOSED — final state

- SPEC-24 amended: §9 (pass-2 addenda, F-18…F-29) + §10 (artifact audit, F-30…F-38 + L-notes)
  + corrected totals: **38 findings (H=8, M=24, L=6)**; priority order led by F-22, then the
  sync/create seam cluster (F-34/F-31/F-30), panics (F-10/F-24), NAT-at-create (F-33).
- This worklog: complete evidence trail incl. the three judgment reversals worth recording —
  (a) F-31 initially cleared, overturned by the decisive quoting trace (subagent right);
  (b) F-30's "H" instinct tempered to M after mapping which flows squid terminates;
  (c) finding 4's dubious-ownership held at M, not H, because the live 2026-10-02 gate
  results contradict the fatal claim — one in-guest probe settles it.






