# ASB Spec Package Audit

Auditor pass over `/data/plans/agent-sandbox/spec/` (24 spec files + README + all artifacts).
Every file was read in full; `.sh` files pass `bash -n`; all 12 `.ps1` parse clean under
PowerShell ([System.Management.Automation.Language.Parser]); both cloud-init templates are
valid YAML after token substitution and every `{{include:...}}` resolves to an existing file
under `artifacts/`. Findings below are the residual problems. Severity:
**Critical** = build-stopping, **Major** = will cause a wrong implementation, **Minor** = clarity.

`ASB-SPEC-21-changes.md` was treated as history and is cited only as evidence of intent.

---

## CRITICAL (build-stopping)

### C1. SPEC-06 does not exist — the file is a byte-identical duplicate of SPEC-03
- `ASB-SPEC-06-cloud-init-templates.md` == `ASB-SPEC-03-vm-factory.md` (md5 `886e850b9ab5949688166b3a2b7a835a` for both; `diff` = identical, including the title line "ASB-SPEC-03: VM Factory" at 06:1).
- What is lost: the entire **cloud-init template spec** — §00:55 maps 06 to "the three cloud-init templates: what's baked, include mechanism", §00:78–79 lists two templates, and multiple specs **depend on contracts that were only defined there**:
  - `ASB-SPEC-03-vm-factory.md:22–23` — hash input re-indents includes "per §cloud-init-templates".
  - `ASB-SPEC-22-testing.md:42` — unit-tests "template include expander | directive regex (own-line, indent re-applied, empty lines empty, trailing-newline dropped); missing include = error; nested indentation" — the regex/indent contract exists nowhere.
  - `ASB-SPEC-22-testing.md:56` — "real embedded templates × real expander → render all three templates" (there are two templates, and no expander contract).
- Also §00:55 says "**three** cloud-init templates" while the artifacts carry exactly **two** (`sandbox-template…`, `gateway-template…`).
- Fix: restore a real SPEC-06 that (a) lists the two templates, (b) defines the `{{include:shared/<file>}}` directive regex, own-line rule, indent re-application, empty-line handling, trailing-newline handling, missing-include error, and (c) defines the `{{ASB_HOST_SSH_PUBKEY}}` substitution (currently documented only obliquely in §03 and the gateway template comment). Correct §00:55 "three" → "two".

### C2. Sandbox template does not seed the host SSH public key — template build and per-sandbox config pushes cannot authenticate
- `artifacts/gateway-template.user-data.yaml.template:3–11` has `users[0].ssh_authorized_keys: [{{ASB_HOST_SSH_PUBKEY}}]`.
- `artifacts/sandbox-template.user-data.yaml.template:2–8` defines the `agent` user with **no `ssh_authorized_keys`** and the token `{{ASB_HOST_SSH_PUBKEY}}` appears **nowhere** in the file.
- Contracts broken:
  - `ASB-SPEC-03-vm-factory.md:23–27` — the content hash substitutes `{{ASB_HOST_SSH_PUBKEY}}` in "**the templates**" (both); if the sandbox template has no token, its hash silently never varies with the host key and the substitution contract is unimplementable as stated for the sandbox image.
  - `ASB-SPEC-03-vm-factory.md:44–45` (step `ssh-wait`) — "the template seeds the host's CLI-managed public key into the user" for both templates; without it, template-build SSH to the sandbox template fails and the build can never complete the `cloud-init` wait (§03:48).
  - `ASB-SPEC-10-create-pipeline.md:60` — step `sandbox-config` pushes proxy env/netplan/CA over SSH **before** step `workspace` (the only step that installs `authorized_keys`, §10:63, §09:21–23). The gateway gets away with this only because its template bakes the key; the sandbox does not.
- Fix: add the same `ssh_authorized_keys: [{{ASB_HOST_SSH_PUBKEY}}]` block (and the explanatory comment) to the sandbox template's `agent` user.

### C3. PowerShell runner escaper: `$` is not a trigger character, so bareword args are variable/subexpression-expanded
- Rule (identical in three places): `ASB-SPEC-05-hyperv-firewall.md:9`, `ASB-SPEC-17-cli.md:59`, `ASB-SPEC-22-testing.md:34` — "bare token (no whitespace `'` `"` `` ` `` `,` `;`) → verbatim".
- `$` (and therefore `$var` and `$(...)`) is not in the trigger set. Verified against real pwsh:
  - `& { param($a) … } -- 'C:\repos\asb$(whoami)'` → received as **`C:\repos\asbagent`** (subexpression expanded, output truncated).
  - A bareword containing `;` unquoted arrives truncated (`a;b` → `a`), confirming the quoted set matters — `$` is the missing member of the same family.
- Any positional arg that is "clean" per the rule but contains `$` (host paths like `C:\repos\asb$(build)`, `my$name`, GUIDs are fine but dollar paths are legal on Windows) silently corrupts the command the script receives — the exact failure class the escaper exists to prevent.
- Fix: add `$` to the trigger set in all three specs (quote anything containing `$`, whitespace, `'`, `"`, backtick, `,`, `;`), and update the §22 escaper test table row.

### C4. `create-vm.ps1` never starts the VM, while both specs say the one invocation covers "the whole clone sequence + start"
- `artifacts/scripts/hyperv/create-vm.ps1` — no `Start-VM` anywhere (ends at `Enable-VMIntegrationService … -TimeSync`, line 87).
- `ASB-SPEC-03-vm-factory.md:80–81` — "Embedded scripts: `artifacts/scripts/hyperv/create-vm.ps1` (the whole clone sequence **+ start**, one invocation)".
- `ASB-SPEC-03-vm-factory.md:76` (clone step 5) and `ASB-SPEC-10-create-pipeline.md:56` (step `clone` "start both") — the start is required for the seedless cloud-init probe and every later step.
- Fix: either add `Start-VM -Name $VmName` to the script (and a Running-wait contract), or correct §03:80/§10 to state the CLI calls `Start-VM` separately. Given §03:107's 300 s start timeout is a lifecycle operation, pin which layer owns it.

