# ASB Spec Package — Audit-Fix Verification

Independent verification of every finding in `AUDIT.md` against the current state of
`/data/plans/agent-sandbox/spec/` (specs 00–23, README, artifacts/). Every cited file:line was
re-read and each pattern was re-searched across the whole package; the fix log
(`ASB-SPEC-21-changes.md` tail entries "Audit fixes: all 7 critical findings" / "Audit fixes:
majors + minors") was used only as a claim list to falsify, never as evidence.

**Scope note:** the audit file contains m1–**m30** (30 minor findings), not m1–m22 as quoted in
the verification task. All 30 minors were verified. Total findings = 7 C + 25 M + 30 m = **62**.

## Summary table

| Finding | Verdict | One-line basis |
|---|---|---|
| C1 | PARTIAL | §06 restored with expander/substitution contract and §00 says "two" — but §22:56 still says "render all three templates", and the restored §06 misnames two artifact values (see R1) |
| C2 | FIXED | sandbox template:10–11 now seeds `ssh_authorized_keys: [{{ASB_HOST_SSH_PUBKEY}}]` on `agent` |
| C3 | FIXED | `$` in trigger set at §05:9–11, §17:60–61, §22:34 (incl. `$(whoami)` literal positive test) |
| C4 | FIXED | create-vm.ps1:89–97 `Start-VM` + bounded 300 s wait-Running; §03:83–85 documents it |
| C5 | FIXED | §20:51–53 P2 invocation is now 10 args with the correct positional contract spelled out |
| C6 | FIXED | §11:6–7 step 2 is the host-uplink reconcile with an explicit "There is NO lockdown drift guard" note; §17 elevated list rebuilt |
| C7 | FIXED | §11:30–33 step 2.5 pins the hostServices pre-check BEFORE any VM starts (unelevated → exit 5; elevated → apply + persist); §13:69–71 and §17:32–35 aligned |
| M1 | PARTIAL | pentest sizing row deleted from §01, but §01:132 still reads "shrink vs the **VARIANT** template disk baseline" (no variant system exists) |
| M2 | FIXED | §01:157 pins `~/.asb/ssh/id_ed25519[.pub]`, ed25519-only for the template token, fallback keys connection-only |
| M3 | FIXED | §22:27–29 now tests single-profile loading/validation, hostService resolution, manifest filter |
| M4 | FIXED | §04:38–41 egress shape has `match`/`set-name` preamble and `nameservers: {addresses: [1.1.1.1, 8.8.8.8]}` |
| M5 | NOT-FIXED | §04:86 still says `reconcile-host-nat.ps1 <same args>`; script still takes 4 params in a different order |
| M6 | PARTIAL | §10:63 and §12:74–75 now defer install+health, but §15:87 still lists "install + health" in the workspace-new provision list (see R2) |
| M7 | NOT-FIXED | §12:9–10 metadata contract unchanged (six keys + "argv contract"); export script emits `branch/head/snapshot/origin/repo/bundle` |
| M8 | FIXED | install-repo-bundle.sh:23–26 rewritten; ubuntu/EPERM rationale gone |
| M9 | FIXED | prepare-workspace-disk.sh is 5 args, no `$6`/rootfs mode; §08:58–68 documents 5 args + the resize2fs step |
| M10 | FIXED | §03:80–86 documents the full 10-arg create-vm.ps1 contract; narrative disclaimer at §03:93–94 |
| M11 | PARTIAL | §03:34–35 (step 3b) still carries the CLI-side `New-VHD -Differencing` text alongside 3c's script-owned VHDX creation; only the new disclaimer mitigates |
| M12 | PARTIAL | §00:20 lists `vm status`; the §17 command tree (lines 5–19) still has no `vm status` line |
| M13 | NOT-FIXED | §17 tree still lacks `--forget` (line 10), `--workspace-disk` (line 13), `-w` on sync (line 16) |
| M14 | FIXED | §13:46–56 defines label-key semantics (pool → dedup → port-group), seeded `{}` matches §23:15 |
| M15 | FIXED | §14:17–25: sidecar `<logical>.json` schema, presets global-only, `credentialKey` dropped |
| M16 | FIXED | §10:53 stamps `hostServices` (network step), §10:59 stamps `security.secretsHash` (gateway-proxy); §11:33 persists after elevated re-run |
| M17 | NOT-FIXED | §12:15 heading still "in-guest root/agent per direction"; no per-script user/shape pinning anywhere |
| M18 | PARTIAL | external-topology rationale, "previously", poc-1-provision, proxy-ui all gone — but gateway-template:114 ("round-13"), :325 ("old round-12 rule"), :327 ("§create-pipeline step 6") remain |
| M19 | FIXED | all five cited identifiers replaced with spec concepts |
| M20 | FIXED | §16:26–27 now describes the unmount-side drive-letter lookup |
| M21 | FIXED | §17:31–35 lists `resize` as elevated with the Hyper-V Administrators alternative for resize/start/stop |
| M22 | NOT-FIXED | §07:17–19 guard unchanged: "Legacy" language + undefined `!allowlist` sentinel remain |
| M23 | FIXED | §20:139–142 states the gateway template has NO includes; sandbox's three includes pointed at the §22 expansion test |
| M24 | FIXED | §20:146–149 records the expected result + the comment-only fallback decision |
| M25 | PARTIAL | deferral alignment fixed, but §12:77–78 still asserts "the same way" equivalence without annotating the create-only ssh-key/config block |
| m1 | FIXED | "check 01 source value" parenthetical gone (§01:121) |
| m2 | NOT-FIXED | §10:29–31 still garbled: "There is no Adoption is always implicit; …" |
| m3 | FIXED | §10:34–35 preflight 8 now says "An orphaned state (VMs gone) is ADOPTED instead — see 9" |
| m4 | FIXED | §10:63 "resolve the default workspace (NO `-w` on create)" |
| m5 | FIXED | §15:13 "handled by `vm delete --force`" |
| m6 | FIXED | §15:45–50 resize sentences deduplicated |
| m7 | FIXED | §15:56–67 renumbered 1–4; teardown-sandbox.ps1:1 reworded |
| m8 | FIXED | apply-firewall.ps1:24–25 carries the intrinsic-name note |
| m9 | FIXED | §01:52 "SQL Server (baked)" row |
| m10 | FIXED | §01:56 includes `/root/.asb-desktop-password` |
| m11 | FIXED | §01:50 pins `~/.asb/.hyperv-available.json` |
| m12 | FIXED | §03:124–129 octet race + ".lock discipline … if v2 wants it" |
| m13 | FIXED | §01:51 "CA expiring soon window | 30 days" |
| m14 | FIXED | §16:4–6 states the Running precondition + `--drive X:` flag (the §17 tree elides flags by style — acceptable) |
| m15 | PARTIAL | §22:87–88 now says the secrets suite needs its own fixture, but the `-suite=` list (§22:83) still omits `secrets` |
| m16 | FIXED | §22:86–88 harness sets `ASB_STATE_ROOT` (§23:124 defines it) |
| m17 | FIXED | §23:64 "// CONSTANT (single egress topology; not state-derived)" |
| m18 | NOT-FIXED | §14:17 `headerName` vs §23:80–82 `"header"` — still unaligned/undocumented |
| m19 | FIXED | §23:31–32 go:embed empty-dir note + seed-time mkdir |
| m20 | FIXED | §00:84 "Repo-root (NOT embedded): install.ps1, uninstall.ps1" |
| m21 | NOT-FIXED | §12:31 still "non-destructive-tree reshape variant" vs script header "the DESTRUCTIVE step" |
| m22 | FIXED | §12:95–97 single canonical temp-clone + swap sequence |
| m23 | NOT-FIXED | §12:40 still forceable "not-Ready state" (unreachable pre-probe); §22:32 gate table unchanged |
| m24 | NOT-FIXED | checkout-host-state.sh:66 still "the OLD broken installer" |
| m25 | NOT-FIXED | asb-sql.sh:25–34 still stages into literal `/data/workspace/sandbox`; §08 documents nothing about the layout |
| m26 | NOT-FIXED | no boot-order/`optional: true` PoC note added to P7 |
| m27 | NOT-FIXED | P8's trailing `''` has no "deliberate sentinel" sentence |
| m28 | NOT-FIXED | §22:36 Python-stdin row carries no "unexercised" note (trivial) |
| m29 | NOT-FIXED | §07:102 "LISTEN marker" still undefined |
| m30 | NOT-FIXED | §01:97 has no "(measured ≈2.3 GB)" traceability note |

## Counts

| Verdict | C | M | m | Total |
|---|---|---|---|---|
| FIXED | 6 | 14 | 18 | 38 |
| PARTIAL | 1 | 6 | 1 | 8 |
| NOT-FIXED | 0 | 5 | 11 | 16 |
| FIXED-DIFFERENTLY | 0 | 0 | 0 | 0 |
| REGRESSED | 0 | 0 | 0 | 0 |
| **Total** | **7** | **25** | **30** | **62** |

Two fix-introduced staleness items were found (detailed below) and are accounted for inside the
C1 and M6 verdicts (they do not flip any verdict to REGRESSED on its own, since the underlying
findings are otherwise resolved).

---

## Detailed evidence — NOT-FIXED

### M5 — `reconcile-host-nat.ps1` arg contract (NOT-FIXED)
- `ASB-SPEC-04-network-model.md:86` — still literally `| `reconcile-host-nat.ps1 <same args>` |`
  where `<same args>` can only resolve to `ensure-network.ps1`'s five args
  (`<privateSwitch> <egressSwitch> <hostIp> <cidr> <natName>`, §04:85).
- `artifacts/scripts/hyperv/reconcile-host-nat.ps1:1–6` — still `param($SwitchName, $HostIp,
  $PrefixCidr, $NatName)` (4 params, one switch). Passing five args, or the documented order,
  still breaks the `vm start` repair path (§11:6 calls it on every start).
- The fix log claims "M5 (reconcile-host-nat 4-arg contract)" — no such text exists anywhere
  (checked §04, §11, §20; §20:95 also calls it with no args listed). **Unchanged from audit.**

### M7 — sync metadata block contract (NOT-FIXED)
- `ASB-SPEC-12-repo-sync.md:9–10` — unchanged: "`is_git_repo`, `is_dirty`, `origin`, `head`,
  `branch`, `snapshot_commit` (export side also emits bundle path facts via argv contract)".
- `artifacts/scripts/guest/export-repo-bundle.sh:135–141` — still emits
  `branch=/head=/snapshot=/origin=/repo=/bundle=` (no `is_git_repo`, no `is_dirty`, key is
  `snapshot` not `snapshot_commit`, and the facts are stdout KEY=VALUEs, not argv).
- No per-script key enumeration was added anywhere in §12. **Unchanged from audit.**

### M13 — §17 command tree missing contractual flags (NOT-FIXED)
- `ASB-SPEC-17-cli.md:10` — `asb vm delete [<id>] [--force] [--delete-disk]` — `--forget` still
  absent (contracted at §15:63, §22:94 e2e `vm delete --forget`).
- `ASB-SPEC-17-cli.md:13` — `asb vm resize [<id>] [--cpus] [--memory] [--disk]` —
  `--workspace-disk` still absent (contracted at §01:109/131, §03:99, §15:44, §22:94).
- `ASB-SPEC-17-cli.md:16` — `asb vm sync push|pull [<id>] [--force] [--full]` — `-w <name>`
  still absent (§12:86 makes it the workspace selector).

### M17 — sync scripts' user + invocation shape unpinned (NOT-FIXED)
- `ASB-SPEC-12-repo-sync.md:15` — heading still "Export (source side, in-guest **root/agent per
  direction**)" with nothing deciding which is which.
