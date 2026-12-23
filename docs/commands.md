# Command reference

Start with `asb config set <repo>` to [select your configuration](configuration.md).
Help, shell completion, version, upgrade, config management and
`asb auth ensure-renewal` remain available before setup.

Most commands infer the sandbox ID from the current directory when omitted.
`asb config refresh` requires an explicit ID or `--all`.

| Command | What it does |
|---|---|
| `asb new --profile P --agent A` | Create a sandbox: VM pair + gateway + default workspace (`--name`, sizing overrides, `--diag-capture=false` to disable guest diagnostics, `--nested` to let the sandbox host sandboxes of its own). The guest distro comes from the profile |
| `asb build [--force] [--images k,k] [--distro d] [--nested]` | Check upstream for newer base images, acquire them when published, and build templates (idempotent; content-hash + base-image gated). `--distro` limits the sandbox template to one guest (default: every supported distro) plus the shared gateway; `--images` addresses build-info keys directly. Old base images are reclaimed once no template parents them. `--nested` bakes the KVM/libvirt toolchain into the sandbox template; `asb new --nested` rebuilds automatically when it is missing |
| `asb list [--json]` | List sandboxes (works without Hyper-V) |
| `asb start` / `asb stop [--all]` | Boot / quiesce the VM pair (sandbox first, then gateway) |
| `asb status` | VM states + the seven gateway readiness checks + drift advisories |
| `asb show [--json]` | The sandbox's full record in one view, grouped into identity / network (+ a VM table) / storage / security / workspaces / gateway-services sections on a color tty (flat key/value on a pipe). Covers identity (status, timestamps, profile, agent, nested), the private network (subnet, switch, egress IP), both VMs (name, IP, live state), sizing + workspace disk, CA fingerprint, effective secret names, workspaces / host services / harnesses. Static and gate-free — unlike `status`, it needs no VM runtime (VM states render as Unknown), and a spinner covers the VM snapshot on a tty |
| `asb run [-w ws] [--agent A] [--no-tabs] [--tmux [id]] [-- agent args…]` | Start the pair (if needed) and launch the workspace's agent; `--agent A` rides that one run; tabs are the default (agent + workspace shell in tmux, reattaches to a live session for the same agent), `--no-tabs` launches the agent alone; `--tmux <id>` attaches an EXTRA tmux session for the same workspace and agent (plain runs for an agent share one), so several agent+shell pairs can run side by side; args after `--` pass through verbatim |
| `asb harness <harness> [<id>]` | Install/start a global harness (web UI) and tunnel to it |
| `asb shell` / `asb exec -- cmd…` | Interactive SSH in the workspace / run a captured command as the agent user |
| `asb code` | Open the workspace in VS Code Remote-SSH |
| `asb ssh [--write]` | Print (or upsert) the SSH config block for the sandbox VM |
| `asb sync push\|pull [-w ws] [--full]` | Git-bundle repo sync host↔sandbox, with dirty/divergence gates (`--force` overrides) |
| `asb workspace new\|delete\|list\|set-agent` | Workspaces: one repo/dir per workspace with per-agent homes on its disk; `set-agent` switches the workspace's default agent |
| `asb secret add\|list\|remove` | Encrypted credential store + gateway injection bindings (values never on argv, never printed). Presets: bare `add gh` = this sandbox (overrides global), `add global gh` = every sandbox, `add gh:<owner>` = one GitHub account/org; `list` shows the effective view with each binding's source |
| `asb auth ensure-renewal` | Start or reuse the background renewal worker for existing Claude and Codex logins. Does nothing when neither login is configured. |
| `asb auth login\|status\|logout` | Host OAuth login and gateway renewal for [Claude Code](claude-oauth.md) and [Codex](authentication.md#codex-login). Use `login <provider> --import-local` to share the host login. |
| `asb mount [<id>]` / `asb unmount [<id>]` | **Windows** maps `/data` over SMB to a free drive letter. Use `--drive Z:` to choose one. **[macOS](workspaces.md#mount-sandbox-data-on-macos)** mounts `/data` with rclone over SFTP. Use `-w <workspace>` to mount or unmount just one workspace. Without `-w`, `asb unmount` disconnects all mounts for that sandbox. On **Linux**, use `asb sync` or `asb shell`. |
| `asb resize` | Resize a stopped sandbox and grow its guest filesystems; disks are grow-only; cpus/memory move freely |
| `asb delete [--forget] [--delete-disk]` | Tear down (state, CA, workspace disk preserved by default) |
| `asb gateway logs\|shell\|ssh\|diag` | Squid access log stream, gateway inspection, DNS/proxy diagnostics |
| `asb host diag` / `asb host natfix` | Host egress-stack dump / repair (vNIC IP, NetNat); `diag` is read-only and works without Hyper-V, `natfix` is elevated. `diag` also dumps the guest mgmt plane (Default Switch, per-VM IPs as reported via KVP, Key-Value Pair Exchange status) |
| `asb host netreset [--heavy]` | Restart the Default Switch vNIC (guests re-lease DHCP); `--heavy` restarts the hns service (re-creates ALL HNS networks). Elevated. Host-side recovery for the "VMs report no IP after a host reboot" failure mode |
| `asb config set\|show\|pull\|remove` | Centralize profiles/agents/harnesses in a git repo (automatically synced on most commands) |
| `asb config refresh <id>` / `asb config refresh --all` | Push saved secrets and local configuration to one running sandbox or all running sandboxes without pulling the repository or starting VMs. |
| `asb upgrade [--check]` | Install a newer stable host CLI or check availability without installing |
| `asb version` | Print the version |

A workspace's agent is a **default**, not a cage: `asb run --agent codex`
launches codex for that one run (the workspace's default is untouched),
while `asb workspace set-agent --agent opencode` makes opencode the default —
the next plain `asb run` launches it. Each agent keeps its own home on the
workspace disk (`agent-home/<agent>/`: the seeded config plus its persistent
state), and the first use of an agent on a workspace provisions it (config
seed + install + health, stamped — later runs skip straight to launch).
`asb workspace list` and `asb list --json` show the full agent set.

Homes are per workspace, so agents in different workspaces never share state:
each `asb run` can be open in its own terminal and they do not interfere (the
example OpenCode manifest points all four XDG bases — config, data, state, cache —
into the workspace's own home, and gives each workspace its own background
service port). Everything lands under `/data`, so sessions survive
`asb delete` + `asb new`.

[Documentation index](README.md) · [Getting started](../README.md)
