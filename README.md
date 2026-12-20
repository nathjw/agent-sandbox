# Agent Sandbox

Run coding agents in a disposable Linux VM with a copy of your Git project.
A gateway VM limits network access and supplies [host-managed credentials](docs/networking.md).

**[Agent Sandbox Desktop](desktop/README.md)** manages local sandboxes, workspaces,
network access and host settings. [Install the desktop in one command](desktop/README.md#install-the-desktop)
on Windows, Linux or macOS. The release includes its own matching `asb` CLI.

## Run Claude Code

**Give your agent this prompt**

> Follow https://github.com/nathjw/agent-sandbox#readme to install the latest
> stable asb on this host. Check virtualization and Git, load the example config,
> and pause for me to sign in to Claude Code and enter my GitHub token privately.
> Create the demo sandbox for this project and show me how to launch Claude.

**Or install manually** with hardware virtualization enabled and at least
6 GiB free for the pair shown below. Windows and Ubuntu use x64 hosts.

**macOS on Apple silicon** — run this command in a native arm64 terminal
as your regular user. Have Git and SSH on PATH. The installer uses Homebrew
if QEMU is missing. You don't need Go or a checkout of this repository.

```sh
installer=$(curl -q -fsSL https://raw.githubusercontent.com/nathjw/agent-sandbox/main/install.sh) && bash -c "$installer" -- --release && export PATH="$HOME/.local/bin:$PATH"
```

If the installer prints a PATH reminder, add the export to `~/.zprofile`
for future terminals. See [macOS setup](docs/installation.md#macos-on-apple-silicon).

**Ubuntu 22.04 / 24.04 with KVM** — run as your regular user. Setup uses
`sudo` for missing dependencies. Log out and back in if prompted.

```bash
installer=$(curl -q -fsSL https://raw.githubusercontent.com/nathjw/agent-sandbox/main/install.sh) &&
  bash -c "$installer" -- --release
```

**Windows with Hyper-V** — install Git, the OpenSSH client, PowerShell 7 and
QEMU. Open PowerShell and check both tools are on PATH before installing.

```powershell
Get-Command pwsh, qemu-img -CommandType Application -ErrorAction Stop
$installer = Invoke-RestMethod https://raw.githubusercontent.com/nathjw/agent-sandbox/main/install.ps1
& ([scriptblock]::Create($installer)) -Release
```

On Windows, open a new elevated PowerShell for initial VM setup.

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