### C5. PoC P2's `create-vm.ps1` invocation shape contradicts the script's `param()` block
- `ASB-SPEC-20-poc.md:51` — `create-vm.ps1 poc-clone <template.vhdx> <clone.vhdx> <size> 2G 2 "Default Switch" "" ""` (9 values).
- `artifacts/scripts/hyperv/create-vm.ps1:28–39` — `param($VmName, $Differencing, $ParentVhdxPath, $VhdxPath, $SizeBytes, $MemoryBytes, $CpuCount, $DefaultSwitchName, $InternalSwitchName, $ExtraSwitchNames)` (10 params, `$2` is the `"true"/"false"` differencing flag).
- As written, `Differencing` binds to `template.vhdx` (≠ `"true"`) so the script takes the **full-copy** branch, `ParentVhdxPath` binds `clone.vhdx`, `VhdxPath` binds the size value, etc. — the PoC that validates the differencing-clone design actually runs the copy path with garbage paths.
- Fix: P2 invocation must be `create-vm.ps1 poc-clone true <template.vhdx> <clone.vhdx> <size> 2G 2 "Default Switch" "" ""`. No spec outside P2 documents the `create-vm.ps1` arg order at all (see M10) — add the canonical arg list to §03.

### C6. `vm start` step 2 requires a warm-path lockdown reconcile that §05 explicitly abolished
- `ASB-SPEC-11-warm-run.md:6–7` — "Host-vNIC lockdown guard (§hyperv-firewall reconcile): drift+ports → elevated re-apply; ElevationRequired → hard-stop (exit 5…)".
- `ASB-SPEC-05-hyperv-firewall.md:57–59` — "There is NO warm-path reconcile: every address in the rule set is a CLI-owned constant; nothing drifts." The "host-vNIC drift guard" concept is the removed direct/hostAccess design (`ASB-SPEC-21-changes.md`, networking pass, item 1: "the entire host-vNIC drift guard … gone"; the sandbox Default-Switch lockdown is address-free).
- `ASB-SPEC-17-cli.md:33–34` — elevation matrix lists "warm-path lockdown re-applies (guard pre-checks…)" — same leftover; and there is no such guard to pre-check.
- Consequence: an implementer of `vm start` builds an unelevated drift-detection pass, a `HostVnicIpApplied`-style state concept, and an exit-5 hard-stop path for a guard that §05 says cannot exist. Fix: replace §11 step 2 with the real warm-path need — the **hostServices reconcile** (§11 step 3 already covers it; deduplicate) — and strike "warm-path lockdown re-applies" from §17's elevated list (or reduce it to "hostServices-driven `apply-firewall.ps1` re-run").

### C7. The apply-firewall re-run elevation contract is unimplementable as sequenced in §11
- `ASB-SPEC-11-warm-run.md:39–41` — "hostServices reconcile: resolved set ≠ persisted set → **elevated** full re-run of `apply-firewall.ps1` …; unelevated → skip + keep persisted set" — but this check sits inside `vm run`'s warm-refresh block (step 3), *after* `vm run` has already started the VMs (steps 2+). §11 gives `run` no elevation pre-check, while §17:33–35 says only `new`/`delete`/`build` are elevated verbs and run/start are "normally unelevated and only hard-stop with exit 5 when an elevated repair is needed".
- Net: whether a hostServices change mid-run is applied, skipped, or hard-stops depends on ordering the spec never states (reconcile before VM start? before the firewall step? after?). `ASB-SPEC-13-config-and-agents.md:62` says "Changes take effect next `vm run` (allowlist recompute + egress lockdown re-apply; elevated pre-flight per §warm-run)" — but §warm-run contains no such pre-flight ordering.
- Fix: pin the sequence in §11 (e.g. step 2 = evaluate hostServices drift; if drift and unelevated → print remediation + exit 5 **before starting VMs**; if drift and elevated → re-run `apply-firewall.ps1` then continue), and align §13's pointer.

---

## MAJOR (would cause wrong implementation)

### M1. §01 still carries the dropped pentest variant
- `ASB-SPEC-01-constants.md:108` — "Pentest template sizing | mem 8G / disk 30G (variant-aware grow-only baseline)".
- `ASB-SPEC-01-constants.md:130` — "`--disk` shrink vs the **VARIANT** template disk baseline is refused".
- The pentest template and `imageVariant` were dropped (`ASB-SPEC-21-changes.md`, "Drop the pentest template + imageVariant"; §02:136–137 "one template each; `profile.json` carries no `imageVariant`"); §10:33 and §22:33 both use the uniform 15G sandbox-template baseline. `artifacts/` contains exactly two templates. Fix: delete the pentest row; reword §01:130 to "the sandbox template disk baseline (15G)".

### M2. §01 and §02 disagree on where the host SSH key lives — the template content hash depends on it
- `ASB-SPEC-01-constants.md:155` — "host SSH key | `~/.ssh/id_ed25519[.pub]` (generated if absent)".
- `ASB-SPEC-02-host-layout.md:26` — "`ssh/ id_ed25519(.pub)? # CLI-managed key (fallback: ~/.ssh/id_ed25519)`".
- `ASB-SPEC-09-guest-channel.md:17–20` — "CLI-managed key at `~/.asb/ssh/id_ed25519` (+`.pub`), generated on first use … Fall back to an existing `~/.ssh/id_ed25519|id_rsa|id_ecdsa`".
- §03:24's template hash substitutes "the host's CLI-managed ed25519 public key" — which file is authoritative decides whether `vm build` rebuilds. Two of three specs say `~/.asb/ssh/id_ed25519` (with a fallback), §01 says `~/.ssh/id_ed25519`. Also §09's fallback list includes id_rsa/id_ecdsa while the hash contract (§03:24) says "ed25519 public key" — an RSA fallback key cannot feed the ed25519 substitution. Fix: §01 row → `~/.asb/ssh/id_ed25519[.pub]`; state the fallback's interaction with the hash (e.g. fallback keys are used for connections but never for the template token, or only an ed25519 key may be substituted).

