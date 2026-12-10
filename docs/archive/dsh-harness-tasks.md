# dsh global harness — implementation task tracker

> Archived development record. This is not a current plan or setup guide.
> See the [current documentation](../README.md).

*Working tracker for implementing `docs/plan-dsh-global-harness.md`. COMPLETE — all
tasks implemented, validated, live-verified on the dev VM, and final-reviewed.
Final HEAD at review time: `2b914f4` (2026-10-13).*

## Status legend

- [ ] pending
- [~] in progress
- [x] done (validator passed)
- [!] blocked / needs decision

## Tasks

### T1 — `internal/harnesses` package (manifest, seeds, unit render, tests)
- [x] Implementer — commit `ec3acbb` (2026-10-13): `Manifest{Name,Install,Serve,Health,Port,Env,Workdir}`,
      `Load`/`Validate`/`List`, `RenderServe`/`RenderHealth` (`{port}` token), `RenderUnit`
      (deterministic, dsh golden pinned), `ConfigDir`/`HasConfig`, dsh seed (byte-exact from
      the config repo), 10 tests. Deviations: imported `guest.POSIXSingleQuote` (no cycle);
      `After=network.target` kept; `unitName` arg not embedded in unit text.
- [x] Validator pass — commit `5d40bac` (test-only: boundary-pass coverage, sharper
      failures). All checklist items pass. Flagged: env values with spaces would need
      systemd quoting (no manifest uses them); plan §2 has a doubled-`web` typo in
      ExecStart (seed manifest is authoritative — fix plan text opportunistically).

### T2 — firstrun seeding + config-repo sync + state stamp
- [x] Implementer — commit `3820ffc`: firstrun seeds `harnesses/dsh/harness.json`
      (manifest only, no config/); config-repo dir set consolidated to
      `syncedDirs = [agents profiles harnesses]` (harnesses is a REQUIRED repo dir now,
      like agents/profiles); `state.State.Harnesses map[string]string` + null→empty guard
      + round-trip tests; e2e config-suite fixture updated.
- [x] Validator pass — commit `e5b4949`: all items pass. Judgment: harnesses/ stays a
      REQUIRED repo dir (consistent with agents/profiles); sync error improved to name
      every missing dir + the `.gitkeep` repair hint. SchemaVersion stays 1.

### T3 — `internal/app` load flow
- [x] Implementer — commit `7b3b503`: `LoadHarness` on `*RunFlow` (prelude mirrors
      RunInteractive: loadState→config.Load→snapshot→Start→WarmRefresh); install/health
      exec mirrors launchAgent (exit 41/42, ProxyAwarePrefix, DirectAgentArgs, 10 min);
      stamp saved via `state.NewStore(...).Save(st)` (nil-guarded, success-only); seed
      push w/ explicit chown/chmod (pushText honors `PushOpt{Owner}` — client.go:272);
      first-boot dance (restart→poll→stop→re-push) only when freshly seeded; unit via
      quoted heredoc + chmod 644 + daemon-reload; health poll 30×2s w/ is-active + diag;
      URL capture last-match w/ journalctl fallback; redaction invariant noted at return.
- [x] Validator pass — commit `2646fcd`: items A–J pass after fixes. REAL catch: the
      generic exec helper Logf'd stdout tails → tokenized URL could reach the
      invocation log via `cat web.log` / journalctl capture / diag excerpts; added
      `execQuiet` (metadata-only Logf) for all four surfaces + `redactDSHWebURLs` on
      the diag error. Also fixed a dead stepTimed window (Start re-opens `preflight`)
      and flag naming in skip/forced lines. Notes: seed `.env` content rides the
      `pushed-content` Logf line (same convention as opencode.json literal apiKey —
      accepted); `hostServicesPreCheck` not in LoadHarness prelude (lands on next
      `asb run`); exit-41-in-subshell quirk inherited byte-identical from launchAgent.

### T4 — CLI `asb load <harness> [<id>]`
- [x] Implementer — commit `68692d5`: `newLoadCmd()` wired in verbCommands (shim rides
      automatically — both root + `asb vm` pinned by TestLoadWiredRootAndShim); flags
      --no-tunnel/--force-harness-install/--reseed via `loadOptionsFrom`; RunFlow
      construction copied from verbRun; exit codes: usage 2, unknown harness 1
      (stderr lists available), ElevationRequired 5, ssh exit propagated; tunnel =
      LaunchAgentTTY spawn shape (`ssh -N -L host:127.0.0.1:guest` + SSHInteractiveOpts
      + app.VMSSHTarget resolved after the flow); URL via raw stdout only.
