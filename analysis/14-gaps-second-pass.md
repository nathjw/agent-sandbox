# 14 — Second-Pass Gaps Filled (dotClaude details, profiles/variants, guards, launches)

## dotClaude bundle → see 13 (new doc). Key facts:
- Deep JSON merge (arrays replaced, objects recurse); agents/skills/commands = file overlay;
  CLAUDE.md/status-line.py whole-file replace; host CLAUDE.md only when no layer supplies one;
  `.credentials.json` NEVER copied (skip + final sweep + warn); hash = SHA-256 over
  (relpath ∥ content) sorted; push = stage /tmp + sudo mv + chown (Go can write directly via SSH).

## Profile image variants (pentest on Windows)

- `profile.json` fields: `sqlAutoStart`, `injectGitCredentials`, `imageVariant`
  (`pentest`), `requireRepoConsent` (+ CLI `--with-repo` bypasses the consent gate).
- pentest profile: `injectGitCredentials: false`, `requireRepoConsent: true`, cloud-provider
  allowlist groups (amazonaws/azure/googleapis), `targets: []`.
- Pentest golden template EXISTS on Windows too (285 lines, security tooling: nmap/nikto/sqlmap/
  ffuf/nuclei/httpx/subfinder/jwt_tool/awscli; 8G mem/30G disk/`claude-sbx-pentest-golden`;
  cloud-init runcmd installs are best-effort `|| true`-wrapped). Template now copied to
  `reusable/vm-templates-and-scripts/pentest-golden.user-data.yaml.template`.
- Variant resolution: `imageVariant` → sandbox golden key (`sandbox`/`pentest-sandbox`); unknown
  variant throws. Golden-disk baseline for grow-only check = variant's golden disk (15G/30G).
- Go port decision needed: keep pentest variant (2nd golden) or drop. Template is self-contained;
  keeping it costs nothing beyond hash-gated build time.

## Warm-run guards (both must be ported)

- **LegacyGatewayGuard**: state with `NetworkTopologyVersion != 1` (i.e. missing/null) + Windows →
  refuse with recreate guidance BEFORE the tightened lockdown/heal could strand a pre-egress-NAT
  gateway. For a fresh port this guard is only needed if old state files must be supported —
  recommend keeping the version field, dropping the legacy handling (new tool, no legacy users).
- DECISIONS (single source, supersedes the notes in 12/16):
  - **SSH config prune on `vm rm`: PRUNE** the marker-delimited block on Windows (a deliberate
    improvement over the C#, which leaves it — documented divergence).
  - **Pentest variant: KEEP** (USER-CONFIRMED, see 20).
- **HyperVHostVnicLockdownGuard** (warm path, Hyper-V): compares persisted host-services/hostAccess
  record against freshly-resolved `hostServices`; on mismatch or Default-Switch host-IP drift,
  re-applies the Default-Switch lockdown (elevated). Message: "Re-applied host-access firewall
  rules (Default Switch host IP changed: {old} -> {new})."

## Claude Code launch (exact shape)

- `ssh -t <alias> "<sudo -iu agent bash -lc '<script>'>"` where script =
  `cd '<workspace>' && claude <forwarded args>`; each forwarded arg POSIX single-quoted
  (`'O''Brien'` idiom); exit code propagated. Login shell (env from /etc/profile.d) is deliberate.
- Gateway target alias suffix: provisioning aliases for the gateway exist too (SshTarget.Gateway).
- Go: same ssh.exe exec for TTY fidelity; `context` controls cancellation.

## Clock push (bootstrap)

- `sudo date -u -s @<epoch>` (GNU @-form, locale-free) to BOTH guests on `vm start`/`vm run`;
  best-effort (non-zero → warn + continue). Plus the per-sandbox htpdate unit (06) as steady state.
  On Hyper-V the Time Sync integration service is primary; push + htpdate are belt-and-braces.

## VM name suffix (create)

- 6-char lowercase+digits (`ShortIdGenerator`, crypto-random) appended per create:
  `claude-sbx-<id>-<suffix>`, `claude-gw-<id>-<suffix>` — fresh `.mshome.net` DNS record each
  create/recreate, stale-DNS reuse sidestepped. vSwitch keyed by id only (no suffix). Names are
  persisted in state; every verb reads them from state (never re-derives).

## SSH config writer

- Windows: marker-delimited block in `~/.ssh/config` itself (no Include file): see 07. Alias =
  `claude-sbx-<vmName>` (note: VM name, not id). `vm ssh --write` replaces stale block for same
  alias. (macOS `config.d` include mechanism excluded.)
- `ProvisionAlias` ensures the config block exists before any ssh invocation (lazy ensure inside
  BuildLoginShell/BuildCapturedCommand via `SshKeyInstaller.GetConnectionInfo`).

## Verb gating (VmEntryGate)

- Declarative list of verbs that DON'T need the VM runtime (`ls, options, recover, disk.*, gateway.allow.*, secret.*`).
  Everything else checks multipass availability → in Go: check the VM-runtime prerequisite instead.
  Worth keeping the pattern: `vm secret`/`vm disk` must work without Hyper-V/VMs.

## State schema (VmSandboxState)

- Persisted JSON with `SchemaVersion`, `Status` (Provisioning/Ready/…), `LastCompletedStep` +
  name (resume/diagnostics), plus all fields in 09. Early checkpoint after step 3 (Status=Provisioning,
  LastCompletedStep=3) so a killed create leaves rm/shell/ls something to operate on; per-step
  checkpoints after 4–17; step 18 writes Status=Ready.
- Pre-flight ordering in create: git identity resolution (interactive prompt BEFORE long steps;
  persisted to gitignored local layer as `<local dotClaude dir>/git-identity.json` (VERIFIED GitIdentityResolver.IdentityFileName) → orphaned-disk adoption decision (`--fresh-disk` refuse /
  prompt / `--reuse-disk`) → grow-only disk validation vs golden baseline (variant-aware) → steps.