### M3. §22 unit tier still tests a 3-layer config merge that §13 abolished
- `ASB-SPEC-22-testing.md:27` — "`internal/config` merge | deep-merge semantics: scalar/whole-array replacement (not concat), object recursion; 3-layer precedence; local-profile-wins-over-builtin; missing base → empty".
- `ASB-SPEC-13-config-and-agents.md:6–7` — "there are NO defaults layer, NO local overrides, NO merging — a single profile and a single agent are each used as-is" (also §21 "Profiles simplified" dropping the defaults/local layers).
- Implementing to §22 produces the deleted 3-layer system. Fix: replace the row with single-profile loading/validation tests (ports.json + profile.json parse, `injectGitCredentials`, hostService validation).

### M4. Egress netplan YAML shape is invalid netplan (breaks the "byte-exact shapes" contract)
- `ASB-SPEC-04-network-model.md:39` — "`nameservers: [1.1.1.1, 8.8.8.8]`" directly under the interface. Netplan requires `nameservers: {addresses: [...]}`; the bare-list form is a schema error and `netplan apply` would fail (in a detached apply, where the failure is only seen via the route-settle poll).
- Same line block also omits the `match: macaddress`/`set-name` preamble that §04:29–30 declares for **all** shapes ("Byte-exact YAML shapes (interface name, then `match: macaddress…`, `set-name: <name>`)") — the egress snippet shows neither.
- Fix: render the egress shape with `match`/`set-name` and `nameservers: {addresses: [1.1.1.1, 8.8.8.8]}` (the privnet shape at §04:33–36 uses the correct map form).

### M5. `reconcile-host-nat.ps1` arg contract mismatch ("<same args>")
- `ASB-SPEC-04-network-model.md:84` — "`reconcile-host-nat.ps1 <same args>`" where `<same args>` refers to `ensure-network.ps1`'s five args (`<privateSwitch> <egressSwitch> <hostIp> <cidr> <natName>`, §04:83).
- Script (`artifacts/scripts/hyperv/reconcile-host-nat.ps1:1–6`) takes **four** params in a different order: `$SwitchName, $HostIp, $PrefixCidr, $NatName` (one switch — there is nothing to reconcile on the private switch).
- `ASB-SPEC-11-warm-run.md:8` calls it on every `vm start` — the implementer passing five args (or the documented order) breaks the repair path. Fix: §04:84 → "`reconcile-host-nat.ps1 <switch> <hostIp> <cidr> <natName>` (egress switch only)".

### M6. Step `workspace` and the ordering rationale contradict each other about agent install/health
- `ASB-SPEC-10-create-pipeline.md:63` — step `workspace` actions: "… repo install … → **agent `install` (idempotent, proxy-aware)** → **`health` check** → seed agent `config/`…".
- `ASB-SPEC-10-create-pipeline.md:76–78` — "Ordering note: `firewall` comes AFTER `bootstrap`/`workspace` on purpose — … **agent install/health run on the NEXT `vm run`**".
- These are mutually exclusive. §12:74–75 (workspace-new provision) and §11:48–49 (run step 6) both run install+health, so the mechanism exists; the question is whether create runs it through the privnet permit-all window or defers. Fix: pick one (deferring matches the stated rationale and §22 e2e "vm run launches the default workspace's agent (claude --version health then run)"), and correct §10:63 to "seed agent `config/`; install+health deferred to first `vm run`".

### M7. Sync metadata block contract does not match `export-repo-bundle.sh`'s output
- `ASB-SPEC-12-repo-sync.md:9–10` — block keys: `is_git_repo, is_dirty, origin, head, branch, snapshot_commit` ("export side also emits bundle path facts via argv contract").
- `artifacts/scripts/guest/export-repo-bundle.sh:135–141` emits: `branch=`, `head=`, `snapshot=` (not `snapshot_commit`), `origin=`, `repo=`, `bundle=` — **no** `is_git_repo`, **no** `is_dirty` (an export-side repo is by definition a repo; dirtiness is the snapshot≠head fact).
- The parser implementer must guess key names per direction. Fix: §12 metadata section should enumerate per-script blocks: `inspect-repo.sh` → the six documented keys; `export-repo-bundle.sh` → `branch/head/snapshot/origin/repo/bundle`; drop "argv contract" phrasing for the bundle facts (they are stdout KEY=VALUEs).

### M8. `install-repo-bundle.sh` rationale cites a `ubuntu` transfer user that does not exist
- `artifacts/scripts/guest/install-repo-bundle.sh:23–26` — "The bundle file … is owned by the `ubuntu` transfer user … the `agent` user this script runs as cannot delete it directly".
- `ASB-SPEC-01-constants.md:31` / `ASB-SPEC-09-guest-channel.md:9` — the SSH/sudo user is `agent` on BOTH VMs; `ASB-SPEC-21-changes.md` records "no `ubuntu` user (one SSH user everywhere)". Staged pushes land in `/tmp/asb-push-<hex>` owned by `agent` (§09:66), so agent *can* `rm` it — the stated EPERM rationale is false (harmless, but it documents a wrong permission model and is leftover history).
- Fix: rewrite the note (bundle removed post-install by a separate `sudo rm -f` decoupled from the exit path — keep that part; drop the ubuntu/EPERM rationale).