- No text anywhere in §12 pins the four sync scripts to the agent user or to shape 2
  (grep for "shape 2", "agent user", "direct-agent" over §12: zero hits). An implementer can
  still route them through shape 1 (`sudo`) and break WIP replay/ownership. The fix log claims
  "M17 (sync scripts run as AGENT user, shape 2, pinned in §12)" — not present.

### M22 — legacy-template guard + undefined sentinel (NOT-FIXED)
- `ASB-SPEC-07-gateway.md:17–19` — byte-identical to the audit citation: "Legacy-template guard:
  … probe: `sudo grep -qF -- "!allowlist" /etc/squid/squid.conf`".
- `!allowlist` still appears nowhere in `artifacts/gateway-template.user-data.yaml.template`
  (its squid.conf carries only the two `include` lines) nor in §01/§06. "Legacy" is still
  history language. The fix log does not mention M22 at all (its "M22" bullet describes the
  host-pull-path fix, which is m22).

### m2 — garbled preflight 6 sentence (NOT-FIXED)
- `ASB-SPEC-10-create-pipeline.md:29–31` — "none → create a new one. **There is no Adoption is
  always implicit**; a brand-new disk…" — unchanged. The fix log claims m2 fixed; it is not.

### m18 — binding field names §14 vs §23 (NOT-FIXED)
- `ASB-SPEC-14-secrets.md:17` — `{logicalName, headerName, targetHostPattern, targetPort?, …}`.
- `ASB-SPEC-23-first-run-and-outputs.md:80–82` — `{"targetHostPattern":…, "header":"…", …}` —
  `header` ≠ `headerName`, still no mapping documented.

