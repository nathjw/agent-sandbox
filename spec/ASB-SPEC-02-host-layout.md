# ASB-SPEC-02: Host Layout & State

## `~/.agent-sbx/` layout

```
~/.agent-sbx/
  .build-info.json                 # template build metadata (per-image entries)
  base/
    noble-server-cloudimg-amd64.vhdx   # downloaded once, hash-verified
    noble-server-cloudimg-amd64.vhdx.sha256
  sandboxes/
    <id>/
      state.json (+ .bak/.tmp/.lock)
      sandbox.vhdx                 # differencing clone of the sandbox template
      gateway.vhdx                 # differencing clone of the gateway template
      seed-*.iso                   # (template build only; clones are seedless)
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
  local/
    ports.json                     # personal port/network overrides
    profiles/<name>/…              # local profiles (ports.json, profile.json, dotClaude overlay)
    git-identity.json
  desktop/                         # (deferred) .rdp files
  diagnostics/                     # (deferred)
```

Sandboxes dir listing rule: enumerate NON-recursively `sandboxes/*/state.json` (dot-dirs and
`.bak`/`.tmp` never match). An id must match `[A-Za-z0-9._-]+` (single path segment, no `..`);
Workspace names: `[A-Za-z0-9._-]+`, unique per sandbox; `_global` is reserved as a secrets
scope and rejected as a sandbox id. `default` is a REQUIRED workspace (always present; the
create pipeline provisions it first).

## state.json schema (clean schema, version 1, camelCase, enums as names)

```jsonc
{
  "schemaVersion": 1,
  "id": "my-project",
  "status": "Ready",                    // Provisioning | Ready | ProvisioningFailed
  "lastCompletedStep": 18,              // int, 0..18 (create pipeline position)
  "lastCompletedStepName": "Saving sandbox state",
  "createdAt": "2025-01-01T00:00:00Z",  // RFC3339
  "updatedAt": "…",
  "sandboxVmName": "asb-sbx-my-project-ab12cd",
  "gatewayVmName": "asb-gw-my-project-ab12cd",
  "vSwitchName": "asb-net-my-project",
  "cidrOctet": 5,                        // 2..254
  "sandboxIp": "10.42.5.10",
  "gatewayIp": "10.42.5.2",
  "workspaceDiskPath": "C:\\Users\\…\\workspaces\\my-project.vhdx",
  "workspaceDiskSizeBytes": 53687091200,
  "caFingerprintSha256": "…",
  "profileName": "cloud-authentication",      // null = none
  "networkType": "Nat",                       // Nat | External
  "networkTopologyVersion": 1,
  "sizing": {                                 // APPLIED sandbox-VM sizing (persisted; source of truth
    "cpus": 8,                                // for vm resize + --recreate; not what the template has)
    "memoryBytes": 17179869184,
    "diskBytes": 53687091200
  },
  "templateImageHash": "…",                     // sandbox template content hash at clone time
  "caMaterialHash": "…",
  "configBundleHash": "…",
  "gitIdentityHash": "…",
  "secretsHash": "…",
  "policyHash": "…",
  "hostVnicIpApplied": "172.20.48.1",         // last Default-Switch host IP the lockdown used
  "allowlist": ["extra.example.com"],         // per-sandbox extra allow hosts (vm gateway allow)
  "secretBindings": [ /* sandbox-scope bindings snapshot; see §secrets */ ],
  "hostAccessPorts": [],                      // direct TCP ports (resolved hostServices tcp)
  "hostServices": [ {"name":"sql","port":1433,"protocol":"tcp"} ],
  "sqlAutoStart": false,                      // null = unset → profile default
  "desktopEnvironment": null,                 // (deferred) "xfce" | "gnome"
  "desktopToolingHash": null,                 // (deferred)
  "workspaces": [                                 // FIRST-CLASS: every workspace is listed, including default
    {"name":"default", "inVmPath":"/data/workspace/default", "hostPath":"C:\\repos\\my-project"},
    {"name":"feature-x", "inVmPath":"/data/workspace/feature-x", "hostPath":null}   // hostPath null = not host-bound
  ]
}
```

Deserialization guards: `hostAccessPorts`, `hostServices`, `workspaces` must deserialize null →
empty slice (Go: custom UnmarshalJSON or pointer+coalesce). Unknown fields ignored (forward
compat). Enum values persisted as names.

## Atomic persistence contract

- Write: serialize → `<path>.tmp` → replace. When a `.bak` is kept: on successful replace the
  previous file becomes `<path>.bak` (Windows `MoveFileEx(REPLACE_EXISTING)` chain or
  `File.Replace`-equivalent).
- Read: parse failure on the primary → try `<path>.bak` → else error.
- Cross-process write lock: `<path>.lock` opened with exclusive share (Go: `CreateFile` with
  `GENERIC_READ|WRITE` and no sharing), poll 100 ms, timeout 30 s → error. Lock file removed on
  release. All state writes go through this; reads are lock-free (atomic replace makes them safe).
- build-info.json: same atomic write; no lock contention expected (single writer verbs).

## Template build info (`.build-info.json`)

```jsonc
{
  "images": {
    "sandbox":  {"templateVmName":"asb-sbx-template-x9y2z1","contentHash":"…","builtAt":"…","asbVersion":"0.1.0"},
    "gateway":  {"templateVmName":"asb-gw-template-…", "contentHash":"…", "builtAt":"…", "asbVersion":"…"},
    "pentest-sandbox": { … }
  }
}
```

- Image keys: `sandbox`, `gateway`, `pentest-sandbox` (variant resolution: `imageVariant`
  null/`default` → `sandbox`; `pentest` → `pentest-sandbox`; anything else → error).
- Content hash input (EXACTLY): `"imageKey=<key>\n" + <expanded template>`. CPUs/memory/disk,
  role labels, and CLI version are NOT hash inputs (a CLI upgrade must not force a rebuild).
- Each rebuild uses a fresh suffixed live name `<base>-<6hex>`; the OLD template is deleted by the
  PREVIOUSLY PERSISTED suffixed name; the new name is persisted here. Clone steps read
  `templateVmName` from this file, never from the base constant.
- Selective rebuild (`--images sandbox,gateway`) preserves unselected persisted entries.

## Logging

- File log per invocation under `~/.agent-sbx/logs/<yyyyMMdd-HHmmss>-<verb>.log` (structured
  key=value lines, debug level controlled by `--debug`/env).
- Console output is human-facing only (see §cli); secrets never logged (values revealed
  transiently; fingerprints only: `len=<n> sha256_8=<8hex>`).