### M9. `prepare-workspace-disk.sh` has a 6th arg and a "macOS rootfs mode" that no spec knows about
- `artifacts/scripts/guest/prepare-workspace-disk.sh:44–46` — `$6 use_data_disk` ("disk"|"rootfs"); `:82–86` — "rootfs mode (**macOS**): no dedicated data disk…".
- `ASB-SPEC-08-sandbox-config.md:58–60` documents exactly five args; §00:27 is Windows-only (no macOS exists in this product); no spec ever passes `$6` (fine — it defaults — but the mode is dead, undocumented code whose only effect is to skip the mount/format/resize steps).
- Also the header comment says "Positional arguments (all required)" for $1–$5 then adds optional $6 — the §09:101 invariant "every in-guest script is parameterized positionally" is satisfied, but the artifact/arg-count drift is exactly the class of bug this audit is for. Fix: delete `$6`/rootfs mode (or document it in §08), and add the missing grow-only `resize2fs` note to §08's step list (the script's step 3b at :92–97 implements §03:92–95 / §15:49 but §08's numbered list stops at "chown agent on all paths" — add the resize step there).

### M10. `create-vm.ps1`'s argument list is defined nowhere outside the (broken) PoC
- §03:80 says the script exists and what it does; §10:56 says the clone step uses it; but **no spec** gives its 10-positional contract (`VmName Differencing ParentVhdxPath VhdxPath SizeBytes MemoryBytes CpuCount DefaultSwitchName InternalSwitchName ExtraSwitchNames`). The only invocation sample is P2 (C5, wrong). Also §03:67–68 (clone step 1) tells the CLI to run `New-VHD -Differencing` itself, while the script (create-vm.ps1:47–55) creates the same VHDX — a second creation on the same path fails; the script is authoritative (P2/P9 drive it), so §03 step 1 must be re-attributed ("done inside create-vm.ps1"). Fix: document the arg list in §03 (or §04's script table) and fix §03 clone step 1.

### M11. `build-template.ps1` double-creates the template differencing VHDX
- `ASB-SPEC-03-vm-factory.md:34–35` (step `disk`) — CLI "create[s] differencing VHDX from the base image … (`New-VHD -Differencing -ParentPath …`)".
- `artifacts/scripts/hyperv/build-template.ps1:24` — the script itself runs `New-VHD -Differencing -ParentPath $BaseVhdx -Path $TemplateVhdx -SizeBytes $SizeBytes`.
- If the CLI performs §03 3b and then calls the script (§03 3c), the second `New-VHD` throws (file exists) — and §03 3c even lists "differencing VHDX (`New-VHD -Differencing`, size ≥ parent)" among the script's one-invocation actions, contradicting 3b. Fix: strike the VHDX creation from §03 3b (CLI only computes paths/hash; the script owns VHDX+VM creation), keeping §03 3b's path/location statements.

### M12. `vm status` is missing from the command surface in §00 and §17
- Defined at `ASB-SPEC-15-verbs-core.md:77–82`; referenced by `ASB-SPEC-07-gateway.md:107`, `ASB-SPEC-11-warm-run.md:11`, and the e2e network suite (`ASB-SPEC-22-testing.md:92`). `ASB-SPEC-21-changes.md` (consistency pass) claims it was "added to §15 … + §17 tree" — the §17 tree (`ASB-SPEC-17-cli.md:5–19`) has **no** `vm status` line and §00:19–23's verb list omits it.
- Fix: add `asb vm status [<id>]` to the §17 tree and to §00's core verb list.

### M13. §17 command tree is missing flags that other specs make contractual
- `ASB-SPEC-17-cli.md:13` — `asb vm resize [<id>] [--cpus] [--memory] [--disk]` — **`--workspace-disk` missing** (contracted in §01:129–131, §03:89, §15:44, §02 schema `workspaceDiskBytes`, §21).
- `ASB-SPEC-17-cli.md:10` — `vm delete [<id>] [--force] [--delete-disk]` — **`--forget` missing** (§15:65, §23:132, §22:91 e2e assert it).
- `ASB-SPEC-17-cli.md:16` — `vm sync push|pull [<id>] [--force] [--full]` — **`-w <name>` missing** (§12:85 makes it the workspace selector).
- Fix: add the three flags to the tree.

### M14. `networkAllow` shape is an object of groups; every consumer treats it as a flat entry list
- `ASB-SPEC-13-config-and-agents.md:46` — `"networkAllow": { "group": ["host", "*.host.com", "host:8443"] }` (a JSON **object** keyed by group name).
- Consumers: §13:72–73 union "the sandbox's ONE profile's `networkAllow` groups"; §07:33–34 "defaults ∪ the sandbox profile `networkAllow` ∪ host-service entries → trim/distinct/sort" (flat entries); §07:39 "default group always rendered first, then explicit ports ascending" (port groups, not config groups). Nothing defines: the meaning of the object key, ordering across multiple keys, whether a key is a label or a port group, or merge/duplicate rules across keys.
- Fix: define the semantics — either make `networkAllow` a plain array of entries (`{"networkAllow": ["host", …]}`) or specify key semantics (label only; union across keys; entries pooled then port-grouped as §07 says). Update §23:14 seeded `ports.json` accordingly (it seeds `"networkAllow": {}` — an object; if the shape becomes an array it must be `[]`).

### M15. Secrets: preset scope, binding-metadata storage, and `credentialKey` are undefined
- `ASB-SPEC-14-secrets.md:24–28` — `vm secret add claude` / `add gh` carry **no scope argument**; §14:6 says scope is `_global` or a sandbox id. Are presets global-only? Can they target a sandbox (`vm secret add <id> claude`)? §14:51's hint ("applies to every sandbox on next run/new") implies global — state it.
- §14:55 — `remove` "deletes the value file + **any binding metadata**" — where does binding metadata live (a sidecar JSON per logical? inside `.bin`? state-only)? §14:19 says bindings are "snapshot … in the global store metadata" but no file format is given anywhere.
- §14:17 binding record has `credentialKey` but the store layout is `<logical>.bin` (§01:150, §14:5) — the logicalName↔credentialKey relationship (same? alias?) is undefined; §23:77–83's `--json` output has no credentialKey either.
- Fix: pin the store sidecar schema (e.g. `<logical>.json` next to `.bin` holding the binding list), define preset scope rules, and define `credentialKey` (or drop the field).

### M16. `state.security.secretsHash` and `state.hostServices` have no writer
- `ASB-SPEC-02-host-layout.md:87,91` define both; readers: §11:37 (secrets hash gate), §11:39 (hostServices reconcile), §02:90 ("read by the firewall (per-port allows) and the gateway"), §23:65 (`vm list --json`).
- §10's step table stamps `security.caFingerprint` (checkpoint row, :55), `config.sizing`, `refresh.*` — but **never** `security.secretsHash` (the `gateway-proxy` step pushes the secret include and should stamp the canonical hash from §14:39–43) and never `hostServices` (the create context carries HostServices, §10:100, but no step is said to persist it; `vm list`/`vm run`'s reconcile then compare against an always-empty snapshot, making every run think hostServices drifted).
- Fix: §10 step `gateway-proxy` gains "stamp `security.secretsHash`"; the `network` or `ca` checkpoint row gains "stamp `hostServices` snapshot"; state the same for the §11 reconcile writer after a successful elevated re-run.