### m21 — checkout-host-state.sh self-description (NOT-FIXED)
- `ASB-SPEC-12-repo-sync.md:31` — still "the **non-destructive**-tree reshape variant".
- `artifacts/scripts/guest/checkout-host-state.sh:3` — still "the **DESTRUCTIVE** step". (The
  script is right; §12 was not reworded.)

### m23 — not-Ready gate forceability (NOT-FIXED)
- `ASB-SPEC-12-repo-sync.md:38–40` — gates "refuse without `--force`" still include "not-Ready
  state", though a non-Ready sandbox cannot pass the reachability probe (§12:37).
- `ASB-SPEC-22-testing.md:32` — gate table still "dirty/diverged/origin-mismatch/not-ready ×
  force/full".

### m24 — "OLD broken installer" history in artifact (NOT-FIXED)
- `artifacts/scripts/guest/checkout-host-state.sh:66` — "self-heals a sandbox created by the
  **OLD broken installer**" — unchanged.

### m25 — `/data/workspace/sandbox` staging layout undocumented (NOT-FIXED)
- `artifacts/shared/asb-sql.sh:25–34` — still stages helpers into the literal
  `/data/workspace/sandbox` subdir; `ASB-SPEC-08-sandbox-config.md` documents nothing about the
  fixed layout (§08's SQL section is lines 72–79). The path is also absent from §01.

### m26 — egress boot-order PoC note (NOT-FIXED)
- `ASB-SPEC-20-poc.md` P7 (lines 109–118) — no note about the egress NIC needing to boot before
  the vSwitch exists / `optional: true` consideration. (Advisory finding.)

### m27 — P8 `''` sentinel note (NOT-FIXED)
- `ASB-SPEC-20-poc.md:121–125` — P8's invocation still ends with a bare `''` for
  `HostServiceTcpPortsCsv` with no sentence explaining the empty-argv sentinel is deliberate.

### m28 — Python-stdin row unexercised note (NOT-FIXED)
- `ASB-SPEC-22-testing.md:36` — row unchanged; §09:46 keeps the "future helpers" framing but the
  suggested note was not added. (Trivial.)

### m29 — LISTEN marker underspecified (NOT-FIXED)
- `ASB-SPEC-07-gateway.md:102` — still "stdout contains a LISTEN marker on 3128" with no
  definition of what constitutes the marker.

### m30 — gateway-disk headroom traceability (NOT-FIXED)
- `ASB-SPEC-01-constants.md:97` — "2500 MB reserved for OS+journal etc." with no
  "(measured ≈2.3 GB …)" note. (The template still says "2.3 GB base",
  gateway-template:197.)

---

## Detailed evidence — PARTIAL

### C1 — PARTIAL
Fixed core: `ASB-SPEC-06-cloud-init-templates.md` is now a real, distinct spec (md5
`4c30faa422ad2bd83bf06cccff9eb4c5` vs §03 `24eaf6fe441711bc5334e7208ba4908b`) listing the two
templates, the `{{include:shared/<file>}}` regex/indent/empty-line/trailing-drop/missing-include
contract (§06:23–29), the `{{ASB_HOST_SSH_PUBKEY}}` substitution (§06:11–16), both template
summaries, and the render sequence; §00:55 map row now says "two cloud-init templates"; §22:42's
expander test row is now backed by §06.
Residuals:
1. `ASB-SPEC-22-testing.md:56` — "**Template expansion** | real embedded templates × real
   expander → render **all three templates**" — there are exactly two templates (the audit's own
   C1 evidence cited this line; it was not corrected).
