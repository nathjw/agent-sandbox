# ASB-SPEC-15: Core Verbs (per-verb contracts)

> Archived development record. This is not a current plan or setup guide.
> See the [current documentation](../../README.md).

Common: id defaults to cwd basename (`VmNameResolver` semantics; cannot-infer → error naming
cwd); state preflight → "No state for sandbox '<id>'" + exit 1; platform guard exit 3; see §cli
for elevation/exit codes and §warm-run for start/stop/run.

## `vm list [--json]`

Scan `~/.asb/sandboxes/*/state.json` (+ Get-VM live state per VM name). Plain table:
ID, STATUS, VMS, IPS, PROFILE (workspaces and the hostServices note appear only under
`--json`).
`--json` machine-readable. Orphan clones (suffixed names without state) are NOT listed here
(they're handled by `vm delete --force`).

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
workspace. (No fallback transport — the in-box ssh.exe is the transport.)

Dial-target contract (2026-10-09 incident): the dial IP is the KVP-reported mgmt IPv4 from the
Default-Switch adapter ONLY; a resolution miss (dead guest KVP daemon) ERRORS with the
remediation instead of falling back to the state-recorded IP — that record is the privnet
address (10.42.N.10), which the host cannot route, so a fallback dial hangs ~75 s and times
out (§04).

Task TUI (§23 feedback parity, 2026-10-09): the dial-target resolution (KVP IP probe) rides
a `Connecting to sandbox '<id>'` task (spinner on a tty; plain line otherwise) — a VM that
is booting used to leave the verb silent for seconds. `vm exec` runs its captured exec
inside a `Running on sandbox '<id>'` task (captured output prints after the frame);
`vm gateway shell` mirrors shell with a `Connecting to gateway` task; `vm gateway diag`
runs its 120 s diag exec inside a `Running gateway diagnostics` task; `vm gateway logs`
probes reachability inside a `Connecting to gateway logs` task (the `tail -F` stream itself
stays OUTSIDE the task — unbounded streams must not own the spinner). `vm code` prints a
one-line `opening VS Code → …` confirmation before the TTY hand-off. `vm resize` wraps the
apply+in-guest-grow in a `Resizing sandbox '<id>'` task; `asb host natfix` wraps the repair
in a task; `workspace new/delete` ride tasks (bundle push + seed / delete). Instant verbs
(secret add/remove, config, list, status) keep their existing success/table output.

## `vm exec [<id>] [-w <name>] -- <cmd…>`

No command after `--` → exit 2. Captured exec as agent (shape 2 §guest-channel); workspace
require-exists; propagate exit code; stream nothing (captured output printed after completion; stdout then stderr sequentially — interleaving is not preserved, an accepted §09 captured-exec property).

## `vm gateway logs [<id>]`

`sudo tail -F /var/log/squid/access.log` (`-F` = rotation-safe; ssh.exe streaming). Format =
header-excluding `asbnohdr` columns: `%ts.%03tu %>a %Ss/%03>Hs %<st %rm %ru %mt`. Verdict
colouring: 2xx/3xx (incl. `NONE_NONE/200` bumped CONNECT) → green; `TCP_DENIED`/403 or
non-success `NONE_NONE` → red + BLOCKED tag; other non-2xx/3xx → red. Header bytes never appear.

## `vm resize [<id>] [--cpus N] [--memory <s>] [--disk <s>] [--workspace-disk <s>]`

VM must be Stopped (else "VM must be stopped" exit 1); the two DISKS are grow-only
(`Resize-VHD` refused on shrink with both values); cpus and memory resize FREELY in either
direction (2026-10-10 contract change — the old blanket grow-only rule is gone); apply via
Hyper-V (§vm-factory); persist new values into
`state.config.sizing` (diskBytes / workspaceDiskBytes). `--workspace-disk` grows the persistent data
disk; the guest filesystem expands via the resize verb ITSELF (2026-10-09, moved off the
run cold-start path): start both VMs → run the idempotent prepare-disks pass in-guest
(growpart + resize2fs are no-ops when already full-size; covers the root disk after `--disk`
AND the data disk after `--workspace-disk`) → stop again, so the stopped-only contract holds
after the verb returns. A guest grow failure warns (the host-side VHDX is already applied;
the next grow converges). No flags → print current sizing (VM disk + workspace disk). At least one
flag required (exit 2).

## `vm delete [<id>] [--force] [--delete-disk]` (elevated)

Teardown steps (best-effort per step; NO interactive confirmation — `--force` continues
through failures + cleans orphan clones by suffix-scan when state is missing; an id that
fails id VALIDATION (`..`, reserved names, …) hard-fails even under `--force` — only the
valid-id-but-no-state case is tolerated, otherwise a mistyped id in a script would
wildcard/whole-tree-delete host state):
1. `teardown-sandbox.ps1 <sandbox> <gateway> <privateSwitch> <grace>` — both VMs (graceful→
   force) + the private vSwitch in one invocation; the CLI then deletes the clone VHDXs
   (template-parent-guarded).
2. PRESERVE state.json (+ lock/bak), the CA dir, the sandbox-scope secrets, and (default) the
   workspace VHDX — `vm new` adopts the orphaned state and re-attaches everything
   (§create-pipeline preflight 9): `config` + `workspaces` + `workspaceDisk` + `security`
   survive; `vms` is replaced. `--forget` deletes state.json + CA + sandbox secrets instead —
   for "I'm done with this id for good".
3. Prune `~/.ssh/config` marker block.
4. (`--delete-disk`) delete the workspace VHDX (refuses if attached to a live VM; orphan check
   by name). Default preserves it — the workspace + agent state survive delete→new.
Confirmation prompt lists what will be removed/preserved.

## `vm build [--force] [--images <keys>]`

§vm-factory. Elevated (Hyper-V). Idempotent by hash; selective rebuild preserves unselected
entries; prints per-image up-to-date/rebuilt + hash.

## `vm status [<id>]`

Health report (never fixes anything; read-only): both VMs' live states; the seven gateway
readiness checks WITHOUT short-circuit (one row per check, §gateway); gateway disk health
(rootfs % full vs the sizing contract); per-sandbox
drift advisories (template stale, CA expired/expiring). Exit 1 when state missing.

## `vm workspace new <id> -w <name> --agent <name>` / `delete <id> -w <name> [--force]` / `list [<id>]`

- `new`: sandbox must be Ready + reachable; `-w` REQUIRED (no default — creating `default`
  again is an error; it always exists); `--agent` REQUIRED (must exist in
  `~/.asb/agents/`); name rules per §repo-sync. Provisions per §repo-sync (mkdir +
  agent-home + implicit repo source + agent config seed; agent `install` + `health` deferred
  to run (the agent home lives at `/data/.config/workspace/<name>/agent-home/`, outside the
  repo tree).
- `delete`: refuse `default` (sandbox anchor); `--force` (no interactive confirmation);
  removes `<inVmPath>` (incl. the agent home) + the state record. Workspace disk (the VHDX)
  is untouched.

## `vm secret …` — §secrets. `vm sync …` — §repo-sync. `vm mount/unmount` — §verbs-mount.

Allowlist changes: edit the profile's `ports.json`, then `vm run` recomputes + pushes (§warm-run).
`vm gateway logs` answers "what was blocked".

## Launch banner (create + run completion)

Sandbox/gateway names + IPs, default workspace name/host/agent + guest path, profile, ssh
one-liner, `asb code` hint, arg-forwarding hint: `asb run <id> -- -c`.