### M17. Guest sync scripts' user + invocation shape are unpinned
- §09:42–46 defines four shapes; §09:43 names only `prepare-workspace-disk.sh` / `apply-egress-masquerade.sh` as shape-1 users. For the four sync scripts §12:16 says "in-guest **root/agent per direction**" — which is which?
- Necessaries (derivable but not stated): `inspect-repo.sh`, `export-repo-bundle.sh`, `install-repo-bundle.sh`, `checkout-host-state.sh` must run as **agent** (shape 2/direct-agent variant, §09:51–53) — the workspace is agent-owned and the sentinel identity must be the agent's; none needs root. As specified, an implementer could run them via shape 1 (`sudo`) and break WIP replay/ownership.
- Fix: §12 Transport section should pin per script: "inspect/export/install/checkout — agent user, shape 2 (direct-agent argv or base64-wrapped)". The export script's own header (:53–54) hints shape 3 via "GuestShell.WrapScriptWithArgs" (also source leakage — see M18).

### M18. Artifacts carry removed-design history and stale cross-references
- `artifacts/scripts/guest/apply-egress-masquerade.sh:67–76` — a whole block describing "Under the **`external` topology** … bridged onto the operator's real corporate LAN" — the external topology was removed (§01:66 "SINGLE (NAT…) — no `--network`/`--external-nic` flags"; §21 "Drop the external egress topology"). The rules themselves are still correct defense-in-depth; the rationale describes a topology that cannot exist and will mislead a reader auditing the security posture.
- `artifacts/sandbox-template.user-data.yaml.template:38,43,51,95,230` — five references to "**ASB-SPEC §proxy-config**" — no such spec id exists (the map, §00:57, has `sandbox-config`). A builder following these lands nowhere. Also :88–89 "…and so **previously** ran with no CA config at all" (history language).
- `artifacts/gateway-template.user-data.yaml.template:82–87` — "This is a **DELIBERATE reversal of the prior** 'inherit host resolv.conf' approach" (history); :110–115 "**round 13** … Reproduces the **retired** in-process addon's…"; :119–123 "round-13 defaults… bottlenecked"; :181–186 "The **previous** round-13 config carried `cache deny all`"; :331–334 "the old **round-12** rule"; :102 "validated by the round-13 PoC (**poc-1-provision.ps1 lines 196-247**)" — a file that does not exist in this package; :196 "ASB template tests" (none specified); :319 "the tail in **vm proxy-ui / vm logs --proxy**" — both verbs are gone (`vm logs` dropped, `vm proxy-ui` never existed in this set; the verb is `vm gateway logs`).
- Stale numeric step references (steps are stable string IDs per §10:44–46): `apply-egress-masquerade.sh:5` and `gateway-template…:334` "create **step 6**" (the step is `gateway-network`); `apply-firewall.ps1:1` "create **step 13**" (`firewall`); `ensure-network.ps1:2` "(**step 2**)" (`network`); `teardown-sandbox.ps1:1` "delete flow **steps 1-2**".
- §21 (2025-09-30 "Networking second pass") claims exactly this class of language was swept — these survived. Fix: rewrite each as current-design statements (per §05 §09 current facts) and replace step numbers with step IDs.

### M19. Old-source identifier leakage in guest scripts and template
- `artifacts/scripts/guest/checkout-host-state.sh:6` — "host-side **GitBundleService.ApplyBundleToHostAsync**"; `export-repo-bundle.sh:54` — "**GuestShell.WrapScriptWithArgs**"; `:91` — "**CreateSyncRefBundleAsync**"; `gateway-template…:235` — "**SquidAllowlistRenderer**"; `:297` — "**ICaInstaller**". These are identifiers of a codebase the spec package explicitly replaces (README: "built from DIRECTLY, with NO access to any prior codebase") — a builder cannot resolve them and they imply missing contracts. Fix: replace with the spec concepts (§12 bundle applier, §09 invocation shapes, §07 allowlist renderer, §07 CA install).