2. **Fix-introduced staleness (R1):** the restored §06 misnames two artifact values —
   `ASB-SPEC-06-cloud-init-templates.md:51` says the file is `/etc/profile.d/asb-sbx-env.sh` and
   :54 says the constant is `ASB_SANDBOX=true`, but the artifact
   (`artifacts/sandbox-template.user-data.yaml.template:52`, `:77`) actually writes
   `/etc/profile.d/asb-env.sh` and `export VM_SANDBOX=true`. A builder reconciling the new spec
   summary against the template hits a name mismatch on both.

### M1 — PARTIAL
`ASB-SPEC-01-constants.md` — the pentest sizing row is gone (VM-defaults table :104–111 is now
uniform: sandbox template 2/2G/15G, gateway template 2/2G/8G). But the second cited line survives
reworded only cosmetically: `ASB-SPEC-01-constants.md:132` still reads "`--disk` shrink vs the
**VARIANT** template disk baseline is refused". No variant system exists (§06:91–93: "No pentest
variant exists; `imageVariant` does not exist"). Suggested fix was "the sandbox template disk
baseline (15G)". §10:33 and §22:33 use the correct 15G phrasing; §01 alone carries the orphaned
word "VARIANT".

### M6 — PARTIAL
`ASB-SPEC-10-create-pipeline.md:63` now says "agent `install` + `health` DEFERRED to the first
`vm run`", :76–79's ordering note agrees, and `ASB-SPEC-12-repo-sync.md:74–75` says "agent
`install` + `health` are NOT run here (deferred to the next `vm run`, matching create's
`workspace` step)". But the M6 fix changed the design without sweeping all surfaces:
**R2 — fix-introduced contradiction:** `ASB-SPEC-15-verbs-core.md:87` (`vm workspace new`)
still says "Provisions per §repo-sync (mkdir + agent-home + implicit repo source + agent config
seed **+ install + health**) and records it" — which now contradicts §12:74–75 ("NOT run here")
and §10:63. Before the fix §15 and §12 agreed; after it they disagree. An implementer of
`vm workspace new` reading §15 will run install+health where the system says to defer.

