# ASB-SPEC-02: Host Layout & State

> Archived development record. This is not a current plan or setup guide.
> See the [current documentation](../../README.md).

## `~/.asb/` layout

```
~/.asb/
  .build-info.json                 # template build metadata (per-image entries)
  base/
    noble-server-cloudimg-amd64.vhdx   # downloaded once, hash-verified
    noble-server-cloudimg-amd64.vhdx.sha256
  sandboxes/
    <id>/
      state.json (+ .bak/.tmp/.lock)
      sandbox.vhdx                 # differencing clone of the sandbox template
      gateway.vhdx                 # differencing clone of the gateway template
  sandboxes/.templates/            # template VMs' VHDXs + seed ISOs (dot-dir; excluded from listing)
    <base>-<liveSuffix>.vhdx
    <liveName>-seed.iso
  workspaces/
    <id>.vhdx                      # persistent workspace disk (survives vm delete)
  ca/
    <id>/asb-ca.crt, asb-ca.key    # per-sandbox CA material (user-only ACL)
  secrets/
    <scope>/<logical>.bin          # scope = `_global` or <sandbox id>; DPAPI CurrentUser
  ssh/
    id_ed25519(.pub)?              # CLI-managed key (fallback: ~/.ssh/id_ed25519)
  logs/
    <timestamp>-<verb>.log         # file log per invocation
  profiles/
    default/                       # seeded at first install, never touched after
      ports.json, profile.json
    <name>/…                       # user-created profiles
  agents/
    claude,codex,opencode/         # seeded at first install, never touched after
      agent.json, config/
    <name>/…
  desktop/                         # .rdp files (§desktop)
```

Sandboxes dir listing rule: enumerate NON-recursively `sandboxes/*/state.json` (dot-dirs and
`.bak`/`.tmp` never match). An id must match `[A-Za-z0-9._-]+` (single path segment, no `..`).
Workspace names: `[A-Za-z0-9._-]+`, unique per sandbox; `_global` is reserved as a secrets
scope and rejected as a sandbox id. `default` is a REQUIRED workspace (always present; the
create pipeline provisions it first).

## state.json schema (clean schema, version 1, camelCase, enums as names)

Groups match the lifecycle: `config` + `workspaces` + `workspaceDisk` + `security` survive the
delete→new recreate path; `vms` is replaced by it.

```jsonc
{
  "schemaVersion": 1,
  "id": "my-project",
  "status": "Ready",                    // Provisioning | Ready | ProvisioningFailed
  "createdAt": "2025-01-01T00:00:00Z",  // RFC3339
  "updatedAt": "…",

  // the two VMs and their wiring — replaced by the delete→new recreate path
  "vms": {
    "sandbox": { "name": "asb-sbx-my-project-ab12cd", "ip": "10.42.5.10" },
    "gateway": { "name": "asb-gw-my-project-ab12cd",  "ip": "10.42.5.2"  },
    "vSwitch": "asb-net-my-project",
    "cidrOctet": 5                          // 2..254; ips are 10.42.<N>.10 / .2 (also stored — read constantly)
  },

  // user intent at create/resize — survives the recreate path (absent flags reuse it)
  "config": {
    "profileName": "cloud-authentication",  // REQUIRED at create; always set
    "sizing": {                             // APPLIED sizing; source of truth for vm resize
      "cpus": 8,                            // and the recreate path; not what the template has
      "memoryBytes": 17179869184,
      "diskBytes": 53687091200,             // sandbox VM root disk
      "workspaceDiskBytes": 53687091200     // persistent /data VHDX
    },
    "consolePassword": "…"                  // VM Connect console login (both VMs); PLAIN TEXT by decision
  },

  // the persistent data disk — survives the recreate path (unless --delete-disk)
  "workspaceDisk": { "path": "C:\Users\…\workspaces\my-project.vhdx", "sizeBytes": 53687091200 },

  // security material — survives the recreate path
  "security": {
    "caFingerprint": "…",
    "caMaterialHash": "…",
    "secretBindings": [ /* sandbox-scope bindings snapshot; see §secrets */ ],
    "secretsHash": "…"
  },

  // profile-derived snapshot read by the firewall (per-port allows) and the gateway
  "hostServices": [ {"name":"litellm","port":4000} ],

  // refresh gates — derived state; updated by warm runs
  "refresh": {
    "templateImageHash": "…",               // sandbox template content hash at clone time
    "gitIdentityHash": "…"
  },

  // FIRST-CLASS: every workspace is listed, including default — survives the recreate path
  "workspaces": [
    {"name":"default", "inVmPath":"/data/workspace/default", "hostPath":"C:\repos\my-project", "agent":"claude", "createdAt":"2025-01-01T00:00:00Z"},
    {"name":"feature-x", "inVmPath":"/data/workspace/feature-x", "hostPath":null, "agent":"claude", "createdAt":"…"}
  ],

  // deferred feature (§desktop) — parked under its future home
  "desktop": { "environment": null, "toolingHash": null }   // "xfce" | "gnome"
}
```

Deserialization guards: `hostServices`, `workspaces` must deserialize null →
empty slice (Go: custom UnmarshalJSON or pointer+coalesce). Unknown fields ignored (forward
compat). Enum values persisted as names.

## Atomic persistence contract

- Write: serialize → `<path>.tmp` → `os.Rename` over the primary. When a `.bak` is kept: the
  CURRENT file is copied to `<path>.bak` BEFORE the rename (copy-previous → `.bak`, then
  tmp+rename — NOT a MoveFileEx chain: the chain's intermediate window left both names absent
  after a crash, F-1).
- Read: parse failure on the primary → try `<path>.bak` → else error.
- Cross-process write lock: `<path>.lock` opened with exclusive share (Go: `CreateFile` with
  `GENERIC_READ|WRITE` and no sharing), poll 100 ms, timeout 30 s → error. The lock file is
  deliberately NEVER deleted on release (F-1: a waiter opening the lock during the
  delete-pending window gets ERROR_ACCESS_DENIED, which the poll loop treats as fatal); the
  empty file stays and CreateFile opens it for the next waiter. All state writes go through
  this; reads are lock-free (atomic replace makes them safe).
- build-info.json: same atomic write; no lock contention expected (single writer verbs).

## Template build info (`.build-info.json`)

```jsonc
{
  "images": {
    "sandbox":  {"templateVmName":"asb-sbx-template-x9y2z1","contentHash":"…","builtAt":"…","asbVersion":"0.1.0"},
    "gateway":  {"templateVmName":"asb-gw-template-…", "contentHash":"…", "builtAt":"…", "asbVersion":"…"}
  }
}
```

- Image keys: `sandbox`, `gateway` (one template each; `profile.json` carries no
  `imageVariant` field).
- Content hash input (EXACTLY): `"imageKey=<key>\n" + <expanded template>`. CPUs/memory/disk,
  role labels, and CLI version are NOT hash inputs (a CLI upgrade must not force a rebuild).
- Each rebuild uses a fresh suffixed live name `<base>-<6hex>`; the OLD template is deleted by the
  PREVIOUSLY PERSISTED suffixed name; the new name is persisted here. Clone steps read
  `templateVmName` from this file, never from the base constant.
- Selective rebuild (`--images sandbox,gateway`) preserves unselected persisted entries.

## Logging

- File log per invocation under `~/.asb/logs/<yyyyMMdd-HHmmss>-<verb>.log` (structured
  key=value lines, debug level controlled by `--debug`/env).
- Console output is human-facing only (see §cli); secrets never logged (values revealed
  transiently; fingerprints only: `len=<n> sha256_8=<8hex>`).
