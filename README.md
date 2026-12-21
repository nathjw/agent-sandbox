# Agent Sandbox

Run Claude Code, Codex, OpenCode or DSH in a disposable Linux VM on your
computer. Your agent installs dependencies, edits code and runs tests on a
copy of your Git project. **You decide when to pull changes back.**

- A separate gateway VM blocks outbound connections unless your profile allows them.
- The gateway adds [host-managed tokens](docs/authentication.md) to matching requests
  so the agent can use a service without seeing the token.
- Stop both VMs between sessions. Your files and agent history stay on the
  [workspace disk](docs/workspaces.md).

[Install](#install-agent-sandbox) · [Desktop quick start](#first-launch) · [CLI quick start](#run-claude-code) · [All guides](docs/README.md)

![Agent Sandbox desktop showing the running demo workspace, agent selector, shell, VS Code and Git sync controls](docs/screenshots/workspaces.png)

## Install Agent Sandbox

Enable hardware virtualization. As your regular user, run the command for
your platform to install the desktop app and `asb` CLI. [Requirements and CLI-only install](docs/installation.md)

### Windows x64

Enable Hyper-V and install Git, OpenSSH Client, PowerShell 7 and QEMU.
Run the installer in PowerShell. Initial network setup requires administrator
rights on the same account.

```powershell
& ([scriptblock]::Create((Invoke-RestMethod https://raw.githubusercontent.com/nathjw/agent-sandbox/main/install.ps1))) -All
```

### Ubuntu x64 or macOS on Apple silicon

- **Ubuntu 22.04 or 24.04** requires `/dev/kvm`, `curl` and `sudo`.
  Setup installs missing packages. Log out and back in if prompted.
- **macOS** requires a native arm64 terminal, Git, SSH and either QEMU or Homebrew.

```sh
installer=$(curl -q -fsSL https://raw.githubusercontent.com/nathjw/agent-sandbox/main/install.sh) && bash -c "$installer" -- --all && export PATH="$HOME/.local/bin:$PATH"
```

Add the PATH export to your shell profile if prompted.

## First launch

Both quick starts use a local Git project with at least one commit and a
[Git identity](docs/installation.md#git-identity). Allow 6 GiB of RAM for the
example below, including 2 GiB for the gateway. Keep secrets out of project files.

Open **Agent Sandbox** from Start, the Ubuntu application menu or Apps on macOS.

1. In **Get started**, choose **Use example repository** for the
   [agent settings and network rules](https://github.com/nathjw/agent-sandbox-config-example).
2. Choose **development** and **Build templates**. The first download and
   build can take several minutes.
3. **Skip** the GitHub token. Local sync needs no token or remote.
4. **Sign in to Claude** in your browser. When the button reads **Claude connected**,
   select **Continue**. You can also **Skip** and sign in later under **Global secrets**.
5. Select **New sandbox**, name it `demo`, choose your project folder and select **claude**.
6. Under **Resources and options**, enter `2` for **vCPUs** and `4G` for
   **Memory**. Leaving **Memory** blank gives a new sandbox half your computer's RAM.

<img src="docs/screenshots/new-sandbox.png" width="556" alt="New sandbox dialog with the development profile, Claude, 2 vCPUs and 4 GiB of memory">

Select **Create sandbox**, then **Run agent**. Try asking Claude to
*add a test for an edge case and run it*.

In **Workspaces**, review edits using **VS Code** or **Shell**. With a clean
local working tree, use **Pull** to bring back commits and uncommitted edits.
**Push** sends local changes into the sandbox.

## Run Claude Code

To start from the CLI instead, run these commands in your Git project and
sign in when your browser opens. On Windows, elevate PowerShell for initial setup.

```sh
asb version
asb config set nathjw/agent-sandbox-config-example
asb auth login claude
asb new --name demo --profile development --agent claude --cpus 2 --memory 4G
asb run demo
```

Press `Ctrl-b`, then `d` to detach. Run `asb run demo` to reconnect,
`asb sync pull demo` to bring changes back or `asb stop demo` to stop both VMs.
See [Codex sign-in](docs/authentication.md#codex-login) and [other agents](docs/agents.md).

## Make the config yours

Check which services your agent can reach under **Network → Allowed hosts**.

<img src="docs/screenshots/allowed-hosts.png" width="744" alt="Allowed hosts filtered by openai, showing the API and authentication hosts on ports 80 and 443">

To customize access, clone the example outside your project.

```sh
git clone https://github.com/nathjw/agent-sandbox-config-example.git my-asb
cd my-asb
asb config set "$(pwd)"
```

Edit `profiles/development/ports.json`, commit on `main`, then run
`asb config pull`. The gateway refreshes on the next agent run.

[Configuration](docs/configuration.md) · [Network access](docs/networking.md) · [Troubleshooting](docs/troubleshooting.md) · [Updates](docs/installation.md#update-and-removal) · [MIT](LICENSE)
