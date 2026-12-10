# Installation and host requirements

Install Git and [Go 1.27 or newer](https://go.dev/doc/install) before running the installer. `go version` must
meet the version in [`go.mod`](../go.mod). The supported host paths are Ubuntu
22.04/24.04 with KVM/libvirt and Windows with Hyper-V; the default guest is
Ubuntu 24.04. A macOS provider is not implemented.

On Linux, hardware virtualization must be enabled and `/dev/kvm` available.
The installer configures the virtualization packages, groups, storage pool
and AppArmor access; log out and back in after group changes. Verify with
`test -r /dev/kvm` and `virsh -c qemu:///system uri`.

On Windows, [enable Hyper-V](https://learn.microsoft.com/en-us/windows-server/virtualization/hyper-v/get-started/install-hyper-v)
through Windows Features and reboot if requested.
Install the OpenSSH client optional feature. The first host-network setup
needs an elevated PowerShell session. Later VM operations accept membership
in Hyper-V Administrators, but host-network repair still needs elevation.
Use the same user account so the state and encrypted credentials match.

### Windows (Hyper-V)

```powershell
git clone https://github.com/nathjw/agent-sandbox.git
cd agent-sandbox
.\install.ps1        # builds bin\asb.exe when missing/stale; installs to %LOCALAPPDATA%\asb\bin
```

`.\uninstall.ps1` removes the binary and PATH entry (host state under `~/.asb/` is kept).

### Linux (KVM + libvirt; Ubuntu 22.04 / 24.04)

```bash
git clone https://github.com/nathjw/agent-sandbox.git
cd agent-sandbox
./install.sh         # missing apt deps, groups, pool, AppArmor rules; builds + installs bin/asb
```

Both installers are local-only: they build this checkout (`build.sh` / `build.ps1`, run
when `bin/asb` is missing or older than the sources) and install that binary. There is
no download path and no version option — the binary reports
`0.0.0-dev+<git short SHA>`, plus `-dirty-<fingerprint>` when the tree has uncommitted
or untracked changes. Go must satisfy the version in `go.mod` whenever a build runs; an
up-to-date `bin/asb` is installed as-is. On Linux you can run the installer directly
(privileged steps use `sudo`) or with `sudo`; both provision your regular account.
`build.sh` never needs `sudo`; a fully provisioned host (with the kvm/libvirt groups
active) re-runs `install.sh` without a sudo prompt — package, group, pool, virsh and
AppArmor steps are skipped when already in place.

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

> **Sizing note:** the default profile sizes the pair at 16 GiB (sandbox) +
> 2 GiB (gateway).
>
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

The demo needs an initial Git commit. ASB also derives the guest's Git identity
from the host repository or global Git settings. If none are configured, set
these **inside your project**, replacing both values with your identity:

```sh
git config user.name "Your Name"
git config user.email "you@example.com"
```

Use `--global` only if you want those defaults for every repository.

## Update and removal

Update your checkout with `git pull --ff-only`, then rerun its installer.
Existing VM images are separate: see [image updates](images.md).

On Linux, remove `~/.local/bin/asb` to uninstall the CLI. On Windows, run
`.\uninstall.ps1` from the source checkout. Neither removes VM state or disks.
Use `asb delete` for sandbox lifecycle before removing the binary, and see
[storage retention](workspaces.md#lifecycle-and-storage) before deleting data.

If `asb` is not found, open a new terminal after installation. On Linux verify
that `~/.local/bin` is on PATH; on Windows the installer adds
`%LOCALAPPDATA%\asb\bin` to your user PATH.

[Documentation index](README.md) · [Getting started](../README.md)
