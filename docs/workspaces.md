# Workspaces and daily use

## Repository sync

Run `asb new --profile development --agent claude` from a Git project with an
initial commit. Creation copies the project to `/data/workspace/default` and
records the host path. The sandbox ID defaults to the directory basename.
Use an explicit ID when issuing commands from elsewhere.

```sh
asb sync push sandbox-demo
asb run sandbox-demo
asb sync pull sandbox-demo
```

Sync uses Git bundles over the managed SSH connection. No GitHub token or
remote is needed. Commits and working-tree snapshots travel together; dirty
source changes are replayed unstaged at the destination. Ignored files are
not a general file-copy channel. Keep build outputs and secrets out of the
project; do not assume every untracked local file is excluded.

A dirty destination or divergent history causes sync to refuse. Save your
host work before pulling and inspect both sides before resolving a conflict.
Do not use `--force` as the normal workflow: it stashes a destination where
possible and overrides guards. `--full` is for deliberate complete transfers.

For uncommitted agent edits, `git diff` shows what came back. If the agent
committed instead, use `git log`/`git show` or
compare against your starting commit; an empty working-tree diff does not
mean no work was transferred. Review before publishing any changes.

## Multiple workspaces and agents

`asb workspace new --help` describes adding another project to a VM pair.
Use `-w NAME` on `run` and `sync` to select it. Each workspace keeps its own
agent homes and sessions on `/data`; changing agents with `--agent` does not
change the project or permanently switch its default.

The DSH definition explicitly shares a sandbox-wide harness home, so its
provider settings and sessions are shared across those launches. See
[harnesses](harnesses.md).

## Lifecycle and storage

| Command | Effect |
|---|---|
| `asb stop sandbox-demo` | Stop both VMs; retain their disks and state |
| `asb run sandbox-demo` | Start if necessary and attach to the agent |
| `asb delete sandbox-demo` | Remove the VM pair; retain state, CA and workspace disk |
| `asb delete sandbox-demo --delete-disk` | Also delete the persistent workspace disk |
| `asb delete sandbox-demo --forget` | Also forget the sandbox state/configuration |

Sync valuable work back before destructive cleanup. `--delete-disk` removes
workspace files, agent sessions and DSH state on that disk. Recreate a retained
sandbox with `asb new --name sandbox-demo --profile development --agent claude`
from its host project to reuse its workspace disk. Use the same profile for
shared DSH-home behaviour. Refreshing templates does not upgrade existing VMs;
see [images](images.md).

On Linux, disk storage is under `/var/lib/libvirt/asb`; configuration, keys,
secrets and logs are under `~/.asb`. Windows and macOS store state and disks in `~/.asb`.
`asb show sandbox-demo` reports actual paths and sizing. Windows additionally
supports `asb mount` for an SMB drive mapping; Linux uses sync or SSH.

## Mount sandbox data on macOS

Like the Windows SMB share, `asb mount` opens the running sandbox's entire
`/data` tree. Finder shows files accessible to the guest's `agent` account.
The default repository is under `workspace/default` inside the mount.

Install [rclone](https://rclone.org/downloads/) with `nfsmount`
support on the Mac. The commands below use Homebrew. Only mounting needs
this dependency.

```sh
brew install rclone
rclone nfsmount --help
asb start sandbox-demo
asb mount sandbox-demo
open ~/asb-mounts/sandbox-demo/@data
```

To expose only one repository, use `-w`. For example, `asb mount sandbox-demo
-w default` exposes just `/data/workspace/default` at
`~/asb-mounts/sandbox-demo/default`. The full mount and scoped mounts can
coexist. Use `--path` with either form to choose an empty directory outside
asb's state and disk directories.

```sh
asb mount sandbox-demo -w backend --path "$HOME/Projects/guest-backend"
asb unmount sandbox-demo -w backend
asb unmount sandbox-demo
```

Without `-w`, unmount disconnects every volume for that sandbox.
Stopping or deleting the sandbox also unmounts it, and deleting a workspace
unmounts just that workspace. Close files and leave the directory in your
terminal if macOS reports it as busy. After a restart, run `asb mount` again.

Edits go to the guest. Your original host checkout changes only when you
sync back. Directory listings can take a few seconds to refresh. Run builds,
dependency installs and Git operations inside the guest for native performance
and Linux filesystem semantics.

**Local access** — rclone uses the existing SSH connection details for SFTP.
It exposes the selected tree through a temporary NFS service listening on
Mac loopback. Other local users and processes may be able to access it.
Use only on a trusted Mac. A full mount can include hidden configuration,
agent sessions and logs. If you want access limited to one project, unmount
the full volume before mounting that workspace alone.
The guest gets no new access to Mac directories. The SSH host key policy is
the same as the CLI's managed connections. No guest SMB service or macFUSE
driver is needed.

Mount logs and the private write cache are under
`~/.asb/mounts/<sandbox>/` by default. Writes flush on close. Normal
`asb unmount` removes the cache. If the process crashes, inspect the cache
and the guest for unsaved changes before deleting any files.

## Agent and shell tabs

`asb run` attaches a tmux session inside the sandbox: the first window is the
agent, the second is a login shell in the same workspace. Sessions are scoped
to the workspace and agent (`asb2-<workspace>-<agent>`), so changing the
workspace's agent starts or reattaches that agent's session instead of the
previous agent's. The `asb2-` namespace keeps these names distinct from legacy
workspace-only sessions (`asb-<workspace>`). Non-alphanumeric characters in a
component are escaped as `_xx`, so hyphens inside names cannot be confused
with the separators. `asb run --tmux <id>` attaches an extra one
(`asb2-<workspace>-<agent>-<id>`) so you can keep several independent
agent+shell pairs going. Switch by clicking
the window names in the status bar, or with `Ctrl-b n` (or `Ctrl-b 0` /
`Ctrl-b 1`); detach with `Ctrl-b d`. The session keeps running after detach,
and the next `asb run` for the same agent reattaches. A session that records a
different agent is replaced so a run never attaches to the wrong agent.
`asb run --no-tabs` launches the agent alone; piped/non-TTY runs do the same
automatically.

Exiting the agent — Ctrl-C or the agent's own quit — closes the whole session
and returns `asb run` to the host, so there is no second "exit" in the shell
tab. From either tab, `Ctrl-b X` asks before exiting the session. Exiting only
the shell tab leaves the agent running (the next run recreates the shell tab).

The status bar is dark grey (`#2B2B2B`) with a near-black badge carrying
🤖 `Agent Sandbox` and a lighter-grey active tab; the right side shows
`C-b n next | C-b d detach | C-b X exit`. Mouse support is enabled for the tab
bar, so clicking the window names still works. tmux is told the terminal does
24-bit colour, so themed agents render truecolor rather than a washed-out
256-colour approximation. If the prefix does nothing, the key is being eaten before the guest
tmux: from inside a host tmux session press `Ctrl-b` twice before the command,
and in a terminal that binds `Ctrl-b` (VS Code toggles the sidebar) click the
tabs or rebind the terminal shortcut.

It is ordinary tmux in the guest, so it behaves the same from Windows Terminal
and Linux terminals. The sandbox template bakes tmux; a sandbox created before
that can install it once with
`asb exec <id> -- sudo apt-get install -y tmux` — otherwise the default tabs
launch warns and falls back to the plain single-agent launch.

[Documentation index](README.md) · [Getting started](../README.md)