- [x] Validator pass — commit `97dd4c6` (test-only): PASS on all items A–I. Wiring
      pinned root+shim; exit mapping matches verbRun; tunnel argv matches
      LaunchAgentTTY shape; `app.VMSSHTarget` confirmed as the exported resolver
      (helpers.go:213, used by verbs_ssh/gateway); URL in exactly one place (raw
      stdout); redaction clean. Gap fixed: TestSSHForwardOneLiner pins the one-liner.

### T4.5 — Linux-only test bugs (user: fix when it makes sense)
- [x] Pair 1 — commit `a65294c`: libvirt TestContainedInSeparatorAware now builds
      separator-aware fixtures (Windows literals pinned behind runtime.GOOS guard);
      secrets TestStoreRejectsHostileScopeAndName gets `EnsureAgeKey` on Linux
      (mirrors secrets_test.go:77-83). Test-only; containedIn/store untouched.
      CONFIRMED PASSING on the Linux e2e run.
- [x] Pair 2 — commit `1d319ab`: TestHostOSVerbMarking true two-way GOOS swap;
      TestDialTarget provider-aware gate (windows→hyperv/.mshome.net,
      linux→libvirt/bare-name, mirroring launch_test.go); stale asb-dsh-web
      comment in harnesses.RenderUnit fixed. All 27 packages green on Windows.

### T6 — Genericize the flow + rename the verb (user ask)
- [x] Implementer — commit `a8472b5`: manifest gains generic knobs
      `home`/`homeEnv`/`logFile`/`urlPattern` (LogPath() helper; RenderUnit merges
      homeEnv→Home into the sorted env map — dsh golden byte-identical); ZERO
      dsh/DSH/web.log literals left in load_harness.go + verbs_harness.go
      (extractHarnessURL/redactURLs pattern-parameterized; journalctl branch greps
      nothing literal); verb renamed `asb load` → `asb harness` (root+shim,
      TestHarnessWiredRootAndShim); seed JSON updated byte-exact vs the config repo
      (SHA-256 proven + TestSeededHarnessMatchesConfigRepo); e2e config fixture
      gained a valid urlPattern (deviation, flagged). Config repo pushed `386a08e`.
      Mirror semantics verified: config-repo pull OVERWRITES the state-root
      harness.json → existing sandboxes self-heal to the new fields.
