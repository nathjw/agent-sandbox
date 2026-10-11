# ASB-SPEC-14: Secrets

## Credential store (host)

- Path: `~/.asb/secrets/<scope>/<logical>.bin`. Scope: `_global` (CLI token `global`) or
  a sandbox id. Per-sandbox bindings override global on the
  `(LogicalName, TargetHostPattern, HeaderName)` triple.
- Encryption: DPAPI (`CryptProtectData`, CurrentUser scope) over UTF-8 bytes; Go via
  `golang.org/x/sys/windows` syscall. Value wrapper type with one-time `Reveal()`.
- Never: on a command line (hidden prompt or `--stdin`), echoed, logged, or listed (list shows
  names + binding metadata only).
- Reserved: `_global` rejected as a sandbox id; `__smb` (mount) and `__desktop` (§desktop) are
  reserved logical names.
- Input validation (2026-10-10 hardening; enforced in the store before ANY filesystem
  effect): the scope is `global` or a valid sandbox id (SandboxIDRE charset, no `.`/`..`,
  no path separators, no Windows reserved device names) — never accepted verbatim as a path
  segment; the logical name is a single segment of `[A-Za-z0-9._-]` (leading `.`, `_`, `-`
  allowed — the reserved `__smb`/`__desktop` need them — with exact `.`/`..` and Windows
  reserved device names rejected). The VALUE must be control-character-free (a `\n`/`\r`/C0/
  DEL byte would break or inject into the rendered Squid include) and the header name must
  be an RFC 7230 token — both rejected at `secret add` with an actionable error and
  re-checked at render time (defense in depth). The binding TARGET is validated through the
  allowlist entry parser (`--host x.com:443` splits into the bare host + TargetPort;
  wildcards are NOT supported — the render emits a bare-host dstdomain) and re-checked at
  render; a hostile stored target is skipped loudly, naming the binding.

## Binding record & store layout

Binding record: `{logicalName, headerName, targetHostPattern, targetPort?, scheme:
raw|bearer|token|basic, basicUsername?}` (no separate credentialKey — the logicalName IS the
store key). Snapshot: `state.security.secretBindings`. Store metadata: sidecar
`~/.asb/secrets/<scope>/<logical>.json` (the binding list for that logical name, written by
`secret add` alongside the `.bin` value file) — `secret remove` deletes BOTH files.

Preset scope: `vm secret add claude` / `add gh` write to the GLOBAL scope only (they have no
scope argument; the printed hint says "applies to every sandbox"). A per-sandbox anthropic or
github binding can be made with the generic form (`vm secret add <id> my-claude --host …`).

## Presets

| Command | Logical | Bindings |
|---|---|---|
| `vm secret add claude` (global scope only) | `anthropic-auth-token` | api.anthropic.com, `Authorization`, bearer |
| `vm secret add gh` (global scope only) | `github-token` | 3 bindings from ONE value: api.github.com (`Authorization: token <pat>`); github.com + codeload.github.com (`Authorization: Basic base64(x-access-token:<pat>)`) |
| `vm secret add <scope> <name> --host <h> [--port <n>] [--header <h>] [--scheme …] [--username <u>]` | custom | |
| `vm secret add <scope> <name> --service <name>` | custom | resolves the service from the sandbox profile's ports.json to `host.agent-sbx.internal:<port>`; profile-declared services bind with explicit `--host/--port` |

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

- `add`: value rides STDIN — piped stdin is read directly; on a TTY a plain (non-hidden) bufio prompt is used (no term.ReadPassword dependency); never argv; prints a hint
  ("applies to every sandbox on next run/new").
- `list [<scope>] [--json]`: names + binding metadata only.
- `remove <scope> <name>`: deletes the value file + any binding metadata.