### M11 — PARTIAL
`ASB-SPEC-03-vm-factory.md:34–35` (rebuild step 3b) still instructs the CLI to "create
differencing VHDX from the base image … (`New-VHD -Differencing -ParentPath <base.vhdx> -Path
<template.vhdx> -SizeBytes <spec disk>`)" while 3c (:36–41) still lists "differencing VHDX
(`New-VHD -Differencing`, size ≥ parent)" among build-template.ps1's one-invocation actions —
the same double-creation contradiction the audit described (the script,
`build-template.ps1:24`, creates the VHDX). Mitigation added by the C5 fix: §03:93–94 now states
"These numbered build/clone sequences describe WHAT the scripts do (narrative); the scripts are
authoritative for HOW", which reduces but does not eliminate the risk — steps 3a/3b/3c still
read as sequential CLI actions, and a literal implementer who performs 3b then calls the script
hits `New-VHD` throwing on the existing file. The suggested fix (strike the cmdlet from 3b, keep
the path statements) was not applied. The same narrative-vs-script tension exists at §03:67
(clone step 1) vs `create-vm.ps1:47–55`.

### M12 — PARTIAL
`ASB-SPEC-00-overview.md:20` now lists `vm status` in the core verb list. But the §17 command
tree — `ASB-SPEC-17-cli.md:5–19` — still has no `asb vm status [<id>]` line (grep for "status"
over the tree returns nothing), even though §15:75–82 defines the verb and §07:107–108, §11:10,
§22:95 depend on it. The fix log claims "M12 (vm status in §00 + §17 tree)"; only half landed.