- [x] Validator pass — commit `6d7c8fc`: stale-seed error now actionable ("refresh
      the manifest (asb config pull) or add urlPattern…"); home-without-homeEnv
      RenderUnit test added; execQuiet comment nit; all items A–H pass, 24 packages
      green. Flag: the completed tracker keeps `asb load` in its T4 heading
      (historical snapshot — left as the record).
- [x] Plan reconciled: §2 schema block = the new fields; §6 renamed-verb note.

### T5.6 — Live-check findings (dev VM @ 4687f3a, fresh root ~/dsh-live-state)
- [x] Checklist ran: install ✅ (dsh 0.2.0-rc.2, node-pty ships prebuilds/linux-x64 —
      no addon compile); load ✅ after a workaround; stamp/skip ✅ (2nd load 14 s);
      tunnel ✅ (pinned argv, LISTEN verified, dies on timeout); UI via tunnel ✅
      (401 = token gate); litellm reach ✅ (401/200 through the proxy — warm refresh
      picked up the ports.json edit); recreate ✅ (/data survived, install re-ran,
      NO re-seed, no dance, 122 s). Setup notes: templates are PER-DISK-ROOT (fresh
      root paid ~12 min cold); sandbox default 16 GiB > host RAM → create with
      --memory 4G on the 15 G dev VM.
- [x] BLOCKER found + fixed — commit `f6f4213`: the pre-start install+health exec ran
      the manifest's PORT health probe before the unit existed → fresh-sandbox first
      load always failed exit 42 (+ misdiagnosed as networkAllow). Fix: install-only
      pre-start exec; stamp+save moved AFTER the post-start health poll.
- [x] Bug A (user report) EACCES on package.json.lock — FIXED, commit `74e15fa`:
      own-pass now `chown -R agent:agent <dshHome>` (dirs AND files; modes 600/644
      kept). LIVE-VERIFIED: agent creates files in profiles/web/; .env stays 0600.
      Fresh-load fix re-verified in the same run: load w/o workaround 2m12s (install
      re-ran, dance, healthy, URL), stamp == new VM name, 2nd load 15.3 s skip.
- [x] Bug B (user report) no_proxy `[::1]` → InvalidURL — PINNED, no asb change:
      asb's env is clean (profile.d + /etc/environment = `localhost,127.0.0.1` only);
      the LIVE dsh process env is clean; the brackets come from dsh's own
      `dsh-http-proxy` (`LOOPBACK_NO_PROXY` + `withLoopback()` ALWAYS appends and
      rewrites process.env — deliberate, undici needs brackets). In asb's sandbox a
      headless model round-trip ran clean twice (litellm/glm-5.3-flash, the user's
      fixed seed). No httpx2/InvalidURL string anywhere in the installed tree → the
      user's error came from a consumer outside this dsh install. Documented in the
      agent-testing.md troubleshooting table. Any real fix is upstream dsh.

### T5 — Docs, gates, e2e + live checks (devkvm-host)
- [x] Docs — commit `2f0dd48`: agent-testing.md §5 "dsh global harness (load)"
      subsection (prereqs, usage, flow, recreate story, troubleshooting table,
      fresh-sandbox verify checklist); README verb row + config-repo shape updated
      to `agents/profiles/harnesses`. Follow-up `5fa3bc5`: no_proxy `[::1]`
      troubleshooting row.
- [x] Full gates on Windows — green at every commit; final review re-ran all.
- [x] Dev VM gates + e2e regression — all green after the test fixes; e2e `config`
      (~2.5 min) + `core` (~6.5 min) PASS at `2646fcd` on a fresh root; lifecycle
      skipped (time guard). No leftover VMs; disk 40 G free.
- [x] Live dsh checklist (plan §8) — see T5.6; all items pass.
- [x] Final review + fix pass — commits `c336cca` (REAL catch: harness seed `.env`
      was staged world-readable in guest /tmp AND content-logged via the pushed-
      content line → now `restrictedPushPath`-protected, 3 test cases; plus a
      trailing-period nit + comment reflow) and `2b914f4` (unknown-harness error
      rides Console.WriteError like every sibling verb — was the only raw stderr
      Fprintf in cmd/asb). All 7 checklist items PASS: rule 2/3/4 clean, unit name
      + DSH_HOME + flags single-sourced, redaction airtight, no dead code, no
      schema bump, spec/artifacts untouched. Flagged-not-fixed: `harnesses.Load`
      dir return unused by production callers (parity with agents.Load precedent);
      journald URL capture greps the `dsh web:` label (fine while dsh is the only
      seed); pre-existing `gofmt` artifact in non-feature mpr_windows.go.

## Notes / decisions log

- T1: seed ships manifest only — no default `config/` (the user's config repo
  `example-user/sandbox-config` carries it).
- Concurrency: max 3 sub-agents; implementer→validator serialized per task.
- Dev-VM learnings worth keeping: templates are PER-DISK-ROOT (a fresh root pays
  ~12 min cold — image download + template build); the default 16 GiB sandbox
  OOMs a 15 GiB host (`asb new --memory 4G`); `E2E_TEMPLATE_CACHE=$HOME/.asb`
  (not ~/cache); e2e must launch from ~/asb-src (repoRoot walks up to go.mod);
  `cd X && nohup … &` holds the ssh channel — background only the simple command.
- dsh runtime facts learned live: dsh 0.2.0-rc.2 npm-global installs clean on
  Ubuntu 24.04/Node 22 (node-pty ships linux-x64 prebuilds, no compile); dsh's
  `dsh-http-proxy` rewrites its own process env `no_proxy`/`NO_PROXY` at boot,
  always appending `localhost,127.0.0.1,::1,[::1]` (deliberate, undici) — asb's
  provisioned env is clean and a headless model round-trip runs through the
  proxy; `asb load` on the 4G sandbox: first load ~2m12s (install+dance), stamped
  reload ~15 s, post-recreate load ~2 min.
