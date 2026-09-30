# ASB-SPEC-14: Secrets

## Credential store (host)

- Path: `~/.agent-sbx/secrets/<scope>/<logical>.bin`. Scope: `_global` (CLI token `global`) or
  a sandbox id. Per-sandbox bindings override global on the
  `(LogicalName, TargetHostPattern, HeaderName)` triple.
- Encryption: DPAPI (`CryptProtectData`, CurrentUser scope) over UTF-8 bytes; Go via
  `golang.org/x/sys/windows` syscall. Value wrapper type with one-time `Reveal()`.
- Never: on a command line (hidden prompt or `--stdin`), echoed, logged, or listed (list shows
  names + binding metadata only).
- Reserved: `_global` rejected as a sandbox id; `__smb` (mount), `__desktop` (deferred) are
  reserved logical names.

## Binding record

`{logicalName, credentialKey, headerName, targetHostPattern, targetPort?, scheme:
raw|bearer|token|basic, basicUsername?}` — persisted in state (sandbox scope snapshot) and in
the global store metadata; values only in the store.

## Presets

| Command | Logical | Bindings |
|---|---|---|
| `vm secret add claude` | `anthropic-auth-token` | api.anthropic.com, `Authorization`, bearer |
| `vm secret add gh` | `github-token` | 3 bindings from ONE value: api.github.com (`Authorization: token <pat>`); github.com + codeload.github.com (`Authorization: Basic base64(x-access-token:<pat>)`) |
| `vm secret add <scope> <name> --host <h> [--port <n>] [--header <h>] [--scheme …] [--username <u>]` | custom | |
| `vm secret add <scope> <name> --service <name>` | custom | resolves the service from the merged ports config (default+local) to `host.agent-sbx.internal:<port>`; profile-declared services bind with explicit `--host/--port` |

## Merge & profile filter

`MergeBindings(sandbox, global)`: sandbox wins per triple. Profile `injectGitCredentials=false`
(when a profile sets it): drop the `github-token` binding from BOTH the global and sandbox sets at create
AND warm refresh; an explicit per-sandbox github-token binding is ALSO dropped (hard block +
warn — operator asked for what the profile forbids). Anthropic token untouched.

## Warm-refresh hash (canonical form; §host-layout)

Sort bindings Ordinal by (LogicalName, TargetHostPattern, HeaderName); lines
`"{LogicalName}\t{TargetHostPattern}\t{HeaderName}\t{Scheme}\t{BasicUsername}\t{sha256(value)|<missing>}\n"`;
outer SHA-256 (uppercase hex). Value hash (not raw bytes) keeps secrets out of serialization;
`<missing>` when the store lacks the value (a value set after the last run drifts the hash).

## Push (single-pass)

Render ONE include from the merged set (§gateway) → staged push (0600 root:proxy; restricted
host temp) → `squid -k parse` → swap → reconfigure. Sandbox source IP scopes every injection.

## UX

- `add`: hidden prompt (term.ReadPassword) or `--stdin`; never argv; prints a hint
  ("applies to every sandbox on next run/new").
- `list [<scope>] [--json]`: names + binding metadata only.
- `remove <scope> <name>`: deletes the value file + any binding metadata.