### M20. §16's description of `resolve-local-path.ps1` contradicts the script
- `ASB-SPEC-16-verbs-mount.md:21–22` — "`resolve-local-path.ps1` converts a host path to its `\\?\`-prefixed local device form (used for path resolution on the host side)".
- Script (`artifacts/scripts/windows/resolve-local-path.ps1:1–15`) — takes `$Remote` (a UNC) and prints the **LocalPath drive letter** from `Get-SmbMapping` (i.e. it is the `vm unmount` remote→drive lookup, per its own header :2–8).
- Fix: correct §16 (the script is the unmount-side lookup; there is no `\\?\` device-path helper in the package — if §16's mount flow needs one, that is a gap, but nothing else references `\\?\`).

### M21. `vm resize` (and start/stop) sit outside the elevation matrix though they drive admin-only Hyper-V cmdlets
- `ASB-SPEC-17-cli.md:33–35` — elevated: `new`, `delete`, `build` (+ warm-path lockdown re-applies); "Unelevated verbs: everything else (Get-VM reads, SSH, SFTP, SMB, config pushes)".
- `ASB-SPEC-15-verbs-core.md:44–53` — `vm resize` runs `Set-VMProcessor`/`Set-VMMemory`/`Resize-VHD` (§03:89–91), which require administrator (or Hyper-V Administrators) rights; §11:4/§15 stop/start run `Start-VM`/`Stop-VM` — same privilege class. The matrix marks them unelevated with no note.
- Fix: add `resize` to the elevated list (or state the Hyper-V Administrators-group alternative for start/stop/resize and probe it), otherwise the first unelevated `vm resize` fails with an access error the spec never anticipates.

### M22. §07's "legacy-template guard" defends against a template that cannot exist, and its sentinel is undefined
- `ASB-SPEC-07-gateway.md:17–19` — "Legacy-template guard: refuse pushing the include to a gateway whose squid.conf still carries its own http_access rules (probe: `sudo grep -qF -- \"!allowlist\" /etc/squid/squid.conf`; exit 0 = old-format config → fail…)".
- "Legacy" is history language (§21's sweep was supposed to remove it); the sentinel `!allowlist` appears **nowhere** in the current gateway template (its squid.conf, gateway-template:105–231, carries only the two `include` lines) and is not defined in §01 or §06. The probe works only accidentally (current configs don't contain the string → "treat as current").
- Fix: either drop the guard (all templates are include-only by construction) or define the marker as a baked constant and name it in §01/§06; reword "Legacy" to current design.

### M23. P10 instructs expanding "the two `{{include:shared/…}}`" in the gateway template — it has none
- `ASB-SPEC-20-poc.md:139–140` — "render `artifacts/gateway-template.user-data.yaml.template` (substitute `{{ASB_HOST_SSH_PUBKEY}}`, **expand the two `{{include:shared/…}}`** — both per §06)".
- The gateway template contains zero includes (verified); the **sandbox** template carries three (`shared/setup-sql.sh`, `shared/workspace-CLAUDE.md`, `shared/asb-sql.sh`). P10 cannot be executed as written and the PoC operator will conclude the template is malformed. Fix: P10 → "substitute `{{ASB_HOST_SSH_PUBKEY}}` (the gateway template has no includes; the sandbox template's three `{{include:shared/…}}` are exercised by the §22 expansion integration test)".

### M24. Gateway placeholder allowlist may not parse: empty `acl … dstdomain` / the zero-arg ACL form is unvalidated
- `artifacts/gateway-template.user-data.yaml.template:241–250` — placeholder emits `acl allowlist dstdomain` and `acl wildcard_apex_excluded dstdomain` with **no arguments**, claiming "these match nothing".
- Squid's dstdomain ACL parser requires at least one value; a valueless `acl X dstdomain` is commonly a FATAL at `squid -k parse` — which would fail the very first readiness probe (§07:103) and template boot. Nothing in the specs validates this placeholder shape (§07:50's "declare the ACL even when empty" asserts the renderer emits empty ACLs, presumably the same risk for real pushes when a group is empty).
- Fix: P10's readiness probe covers the template placeholder (its step 2 runs the §07 probe) — add an explicit expected result ("placeholder parses; if squid rejects empty dstdomain ACLs, the renderer must emit a `# no entries` comment-only group instead of a zero-arg ACL, and §07's 'declare even when empty' rule changes accordingly") so the PoC records the decision instead of failing mysteriously.

### M25. Which parts of create run `install`/`health` — and the repo source — leave the workspace step's failure domain ambiguous with `vm workspace new`
- `ASB-SPEC-10-create-pipeline.md:63` vs `ASB-SPEC-12-repo-sync.md:70–77` — the two procedures are described as "the same" ("same for create's default workspace") but §10:63's step also includes the **host SSH key ensure + `~/.ssh/config` block** and the repo install; §12's workspace-new list omits the ssh key/config block. If an operator creates a second workspace on a fresh host account state… the key already exists, so it is harmless — but the spec asserts equivalence that is not exact. Fold the key/config step into §12's provision procedure (or annotate it as create-only) so the shared procedure is genuinely shared.

---

## MINOR (clarity / polish)

### m1. §01 self-referential editing note left in the text
`ASB-SPEC-01-constants.md:119` — "1800 (TemplateVmLaunchTimeoutSeconds — **check 01 source value; set 1800**)". Drop the parenthetical.

### m2. Garbled sentence in §10 preflight 6
`ASB-SPEC-10-create-pipeline.md:31` — "There is no Adoption is always implicit; a brand-new disk…". Rewrite: "Adoption is always implicit; …".

### m3. Preflight 8/9 read as contradictory
`ASB-SPEC-10-create-pipeline.md:34–42` — 8 says "Existing state for the id → REFUSE", 9 says "EXISTING state.json … → ADOPT". 9 refines 8 (adopt only when VMs are gone) but the ordering invites implementing the refuse first. Add to 8: "(unless the VMs no longer exist — see 9)".

### m4. Step `workspace` mentions `-w` though `-w` is not allowed on create
`ASB-SPEC-10-create-pipeline.md:63` — "resolve the workspace (`-w`, default `default`)" contradicts §10:7 ("-w on new → exit 2"). Reword: "resolve the default workspace (no `-w` on create)".

