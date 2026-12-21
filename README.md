# Agent Sandbox

Run coding agents in a disposable Linux VM with a copy of your Git project.
A gateway VM limits network access and supplies [host-managed credentials](docs/networking.md).

## Install Agent Sandbox

Run **one command** as your regular user. It installs [Agent Sandbox Desktop](desktop/README.md)
and the matching `asb` CLI on PATH from the same verified release.
Enable hardware virtualization first. [Host requirements and CLI-only install](docs/installation.md)

**Windows x64 · PowerShell** — enable Hyper-V and install Git, OpenSSH Client,
PowerShell 7 and QEMU. Put `pwsh` on PATH. Sandbox finds `qemu-img.exe` on
PATH or in the default QEMU folder under Program Files.

```powershell
& ([scriptblock]::Create((Invoke-RestMethod https://raw.githubusercontent.com/nathjw/agent-sandbox/main/install.ps1))) -All
```

**Ubuntu x64 or Apple silicon Mac · Terminal** — Ubuntu 22.04 / 24.04 uses
`sudo` for missing KVM dependencies. Log out and back in if prompted.
On macOS use a native arm64 shell with Git and SSH. Setup uses Homebrew
if QEMU is missing.

```sh
installer=$(curl -q -fsSL https://raw.githubusercontent.com/nathjw/agent-sandbox/main/install.sh) && bash -c "$installer" -- --all && export PATH="$HOME/.local/bin:$PATH"
```

If prompted, add the PATH export to your shell profile for future terminals.

Open **Agent Sandbox** from Start, the Ubuntu application menu or
**Apps** on macOS (`~/Applications/Agent Sandbox.app`). Windows needs administrator rights for initial
network setup. Use the same account throughout.

### First launch

**Get started** guides you through four steps.

1. Choose the [example configuration](https://github.com/nathjw/agent-sandbox-config-example)
   or connect a trusted Git repository or local clone.
2. Select a profile and click **Build templates**. The first build downloads
   the sandbox and gateway images and can take several minutes.
3. Save a GitHub token in **Global secrets** for use across sandboxes, or
   select **Skip**.
4. Sign in if needed, then click **New sandbox** and choose a local Git project
   with at least one commit.

Setup recognizes existing configuration and template builds. Once you have a
sandbox, the desktop opens your inventory directly.

## Run Claude Code

**Give your agent this prompt**

> Follow https://github.com/nathjw/agent-sandbox#readme to install the latest
> stable asb on this host. Check virtualization and Git, load the example config,
> and pause for me to sign in to Claude Code and enter my GitHub token privately.
> Create the demo sandbox for this project and show me how to launch Claude.

**Or use the CLI** after installation. Allow at least 6 GiB of free memory
for the pair shown below. On Windows use an elevated PowerShell for initial setup.

**Choose a config repo and sign in on the host.** ASB starts with no agents,
harnesses or profiles. Use the [example config](https://github.com/nathjw/agent-sandbox-config-example)
below or [clone it to customize it](#make-the-config-yours). Finish Claude Code
login in your browser.

```sh
asb version
asb config set nathjw/agent-sandbox-config-example
asb auth login claude
```

For [Codex](docs/authentication.md#codex-login), use `asb auth login codex` or
`asb auth login codex --import-local` to share your host ChatGPT login.

Create a [fine-grained GitHub token](https://github.com/settings/personal-access-tokens/new)
for just your project. Paste it at the terminal prompt, never into chat.

```sh
asb secret add demo gh
```

**Start in your project’s Git directory** with at least one commit and a
[Git identity](docs/installation.md#git-identity). The first build takes several minutes.

```sh
asb new --name demo --profile development --agent claude --cpus 2 --memory 4G
asb run demo
```

Ask Claude to explain how to run the tests. Detach with `Ctrl-b d`, reconnect
with `asb run demo`, or bring changes home with `asb sync pull demo`.

## Make the config yours

> Clone https://github.com/nathjw/agent-sandbox-config-example outside my project.
> Point asb at the local clone, review the development allowlist with me,
> commit my edits on main and verify the config sync.

**Or use Bash or PowerShell** outside your project.

```sh
git clone https://github.com/nathjw/agent-sandbox-config-example.git my-asb
cd my-asb
asb config set "$(pwd)"
```

Edit `profiles/development/ports.json`, then run `git commit -am "Adjust network access"`
and `asb config pull`. To share a fork, push to `main` and run
`asb config set YOUR-ACCOUNT/YOUR-REPO`. [Configuration guide](docs/configuration.md)

## Update asb

Release builds offer **Update now**, **Skip for 24h** or **Skip this version**.
Run `asb upgrade` anytime. [Installation and updates](docs/installation.md) ·
[All guides](docs/README.md) · [MIT](LICENSE)
