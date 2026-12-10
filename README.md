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
```

The second command opens a host browser to authorize Claude Code. You need a
Claude account with Claude Code access. This walkthrough uses that one login;
it needs no GitHub token. For an existing host Claude login, API credentials,
or another agent, see [authentication](docs/authentication.md) and
[agent setup](docs/agents.md).

The CLI also seeds a built-in `default` profile on first use. Here we explicitly
use the example's `development` profile so the configuration is visible and
easy to copy. Config repos follow their `main` branch and are checked on each
command; [fork the example](docs/configuration.md) when you want your own policy.

## 3. Give an agent a real task

The included [expense-report demo](examples/expense-report) is a small Python
CLI that totals a CSV file. It uses only Python's standard library, available
in the sandbox. Copy it out of this checkout to make an independent project.

From the `agent-sandbox` directory on Linux:

```bash
cp -r examples/expense-report ../sandbox-demo
cd ../sandbox-demo
```

Or from the same directory in PowerShell:

```powershell
Copy-Item -Recurse examples/expense-report ../sandbox-demo
Set-Location ../sandbox-demo
```

In either shell, initialize the demo and create its sandbox:

```sh
git init -b main
git add .
git commit -m "Start expense report demo"
asb new --profile development --agent claude --cpus 2 --memory 4G
asb exec -- python3 -m unittest -v
asb run
```

If Git asks for your name/email, [configure your identity](docs/installation.md#git-identity)
and retry the commit first. `asb new` names the sandbox `sandbox-demo` from the
directory, builds the required templates, and copies the Git project into
`/data/workspace/default`. You do not need a separate build or initial sync.

When Claude opens, give it this task:

> Add an optional `--category` argument to `expenses.py` so I can report only
> one category. Preserve the current behaviour when omitted. Add tests for a
> matching category, an unknown category, and the unfiltered total. Run the
> tests and show me the result. Leave the changes uncommitted for my review.

The terminal has agent and shell tabs. Use `Ctrl-b n` to switch and `Ctrl-b d`
to detach; `asb run` reconnects. Exit Claude when the task is finished.

## 4. Check the result and bring it home

Back on the host, still in `sandbox-demo`:

```sh
asb exec -- python3 -m unittest -v
asb exec -- python3 expenses.py sample.csv --category travel
asb sync pull
git status --short
git diff
```

The filtered example should print `travel: 27.50` and `total: 27.50`.
Review the changes, then commit them yourself. Keep the host checkout unchanged
while the agent works: sync refuses a dirty or diverged destination. See
[workspace sync](docs/workspaces.md) for conflicts, committed changes and
sending later host edits back with `asb sync push`.

```sh
asb stop
```

`asb run` starts the pair again. When you want to remove the VMs, use
`asb delete`: the workspace disk and configuration remain for reuse. Explicit
disk deletion is separate; see [lifecycle and storage](docs/workspaces.md).

## Next steps

- [Customize profiles, agents and your own config repo](docs/configuration.md)
- [Use Codex, OpenCode, or the DSH browser harness](docs/agents.md)
- [Understand networking and credential boundaries](docs/networking.md)
- [Troubleshoot a first run](docs/troubleshooting.md)
- [All help pages and command reference](docs/README.md)
- [Build and contribute](docs/development.md)

Licensed under [MIT](LICENSE).