### m5. Stale `rm` verb name in §15
`ASB-SPEC-15-verbs-core.md:13` — "they're handled by `rm --force`" — the verb is `vm delete` (§21 rename). 

### m6. Duplicated sentences in §15 resize
`ASB-SPEC-15-verbs-core.md:50–53` — "No flags → print current sizing." appears twice and "At least one flag required (exit 2)" is stated twice with different framing. Deduplicate.

### m7. §15 delete-flow list is numbered 1,3,4,5 (step 2 missing)
`ASB-SPEC-15-verbs-core.md:59–68` — renumber 1–4 (the clone-VHDX deletion lives inside step 1). `artifacts/scripts/hyperv/teardown-sandbox.ps1:1` likewise says "delete flow steps 1-2" — replace with "the delete flow's VM+switch teardown".

### m8. "Default Switch" hardcoded in `apply-firewall.ps1` without the intrinsic-name exception note
`artifacts/scripts/hyperv/apply-firewall.ps1:44,53` — literal `'Default Switch'`; §00:101's invariant says "no environment values in script bodies", and the documented exception exists only in `get-default-switch-host-ip.ps1:3–5`. Add the same note (and/or a §01 constants row for `Default Switch`) to apply-firewall.ps1.

### m9. SQL constants exist in artifacts but not in §01 — violating §01's own "nothing may hardcode these" rule
`ASB-SPEC-01-constants.md:3–4` vs `artifacts/shared/asb-sql.sh:9–14` (`sa`/`Password01!`/1433/2022-latest), `setup-sql.sh:31–34`, `workspace-CLAUDE.md:10–14`, and the sandbox template's `SQL_IntegrationTest_*` env (:72–74). Add a §01 "SQL Server (baked)" block (container name, image, port, SA password, env var names) so the artifacts have a source of truth.

### m10. Desktop staged-file path missing from §01's staging table
`ASB-SPEC-18-desktop.md:26` — `/root/.asb-desktop-password`; §01:53 lists only `.asb-chpasswd`/`.asb-smbpasswd`. Add it (harmless — §18 is deferred — but §01 is "the single source of truth").

