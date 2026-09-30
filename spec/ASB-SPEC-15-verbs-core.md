# ASB-SPEC-15: Core Verbs (per-verb contracts)

Common: id defaults to cwd basename (`VmNameResolver` semantics; cannot-infer → error naming
cwd); state preflight → "No state for sandbox '<id>'" + exit 1; platform guard exit 3; see §cli
for elevation/exit codes and §warm-run for start/stop/run.

## `vm list [--json]`

Scan `~/.agent-sbx/sandboxes/*/state.json` (+ Get-VM live state per VM name). Table:
ID, Status, VMs state, IPs, Profile, Workspaces (each with hostPath or `-` + agent),
hostServices note.
`--json` machine-readable. Orphan clones (suffixed names without state) are NOT listed here
(they're handled by `rm --force`).

## `vm ssh [<id>] [--write]`

Print the rendered block + one-liner:
`ssh -i "<key>" -o StrictHostKeyChecking=no -o UserKnownHostsFile=NUL agent@<vm>.mshome.net`.
`--write`: idempotent marker-block write into `~/.ssh/config` (stale block for the same alias
replaced). `vm code` ensures the block first.

## `vm code [<id>] [-w <name>]`

Ensure ssh block → launch `code --remote ssh-remote+<alias> /data/workspace/<ws>`
(require-exists workspace). `code` CLI missing → typed error (exit 1).

## `vm shell [<id>] [-w <name>]`

Interactive: `ssh -t <alias>` (direct login shell as agent; same env as Claude). Require-exists
workspace. (No fallback transport — the in-box ssh.exe is the path.)

## `vm exec [<id>] [-w <name>] -- <cmd…>`

No command after `--` → exit 2. Captured exec as agent (shape 2 §guest-channel); workspace
require-exists; propagate exit code; stream nothing (captured output printed after completion).

## `vm gateway logs [<id>]`

`sudo tail -F /var/log/squid/access.log` (`-F` = rotation-safe; ssh.exe streaming). Format =
header-excluding `asbnohdr` columns: `%ts.%03tu %>a %Ss/%03>Hs %<st %rm %ru %mt`. Verdict
colouring: 2xx/3xx (incl. `NONE_NONE/200` bumped CONNECT) → green; `TCP_DENIED`/403 or
non-success `NONE_NONE` → red + BLOCKED tag; other non-2xx/3xx → red. Header bytes never appear.

## `vm gateway allow list|add|remove [<id>] [<host>]`

- `list`: effective allowlist annotated by source (Default / Profile(<group>) / Sandbox /
  HostService).
- `add <host>`: normalize (`host.com` / `*.host.com` only; port-suffixed REJECTED — port
  scoping is ports.json's job); reject if already effective; gateway-ready pre-check;
  live-apply FIRST (validate-swap-reconfigure — parse failure leaves live config AND state
  untouched) → then persist `state.Allowlist ∪ {new}` + `PolicyHash` recomputed from the SAME
  render (byte-identical to warm refresh's computation).
- `remove <host>`: reject default/profile entries ("part of the default/profile policy — change it
  in profile config"); remove from `state.Allowlist` only; same live-apply-then-persist.
- Typed outcomes with operator messages: Added / AlreadyPresent / Rejected / Failed.

## `vm resize [<id>] [--cpus N] [--memory <s>] [--disk <s>] [--workspace-disk <s>]`

VM must be Stopped (else "VM must be stopped" exit 1); both disks grow-only (`Resize-VHD`
refused on shrink with both values); apply via Hyper-V (§vm-factory); persist new values into
`state.sizing` (diskBytes / workspaceDiskBytes). `--workspace-disk` grows the persistent data
disk; the guest filesystem expands on next start (one-shot grow-only `resize2fs` at workspace
disk prep, which is idempotent). No flags → print current sizing (VM disk + workspace disk).
At least one flag required (exit 2).
No flags → print current sizing. Conflicting/all-empty handling: at least one flag required
(exit 2).

## `vm delete [<id>] [--force] [--delete-disk]` (elevated)

Teardown steps (best-effort per step; `--force` skips confirm + continues through failures +
cleans orphan clones by suffix-scan when state is missing):
1. Stop+delete both VMs + clone VHDXs (`remove-vm.ps1`).
2. Remove vSwitch `asb-net-<id>`.
3. Delete CA dir.
4. Delete sandbox-scope secrets.
5. Delete state file (+ lock/bak).
6. Prune `~/.ssh/config` marker block (asb decision).
7. (`--delete-disk`) delete workspace VHDX (refuses if attached to a live VM; state already gone
   so the orphan check is by name).
Default preserves the workspace disk. Confirmation prompt lists what will be removed.

## `vm build [--force] [--images <keys>]`

§vm-factory. Elevated (Hyper-V). Idempotent by hash; selective rebuild preserves unselected
entries; prints per-image up-to-date/rebuilt + hash.

## `vm workspace new <id> -w <name> --agent <name>` / `delete <id> -w <name> [--force]` / `list [<id>]`

- `new`: sandbox must be Ready + reachable; `-w` REQUIRED (no default — creating `default`
  again is an error; it always exists); `--agent` REQUIRED (must exist in
  `~/.agent-sbx/agents/`); name rules per §repo-sync. Provisions per §repo-sync (mkdir +
  agent-home + implicit repo source + agent config seed + install + health) and records it.
- `delete`: refuse `default` (sandbox anchor); confirm (or `--force`); removes `<inVmPath>`
  (incl. agent-home) + the state record. Workspace disk (the VHDX) is untouched.
- `list`: workspaces with name, inVmPath, hostPath (or `-`), agent.

## `vm secret …` — §secrets. `vm sync …` — §repo-sync. `vm mount/unmount` — §verbs-mount.

## Launch banner (create + run completion)

Sandbox/gateway names + IPs, default workspace name/host/agent + guest path, profile, ssh
one-liner, `asb vm code` hint, arg-forwarding hint: `asb vm run <id> -- -c`.
