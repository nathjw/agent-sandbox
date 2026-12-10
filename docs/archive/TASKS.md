# asb build task list

> Archived development record. This is not a current plan or setup guide.
> See the [current documentation](../README.md).

Build order follows spec/README (17 shell + 01 constants → 02 → 09 → 03 → 04/05 → 06/07/08 → 10 → 11 → 12 → 13/14 → 15/16). Each item: code + tests land together; commit as you go.

## 2026-10-25 — opencode: per-workspace isolation (concurrent workspaces)

Symptom: opening opencode in a second workspace killed the first workspace's
session. Two independent shared surfaces under the agent user's `$HOME`:

- The seeded run shape linked `~/.config/opencode`, `~/.local/share/opencode`,
  `~/.local/state/opencode`, `~/.cache/opencode` into the *current* workspace's
  `agent-home/.../opencode-state`, so each launch re-pointed those links out
  from under every running session (visible in the log as
  `inotify_add_watch on '/home/agent/.config/opencode' failed: Not a directory`,
  plus the surviving TUI resolving another workspace's DB).
- opencode v2 hardcodes ONE managed background-service port (49374) per user.
  The second workspace's `serve --service` died with `Managed service port
  49374 ... already in use`, leaving that workspace's TUI without a server
  (live evidence: one service listening, the other pid dead).

- [x] Run shape now exports the four XDG bases (`XDG_CONFIG_HOME`,
      `XDG_DATA_HOME`, `XDG_STATE_HOME`, `XDG_CACHE_HOME`) per opencode
      process, pointed at `agent-home/opencode/opencode-state/{config,data,
      state,cache}` (opencode appends `/opencode`). No `$HOME` path is read or
      written, so workspaces cannot see each other.
- [x] Per-workspace managed-service port: derived from the state path
      (`cksum` → 20000-29999, below the ephemeral range), shifted past a
      foreign listener (`ss -ltnH`), and never moved while this workspace's own
      service is alive; persisted with `opencode service set port` only when it
      changes.
- [x] Graceful `opencode service stop` on exit (kept from the earlier fix: a
      SIGKILL leaves the SQLite WAL un-checkpointed and a hard VM teardown
      loses the session).
- [x] One-time migration of the pre-XDG layout (files directly under
      `<kind>/`) into `<kind>/opencode/`, idempotent and non-clobbering, so
      existing sessions survive the upgrade.
- [x] Cache now persists under `/data` too (opencode's downloaded-version
      cache no longer re-fetches after `delete` + `new`).
- [x] Tests: seed-shape invariants (no `$HOME`, no symlinks, helper ordering,
      exec-before-stop, exit-code propagation), bash behavioral cases for the
      migration helper (migrate/repeat/conflict/fresh) and the port helper
      (free/busy/ours with a real bound listener). Verified the REAL rendered
      shape end to end in a sandbox: two workspaces concurrently, distinct
      ports, distinct config/DB paths, `--version` still works, no lingering
      services.
- [x] Config repo (`agent-sandbox-config`): `agents/opencode` and
      `agents/octopusopencode` carry the identical shape.
- [ ] Restart any opencode session started before this change: the first
      launch migrates its state and the old `$HOME` links become inert.

## 2026-10-25 — Direct (non-proxy) egress: `directAllow`

The proxy is HTTP/HTTPS only, so SSH (and every other non-HTTP endpoint) was
unreachable from a sandbox by construction. The gateway data path already
forwards + MASQUERADEs anything the sandbox private NIC admits, so the ACL was
the only missing piece.

- [x] Profile `directAllow: [{ip, ports:[…]}]` (`internal/config`): IPv4
      unicast literals only, TCP 1–65535, refuses 53/3128 and anything inside
      `10.42.0.0/16` / `192.168.64.0/24` (gateway control plane + peer egress
      addresses); duplicate IPs merge; deterministic sort (numeric IP, port).
- [x] Hyper-V §1 (`apply-firewall.ps1`): 9th positional `DirectTcpCsv`, one
      Stateful Allow Outbound TCP per pair @102.. above the deny-all @1; tokens
      validated BEFORE the NIC is cleared (a malformed token leaves the live
      ACL untouched).
- [x] libvirt peer: `asb-priv-sandbox-direct` S1 variant with the zipped-list
      rule (`$DIRECT_IP[@1]` + `$DIRECT_PORT[@1]`, same iterator = pair i with
      i) + its ESTABLISHED reply leg; repeated filterref parameters. Base
      filter unchanged.
- [x] `virt.EgressSpec.DirectRules` + `state.directRules` (null→empty); create
      renders the set, warm run compares profile vs persisted and re-applies
      the whole composition on either delta (elevated).
- [x] Surfaces: `asb show` security section + `--json`, `asb list --json`.
- [x] Nested + `directAllow` refused at create (an inner sandbox's only path is
      its gateway's proxy chain; the outer NIC admits nothing else).
- [x] Credentials deliberately out of scope (per-sandbox human step).
- [x] Tests: config matrix; Hyper-V 9-arg argv (incl. empty CSVs); libvirt
      goldens + plan + define/probe counts; create firewall step; app
      comparators; show/list render; nested refusal. e2e `network` suite gains
      a direct-egress section (declared pair reachable, undeclared port on the
      same IP dropped, proxy still 403s the host, removal closes the ACL),
      SKIPped when the host has no off-subnet address.
- [ ] Not covered by e2e here: the second host IP leg (declared port on an
      undeclared IP) needs a two-address host.

## 2026-10-23 — `asb show` (the full per-sandbox record in one view)

Sandbox details were spread across `status` (live readiness), `list --json`
(inventory), `resize` with no flags (sizing), `workspace list`, `secret list`,
and the raw `state.json` — with several fields (created/updated timestamps, CA
fingerprint, nested flag, workspace-disk path, harness stamps) reachable only
from the file.

- [x] `asb show [<id>] [--json]` (`cmd/asb/verbs_show.go`): identity (status,
      created/updated, profile, default agent, nested), the private network
      derived from the persisted CIDR octet (subnet, switch, egress IP), both
      VMs (name, mgmt IP, live state), sizing + the workspace disk, the CA
      fingerprint, the effective secret names with their scope labels, and every
      workspace / host service / harness.
- [x] Gate-free (same allowlist as `list`): no VM-runtime probe, so it renders
      on a host with no hypervisor — the VM rows degrade to Unknown. ONE
      `SnapshotVMs` spawn covers both states + both IPs (the `list`/`status`
      snapshot discipline); the record's IP is the fallback when a live resolve
      misses.
- [x] `--json` and the text view read the SAME `showView` struct, so they cannot
      drift. `sizeText` renders in the `ParseSize` grammar so sizing round-trips
      into `asb resize` (uneven byte counts fall back to raw bytes).
- [x] Secret names only — never values; the merge is the same
      global-overlaid-by-sandbox view `secret list` shows.
- [x] **Sectioned layout on a color tty** (lipgloss v2): a title strip with the
      record status, then IDENTITY / NETWORK (with a ROLE|VM|ADDRESS|STATE
      table) / STORAGE / SECURITY / WORKSPACES / GATEWAY SERVICES blocks.
      Power states are color-coded — Running green, Unknown amber (the runtime
      could not answer), Stopped/Saved/Paused dim (a quiesced sandbox is normal),
      anything else red. Pipes and `NO_COLOR` keep the flat key/value layout
      byte-stable.
- [x] **Spinner while the VM snapshot loads**: `Console.TaskQuiet` runs the
      same bubbletea mini-TUI (MiniDot spinner + rolling status lines) without
      the plain-mode status chatter, so `asb show | less` and
      `asb show --json | jq` stay pure payload while a tty gets the animation.
      `--debug` still echoes the full step history (its contract).
- [x] Tests: view assembly from a full record, the no-VMs (ProvisioningFailed)
      degrade path, effective-secret labels (global + sandbox + global-only),
      `sizeText` round-trip cases, JSON shape, both renderers (styled sections
      + byte-stable plain), `stateStyle` mapping, unknown-id exit 1, gate-free +
      arg-count assertions, and the TaskQuiet plain/debug contracts.
- [x] Docs: README command table, spec §17 tree + gating note.

## 2026-10-23 — diag collector skipped its boot capture (start-condition latched on an unmounted /data)

Live health check of a freshly recreated sandbox (template rebuilt from the fixed
tree) found the collector **never captured that boot**:
`asb-diag-capture.service was skipped because of an unmet condition check
(ConditionPathIsMountPoint=/data)` at the 45 s boot tick, with `/data` only mounted
at 02:51 (the create pipeline attaches/formats/mounts the workspace disk minutes
after boot; the disk was visible at 02:48 but unmounted until then). The next
15-minute tick then carried on normally — the boot evidence was simply lost.

- [x] **Fix**: the service no longer carries `ConditionPathIsMountPoint=/data` (a
      start condition latches ONCE and never re-evaluates as satisfied); the
      script owns the wait/skip decision (bounded `mountpoint` wait, exit 0 when
      `/data` is absent).
- [x] **Second pass** after the template rebuild: the boot tick now RUNS (no
      longer latched skipped) but still produced no capture — `/data` mounted at
      **03:22:50**, one second after the 120 s wait expired at 03:22:49. The
      create pipeline needs ~188 s to attach+format+mount the workspace disk on a
      fresh clone. Wait raised to **300 s**, `TimeoutStartSec` to **360 s**; the
      test pins both (`seq 1 300`, `TimeoutStartSec=360`) against regression.
      (A host restart is unaffected: fstab mounts the already-attached disk early,
      which is why the wedge run captured correctly.)
- [x] **Regression test**: `TestSandboxTemplateBakesDiagCapture` now fails if the
      rendered service regains the condition, and asserts the script's own
      `mountpoint -q /data` wait.
- [x] Live-verified in the recreated sandbox: unit runs with no condition
      (`Result=success`, `ExecMainStatus=0`) and the capture's `boot_id` matches
      the current boot.
- [x] Pinned template hashes re-derived (both providers); tplcheck OK; gate green.
- [x] Health check also confirmed the other fixes live: kernel 6.8.0-147 with
      matching cloud-tools + KVP `NRestarts=0`/`Result=success`; `20auto-upgrades`
      both `"0"` (no pending kernel upgrades); rustup 1.29.0 / rustc 1.99.1 /
      go1.27.1 from the immutable archive pin; secret scopes (global vs local,
      local wins per sandbox) verified with the real binary.

## 2026-10-23 — template build broken by a mutable Rust download URL (pinned hash drift)

Host `asb build` failed inside the sandbox template's cloud-init: `sh: 1:
/tmp/rustup-init: FAILED`, `sha256sum: WARNING: 1 computed checksum did NOT
match`, then `cloud-init finished with errors (exit 1)` /
`Runparts: 1 failures (runcmd)`. Not related to the diagnostics work.

- [x] **Root cause**: the Rust block pinned a fixed SHA-256 against
      `https://static.rust-lang.org/rustup/dist/<triple>/rustup-init` — that
      path always serves the LATEST rustup-init, so an upstream release
      silently invalidated the pin and failed the whole runcmd. The Go pin is
      safe (versioned tarball URL `go1.27.1.linux-<arch>.tar.gz`).
- [x] **Fix**: pin an IMMUTABLE release archive —
      `https://static.rust-lang.org/rustup/archive/1.29.0/<triple>/rustup-init`,
      hashes verified against the real downloaded bytes (amd64
      `4acc9acc…aa10`, arm64 `9732d6c5…5792`; installer reports 1.29.0).
      Comment records the trap and the version-bump recipe.
- [x] **Guard test** `TestPinnedDownloadsUseImmutableURLs`: fails if the
      template ever goes back to `rustup/dist/`, loses the archive version, or
      drops any of the four pinned hashes (go amd64/arm64 + rustup
      amd64/arm64).
- [x] Pinned template content hashes re-derived (both providers, sandbox).
      `cmd/tplcheck` renders + parses both providers OK; full gate green.

## 2026-10-23 — secret scopes: preset bare form is sandbox-local, global is explicit

User-driven limitation: `asb secret add gh` only wrote the GLOBAL scope, so a
machine could not hold an organisation PAT and a personal PAT (fine-grained PATs
cannot span both).

- [x] Scope model made explicit and breaking (no backward compat, as requested):
      bare `asb secret add gh|claude` = the CURRENT sandbox (cwd basename; requires
      an existing state record — a typo'd cwd must not create an orphan scope);
      `add global gh` = the global scope (every sandbox); `add <id> gh` = that
      sandbox. Local wins per `(logicalName, targetHostPattern, headerName)` triple;
      a sandbox with no local secret falls back to the global value (the store's
      merge + sandbox-first value lookup already had this precedence — only the
      `add` scope selection was wrong).
- [x] `secret list` now defaults to the EFFECTIVE view for the current sandbox
      (global overlaid by local, each binding labelled `(global)`/`(sandbox)`);
      `list global` = global only; `list <id>` = that sandbox's effective view.
      `--json` carries `effective` + per-binding `source`.
- [x] `secret remove` accepts the bare preset form (`remove gh` → current sandbox,
      mapping the token to `github-token`), `remove global gh`, `<scope> <name>`.
- [x] Custom secrets literally named `gh`/`claude` stay reachable: `--host`/`--service`
      selects the generic form; a preset token only resolves without them.
- [x] Tests: scope resolution (bare/global/explicit, no-state refusal), local-vs-global
      effective view, remove-by-preset, generic-name collision; the DPAPI-only
      value-precedence test now runs on Linux too (age) with the org-PAT/personal-PAT
      scenario. e2e secrets suite updated to explicit scopes + source labels.
- [x] Specs §14 (scope/precedence/presets/UX), §17 CLI line; README quick start + table.

## 2026-10-22 — host-restart wedge (kernel upgrade outran the KVP daemon) + baked guest diagnostics

- [x] **Root cause (reproduced live)**: the guest's apt periodic unattended upgrades
      installed a newer kernel image (142 → 147) without cloud-tools for it. The
      `/usr/sbin/hv_kvp_daemon` dispatcher resolves the daemon by RUNNING kernel
      (`/usr/lib/linux-tools/$(uname -r)/`), so the next cold boot (a host restart;
      created VMs are `AutomaticStartAction Nothing`) ran the dispatcher's
      `WARNING ... not found` + exit 2 every 5 s. The `Restart=always` drop-in
      restart-loops it forever → KVP never registers → Hyper-V reports
      `Key-Value Pair Exchange: No Contact` + no guest IP → `asb run` cannot dial.
      Host-side repairs (natfix/netreset/--heavy, stop/start) cannot help; the old
      boot was healthy, so it only surfaced after the reboot; delete→new recovered
      (a fresh clone boots the template kernel until it upgrades too).
- [x] **Fix**: `linux-cloud-tools-virtual` added beside `-common` in both Hyper-V
      packages fragments (the metapackage tracks any kernel installed later; the
      runcmd install matched to `uname -r` stays — the metapackage alone can point
      at a kernel newer than the RUNNING one); periodic guest upgrades disabled
      (`20auto-upgrades` both `"0"`) in the sandbox template AND the shared gateway
      template (libvirt included). Hash pins re-derived consciously.
- [x] **Guest diagnostics baked into the sandbox template** (user request):
      `asb-diag-capture.sh` + `asb-diag-capture.{service,timer}` + `/etc/asb/diag.conf`,
      armed at build; boot (45 s) + 15 min captures into
      `/data/logs/diag/<utc-stamp>/report.txt` on the persistent workspace disk
      (survives delete/recreate). KVP/dispatcher verdict, next-boot kernel check,
      apt/upgrade provenance, DHCP/netplan/DNS, failed units, bounded journal tails;
      no secret material; rotation (`KEEP=144`), nearly-full-/data skip, atomic publish.
      Per-sandbox switch: `asb new --diag-capture=false`. Live-verified in-guest:
      enabled capture, disabled no-op, retention pruning, and the wedged boot's own
      capture recorded `Result=exit-code`, `ExecMainStatus=2`, `NRestarts=8`,
      `daemon path MISSING`, `wrapper_exit=2` — read from the next recreated sandbox.
- [x] Tests: `TestSandboxTemplateBakesDiagCapture`, `TestGatewayTemplateDisablesSelfUpgrades`,
      `TestHyperVKVPCloudToolsMetapackage`, `TestDiagCaptureScriptContract`,
      `TestRenderedDiagScriptRoundTrips`; pipeline order pins the per-sandbox switch.
- [x] Specs: §21 entry; §06 template contract. README + `docs/agent-testing.md`
      retrieval/failure-signature entries.


## 2026-10-15 — Multi-agent workspaces (`asb run --agent`)

- [x] `asb run --agent X` opens any workspace in any seeded agent (claude/codex/opencode);
      first use provisions (config seed → per-agent home `agent-home/<agent>/`, install+health)
      behind per-(workspace, agent) stamps; `asb workspace set-agent` swaps the default
      dial-free; bare `asb run` keeps the default. State schema v2 — per-agent stamps in
      `Workspace.Agents`, flat stamps + the legacy agent-home relocation deleted; pre-v2
      state fails fast (recreate, don't convert). Commits: b324a05 (state substrate),
      a3d94b1 + dc66122 (provisioning/plumbing), f29ee05 + 7271bdc (CLI; the empty-seed
      hash fix — config-less agents still seed once). New agent seeds (gemini/copilot/…)
      deliberately skipped: their runtime egress hosts are not in the default networkAllow.
- [x] Full-feature review (3a1f800, 1a589a7): both `__complete` request forms ride the
      completion fast-path (`__completeNoDesc` used to hit the full gated pre-run), and
      refreshAgentConfigs' converged/stale skip paths are pinned (no dial on an all-skip
      refresh). E2E (core + lifecycle) runs separately.

## 2026-10-06 — Centralized configuration repo (spec 26)

- [x] internal/configrepo: state (config-repo.json), ExpandURL (owner/repo shorthand),
      HeadSHA (ls-remote main), Sync (no-op check / fetch / mirror add+replace-never-delete /
      commit record), ErrUnreachable auto-vs-explicit failure split — unit tests with REAL
      local git repos (mirror, no-delete, no-op, change pull, missing folders, force repair)
- [x] `asb config set|show|pull|remove` (gate-free subtree, config verbs skip the auto
      check) + implicit per-command auto-sync hook in root PersistentPreRunE (before §23
      first-run seeding) — cmd tests: full verb flow vs local bare remote, unconfigured
      paths, gate-free
- [x] e2e `config` suite (local bare repo; chained in -suite=all) — PASS live
- [x] Live smoke: set/show/pull/remove, auto-pull on unrelated command (list), no-op
      second run, unreachable → warn+continue (auto) / hard fail (pull), access
      validation failure on set
- [x] Specs: §26 new; §17 tree + gating note; §21 changelog

## 2026-10-06 — CLI rebuilt on cobra + fang (spec 25)

- cmd/asb rewritten on github.com/spf13/cobra v1.10.2 + github.com/charmbracelet/fang
  v1.0.0: flat verb tree (`asb new`, not `asb vm new`), pflag everywhere, styled
  help/errors, `completion` + hidden `man`, `--version`. Hidden `asb vm` shim keeps the
  old surface working (deprecation hint, exit 2). Exit codes unchanged (§01). See
  spec/ASB-SPEC-25-cobra-cli.md for the full worklog; §21 has the changelog entry.

## SPEC-24 review findings (2026-10-04/05, 38 findings — investigate → fix + test, or update spec if the impl is right)

Priority order from the review: F-22 → F-34/F-31/F-30 (sync/create seam) → F-10/F-24 (panics) → F-33 (NAT at create) → F-4+F-18 (exit 5 + baseline) → F-11 → F-28/F-32/F-35/F-36 (sync) → F-7/F-8 → F-9, then the M/L tail.

SWEEP COMPLETE (2026-10-05): all 38 findings closed. 34 fixed in code with regression tests; 2 invalid-but-adjacent-defect-fixed (F-27 staged-vs-unstaged; F-16 spec-amended); 2 spec amendments (F-16/F-5 §22 re-point). Unit + integration tiers green (uncached); concurrent state test green -count=10. NOT covered here (needs live Hyper-V): the -suite=all e2e sweep, the elevated manprobe decision, the membership-only elevation rewrite.
Each item: (1) investigate validity, (2) fix + regression test, or (3) if the implementation is actually correct, amend the spec instead.

- [x] F-1 (M) state.Store Save/Load race on Windows — FIXED (6360342): lock file never deleted on release (waiter ACCESS_DENIED gone); rotate via copy→bak (primary never absent; failed final rename harmless). TestRotateKeepsPrimaryIntact + concurrent test green -count=8. (Tier reconciliation: test stays in the unit suite — it IS the §22 2a "real file lock" test, runs anywhere.)
- [x] F-2 (M) internal/app 1.9% coverage — PARTIAL RESOLVED (94e3aa9 + earlier): 1.9%→16.7%; all four named seams now unit-tested (hostgit probing, gate composition, GuestAdapter status parsing + hardening, helpers). The heavy verb-flow paths remain e2e-covered (dep seams documented in gate_types.go).
- [x] F-3 (M) §22 Tier-2 gaps — RESOLVED (6d1b01f + F-12): PowerShell-runner integration × real embedded script (Hyper-V-gated) + real-pwsh argv round-trip; .hyperv-available.json marker implemented (F-12). DPAPI smoke already present (tier-2a Windows, skips without DPAPI); MPR/elevation smoke remains e2e-only by design (§22 2b notes the host SMB client deviation, §21).
- [x] F-4 (H) exit 5 hostServices pre-check dead path — FIXED (0fc366a): run.go returns the exported *ElevationRequired; unexported twin deleted; test TestHostServicesPreCheckReturnsExportedType.
- [x] F-5 (H) internal/sync dead code — RESOLVED (3c068ed): package DELETED; the live single implementation is app/gate_types.go (parser + SyncGates + dstAheadOf + mergeBaseAncestor, all unit-tested); §22 row re-pointed.
- [x] F-6 (M) tested network renderers had no production callers — FIXED (735975f): create/netplan.go delegates to network.PrivnetNetplan/EgressNetplan (byte-exact delegate test); normalizeMACForNetplan gone (loud NormalizeMAC at the step). Allowlist parsing verified already-consolidated (gateway→config.ParseAllowEntry).
- [x] F-7 (M) per-sandbox secret values shadowed by global — FIXED (91b49d2): both value loops sandbox-first w/ global fallback; TestMergedSecretsSandboxValueOverridesGlobal (+ render round-trip).
- [x] F-8 (H) secret staging bytes world-readable in guest /tmp — FIXED (91b49d2): PushFile Chmods the fresh staging handle 0600 BEFORE any byte lands; integration test asserts Setattr(0600) precedes first data write (wire-level, portable).
- [x] F-9 (M) adoption doesn't reuse adopted octet — FIXED (5f441ff): PreFlight stamps o.adoptingOctet from the adopted state BEFORE allocateOctet; TestAdoptionStampsOctetBeforeAllocation pins the reuse. (E2E octet-equality assert folded into the F-16 e2e-gaps item.)
- [x] F-10 (H) `vm secret add <scope>` panics on 1 positional — FIXED (0fc366a): guard rejects non-preset 1-positional calls with exit 2; TestSecretAddSinglePositionalUsageExit.
- [x] F-11 (M) e2e -suite=all runs core twice, other suites unreachable — FIXED (b73bfb8): runAll chains core→network→sync→mount→secrets→lifecycle over ONE retained fixture/state root; -suite=full alias added. (Live -suite=all sweep still pending — needs the elevated-manprobe decision; see open items 1/3.)
- [x] F-12 (M) debug surface + per-invocation file log + Hyper-V marker — IMPLEMENTED (0caa009): logs/<stamp>-<verb>.log per invocation; --debug adds PowerShell invocations (script + arg count; values never logged); positive probe persists .hyperv-available.json. SSH-argv logging deferred (the guest channel's join layer is internal; the §23 wording updated to PowerShell-only — see §23).
- [x] F-13 (L) stop --all skip semantics — FIXED (a57e502): StopAll returns skipped when BOTH VMs probe Stopped; probe failure still attempts the stop (§11 fallback).
- [x] F-14 (L) dead-code sweep — DONE (1142e1f + F-31/F-4 commits): shellSQ already gone from HEAD; `refreshed || true`/`seq > 0 || true`/seenName/hasWIP/`_ = err` removed; [debug] fprintf replaced by error-path diagnostics (netplan apply exit now asserted); unmount drive-lookup wired (resolve-local-path.ps1 now referenced); elevationRequiredError.verb gone with the type. Remaining orphans are intentional (EgressIP = §01 constants mapping; ConnectNic/GetDefaultSwitchHostIP = single-use service API; vmfactory.SSHKey overlap noted).
- [x] F-15 (M) §10 preflight 5 git-identity prompt — IMPLEMENTED (bf71f30): TTY-gated prompt persisted after answer; non-tty (e2e/CI) keeps the generic fallback; order now persisted → host config → prompt → fallback.
- [x] F-16 (L) spec deviations recorded via spec amendments (c4f1d39): §01 readiness 60s; §22 conventions (inline goldens); §22 core row vm-code/vm-shell claims matched to the suite; §14 stdin wording matches the piped-stdin implementation.
- [x] F-17 (L) hardening notes — DONE (58709a5 + F-34): pushScript args POSIX-quoted (F-34); host git exitCode budgeted 5m; ColorAccessLine anchored (test pins non-2xx/3xx stays uncoloured); §15 vm-exec ordering note added.
- [x] F-18 (M) state.hostServices never stamped at create — FIXED (0fc366a): newState stamps hostServicesSnapshot(in.Profile.HostServices); TestNewStateStampsHostServicesAndIdentityHash.
- [x] F-19 (M) `vm secret add --service <name>` — FIXED (a57e502): resolves the sandbox's profile hostServices → host.agent-sbx.internal:<port>; explicit --host/--port still override.
- [x] F-20 (M) refresh.gitIdentityHash never stamped at create — FIXED (0fc366a): newState stamps it when InjectGitCredentials && identity resolved; same test.
- [x] F-21 (M) forwarded args poison id resolution — FIXED (0fc366a): resolveExistingID now uses idArgsOnly (strips post--- args); TestIDArgsOnlyStripsForwardedArgs.
- [x] F-22 (H, destructive) sandbox id `..` = path traversal — FIXED (91bdefb): ResolveID rejects `.`/`..` (dot-bearing ids like `...` stay legal); regression test in cli_test.go.
- [x] F-23 (M) --force orphan-clone cleanup — FIXED (a57e502): state-missing + --force now name-scans the VM pair (turnoff+remove) and deletes every *.vhdx in the sandbox dir through the template-parent guard.
- [x] F-24 (M) corrupt state.json nil-deref panics workspaceList + verbResize — FIXED (0fc366a): both sites check the Load error → "no state for sandbox" exit 1.
- [x] F-25 (L) host bundle temp files fixed names — FIXED (2211687): uniqueTempPath appends 6-hex to asb-sync-host.bundle / asb-sync-index / the host bundle copy (guest-side /tmp/asb-sync.bundle stays fixed per §12).
- [x] F-26 (M) `vm new myid` silently ignores positional id — FIXED (0fc366a): positional → exit 2 "use --name <id>"; TestVerbNewRejectsPositional.
- [x] F-27 (M) host pull loses WIP deletions — PARTIALLY INVALID: restore --worktree --staged DOES apply deletions (verified empirically in TestInstallHostBundleReplayUnstaged: mod+delete+untracked all replay). Real delta found instead: replay landed STAGED (guest lands unstaged) — FIXED (18e13d9): `git reset -q` added after restore (the reset the code comment already claimed existed); §15/§12 flattening unaffected.
- [x] F-28 (M) hostSnapshotCommit sets no GIT_AUTHOR/COMMITTER env — FIXED (18e13d9): sentinel identity env (repo config → asb sync sentinel); exportHostBundle fails loudly with the cause on snapshot failure; tests TestExportHostBundleSnapshotsWithoutGitConfig + TestExportHostBundleSnapshotFailureIsLoud.
- [x] F-29 (L) discarded render — FIXED (1142e1f): dead RenderRun + agentHome removed; comment corrected (LaunchAgentTTY re-renders).
- [x] F-30 (H) §04 masquerade silently never runs — FIXED (e7050e0): steps.go passes network.NormalizeMAC(mac), asserts the script exit code; script now `set -euo pipefail`; test TestMasqueradeScriptArgsAndExit asserts colon-lowercase arg + exit-1 propagation.
- [x] F-31 (H) orEmpty("") returns '' literal — FIXED (e7050e0): orEmpty deleted; args now POSIX-single-quoted (empty collapses to empty positional, verified against real bash in TestPushScriptArgsEndToEnd / TestPushScriptEmptyOriginNotTruthy).
- [x] F-32 (M) sync scripts ran as ROOT — FIXED (e1929b6): all four sync scripts + the reshape fetch now run as AGENT (pushScriptAs shape 3 base64-shield, direct-agent argv); dubious-ownership moot (root never touches the workspace).
- [x] F-33 (M) ensure-network.ps1 gets PRIVNET subnet as $EgressCidr — FIXED (070929d): stepNetwork passes 192.168.64.0/24 (egressCidr()); TestPipelineOrder pins the arg.
- [x] F-34 (H, security) root-scope arg injection via pushScript — FIXED (e7050e0): quoteArgs POSIX-single-quotes every arg (escapeArgs deleted); $()/backticks literal (verified end-to-end vs real bash); TestPushScriptBodyArgQuoting pins the body shape.
- [x] F-35 (M) guest re-push merged (cp -a) losing host deletions — FIXED (e1929b6): syncPush routes existing repos through reshapeGuestRepo (bundle fetch + checkout-host-state.sh); fresh create keeps the clone+move path.
- [x] F-36 (M) thin bundles never happened — FIXED (e1929b6): ExportBundle takes peerHead; syncPull passes hostMeta.Head() (unresolvable → the script's merge-base fallback = complete bundle).
- [x] F-37 (M) htpdate -P deviated from §08 pin — FIXED (2e690b4): bare host:port restored; unit + table test updated.
- [x] F-38 (M) WaitVMRunning = unconditional StartVM — FIXED (2e690b4): state-gated like run.go's startVM (Running → no-op).

## Phase 0 — foundation

## Phase 0 — foundation
- [x] Read all specs; confirm environment (Hyper-V, pwsh 7.6.6 always present — user decision: no probe/fallback)
- [x] pwsh argv contract verified empirically (join+re-lex; `& {} -- args` works; `$` must trigger quoting)
- [x] go.mod deps (x/crypto, pkg/sftp, x/sys)
- [x] TASKS.md

## Phase 1 — cli shell + constants + state (§17, §01, §02)
- [x] internal/hyperv: PowerShell runner (argv shape, escaper, embed loader) + tests
- [x] internal/cli: exit codes, version, console (Spin/WriteLine/Warn/Error, NO_COLOR), id resolution + tests
- [x] internal/state: schema (grouped), atomic store (+bak/lock), build-info, hash canonical forms + tests
- [x] internal/artifacts: go:embed of spec/artifacts + parity test vs spec tree

## Phase 2 — config/agents/secrets host side (§13, §14, §23)
- [x] internal/config: profile loading (single, no merge), hostServices resolution, default allowlist table
- [x] internal/agents: agent.json parse/validate, token substitution, seeding specs
- [x] internal/secrets: DPAPI store (windows), bindings, presets, merge+filter, canonical hash
- [x] first-run seeding (§23) wired into CLI entry (verified live: seeds on any command, never-overwrite)

## Phase 3 — network + gateway math (§04, §05, §07)
- [x] internal/network: netplan renderers (privnet/egress, byte-exact), MAC normalisation, CIDR allocator, allowlist renderer + parse
- [x] internal/gateway: CA generation, secret-include renderer, readiness check list, disk health

## Phase 4 — guest channel (§09)
- [x] internal/guest: SSH/SFTP client, four invocation shapes, POSIX single-quote, staged push/pull, ssh-config block, proxy-aware wrapper

## Phase 5 — vm factory + hyperv services (§03, §04, §05 host side)
- [x] internal/hyperv: VM service (start/stop/state/list/probe), network service (ensure-network, apply-firewall, teardown, mac/ip probes, workspace disk)
- [x] internal/vmfactory: base image (download+qemu-img), template build sequence, clone invocation, sizing logic, ISO writing via internal/iso9660

## Phase 6 — create pipeline + sandbox config (§10, §06, §07, §08)
- [x] internal/create: 12-step pipeline with checkpoints, pre-flight, banner
- [x] internal/sandbox: proxy env files, htpdate unit, CA trust, workspace disk prep invocation

## Phase 7 — warm run + verbs (§11, §15, §12, §16)
- [x] internal/run: warm-run gates (hash-gated refresh, hostServices pre-check, readiness, agent launch) — E2E validated (claude launches in-sandbox)
- [x] verbs: list/start/stop/status/ssh/code/exec/shell/resize/delete/build/gateway logs/workspace/secret/sync/mount
- [x] internal/sync: bundle coordinator — E2E validated (push/pull with WIP both ways)
- [x] internal/smbmount: WNetUseConnectionW/WNetCancelConnection2W (guest side validated; host SMB client refuses VMnet targets on this Win11 build — §21 note)

## Phase 8 — cmd/asb wiring + e2e
- [x] cmd/asb main: command tree (§17), gating, elevation, debug surface, ASB_STATE_ROOT
- [x] E2E validation (manual, live Hyper-V): vm build (templates + hash-gate), vm new (12/12 steps + banner), security model (allow 200 / deny 403 / direct dropped), stop/start, delete→new adoption, workspace new (repo+WIP), sync push/pull, secrets (DPAPI + 4 bindings injected), resize (both disks), gateway logs, agent launch (claude runs in-guest); unit suite 17 pkgs green
- [x] E2E harness binary (§22 tier 3) — cmd/asb-e2e COMPLETE: 6 suites + -suite=all|full chaining over ONE retained fixture (F-11 fixed, 5bbbdec); live -suite=all sweep pending the elevated manprobe decision (open item 1)

## E2E harness (§22 tier 3) — task breakdown
Contract: asb-e2e binary; -suite=core|network|sync|lifecycle|secrets|mount|full; -keep; -vv; -asb <path>;
ASB_STATE_ROOT per-fixture temp state root; fixture id asb-e2e-*; every invocation logged to
<root>/e2e-logs/<suite>-<test>.log; suite-scoped fixture (vm new ONCE per suite, teardown after);
suite runs UNELEVATED (Hyper-V Admins membership); template cache: .build-info.json + ssh keys
copied from E2E_TEMPLATE_CACHE (default ~/.asb) so suites do not rebuild templates. State root
lives in the repo (.e2e-state) for easy inspection; retained on failure for the per-test logs.

- [x] harness: flags, fixture create/teardown, asb invocation runner (exit-code capture + logging), assertion helpers, unelevated run (Hyper-V Admins membership; sudo no longer needed)
- [x] core: PASS (2026-10-02, all ~35 checks green): vm build (idempotent: 2nd run fast) | vm new full pipeline (banner + [step-id] lines + state groups vms/config.sizing/workspaceDisk/workspaces[0].agent/security.* + cloud-init disabled in-guest + toolchain health: docker/sql-image/claude/dotnet/node/terraform/gh/pnpm/uv/pwsh/csharpier) | vm list shows it | new usage exits: no --profile→2, no --agent→2, -w→2, on LIVE sandbox→1 | vm run launches agent (claude --version) + run -w missing→error | warm run twice: secret.conf mtime UNCHANGED 2nd run (gates skipped), allowlist mtime CHANGED both runs, corrupt hash → re-push | vm exec echo/exit-code/no-args→2 | vm ssh block print + --write idempotent | vm code (stub on PATH) | vm shell (stdin-scripted) | unknown id→1 | console password in state + sshd drop-in PasswordAuthentication no | delete→new recreate (fresh suffix, same octet, /data marker survives) | resize: running→1, stopped→apply both disks | throwaway sandbox: delete --forget (state+CA+secrets gone) vs default (preserved), --delete-disk removes VHDX
- [~] network: status 4 checks ok | gateway logs streams (raw verdict assertions) | allowlist edit cycle PASS (200→403) | hostServices hop — ROOT CAUSE FOUND (2026-10-02): Windows Firewall silently created per-program Inbound BLOCK rules ("Query User" prompts, dismissed) for asb-e2e.exe / python.exe / pwsh.exe; guest→host inbound to listeners owned by those binaries is dropped (block beats the earlier allow rule — which is why the allow-rule test misled the diagnosis). Host-local self-connects bypass the same WFP inbound path, which masked it. Fix script: scripts/dev/fix-firewall-blocks.ps1 (removes blocks + adds durable allow rules; needs ONE elevated run — awaiting user). Re-run network suite after. Earlier on-host eliminations (bind/route/ARP/iptables/Hyper-V ACLs/WinNAT) stand.
- [x] sync: PASS (2026-10-02, clean confirmation run). The gate machinery had TWO MORE product
  gaps found by the pull failure + gate tests: (a) the in-sync no-op ignored SOURCE WIP (§12
  step 4 requires "no source WIP") so host-side uncommitted changes never transferred — fixed
  with `!src.IsDirty()` (commit fa5ef45); (b) the DIVERGENCE gate (§12 step 3: "destination has
  commits the source lacks") was never implemented — added `dstAheadOf` probe
  (`git merge-base --is-ancestor` in-guest for push, host-side for pull; exit ≥2 = src head
  unresolvable = normal fast-forward case → allow; transport failure fails closed). Unit tests
  in gate_types_test.go cover the full gate table.
- [x] lifecycle: PASS (2026-10-02, 2nd run). First run found real product bug #11: the §11 step-7 template-stale advisory was UNREACHABLE — driftAdvisories recomputed the template hash via a re-render WITHOUT HostPubkey, Render errored on the unresolved token, TemplateHashes silently skipped the key, and the `current != ""` guard made the compare a no-op. Fixed: the advisory now reads the build-info contentHash (the value `vm build` maintains; the clone stamp comes from the same computation), unit-tested in gate_types_test.go (8aa5e49). Also fixed the harness clock-check race (sandbox SSH needs a few seconds post-start — retry x10 @5s). Verified live: the advisory now fires on a bumped contentHash and stays silent when in-sync.
- [~] secrets: 2nd+3rd runs done (2026-10-02). ALL product paths verified green except the sink-network hop: stdin add (presets + custom) ✅ | list metadata-only, no value leak ✅ | list --json binding metadata ✅ (bug #14 fixed: copy-before-fill rendered `bindings: null` for every secret — c4658c5) | injection rendered on the gateway (request_header_add Bearer <value> scoped asb_src + deny-first, live-read from secret.conf) ✅ | remove ✅ | ONLY the final gateway→192.168.64.1:<sink> hop fails — the confirmed host-platform defect (§21), not a product gap. Suite will go fully green on a healthy host or via the hsvc-switch plan.
- [x] mount: PASS (2026-10-02) — guest-side checks green (smbd unit present + enabled by the mount flow); host SMB mapping remains the documented §21 deviation on this build (host client refuses VMnet outbound); suite asserts the guest path and records the deviation rather than failing.
- [x] run all suites; fix every issue found; record results in TASKS.md — DONE (2026-10-05, live Hyper-V):
  **-suite=all chain (core→network→sync→mount→secrets→lifecycle, ONE fixture): core PASS |
  sync PASS | mount PASS | lifecycle PASS | network 3 FAIL (all = the documented §21
  guest→host host-port defect) | secrets 2 FAIL (same §21 sink hop)**. Standalone suite runs
  agree (core/sync/lifecycle/mount PASS ×1-2 each). Product fixes validated live along the way:
  F-30 masquerade (colon-MAC + exit assert — create fails loudly instead of silently
  no-opping), F-32/F-35/F-36 sync agent-user + reshape re-push (fetch into refs/asb-fx/* —
  fetching into refs/heads/* refused at the checked-out branch) + thin bundles, F-11 chain
  dispatch (Chained throwaway id + template-cache pinned to the shared root after suite 1 —
  re-copying the cache onto the running fixture's parent VHDXs dropped the clones to Unknown),
  harness sshGuestRetry (post-resize/recreate SSH dials need up to ~2 min).

## E2E current issues / open items (2026-10-02)

1. hostServices hop — TWO host defects confirmed post-firewall-fix (§21 updated, bb081e3):
   (a) ExtendedAcl RemoteIPAddress is silently DROPPED by this host build (bug #13 — address-scoped
   ACLs impossible; §05 design unaffected for healthy hosts); (b) guest→host local delivery is
   dropped at the vSwitch host-port layer: host→guest + guest→guest L2 work, guest→host times out
   on every path (TCP/ICMP, any IP incl. out-of-NAT-subnet, zero ACLs, any program, direct/via-
   proxy; ARP REACHABLE). NOT fixable from asb. PLAN: dedicated per-sandbox host-services switch
   (asb-hsvc-<id>, 192.168.64.1/24) — §21 has the full breakdown. OPEN probe first (elevated,
   2 min): assign 10.88.0.1/24 to 'vEthernet (asb-net-manprobe)' host vNIC, attach a VM NIC to
   that switch, guest→10.88.0.1 probe → decides switch-wide vs asb-egress-only BEFORE the
   topology work. ALSO cleanup (elevated): Remove-NetIPAddress 10.99.99.1 on the asb-egress vNIC.
2. ~~sync suite flakiness~~ RESOLVED: clean run PASS (2026-10-02) after the source-WIP +
   divergence gate fixes (fa5ef45).
3. All six suites have now run: core/sync/lifecycle/mount PASS; secrets green-except-hop (injection verified at the gateway; sink hop = host defect); network partial (hop checks blocked by the same host defect). REMAINING: the 2-min elevated manprobe switch probe → decides hsvc-switch plan vs degrade-with-warning; then the -suite=full sweep.

## E2E product bugs found & fixed (the point of the exercise)
- core: ran the full map 3x; failures driven from 7 → 2 → (rerun in flight). Fixed along the way:
  refresh.templateImageHash stamp (context→record bridge), vm exec literal `--` (§15), toolchain
  probe login-shell PATH, mgmt-IP re-resolve after recreate, readiness budgets (60s/30s), squid
  first-start poll-with-restart, console-password flow implemented (§10 post-pipeline — was
  never wired), staged-file chpasswd, RAM-settle retry for the fixture, harness retains logs on
  failure, CheckTokenMembership(NULL) probe fix (group membership now detected unelevated)
- core suite final: PASS (sshd drop-in verified in-guest: 99-asb-no-password-auth.conf present)
- sync suite found TWO more real product bugs, both fixed & live-verified:
  a) InspectRepo omitted the required metadata_marker arg (§12 contract $1=dir $2=marker) — the
     inspect script failed closed with is_git_repo=false, so EVERY push/pull gate saw an empty
     guest; in-sync/dirty gates were dead. Commit ab90b48.
  b) inspectHostRepo poisoned Branch() with a bare `git branch` call (lists branches, not the
     current one) — gate branch comparisons never matched. Commit ce959f0.
  plus: agent-home/ excluded via .git/info/exclude at provision (workspace-local, keeps §12
  gates meaningful); export contract fixes (cloneable refs, 11-arg marker) from earlier.
- sync gate re-run found TWO MORE real product gaps (commit fa5ef45, unit-tested in
  gate_types_test.go): (a) in-sync no-op ignored SOURCE WIP — §12 step 4 requires "no source
  WIP"; host-side uncommitted changes never transferred and "already in sync" fired wrongly;
  (b) the DIVERGENCE gate (§12 step 3: destination has commits the source lacks) was NEVER
  implemented — added dstAheadOf probe (git merge-base --is-ancestor; exit ≥2 = src head
  unresolvable = fast-forward case → allow; transport failure fails closed).
- secrets suite found HARNESS bug #10: runWithStdin discarded stdin (stub `_ = stdin`) so every
  `vm secret add` hit EOF — fixed with a real Harness.RunWithStdin (1c4a8a8).
- ENV (not product): Windows Firewall auto-created per-program Inbound BLOCK rules (dismissed
  "Query User" prompts) for asb-e2e.exe/python.exe/pwsh.exe — root cause of the hostServices
  hop; fix script scripts/dev/fix-firewall-blocks.ps1 (one elevated run, user action).
- sync divergence probe LIVE re-verification found bug #12: the exit-code mapping
  (`exit <= 1 && exit != 1`) was true only for 0, so a src head UNKNOWN to the destination
  (exit ≥2 = the normal forward/fast-forward case) was refused as diverged. Fixed with
  mergeBaseAncestor (0=ancestor, 1=diverged, 3=dst unresolvable fail-closed, ≥2=forward case
  allow; cat-file -e gates the dst object). Unit-tested + live-verified all paths: in-sync
  no-op, fast-forward push lands, diverged refuses, guest-WIP pull lands (6e7da5a).
- secrets suite found bug #14: `secret list --json` rendered `bindings: null` for every
  secret (copy-before-fill: the struct was deref-copied into the slice before Bindings was
  appended). Pointer-slice + ordered materialisation; live-verified (c4658c5).
- lifecycle found bug #11: the §11 step-7 template-stale advisory was UNREACHABLE (re-render
  without HostPubkey → Render error → sandboxHash "" → guard no-op). Fixed: advisory now
  reads the build-info contentHash; verified live (fires on bump, silent when in-sync) (8aa5e49).
- NEXT STEPS (in order): (1) ELEVATED probe (decides the hop architecture, 2 min):
  New-NetIPAddress -InterfaceAlias 'vEthernet (asb-net-manprobe)' -IPAddress 10.88.0.1 -PrefixLength 24;
  Remove-NetIPAddress -InterfaceAlias 'vEthernet (asb-egress)' -IPAddress 10.99.99.1 -Confirm:$false
  (cleanup); then attach any VM NIC to asb-net-manprobe + guest→10.88.0.1 probe — pass = hsvc-
  switch plan GO; fail = switch-wide defect, host services degrade with a status warning on this
  host; (2) if probe passes: implement the §21 hsvc-switch plan (ensure-network + 4th gateway NIC +
  §04/05/07/13 constant updates + e2e); (3) full -suite=full sweep + record results; (4) follow-up
  group-membership-only elevation task (planned, not now)
- SUITE SCOREBOARD (2026-10-02): core PASS | sync PASS | lifecycle PASS | mount PASS | secrets
  green-except-hop (bug #14 fixed; injection verified at the gateway layer) | network partial
  (allowlist/gateway-logs PASS; hop checks blocked by the HOST defect, §21)
  logs PASS; hostServices hop checks pending the firewall fix)
Rationale: sudo was a pain point in a previous asb-like app (per-prompt friction, ACL/ownership
mismatches between the elevated and unelevated contexts, environment drift). Hyper-V
Administrators membership grants implicit Hyper-V access via the rootirtualization2 WMI
namespace ACL — no elevation needed (§cli already accepts it; user nathanw is enrolled).

- [ ] asb REJECTS sudo/elevation for all verbs: if the process token is elevated (TokenElevation)
      → error out with remediation "run asb from a normal shell (not elevated)" — asb never needs
      or wants an admin token; the Hyper-V group membership is the access model. Keeps file
      ownership (state root, CA, secrets, SSH key) under ONE user identity.
- [ ] group detection: probe membership in Hyper-V Administrators (S-1-5-32-578) AND
      Distributed COM Users at pre-flight; not a member → clear error naming BOTH groups +
      remediation: "run `asb setup` once (elevated), then log off/on or restart".
- [ ] NEW verb `asb setup` (the ONLY command that must run elevated/sudo): verifies/adds the
      current user to Hyper-V Administrators + Distributed COM Users, prints
      "log off/on or restart for the group membership to take effect", then exits. Idempotent.
      §17 command tree + §23 first-run: any OTHER command without membership → exit 5 with the
      setup hint (first-run seeding still happens before the check).
- [ ] update §cli elevation matrix + §21 changelog; refresh install.ps1 to mention `asb setup`
      after install; e2e harness runs unelevated (no sudo anywhere); remove the elevated-token
      OR-membership dual path (membership becomes the ONLY accepted model).
- [ ] acceptance: full verb set + e2e suites run from a normal shell; `sudo asb …` fails loudly;
      `asb setup` from an elevated shell completes in one shot.

## Validation results (2026-10-01)
- vm build: both templates built end-to-end on real Hyper-V; second run = hash-gated no-op
- vm new: all 12 steps + §23 banner; sandbox Ready; all 4 readiness checks ok
- Security: allowlisted → 200 through ssl_bump; probe.invalid → 403; direct HTTPS → timeout (hypervisor ACL)
- Lifecycle: stop/start with drift advisories; delete (preserve) → new (adopt: fresh suffix, same octet/disk/sizing/workspaces/pw); delete --forget/--delete-disk wired
- Workspaces: default + repo1 (host git repo → bundle → guest repo at HEAD + WIP replayed)
- Sync: push (host→guest WIP), gates (dirty refuse, --force, in-sync no-op), pull (guest→host replay)
- Secrets: presets stored via DPAPI; 4 bindings rendered source-scoped; injected header reaches GitHub
- Resize: running→refuse; stopped→apply (state + VHD + guest ext4 grow)
- Gateway logs: live stream, §15 colouring
- Agent: claude --settings {agentHome}/settings.json runs in-guest via ssh.exe (KVP-IP dial)
- Known deviation: host SMB client refuses VMnet outbound on this build (§21); mount guest-side fully validated

## Working notes
- pwsh 7.6.6 is the runner binary (user decision 2026-10-01; §17 probe/fallback wording superseded)
- PowerShell escaper: bareword charset tightened to `[A-Za-z0-9._\-\\/:]` (superset-safe vs §17 trigger list — `#`,`|`,parens now quote too); verified against real pwsh re-lex
- Windows PowerShell 5.1 quirk retained in scripts: integration service by name `Time Synchronization`
- PoC artifacts live in ~/.asb/poc; PoC VMs (poc-*) still on the host, untouched by asb

## 2026-10-10 - agent-home relocation + mount/exec/UX fixes (in progress)

- [x] **T1. Relocate agent-home out of the repo tree** `/data/workspace/<name>/agent-home` →
      `/data/.config/workspace/<name>/agent-home` (state must not live inside the synced git tree;
      `.git/info/exclude` + staging-merge rationale disappear). Single helper for the path derivation
      (currently 6+ inline string concats). Sites: create/steps.go:426; app/verbs.go:287,298,435
      (incl. CLAUDE_USER_DIR), 331-334 (WorkspaceDelete must now rm BOTH paths); app/run.go:540;
      cmd/asb/verbs_misc.go:111 (shell). WorkspaceNew mkdir: create `/data/.config/workspace` parent +
      chown. Remove the `.git/info/exclude` agent-home line in sync_impl.go:131-139; fix stale comments
      (sync_impl.go:107-111,123-124,162). Existing sandboxes: migrate dir on next run (move if old
      exists + new empty, back-aside otherwise) — same oclink discipline as the opencode run shape.
- [x] **T2. Fix `asb exec` argv space-join mangling** (cmd/asb/verbs_misc.go:134):
      `strings.Join(fwd, " ")` destroys quoting — `sh -c 'x'`, pipes, `\n` all break. Re-quote each
      forwarded element with POSIXSingleQuote so argv boundaries survive (still one bash -lc line).
      Regression test: multi-word + quoted + piped forwarded command renders intact.
- [x] **T3. Secret leak in push logs** (app/guest_adapter.go:339-341): pushed-content echoes file
      content for any path without "secret" in it — `/root/.asb-smbpasswd` (the SMB password) is
      logged verbatim. Redact: never log content for restricted paths (smbpasswd + anything flagged
      RestrictedHostTmp); key the redaction off the same predicate as PushOpt, not a filename grep.
- [x] **T4. mount/unmount UX + single IP resolution + intermittent-67 fix**:
      - Wrap mount/unmount in Console.Task spinner ("Mounting '<id>'" / "Unmounting '<id>'") with
        status lines per sub-step (password → smbd → SMB connect); success line stays; timing printed.
      - ONE IP resolution per invocation: mountSandbox resolves mgmtIP 3x today (mount.go has none —
        the GuestAdapter's ResolveIP dials spawn Get-VMNetworkAdapter per SSH dial: 3 dials = 3 spawns).
        Build a VMSnapshot (ensureSnapshot) and thread its ResolveIP into the GuestAdapter; reuse the
        same IP for the SMB fallback UNC.
      - Intermittent "MPR error 67" on the name-UNC (DNS flaky on Default Switch): the IP fallback only
        fires when the FIRST Map fails AND SandboxIP != "" — but a transient name-resolution blip
        should also retry; better: probe name resolvability once (cheap) and pick name-else-IP order
        explicitly, plus one retry on 67 (53/67 are transient DNS/netpath, not auth). Surface which
        UNC form succeeded (name vs IP) in the final line.
      - unmount: resolve mapped letter via snapshot, not a fresh pwsh spawn; idempotent no-op prints
        a clear "nothing mapped" line instead of silence.
      - `mgmtIP, _ :=` swallowed error (app/verbs.go:582): log under --debug, don't silently skip
        the IP fallback.
- [x] **T5. Verb-by-verb (audit run; status/list/negative-cache/run-errors/secret-list/resize-warning landed; sync tail dial-chaining + workspace-new seed batching deferred - see audit report) UX/logging/efficiency audit follow-ups** (audit report in-flight; fold
      findings here: missing spinners, swallowed errors, redundant pwsh/SSH spawns across status/
      stop/start/exec/shell/code/sync/secret/config/workspace verbs; complex paths new/build/gateway/
      resize are OUT OF SCOPE for logic changes — feedback/logging only).
- [x] **T6. Specs + TASKS.md + e2e**: §01 constants table (agent-home path), §08:108, §10:63, §11:94-95,
      §12:87-100 (provision order + delete two-path), §13:25-32, §15:110-113, §16 (mount UX + retry
      contract), §21 changelog entries; prepare-disks.sh comments. e2e: assert agent-home at the new
      location; mount suite updated for the retry contract.

### Nested sandboxing (sandbox hosts sandboxes)

- [x] **Nested virtualization** — `asb new --nested` + `asb build --nested`.
      Hyper-V: `ExposeVirtualizationExtensions` + MAC spoofing (spoofing is
      mandatory: nested frames cross two vSwitches and the outer one drops
      foreign source MACs). libvirt: host-passthrough already carries VMX/SVM;
      the MAC pin is the part that changes. Capability gated by
      `Provider.NestedVirtSupported` (a host that cannot do it FAILS the create
      loudly). `state.Config.Nested` persists so recreate stays nested.
- [x] **Nested egress chaining** — `detectNestedEgress` (ASB_PARENT_PROXY →
      host proxy env → /etc/environment). Gateway gets a `parent.conf` include
      with `cache_peer` + `never_direct allow all` (never_direct is what makes
      chaining mandatory instead of a silent blackholed direct dial), carries
      NO access policy, and trusts the outer CA. dnsmasq forwarders overridable
      (public resolvers are unreachable inside a sandbox).
- [x] **Nested guest toolchain** — `{{ASB_NESTED_PKGS}}` resolved by the BUILD
      before the content hash, so `--nested` forces the rebuild a different
      guest body requires; lean templates stay ~1 GB lighter. runcmd adds the
      libvirt/kvm groups + dir-pool layout.
- [x] Tests: token gating + hash change, parent include shape (and no policy in
      it), DNS override + fallback, detection matrix, Hyper-V 11th arg +
      fail-loud unsupported. tplcheck renders both nested shapes, both
      providers. Pinned hashes re-derived deliberately.
- [ ] Blocked on host: nested virt still requires the Hyper-V host to run
      `Set-VMProcessor -VMName <vm> -ExposeVirtualizationExtensions $true` with
      the VM OFF, plus `MacAddressSpoofing On` and dynamic memory off. Until
      then `/dev/kvm` is absent and `asb new` here still stops at the probe.
- [ ] Blocked on network: `cloud-images.ubuntu.com` must be allowlisted on the
      outer proxy for `asb build` to fetch the base image (currently 403).