### m11. Hyper-V availability marker path unspecified
`ASB-SPEC-03-vm-factory.md:112` — "persist positive marker `.hyperv-available.json`" — location unstated (presumably `~/.asb/`, but it is absent from §01:144–160 and §02's tree). Pin it (e.g. `~/.asb/.hyperv-available.json`) and note §23's first-run skeleton covers it.

### m12. Concurrent-create octet allocation race unaddressed
`ASB-SPEC-03-vm-factory.md:114–116` covers template-rebuild races only. Two parallel `vm new` runs both scan state for a free octet (§10:53) and can allocate the same one (state write happens at the post-`ca` checkpoint). State the serialization (e.g. the `.lock` discipline of §02 extended across sandboxes, or "don't run two creates simultaneously" like the build note).

### m13. "expiring-soon" CA threshold undefined
`ASB-SPEC-07-gateway.md:87` / §11:17–18 — "expired/expiring-soon" with no window (30 days is the usual). Pin the number in §01.

### m14. `vm mount` preconditions and `--drive` flag unlisted
`ASB-SPEC-16-verbs-mount.md` never states that the sandbox VM must be Running (smbd enable runs in-guest), and §16:20's `--drive X:` override appears nowhere in §17's tree (`asb vm mount|unmount` bare). Add the precondition + flag.

### m15. §22 suite-flag list omits the `secrets` suite
`ASB-SPEC-22-testing.md:83` — `-suite=core|network|sync|mount|lifecycle|full`; the Secrets suite (:97–103) is not selectable. Add `secrets` (and clarify whether it needs its own sandbox fixture — :97 says "no shared fixture needed" but the in-guest curl verification requires a running sandbox).

### m16. §22 has no `ASB_STATE_ROOT` note though §21 claims one was added
`ASB-SPEC-23-first-run-and-outputs.md:123` defines `ASB_STATE_ROOT`; §22 (the e2e harness that needs it) never mentions it. Add "harness sets `ASB_STATE_ROOT` to a fixture root" to §22's harness section.

### m17. `vm list --json` emits a `network` constant with no backing contract
`ASB-SPEC-23-first-run-and-outputs.md:63` — `"network": "nat", // informational constant` — `state.networkType` was removed (§21); the key is fine as a constant but say so explicitly ("constant, not state-derived") so no one hunts for the state field.

### m18. Secret-binding field names differ between §14 and §23
`ASB-SPEC-14-secrets.md:17–18` — `{logicalName, credentialKey, headerName, targetHostPattern, targetPort?, scheme, basicUsername?}`; `ASB-SPEC-23-first-run-and-outputs.md:77–83` — `{host, header, scheme, username}`. Both are contracts for the same data. Align names (or document the mapping).

### m19. Empty seeded `agents/claude/config/` cannot ride `go:embed`
`ASB-SPEC-23-first-run-and-outputs.md:31` — "`config/` — EMPTY directory". `go:embed` cannot embed an empty directory (§17:63–65 embeds `artifacts/**`). Note that the seeder must materialize the empty dir at seed time (e.g. a `.gitkeep`-free explicit mkdir), otherwise first-run cannot honor the contract.

### m20. `install.ps1` / `uninstall.ps1` are referenced but not in the package
`ASB-SPEC-23-first-run-and-outputs.md:128–134` — repo-root scripts, CI-published; `artifacts/` has neither, and §00's artifact list (§00:74–83) doesn't mention them. Fine if they are out of the embed set, but add a line to §00's artifact map ("repo-root (not embedded): install.ps1/uninstall.ps1") so the surface is closed.

### m21. `checkout-host-state.sh` self-description vs §12 wording
`ASB-SPEC-12-repo-sync.md:31` calls it "the **non-destructive**-tree reshape variant"; the script header (`checkout-host-state.sh:3`) calls itself "the **DESTRUCTIVE** step". The script *is* tree-destructive (checkout -B/reset). Reword §12 ("the reshape variant for an already-existing destination repo; destructive to the working tree like the fresh-clone path").

### m22. Host-side install path described two different ways in one bullet
`ASB-SPEC-12-repo-sync.md:95–98` — "clone bundle to temp → set origin → **fetch into the destination** or replace" then "the host pull path: `git clone <bundle> <tmpDir>` → … → **move into place**". Pick one canonical sequence (the temp-clone + swap is what the dirty-destination gate protects) and delete the other.

### m23. `not-Ready` sync gate's `--force` behavior ambiguous
`ASB-SPEC-12-repo-sync.md:38–40` — gates "refuse without `--force`" include "not-Ready state", but a non-Ready sandbox cannot even pass the reachability probe (§12:37). State that not-Ready is unconditional (not forceable) in the §22 gate table too.

### m24. `checkout -B` upstream-tracking comment carries old-tool rationale
`artifacts/scripts/guest/checkout-host-state.sh:66–69` — "self-heals a sandbox created by the **OLD broken installer**" — history language in an artifact (same class as M18).

### m25. `asb-sql.sh` stages helpers into a literal `/data/workspace/sandbox` dir
`artifacts/shared/asb-sql.sh:25–34` — the `sandbox` subdir name is an environment constant living in a "shared" script (§00:101 invariant: no environment values in script bodies — this is a default, not a param, and the script takes none). Either parameterize or document the fixed layout in §08.

### m26. §04's egress netplan omits `dhcp4: false` rationale consistency
`ASB-SPEC-04-network-model.md:38–39` — egress sets `dhcp4: false` (good) but the shape omits `match`/`set-name` (see M4) and `optional: true` is never discussed for the egress NIC despite the gateway needing to boot before the vSwitch exists in every topological corner. Worth a PoC note (P7 covers the push, not the boot-order dependency).

### m27. §20 P8's empty last arg relies on the escaper's `''` sentinel — fine, but say so
`ASB-SPEC-20-poc.md:121–122` ends the invocation with `''` for `HostServiceTcpPortsCsv`. Verified: pwsh receives the literal `''` argv token as an **empty string** under the §17 runner shape, so the PoC matches the escaper contract — add one sentence noting the sentinel is deliberate (an unescaped empty argv element would be *dropped* by pwsh, which is why the escaper maps empty→`''`).

### m28. §22 unit row for guest shapes lists `Python-stdin form` as a shape to build
`ASB-SPEC-22-testing.md:36` — §09:46 says shape 4 has "no current user". Building dead code per the test table vs YAGNI — either drop it from the unit table or keep §09's "available for future helpers" framing (it already does; the §22 row is consistent, just note it is unexercised by any verb).

### m29. §07 readiness check 2's LISTEN marker is loosely specified
`ASB-SPEC-07-gateway.md:102` — "`sudo ss -ltn 'sport = :3128'` → stdout **contains a LISTEN marker**" — define it (`State` column `LISTEN` plus `*:3128`/`<ip>:3128`) so the verdict function is implementable.

### m30. §01 gateway-disk headroom wording
`ASB-SPEC-01-constants.md:94` — "Gateway-disk headroom | 2500 MB reserved for OS+journal etc." vs the template's measured "2.3 GB base" (gateway-template:206). Same ballpark, different numbers — add "(measured ≈2.3 GB; contract 2500 MB)" so the §07 disk-health warning's arithmetic is traceable.

---

## Buildability verdict (per subsystem)

| Subsystem | Buildable from spec alone? | Blockers |
|---|---|---|
| CLI shell (§17) | Mostly | C3 (escaper `$`), M12/M13 (tree omissions), M21 (elevation matrix) |
| State store (§02) | Yes | M16 (two fields with no writer) |
| VM factory (§03+artifacts) | No | C2, C4, C5, M10, M11 (script contracts/sequences) |
| Network model (§04) | Mostly | M4 (invalid netplan shape), M5 (reconcile args) |
| Firewall (§05+artifact) | Yes | C3 (escaper), C7 (warm-path sequencing) |
| Cloud-init templates (§06) | **No** | C1 (spec missing entirely) |
| Gateway (§07) | Yes | M22, M24 (guard sentinel / placeholder parse), m29 |
| Sandbox config (§08) | Yes | M9 ($6/rootfs), m9 (SQL constants) |
| Guest channel (§09) | Yes | M17 (sync-script shapes) |
| Create pipeline (§10) | Mostly | C7, M6, m2–m4 |
| Warm run (§11) | No | C6, C7 (removed-guard leftovers) |
| Repo sync (§12+scripts) | Mostly | M7 (metadata keys), M8, M17, m21–m23 |
| Profiles/agents (§13) | Mostly | M14 (networkAllow semantics) |
| Secrets (§14) | Mostly | M15 (store schema/preset scope) |
| Verbs (§15/§16) | Yes | M20, m5–m7, m14 |
| Desktop / disks (§18/§19) | Yes (deferred) | m10 |
| PoC (§20) | No | C5, M23 |
| Testing (§22) | Mostly | M3, C1 (expander contract) |
| First-run (§23) | Yes | m17–m20 |

**Bottom line:** the package is close to buildable, but five items are true stoppers — the missing SPEC-06 (C1), the sandbox template's missing SSH key seed (C2), the PowerShell escaper's `$` hole (C3), the create/start script-contract tangle (C4/C5/M10/M11), and the removed warm-path guard still governing `vm start` (C6) — plus the unsequenced elevated hostServices re-run (C7). Everything else is fixable with the targeted edits above.
