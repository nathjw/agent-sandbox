# ASB-SPEC-17: CLI Shell (command tree, plumbing, console, PowerShell runner)

> Archived development record. This is not a current plan or setup guide.
> See the [current documentation](../../README.md).

## Command tree

Flat since the 2026-10-06 cobra+fang migration (§25); the old `asb vm <verb>`
surface remains as a hidden deprecated shim.

```
asb new      --profile <name> --agent <name> (§create-pipeline options)
asb build    [--force] [--images <keys>]
asb list     [--json]
asb start|stop [<id>]        # stop also --all
asb delete   [<id>] [--force] [--forget] [--delete-disk]
asb status   [<id>]
asb show     [<id>] [--json]        # the full record in one view (gate-free)
asb run      [<id>] [-w <name>] [-- <args…>]      # existing workspaces only; -w omitted = default
asb workspace new|delete|list [<id>] (-w required; --agent required on new)
asb resize   [<id>] [--cpus N] [--memory <s>] [--disk <s>] [--workspace-disk <s>]
asb shell|code|exec|ssh   (§verbs-core)
asb gateway logs
asb sync     push|pull [<id>] [-w <name>] [--force] [--full]
asb secret   add|list|remove (§secrets; presets: bare form = current sandbox, `global` = every sandbox)
asb config   set|show|pull|remove (§26 centralized config repo; gate-free)
asb mount|unmount  (§verbs-mount)
asb version        (fang also provides --version/-v, `completion`, hidden `man`)
```
Verb gating: `list`, `show`, `secret.*`, `workspace list`, `config.*` work
WITHOUT Hyper-V/VMs (declarative allowlist); everything else requires the Hyper-V
probe (exit 4 when unavailable).

## Exit codes

0 success; 1 failure/no state; 2 conflicting usage; 3 platform unsupported (or Windows-only
feature on wrong host); 4 VM runtime unavailable; 5 not elevated.

## Elevation

Check = Windows elevated token (`OpenProcessToken` + `TokenElevation`,
`golang.org/x/sys/windows`). Elevated verbs: `new`, `delete`, `build`, `resize` (Set-VM*/Resize-VHD need admin; `start`/`stop` likewise drive `Start-VM`/`Stop-VM` — require elevation OR membership of the Hyper-V Administrators group, probed at pre-flight). `run`/`start` are unelevated EXCEPT the hostServices
pre-check: when the resolved set differs from the persisted one, an unelevated run hard-stops
with exit 5 ("re-run elevated") BEFORE starting VMs; an elevated run applies and continues.
No auto-elevation. Unelevated
verbs: everything else (Get-VM reads, SSH, SFTP, SMB, config pushes).
Message: "asb vm requires an elevated shell. Hyper-V cmdlets need administrator privileges…"
+ remediation + note that read-only verbs need no elevation.

## Id resolution

`<id>` positional (optional on every single-sandbox verb; default cwd basename) / `--name` on
new. Reserved id `_global` rejected. Sandbox id charset `[A-Za-z0-9._-]+`.

## Console UX

- Step headers `[step-id] <description>` (create uses the stable step IDs; §create-pipeline);
  the step id is color-tinted on a tty (plain text unchanged for pipes/NO_COLOR).
- Long operations run under `Task(label, fn)`: on a tty a bubbletea v2 mini-TUI
  (spinner + spring-animated progress bar + rolling status lines; percent-bearing
  status lines drive the bar); non-tty/NO_COLOR contexts print the label once and
  plain status lines (progress throttled to one line per 2s). Supersedes the former
  `Spin(label, fn)` `\r`-rewrite spinner (removed 2026-10-06; §25 cobra-cli/fang stack).
- WriteLine (info) / WriteWarning / WriteError (stderr) channels; success lines plain.
- Colors: green allow/2xx, red deny/5xx, yellow warnings (gateway logs colour-coding §verbs-core).
- `--debug` flag → verbose file-log level + command argv logging (secret values redacted).

## PowerShell runner (the ONE Hyper-V invocation contract)

```
argv = ["-NoProfile","-NonInteractive","-ExecutionPolicy","Bypass","-Command",
        "& { <scriptBody> }", "--", <escapedArg>…]
binary = pwsh (pinned 2026-10-01 — supersedes the earlier probe-then-fallback wording;
powershell.exe 5.1 mangles the argv contract).
escaper(arg): ""→"''"; token without whitespace/$/'/"/`/,/; → verbatim;
              else "'" + arg.replace("'","''") + "'"   # $ MUST trigger quoting: pwsh expands $var/$(…) in barewords
exit ≠ 0 → error naming script + stderr.
```
Embed scripts via `go:embed` under the pinned logical names (§overview); loader = `fs.ReadFile`
with loud missing-file error; per-name cache.

## File layout (Go module, suggestion)

```
asb/
  cmd/asb/main.go
  internal/cli/          # command tree, console, exit codes, elevation
  internal/hyperv/       # PowerShell runner + VM service + network service (scripts embedded)
  internal/vmfactory/    # base image, template build, clones, sizing (§vm-factory)
  internal/guest/        # SSH/SFTP client, invocation shapes, push/pull, script loader
  internal/gateway/      # squid includes, CA, readiness, dnsmasq records
  internal/sandbox/      # proxy config, workspace disk prep, claude defaults
  internal/sync/         # bundle service + coordinator
  internal/agents/       # agent definitions (install/run/health), per-workspace seeding
  internal/config/       # profile loading (single profile, no merge)
  internal/secrets/      # DPAPI store, bindings, presets
  internal/state/        # schema, atomic store, build info
  internal/network/      # netplan shapes, topology strategies, cidr allocator
  internal/artifacts/    # go:embed of spec/artifacts/**
```

## Versioning

`asb version` prints semver + commit (§first-run-and-outputs for the source). Build-info stamps `asbVersion` (informational only —
never a rebuild trigger).
