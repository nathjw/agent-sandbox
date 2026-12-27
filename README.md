# Agent Sandbox

Agent Sandbox runs your AI coding agent in an isolated Linux virtual machine
on your computer. The agent can install packages, edit files and run tests on
a **copy of your Git project**. You review the changes and decide when to
bring them back.

You control which sites the agent can reach. A separate virtual machine
called the **gateway** blocks other connections and lets the agent use
services like GitHub without seeing your token.

The [example configuration](https://github.com/nathjw/agent-sandbox-config-example)
includes Claude Code, Codex, OpenCode and DSH. You can [bring your own
agent or harness](#make-the-config-yours), including browser-based tools,
by specifying how to install and run it.

[Install](#install-agent-sandbox) · [Desktop guide](#first-launch) · [Terminal guide](#use-the-terminal) · [All guides](docs/README.md)

![Agent Sandbox showing a project with controls to run an agent, open VS Code and copy changes back](docs/screenshots/workspaces.png)

## Install Agent Sandbox

Enable hardware virtualization, then run the command for your system as your
regular user. Paste the whole block as one command. It verifies the installer
against GitHub’s latest immutable release and installs the desktop app and the `asb` command-line tool.
[Full requirements and installation help](docs/installation.md)

### Windows x64

Enable Hyper-V and install Git, OpenSSH Client, PowerShell 7 and QEMU.
Run this in PowerShell 7. Initial network setup needs administrator rights
on the same account.

```powershell
& {
    $ErrorActionPreference = 'Stop'
    $api = 'https://api.github.com/repos/nathjw/agent-sandbox/releases'
    $r = Invoke-RestMethod "$api/latest"
    $a = @($r.assets | Where-Object { $_.name -ceq 'install.ps1' -and $_.state -ceq 'uploaded' })
    if (!$true.Equals($r.immutable) -or $a.Count -ne 1) { throw 'Expected an immutable GitHub release' }
    $file = New-TemporaryFile
    try {
        Invoke-WebRequest "$api/assets/$([long]$a[0].id)" -Headers @{Accept='application/octet-stream'} -OutFile $file.FullName
        if ("sha256:$((Get-FileHash $file.FullName).Hash)" -ne $a[0].digest) { throw 'Installer digest mismatch' }
        & ([scriptblock]::Create([IO.File]::ReadAllText($file.FullName))) -All
    } finally { $file.Delete() }
}
```

### Ubuntu x64 or macOS on Apple silicon

Use Python 3 and curl to verify the installer before running it.

- **Ubuntu 22.04 or 24.04** needs `/dev/kvm`, `curl` and `sudo`. The installer
  adds missing packages. Log out and back in if prompted.
- **macOS** needs a native arm64 terminal, Git, SSH and either QEMU or Homebrew.

```sh
python3 -I -c '
import hashlib, json, os, subprocess, sys
def get(path, accept):
    return subprocess.check_output(["curl", "-q", "-fsSL", "--proto", "=https", "-H", "Accept: "+accept, "https://api.github.com/repos/nathjw/agent-sandbox/releases/"+path])
r = json.loads(get("latest", "application/vnd.github+json"))
if r.get("immutable") is not True: sys.exit("Expected an immutable GitHub release")
a, = [a for a in r["assets"] if a["name"] == "install.sh" and a["state"] == "uploaded"]
script = get("assets/"+str(int(a["id"])), "application/octet-stream")
if a["digest"] != "sha256:"+hashlib.sha256(script).hexdigest(): sys.exit("Installer digest mismatch")
os.execl("/bin/bash", "bash", "-c", script, "--", *sys.argv[1:])
' --all && export PATH="$HOME/.local/bin:$PATH"
```

Add the PATH export to your shell profile if prompted.

## First launch

This example uses a Claude Code account and 6 GiB of free memory.
[Other agents](docs/agents.md) have their own sign-in steps.

Choose a local Git project with at least one commit and a
[Git name and email](docs/installation.md#git-identity). Start with no
uncommitted changes and leave the original folder unchanged until you
bring edits back.
Keep secrets out of the project. The agent can read the files you copy.

Open **Agent Sandbox** from Start on Windows, the Ubuntu application menu or
Apps on macOS.

1. Choose **Use example repository** to load agent settings and network
   rules. You'll select your own project in **New sandbox**.
2. Choose **development** under **Profile**, then **Build templates**.
   The first download and build can take several minutes.
3. **Add a GitHub token** so the agent can read private code on GitHub.
   [Create a fine-grained token](https://github.com/settings/personal-access-tokens/new?name=Agent+Sandbox&contents=read),
   select only the repositories you need and set **Contents** to **Read-only**.
   Paste the token into the app and select **Save token**.

   The app encrypts the token and stores it locally in **Global secrets**.
   Sandboxes with GitHub access enabled can use its permissions. The gateway
   adds it to matching outbound GitHub requests, so **the agent never sees
   the token**. Local project sync needs no token.
4. Choose **Sign in to Claude** and follow the browser prompts. When you
   see **Claude connected**, select **Continue**.
5. Select **New sandbox**, name it `demo`, choose your project's folder and
   select **claude**. Under **Resources and options**, set **vCPUs** to `2`
   and **Memory** to `4G`. Select **Create sandbox**.

<img src="docs/screenshots/new-sandbox.png" width="556" alt="New sandbox with the development profile, Claude, 2 vCPUs and 4 GiB of memory">

### Try a change

Select **Run agent** and ask Claude to do a small task.

> Add a test for an edge case in this project. Run it and show me what changed.

Open **Workspaces** and review the changes with **VS Code** or **Shell**.
Select **Pull** to copy commits and uncommitted edits back to your project.
**Push** copies changes in the other direction. Neither publishes to GitHub.

Select **Stop** when you're done. Your files and agent history stay in the
[sandbox](docs/workspaces.md) for next time.

## Use the terminal

Prefer the command line? Start in your Git project and run these commands
one at a time. On Windows, use PowerShell as administrator for initial setup.
Enter the [read-only GitHub token from step 3](#first-launch) at the secret
prompt, then sign in to Claude in your browser.

```sh
asb version
asb config set nathjw/agent-sandbox-config-example
asb secret add global gh
asb auth login claude
asb new --name demo --profile development --agent claude --cpus 2 --memory 4G
asb run demo
```

After [trying a change](#try-a-change), press `Ctrl-b` followed by `d` to
leave the session running. Review the files with `asb shell demo`. Type `exit` to
return to your computer, then run `asb sync pull demo` to bring changes back.
Use `asb stop demo` to stop and `asb run demo` to resume.

## Make the config yours

Check **Network → Allowed hosts** to see which sites the agent can reach.
Use a configuration repository you trust. To customize the example, run
these commands from your project's root folder.

```sh
cd ..
git clone https://github.com/nathjw/agent-sandbox-config-example.git my-asb
cd my-asb
asb config set "$(pwd)"
```

- Define your [agent's install and launch commands](docs/configuration.md) in `agents/<name>/agent.json`.
- For a service such as a browser-based coding tool, define a [harness](docs/harnesses.md#define-another-harness) in `harnesses/<name>/harness.json`.
- Set [allowed destinations](docs/networking.md) in `profiles/development/ports.json`.
- For [AO Android away from home](experiments/ts-poc/ao.md), add the [tailnet definitions](examples/tailnet) to your config repo. Run `asb config pull` and `asb harness tailnet` for one local or SSH-connected daemon.

Commit your changes on `main` and run `asb config pull`. The gateway picks
up new network rules the next time you run the agent.

[Other agents](docs/agents.md) · [Sign-in and tokens](docs/authentication.md) · [Troubleshooting](docs/troubleshooting.md) · [Updates](docs/installation.md#update-and-removal) · [MIT](LICENSE)
