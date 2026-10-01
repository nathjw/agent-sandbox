# Round 3 — targeted verification of audit round-2 fixes

Verification of every round-2 item (the 16 NOT-FIXED, 8 PARTIAL residuals, R1/R2 regressions,
13 minors, and 2 observations) from `spec-audit/VERIFICATION.md` against the current state of
`/data/plans/agent-sandbox/spec/`. Each item's cited evidence was re-read in the current files
(line numbers may have moved; searched by content). Results appended incrementally during
verification; this file was then tidied into final form without changing any verdict.

| Item | Verdict | Evidence |
|---|---|---|
| M5 | FIXED | `ASB-SPEC-04-network-model.md:86` now `reconcile-host-nat.ps1 <egressSwitch> <hostIp> <cidr> <natName>` (4 args, egress switch only) — matches the script's `param($SwitchName,$HostIp,$PrefixCidr,$NatName)` (artifacts/scripts/hyperv/reconcile-host-nat.ps1:1-6); §20:95 P6 hand-break test references the script |
| M7 | FIXED | `ASB-SPEC-12-repo-sync.md:9-13` metadata contract is now per-script: inspect emits `is_git_repo/is_dirty/origin/head/branch` (inspect-repo.sh:89-93 exactly), export emits `branch/head/snapshot/origin/repo/bundle` (export-repo-bundle.sh:137-142 exactly), with "(stdout KEY=VALUEs; no argv)" — matches the artifact truth on both counts |
| M13 | FIXED | `ASB-SPEC-17-cli.md` tree: :10 `vm delete [<id>] [--force] [--forget] [--delete-disk]`; :13 `vm resize [...][--workspace-disk <s>]`; :16 `vm sync push|pull [<id>] [-w <name>] [--force] [--full]` — all three previously-missing contractual flags now in the tree |
| M12 | FIXED | `ASB-SPEC-17-cli.md:11` `asb vm status [<id>]` now present in the tree (was §00-only); §00:20 verb list still lists it — both surfaces agree |
| M17 | FIXED | `ASB-SPEC-12-repo-sync.md:17-18` heading now "all four sync scripts run as the AGENT user via §guest-channel shape 2 (direct-agent argv or the base64-wrapped form); never sudo/root" — user + invocation shape pinned; §09:50-62 confirms shape 2 / direct-ssh-as-agent resolves |
| M22 | FIXED | "Legacy-template guard" and the `!allowlist` sentinel are gone from §07 entirely (grep zero hits across §07/§01/§06/gateway-template); §07:10-13 now states squid.conf is include-only by construction with no probe |
| R1 | FIXED | `ASB-SPEC-06-cloud-init-templates.md:51` `/etc/profile.d/asb-env.sh`, :54 `VM_SANDBOX=true` — now matches the artifact exactly (sandbox-template.user-data.yaml.template:52 writes asb-env.sh, :77 exports VM_SANDBOX=true); grep confirms zero `asb-sbx-env`/`ASB_SANDBOX` hits anywhere |
| C1 | FIXED | `ASB-SPEC-22-testing.md:56` "render **both templates**"; §06:16 "rebuilds both templates"; §00 map row says two templates — the three-vs-two residual and the R1 misnames are both resolved, so C1 is fully closed |
| R2 | FIXED | `ASB-SPEC-15-verbs-core.md:87` `vm workspace new` now reads "agent `install` + `health` deferred to the first `vm run`" — agrees with §12:74-75 ("NOT run here… deferred") and §10:63; the contradiction is gone |
| M1 | FIXED | `ASB-SPEC-01-constants.md:132` now "`--disk` shrink vs the sandbox template disk baseline (15G) is refused" — the word "VARIANT" is gone (grep zero hits over §01); matches §06:91-93 (no variant exists) and §10:33/§22:33 phrasing |
| M11 | FIXED | `New-VHD` has zero hits in `ASB-SPEC-03-vm-factory.md`; step 3b (:34-35) now "created inside `build-template.ps1` … the CLI only computes paths + hash"; clone step 1 (:66-68) attributes the VHDX to create-vm.ps1's 10-positional contract; the narrative-vs-script disclaimer at :94 is retained |
| M18 | FIXED | gateway-template.user-data.yaml.template: "round-13" gone (:114 now "The defaults (5 / 4MB / 4MB) bottlenecked cert minting"), "old round-12 rule" gone (:325 now "an old hardcoded `-o ethX` rule"), :327 now "the CLI's create step `gateway-network`" (stable step ID, no numeric reference); grep zero hits on round-13/round-12/"step 6" |
| M25 | FIXED | `ASB-SPEC-12-repo-sync.md:80-82` now reads "provisions the default workspace the same way — plus the one-time host SSH key ensure + `~/.ssh/config` block, which is create-only — before the first `vm run`"; matches §10:63's `workspace` step; the unannotated-equivalence residual is gone |
| m2 | NOT-FIXED | `ASB-SPEC-10-create-pipeline.md:29-31` still garbled: "none → create a new one. **There is no Adoption is always implicit**; a brand-new disk for an id whose disk exists…" — the claimed rewrite was not applied; the sentence is still unparseable |
| m15 | FIXED | `ASB-SPEC-22-testing.md:83` suite flags now `-suite=core|network|sync|mount|lifecycle|secrets|full` — `secrets` is selectable, so the secrets suite (:100-106) has its entry point; the fixture note ("own small sandbox fixture") is retained at :87-88 |
| m16 | FIXED | `ASB-SPEC-22-testing.md:86` harness "sets `ASB_STATE_ROOT` to a per-fixture temp state root (§first-run-and-outputs)"; §23:124 defines `ASB_STATE_ROOT` — the reference resolves |
| m18 | FIXED | `ASB-SPEC-23-first-run-and-outputs.md:80-82` example now uses `headerName` (matching §14's binding schema) — `"header"` is gone; also carries `scheme`/`basicUsername` consistent with §14 |
| m21 | FIXED | `ASB-SPEC-12-repo-sync.md:36` now "the reshape variant … (destructive to the working tree like the fresh-clone path)" — matches checkout-host-state.sh:3 "the DESTRUCTIVE step"; "non-destructive" self-description gone from §12 |
| m23 | PARTIAL | §22:34 gate table was updated ("dirty/diverged/origin-mismatch × force/full; Ready covered by the probe") but **§12:45 step 3 STILL lists "not-Ready state"** among the `--force` gates — the two surfaces now disagree; §12's gate list was not swept |
| m24 | NOT-FIXED | checkout-host-state.sh:66 still "self-heals a sandbox created by the **OLD broken installer**" (:67 "(which left the branch with no upstream)") — history language unchanged despite the fix-log claim ("an earlier installer") |
| m25 | FIXED | `ASB-SPEC-08-sandbox-config.md:79` now documents "stages the helpers to `/data/workspace/sandbox/`"; §01:58 constants row adds "guest-side helpers `/data/workspace/sandbox/{setup-sql.sh,CLAUDE.md}`" — matching asb-sql.sh:25-34 |
| m26 | FIXED | `ASB-SPEC-20-poc.md` P7 step 1 now carries the note: "record whether the NIC surfaces on first boot or needs `optional: true` in netplan … netplan's `optional: true` on egress is the fix and §network-model gains a note". Residual (noted below): §04 gained no such note |
| m27 | FIXED | `ASB-SPEC-20-poc.md` P8 step 1 now explains "the trailing `''` is the DELIBERATE empty-argv sentinel (the escaper emits `''`, the script splits on `,-ne ''` = no host-service ports; §cli)" — and apply-firewall.ps1:71 really does `-split ',' \| Where-Object { $_ -ne '' }` |
| m28 | NOT-FIXED | `ASB-SPEC-22-testing.md:36` Python-stdin row still reads "Python-stdin form" with no unit-test-only/unexercised note; §09:46 keeps "available for future python helpers (no current user)" — the suggested note was not added. (Trivial.) |
| m29 | FIXED | `ASB-SPEC-07-gateway.md:99` now defines the marker: "`sudo ss -ltn 'sport = :3128'` → stdout contains `:3128` (the LISTEN line for the proxy port)" — the vague "LISTEN marker" is concrete |
| m30 | FIXED | `ASB-SPEC-01-constants.md:97` now "2500 MB reserved for OS+journal etc. (measured ≈2.3 GB base)" — traceability note present, matching gateway-template:197 "2.3 GB base" |
| obs: sandbox template "mitmproxy" | FIXED | "mitmproxy" has zero hits across artifacts/ and specs; fix log records sandbox-template "mitmproxy CA" → "asb CA" (sandbox-template.user-data.yaml.template:95 says "the asb CA") |
| obs: §04 masquerade single-arg | FIXED | §04:51-53 heading now "apply-egress-masquerade.sh — gateway, root, positional arg `<egressMAC>`" (single arg); §10:58 `apply-egress-masquerade.sh <mac>`; script header (artifacts/scripts/guest/apply-egress-masquerade.sh:9-11) takes only `$1 egress NIC MAC` — all three agree |

## Fix-introduced cross-checks (spot-sweeps over the round-2 edits)

- No stale copies from R1/R2: grep zero hits for `asb-sbx-env` / `ASB_SANDBOX` / `VARIANT` /
  "three templates" anywhere outside the changes log.
- The P8 sentinel explanation matches the real script (apply-firewall.ps1:71 split logic) and
  the §17:61 escaper table (`""→"''"`) — no dangling reference.
- §12:45's surviving "not-Ready state" (m23) is the only gate-list mismatch found: §22's
  pure-function table was updated, §12's prose was not.
- m26's P7 note promises "§network-model gains a note" — §04 contains no `optional` text at all
  (grep zero). The §-reference itself resolves; the promise inside the note is simply
  unfulfilled. Flagged as a residual on m26, not new breakage.

## Counts

| Verdict | Count |
|---|---|
| FIXED | 24 |
| PARTIAL | 1 (m23) |
| NOT-FIXED | 3 (m2, m24, m28) |
| **Total** | **28** (26 round-2 verdict items + 2 observations) |

Bottom line: the round-2 fix pass genuinely landed — all 5 NOT-FIXED majors (M5, M7, M13, M17,
M22) and both regressions (R1, R2) are fixed, as are 6 of 8 PARTIAL residuals. What remains is
small and cheap: m2 (garbled §10 sentence), m24 (history language in an artifact comment),
m28 (trivial missing note), and the m23 half where §12:45 still lists the unreachable
"not-Ready state" gate that §22 correctly dropped.
