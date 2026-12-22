# Installation and host requirements

Use the [quick start](../README.md#install-agent-sandbox) to install the desktop
and terminal CLI together. The command verifies the installer against the latest
immutable GitHub release. The installer checks the platform archive against both
the SHA-256 digest from GitHub’s API and the checksum file on the [GitHub release](https://github.com/nathjw/agent-sandbox/releases).
The terminal CLI is a separate copy so `asb upgrade` and desktop rollbacks
work independently. For a **CLI-only install**, replace `--all` with `--release`
or `-All` with `-Release` in the quick start command. The default guest is Ubuntu 24.04.

After installing on any platform, [choose a config repo](configuration.md)
before running `asb build` or creating a sandbox. For the example setup, run
`asb config set nathjw/agent-sandbox-config-example`.

On Ubuntu, enable hardware virtualization and check that `/dev/kvm`, curl and sudo are available.
The installer configures the virtualization packages, groups, storage pool
and AppArmor access; log out and back in after group changes. Verify with
`test -r /dev/kvm` and `virsh -c qemu:///system uri`.

On Windows, [enable Hyper-V](https://learn.microsoft.com/en-us/windows-server/virtualization/hyper-v/get-started/install-hyper-v)
through Windows Features and reboot if requested. Install Git, the OpenSSH
client optional feature, PowerShell 7 and QEMU. Hyper-V commands use `pwsh`,
and the first VM build uses `qemu-img` to convert the base image to VHDX.

The desktop and CLI check PATH first, then the QEMU folder under Program
Files. The default Windows installation works without editing PATH.
To install QEMU if it is missing, run the following in PowerShell.

```powershell
winget install SoftwareFreedomConservancy.QEMU
```

For a custom location, add the folder containing `qemu-img.exe` to PATH
and restart the desktop or terminal. Check that `Get-Command pwsh` resolves
to PowerShell 7. Use an elevated session for initial network setup.
Later VM operations accept membership
in Hyper-V Administrators, but host-network repair still needs elevation.
Use the same user account so the state and encrypted credentials match.

## Optional source install

For development, install Git and
[Go 1.27 or newer](https://go.dev/doc/install), then clone the checkout.

```sh
git clone https://github.com/nathjw/agent-sandbox.git
cd agent-sandbox
```

Run `./install.sh` on Ubuntu or macOS, or `.\install.ps1` on Windows. Without release
flags, both installers use the checkout and rebuild missing or stale binaries.
Run `git pull --ff-only` and repeat to update a development build.
Release downloads require an immutable GitHub release. On Ubuntu and macOS install Python 3 and curl first.
To install a release instead, run `./install.sh --release` or
`.\install.ps1 -Release` as your regular user.

## macOS on Apple silicon

Use the [one-command installer](../README.md#install-agent-sandbox) from a native
arm64 terminal as your regular user. It checks the download with `shasum` and installs
the terminal CLI in `~/.local/bin`. It needs Git and SSH, and runs `brew install qemu` if
QEMU is missing. Go is only needed for [source builds](#optional-source-install).

If `~/.local/bin` isn't already on PATH, add
`export PATH="$HOME/.local/bin:$PATH"` to `~/.zprofile` for future zsh login
sessions. The quick start also sets it in the current terminal.

Check the installation before creating a sandbox. On a virtual Mac, the
outer host must expose hardware virtualization.

```sh
uname -m                     # arm64
sysctl -n kern.hv_support    # 1
command -v qemu-img qemu-system-aarch64 git ssh
asb version
asb config set nathjw/agent-sandbox-config-example  # on a fresh installation
asb build                    # optional, also runs on the first asb new
```

The native QEMU package provides the ARM UEFI firmware alongside the
executables. If the firmware is missing, check which QEMU is first on PATH.

QEMU uses fixed guest memory. Reserve additional memory
for macOS and disk space for the base, templates and growing workspace disks.
Use `asb ssh NAME` for the current forwarded port. Use `asb sync` to exchange
project changes. For Finder access, install rclone and
[mount sandbox data or a single workspace](workspaces.md#mount-sandbox-data-on-macos).

Choose an [Ubuntu profile](images.md#choosing-a-guest-distro). Both guests run
Linux arm64. [Orchestrator](harness-bundles.md#orchestrator-releases) requires a
release with the Linux ARM64 daemon. Intel Macs, macOS guests, nested sandboxes
and x86-only tools such as the SQL Server container are outside this configuration.

VM definitions, logs and pair policies live under `~/.asb/qemu` by default.
Use `asb status NAME` to inspect the gateway. If a worker exits, run
`asb stop NAME` followed by `asb start NAME`. See the
[network layout](networking.md#macos-network-layout) for details.

## Linux provisioning

`install.sh` is idempotent (safe to re-run). It installs only the missing packages from
`qemu-system-x86 libvirt-daemon-system virtinst qemu-utils openssh-client git age`, adds
your user to the `kvm` and `libvirt` groups, verifies `/dev/kvm` access, creates +
defines + starts + autostarts the `/var/lib/libvirt/asb` dir pool (base/,
sandboxes/.templates/, workspaces/), teaches the virt-aa-helper AppArmor profile the
pool paths, and installs the binary to `~/.local/bin/asb`. It also warns when no global git identity is set —
`asb new`/`asb sync` derive the sandbox's git identity from it.

**Re-login after the first run**: new group memberships (and a just-created
`~/.local/bin`) only apply to sessions started afterwards - `install.sh` says when that
applies. Verify with `asb version`.

## Sandbox sizing

On all platforms, a new sandbox gets one fewer vCPU than the host's logical
CPU count (at least one) and half the total physical memory reported by the
OS, rounded down to whole GiB. If half the host's memory is below 1 GiB,
the sandbox uses whole MiB instead. If the memory probe fails, the fallback
is 4 GiB. The gateway uses an additional four vCPUs and 2 GiB of memory.
The sandbox and workspace disks each default to 50 GiB.

Choose smaller values in **New sandbox** or pass `--cpus` and `--memory`
to `asb new` if you run several sandboxes together. Recreating a sandbox
keeps its saved sizes unless you override them.

> **Memory is dynamic (Hyper-V).** A VM boots with its requested amount, the
> host reclaims idle guest memory down to that same minimum, and a busy guest
> bursts to **double** it. That is what lets a host run many sandboxes at once:
> the request is a floor-plus-ceiling, not a fixed reservation. `asb resize
> --memory 4G` re-shapes it on a stopped VM. Nested sandboxes (`--nested`) are
> the one exception — Hyper-V rejects dynamic memory with exposed
> virtualization extensions, so they keep fixed memory.
>
> **libvirt/KVM has no automatic overcommit.** The domain is defined with the
> requested memory as both maximum and balloon target, so `asb resize --memory`
> moves it (setmaxmem + setmem) without a recreate, but the guest's memory is
> committed at boot: requesting more than the host has fails at start with
> `cannot set up guest memory`. Budget the sum of running sandboxes' memory
> against host RAM on Linux, and use `--memory` per sandbox to fit more.

## Git identity

Your project needs an initial Git commit. ASB derives the guest's Git identity
from the host repository or global Git settings. If none are configured, set
these **inside your project**, replacing both values with your identity:

```sh
git config user.name "Your Name"
git config user.email "you@example.com"
```

Use `--global` only if you want those defaults for every repository.

## Update and removal

Interactive release builds check GitHub at most once every six hours.
Choose **1** to install for the next invocation, **2** (Enter) to wait 24
hours, or **3** to skip that version. The current command continues.
Preferences live in `~/.asb/cli-update.json` under the active state root.
A failed automatic lookup is silent. Development builds, CI, pipes and JSON
output skip the prompt. Set `ASB_NO_UPDATE_CHECK=1` to disable automatic checks.

Use `asb upgrade --check` to check now or `asb upgrade` to install the latest
newer stable version, even after a skip. This replaces only the host CLI.
See [sandbox tools](agents.md#software-updates) and [VM images](images.md)
for separate updates.

On Linux and macOS, remove `~/.local/bin/asb` to uninstall the CLI. On Windows, run
`.\uninstall.ps1` from the [repository](../uninstall.ps1). Neither removes VM state or disks.
Use `asb delete` for sandbox lifecycle before removing the binary, and see
[storage retention](workspaces.md#lifecycle-and-storage) before deleting data.

If `asb` is not found, open a new terminal after installation. On Linux and macOS verify
that `~/.local/bin` is on PATH; on Windows the installer adds
`%LOCALAPPDATA%\asb\bin` to your user PATH.

[Documentation index](README.md) · [Getting started](../README.md)