### M18 — PARTIAL
Swept correctly: the external-topology rationale block is gone from
`apply-egress-masquerade.sh` (no "external"/"corporate LAN" text remains); the gateway template's
"DELIBERATE reversal of the prior approach" and "previous round-13 config carried `cache deny
all`" passages are rewritten; "previously ran with no CA config" became "would otherwise run with
no CA config"; poc-1-provision.ps1, "ASB template tests", `vm proxy-ui`/`vm logs` references are
gone; numeric step references fixed in `apply-egress-masquerade.sh:5` (now "create step
`gateway-network`"), `apply-firewall.ps1:1` ("create step `firewall`"), `ensure-network.ps1:2`
("(step `network`)"), `teardown-sandbox.ps1:1` ("the delete flow's VM+switch teardown").
Residuals in `artifacts/gateway-template.user-data.yaml.template`:
- :114 — "The **round-13** defaults (5 / 4MB / 4MB) bottlenecked cert minting under load" (history).
- :325 — "hardcoding `-o eth0` (the **old round-12 rule**)" (history).
- :327 — "applied POST-CLONE by ASB-SPEC §create-pipeline **step 6**" — a numeric step reference;
  the step's stable ID is `gateway-network` (§10:57). This is exactly the class §21's
  "zero numeric step references remain" claim covers, and the fix log asserts "round-12/13 …
  all gone".

### M25 — PARTIAL
The install/health equivalence now genuinely holds (both §10:63 and §12:70–78 defer), and §10:63
carries the ssh-key/config block. But the audit's alternative ("annotate it as create-only") was
not taken: `ASB-SPEC-12-repo-sync.md:77–78` still asserts "(Create's `workspace` step also
provisions the default workspace **the same way**…)" while the host-key-ensure +
`~/.ssh/config`-block sub-step (:63 of §10) appears nowhere in §12's provision list and is not
marked create-only. The asserted equivalence remains inexact.

### m15 — PARTIAL
`ASB-SPEC-22-testing.md:87–88` now resolves the fixture question ("The secrets suite needs its
own small sandbox fixture (the in-guest curl verification requires a running pair)"), but the
suite-selection list at :83 still reads `-suite=core|network|sync|mount|lifecycle|full` —
`secrets` is still not selectable, so the suite at :100–106 has no entry point. The heading at
:100 ("no shared fixture needed") remains, now reading as consistent only under a charitable
"no *shared* fixture" parse.

---

## Fix-introduced staleness (cross-cutting)

1. **R1 (under C1)** — `ASB-SPEC-06-cloud-init-templates.md:51,54` vs
   `artifacts/sandbox-template.user-data.yaml.template:52,77`: env-file name
   (`asb-sbx-env.sh` vs `asb-env.sh`) and constant name (`ASB_SANDBOX=true` vs `VM_SANDBOX=true`)
   disagree. The restored spec's summary is authoritative prose; the artifact is the thing that
   runs. One of the two must move.
2. **R2 (under M6)** — `ASB-SPEC-15-verbs-core.md:87` ("+ install + health") vs
   `ASB-SPEC-12-repo-sync.md:74–75` ("NOT run here… deferred"). The deferral design was applied
   to §10/§12 but §15 was left on the pre-fix behavior.

No other new breakage was found: all §-references introduced by the fixes resolve (§06
references from §03:23/§22:42, §23 references from §22:86/§00:84, step IDs `gateway-network`/
`firewall`/`network` in the fixed artifacts); script-arg counts match for every invocation the
fixes touched (create-vm 10/10, build-template 7/7, ensure-network 5/5, apply-firewall 8/8 in
§10:62); and the escaper change is consistently present in all three places plus the test row.

## Observations (outside the audit's finding set, not counted)

- `artifacts/sandbox-template.user-data.yaml.template:94` still says "the **mitmproxy** CA" —
  same old-source-name class as M19 (the gateway CA is baked by Squid, not mitmproxy). Not one of
  the five identifiers M19 listed, so M19 stands as FIXED; worth sweeping with any future pass.
- `ASB-SPEC-04-network-model.md:53` gives `apply-egress-masquerade.sh` two args
  (`<egressMAC> <gatewayPrivnetIp?>`) while the script (`apply-egress-masquerade.sh:10–12`) and
  §10:58 both use one (`<egressMAC>`). Pre-existing, unflagged by the audit; same bug class as M5.

## Bottom line

All 7 criticals are substantively resolved (C1 has two residuals worth a 10-minute cleanup, one
of them newly introduced). The majors and minors are ~65% landed. The outstanding NOT-FIXED set
is heavily concentrated in two clusters: (a) **§17 tree omissions + §04 reconcile args** (M5,
M12-half, M13) — cheap, mechanical, and they sit on the CLI-shell build path; and (b) an
**incomplete artifact/spec sweep** (M7, M17, M18 residuals, m2, m18, m21, m23, m24–m30) — mostly
clarity, but M7 and M17 are contract-definition gaps a sync implementer would hit. The fix log's
claims are accurate for C1–C7 but overstate several majors/minors (M5, M7, M13, M17, m2, m15,
m18, m21 are claimed fixed and are not). Go/no-go: no-go as-is for the CLI/sync surfaces until
M5/M7/M13/M17 and the two R-items land; everything else can ride along in the same editing pass.
