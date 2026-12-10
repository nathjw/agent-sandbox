# ASB-SPEC-14: Secrets

> Archived development record. This is not a current plan or setup guide.
> See the [current documentation](../../README.md).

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

Preset scope: the BARE preset form (`asb secret add gh` / `add claude`) targets the
CURRENT sandbox — a local secret that overrides the global one for that sandbox only.
`asb secret add global gh` writes the GLOBAL scope (every sandbox), and
`asb secret add <id> gh` targets another sandbox. This exists so one machine can hold
different credentials for different sandboxes: e.g. an organisation PAT in the global gh
and a personal PAT in a sandbox's gh (fine-grained PATs cannot span both). The local
value wins for the same `(LogicalName, TargetHostPattern, HeaderName)` triple; a sandbox
with no local secret falls back to the global value.

## Presets

| Command | Logical | Bindings |
|---|---|---|
| `asb secret add gh` (current sandbox — local override) | `github-token` | 3 bindings from ONE value: api.github.com (`Authorization: token <pat>`); github.com + codeload.github.com (`Authorization: Basic base64(x-access-token:<pat>)`) |
| `asb secret add global gh` (every sandbox) | `github-token` | same 3 bindings |
| `asb secret add claude` (current sandbox — local override) | `anthropic-auth-token` | api.anthropic.com, `Authorization`, bearer |
| `asb secret add global claude` (every sandbox) | `anthropic-auth-token` | same |
| `asb secret add <id> gh\|claude` | preset logical | that sandbox's local override |
| `asb secret add <scope> <name> --host <h> [--port <n>] [--header <h>] [--scheme …] [--username <u>]` | custom | |
| `asb secret add <scope> <name> --service <name>` | custom | resolves the service from the sandbox profile's ports.json to `host.agent-sbx.internal:<port>`; profile-declared services bind with explicit `--host/--port` |

A bare preset form requires the cwd basename to be an existing sandbox (a typo'd cwd must
not create an orphan scope); elsewhere pass a scope explicitly. `--host`/`--service` means
the generic form, so a custom secret literally named `gh` stays reachable. A preset token
in `remove` maps to its stored logical name (`gh` → `github-token`).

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

- `add`: value rides STDIN — piped stdin is read directly; on a TTY a plain (non-hidden) bufio prompt is used (no term.ReadPassword dependency); never argv. The success line names the scope and its precedence ("stored for sandbox 'X' (overrides the global secret)" / "stored globally (every sandbox uses it unless a sandbox overrides it)").
- `list [<scope>] [--json]`: names + binding metadata only. With no argument, the EFFECTIVE view for the current sandbox (global overlaid by local, each binding labelled `(global)`/`(sandbox)`); outside a sandbox directory, or with `global`, the global scope only. `--json` carries `effective` + a per-binding `source`.
- `remove gh|claude | remove global gh|claude | remove <scope> <name>`: deletes the value file + any binding metadata; the bare preset form targets the current sandbox's local secret.
