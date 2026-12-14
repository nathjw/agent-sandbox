# Agent Sandbox

Run coding agents in disposable Linux virtual machines, with a copy of your
project and controlled network access. `asb` creates a sandbox VM for the agent
and a gateway VM that permits only the destinations in your network allowlist.
The host's hypervisor enforces that boundary, including against root in the
sandbox. Supported hosts are **Linux with KVM/libvirt** and **Windows with Hyper-V**.

Use it when you want an agent to install tools, edit code and run tests in its
own machine, then bring the results back to your checkout for review. Claude
Code, Codex and OpenCode run in the terminal; the optional DSH harness provides
a browser interface. Agent definitions and network policies are configurable.

```text
Your checkout  <-- git-bundle sync -->  Sandbox VM: agent + project
                                             |
                                      Gateway VM: allowlist
                                             |
                                      Permitted services
```

Host-managed credentials are injected by the gateway; the agent receives
placeholders. This applies to credentials configured through `asb`, not secrets
you put in project files or enter directly into an agent. Allowed services can
receive project data. See [security boundaries](docs/networking.md).

## 1. Install

You need Git, **[Go 1.27 or newer](https://go.dev/doc/install)**, hardware virtualization enabled, and a usable
hypervisor. Allow several GB for images/toolchains and enough RAM for both VMs:
the walkthrough requests 4 GiB for the sandbox plus the gateway's 2 GiB.
The first run downloads and builds VM templates; expect several minutes or
longer depending on your machine and connection. Later creations reuse them.

### Linux — Ubuntu 22.04 / 24.04, KVM + libvirt

```bash
git clone https://github.com/nathjw/agent-sandbox.git
cd agent-sandbox
./install.sh
```

The installer uses `sudo` for missing host packages, groups, storage and
AppArmor configuration. **Log out and back in** if it adds group memberships
or updates your PATH. Then run `asb version` in a new terminal.

### Windows — Hyper-V

Enable Hyper-V and install Git, Go and the OpenSSH client first. In PowerShell:

```powershell
git clone https://github.com/nathjw/agent-sandbox.git
cd agent-sandbox
.\install.ps1
```

Open a new PowerShell window and run `asb version`. The first VM/network setup
needs an elevated PowerShell window; subsequent VM operations also work for
members of Hyper-V Administrators. Continue as the same Windows user.

Both installers build this checkout. There is no binary-download installer.
See [installation and troubleshooting](docs/installation.md) for host setup,
PATH, privileges, storage, updates and removal. macOS is not supported.

## 2. Load the example configuration and sign in

The public [example config](https://github.com/nathjw/agent-sandbox-config-example)
contains a development profile, Claude/Codex/OpenCode definitions, and a clean
DSH harness. Run these commands on your **host**, not inside a VM:

```sh
asb config set nathjw/agent-sandbox-config-example
asb auth login claude
asb auth status
```

The login command opens a host browser to authorize Claude Code. Complete the
sign-in, then check the saved login with `asb auth status`. You need a Claude
account with Claude Code access. If you already use Claude Code on the host,
you can use `asb auth login claude --import-local` instead of the login command
above to reuse that session; keep the host Claude CLI installed for renewal.

The gateway supplies this authentication to Claude inside the sandbox. You do
not need to copy credentials into the VM or sign in again there. This workflow
uses your local checkout, so it needs no GitHub token. See
[authentication](docs/authentication.md) for API credentials and
[agent setup](docs/agents.md) for other agents.

The CLI also seeds a built-in `default` profile on first use. Here we explicitly
use the example's `development` profile so the configuration is visible and
easy to copy. Config repos follow their `main` branch. Most commands check for changes.
Software updates use the configuration already on disk. See [configuration](docs/configuration.md)
to fork the example and choose your own policy.

## 3. Start Claude in your project

Open a terminal on your host in the **existing Git repository you want Claude
to work on**. Use your project's checkout, not the `agent-sandbox` installation
directory. The repo needs at least one commit and a
[configured Git identity](docs/installation.md#git-identity).

Create the project's sandbox once, check that it is ready, then launch Claude:

```sh
asb new --profile development --agent claude --cpus 2 --memory 4G
asb status
asb run
```

`asb new` uses your repository directory's name as the sandbox ID, builds the
required templates, and copies the project into `/data/workspace/default`.
You do not need a separate build or initial sync. `asb status` shows the two
VMs and the gateway readiness checks.

`asb run` opens Claude in that sandbox with your project and the host-managed
login. To check the connection, ask it to summarize the repository and explain
how to run its tests. A successful response confirms it can reach the model
provider with your authentication. You can then give it work on your project.

On later visits, **run `asb run` from the same repository directory**. It starts
the VM pair if needed and reconnects to an existing agent session; you do not
repeat `asb new` or the login setup. The terminal has agent and shell tabs:
`Ctrl-b n` switches tabs, and `Ctrl-b d` detaches while leaving the session running.

## 4. Sync your work and review it

When the agent finishes, exit it or detach to return to your host terminal.
From the same project repository, bring its changes back and inspect them:

```sh
asb sync pull
git status --short
git diff
```

Uncommitted agent edits appear in `git diff`. If the agent made commits, use
`git log` and `git show` to review them. Review the result before publishing it.
Keep the host checkout unchanged while the agent works: sync refuses a dirty
or diverged destination. See [workspace sync](docs/workspaces.md) for conflicts
and how committed and uncommitted changes are transferred.

If you later edit the project on your host, send those changes into the sandbox
before resuming the agent:

```sh
asb sync push
asb run
```

When you are finished, stop the VM pair:

```sh
asb stop
```

The next `asb run` starts it again. When you want to remove the VMs, use
`asb delete`: the workspace disk and configuration remain for reuse. Explicit
disk deletion is separate; see [lifecycle and storage](docs/workspaces.md).

## Update sandbox tools

Use `asb update dev --check` to inspect selected tools in a running sandbox.
Apply one change with `asb update dev --agent codex` or review and confirm
installed tools with `asb update dev --all`. No workspace session is needed.
See [software updates](docs/agents.md#software-updates) for ownership,
pins, activity checks and recovery.

## Next steps

- [Customize profiles, agents and your own config repo](docs/configuration.md)
- [Use Codex, OpenCode, or the DSH browser harness](docs/agents.md)
- [Understand networking and credential boundaries](docs/networking.md)
- [Troubleshoot a first run](docs/troubleshooting.md)
- [All help pages and command reference](docs/README.md)
- [Build and contribute](docs/development.md)

Licensed under [MIT](LICENSE).
