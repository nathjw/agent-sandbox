# asb — agent sandbox CLI

`asb` is a CLI that runs TUI coding agents (Claude Code by default; any agent
definable via an agent definition) inside **disposable VM pairs** with
**deny-by-default egress**. Your credentials never enter the VM, and the sandbox can only
reach the network through an allowlisted proxy — enforced at the hypervisor, where root
inside the guest can't touch it.

```
┌────────────────────────── Windows / Linux host ───────────────────────────┐
│                                                                            │
│  ~/.asb/  state, secrets (DPAPI/age), profiles, agents, disks (pool: Linux)│
│                                                                            │
│      ┌── private network ──────────────────────────────────────┐           │
│      │                                                          │           │
│      │   ┌────────────────┐          ┌────────────────────┐    │ provider  │
│      │   │  sandbox VM    │  HTTP/S  │   gateway VM       │    │  ACLs     │
│      │   │  agent + repo  ├─────────►│  Squid ssl_bump    ├────┼──► egress │
│      │   │  (your agent)  │  + DNS   │  + dnsmasq         │    │  (NAT)    │
│      │   └────────────────┘          └────────────────────┘    │           │
│      │        deny all other egress (hypervisor-enforced)       │           │
│      └──────────────────────────────────────────────────────────┘           │
└────────────────────────────────────────────────────────────────────────────┘
```

## Why

Coding agents want broad network access and hold live credentials. `asb` inverts that:

1. **Deny-by-default egress.** The sandbox's only route out is the gateway;
   hypervisor-enforced ACLs (Hyper-V extended ACLs on Windows, libvirt nwfilter on
   Linux) drop everything else. The rules live on the host, outside the guest's
   reach — even root in the VM cannot disable them.
2. **Allowlist proxy.** The gateway runs Squid (ssl_bump) passing only allowlisted hosts;
   TLS is intercepted with a per-sandbox CA that the sandbox trusts. DNS is gated the same
   way (dnsmasq, default-deny), and DoH/DoT providers are never allowlistable. WebSocket
   upgrades are off by default and opt-in per profile endpoint (wss only); after the
   upgrade the tunnel is opaque, so each grant is deliberately narrow.
3. **Credential injection.** Secrets stay on the host, encrypted at rest (DPAPI on Windows,
   age on Linux). The gateway injects auth headers into matching proxied requests (scoped
   to the sandbox's source IP and the bound host:port), so the sandbox only ever sees
   placeholder env values.
4. **Disposable by design.** Sandboxes are create → run → sync → delete. The workspace
   disk is a separate virtual disk (VHDX on Windows, qcow2 on Linux) that survives
   `delete` by default, so state is recoverable but the compute is throwaway.

## Platform

Dual-host: one provider per host OS, auto-detected (or forced with `ASB_PROVIDER=hyperv`
or `ASB_PROVIDER=libvirt` — a provider that does not match the host OS is rejected):

- **Windows** — Hyper-V enabled (the default on Windows hosts).
- **Linux** — KVM + libvirt via `qemu:///system` (the default on Linux hosts; tested on
  Ubuntu 22.04 / 24.04).

Every VM-touching verb exits early (exit 3) on a host with no usable provider. State
lives under `~/.asb/` (override with `ASB_STATE_ROOT`). On Linux, disk bytes (base
image, template and clone disks, workspace disks) live in the `/var/lib/libvirt/asb`
dir pool the installer creates — `~/.asb` keeps state, secrets, and the CA.

### Nested sandboxes

A sandbox can itself be a host: `asb new --nested` exposes hardware
virtualization to the guest (plus NIC MAC spoofing — nested frames cross two
virtual switches) and bakes the KVM/libvirt userspace into the template, so
`asb` runs inside the sandbox and creates sandboxes of its own. Useful for
developing and testing asb on the platform it targets.

Host prerequisites, which asb cannot set for you:

- **Hyper-V:** VT-x/EPT, Windows 10 / Server 2016+, VM config version ≥ 8.0, and
  the guest VM must be **off** for `Set-VMProcessor -VMName <vm>
  -ExposeVirtualizationExtensions $true`. Dynamic memory must be off (it is
  incompatible with nested virt) and the host VM's adapters need
  `Set-VMNetworkAdapter -MacAddressSpoofing On` so inner guests' MACs survive
  the outer switch.
- **libvirt:** `/dev/kvm` must exist and the host CPU must expose `vmx`/`svm`;
  nested guests inherit them via `host-passthrough`.

Verify inside the sandbox: `grep -cE 'vmx|svm' /proc/cpuinfo` > 0,
`ls -l /dev/kvm`, `command -v virsh qemu-img`, `sudo virsh -c qemu:///system uri`.

Nested egress chains automatically. A sandbox has no direct route out — its only
path is its gateway proxy — so a gateway created inside a sandbox forwards to the
sandbox's own upstream proxy (`cache_peer` + `never_direct`) and trusts its CA.
Detection reads `ASB_PARENT_PROXY`, then the host's proxy environment, then
`/etc/environment`; override with `ASB_PARENT_PROXY`,
`ASB_PARENT_PROXY_CA`, `ASB_PARENT_DNS`. Two consequences worth knowing:

- Policy is the **intersection** of both allowlists, so chaining can never widen
  what a sandbox reaches. A host the outer proxy blocks stays blocked.
- `asb build` inside a nested sandbox goes through that sandbox's gateway, so
  `cloud-images.ubuntu.com` must be allowed there too (it ships in the default
  seed for exactly this reason).

Nested builds are slow by nature — the inner template is a full cloud-init
install running two virtualization layers deep; budget ~25 minutes.

```bash
asb new --nested --cpus 4 --memory 6G --disk 30G --workspace-disk 30G
```

Sizing matters: the sandbox defaults (8 CPU / 16 GiB / 50 GB) assume a real
host, so pass explicit flags when the outer machine is itself a VM.

## Install

### Windows (Hyper-V)

```powershell
git clone <repo> && cd asb
.\install.ps1        # builds bin\asb.exe when missing/stale; installs to %LOCALAPPDATA%\asb\bin
```

`.\uninstall.ps1` removes the binary and PATH entry (host state under `~/.asb/` is kept).

### Linux (KVM + libvirt; Ubuntu 22.04 / 24.04)

```bash
git clone <repo> && cd asb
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

## Quick start

```powershell
asb new                       # sandbox "myslice" (cwd basename) — requires a profile + agent:
asb new --profile default --agent claude
asb build                     # base image (upstream-checked) + VM templates (idempotent)
asb secret add global claude  # store ANTHROPIC_AUTH_TOKEN for every sandbox (DPAPI/age)
asb auth login claude --import-local  # reuse the host Claude login, including claude.ai connectors
asb secret add gh             # GITHUB_PAT for THIS sandbox (overrides the global gh)
asb run                       # boot the VM pair + Claude Code in tmux tabs (agent + shell)
asb run --no-tabs             # plain agent only, no tmux tabs
asb run --agent codex         # one-off: a different agent for this run
asb sync push                 # push host repo state into the VM (git bundles)
#   …agent works in the VM…  asb sync pull
asb status                    # VM states, gateway readiness, drift advisories
asb stop                      # quiesce the pair
asb delete                    # tear it down (workspace disk + state preserved)
```

The sandbox id defaults to the current directory's basename, so `asb` is effectively
per-project: `cd myrepo; asb new --profile default --agent claude; asb run`.

Every verb writes a per-invocation log under `~/.asb/logs/`; add `--debug` (or
`ASB_DEBUG=1`) for verbose timing.

### Agent + shell in one terminal

`asb run` attaches a tmux session inside the sandbox: the first window is the
agent, the second is a login shell in the same workspace. Every plain run in a
sandbox attaches to the SAME session; `asb run --tmux <id>` attaches an extra
one (`asb-<workspace>-<id>`) so you can keep several independent agent+shell
pairs going. Switch by clicking
the window names in the status bar, or with `Ctrl-b n` (or `Ctrl-b 0` /
`Ctrl-b 1`); detach with `Ctrl-b d`. The session keeps running after detach,
and the next `asb run` reattaches. `asb run --no-tabs` launches the agent
alone; piped/non-TTY runs do the same automatically.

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

### Base image updates

Ubuntu publishes a fresh Noble cloud image every few weeks at the same
`cloud-images.ubuntu.com/noble/current/` path. `asb build` checks the published
`SHA256SUMS` on **every** run: when the digest differs from every base already on
disk, the new image is downloaded, verified and converted beside the old ones,
and the templates are rebuilt onto it (the base digest is part of the
build-if-changed gate, so no `--force` is needed).

Base disks are content-addressed (`base/noble-server-cloudimg-amd64-<sha12>.vhdx`,
with a `.sha256` provenance sidecar), so acquiring a new one **never touches the
file an existing template parents** — running sandboxes keep working on the base
they were built from. A base is deleted only when no template points at it any
more, which happens on the first `asb build` or `asb delete` after the last
sandbox on that lineage is gone.

`asb run` checks upstream at most once a day (a ~1 KB request, 5 s budget) and,
when the templates are behind the published image, warns:

```
! a newer Ubuntu base image is available (upstream 1a2b3c4d5e6f, templates
  built from 9f8e7d6c5b4a) — run 'asb build' to fetch it, then recreate the
  sandbox ('asb delete sbx' + 'asb new sbx') to run on it
```

`asb start` prints the same advisory from the cached observation without any
network access. An offline build falls back to the newest local base instead of
failing.

## Guest diagnostics

Each sandbox captures a bounded diagnostic snapshot at boot and every 15 minutes
into **`/data/logs/diag/<utc-stamp>/report.txt`** on its persistent workspace
disk. `/data` survives `asb delete`, so when a sandbox is unreachable (for
example after a host restart) the evidence from the wedged boot is still readable
from the recreated sandbox: `asb exec -- ls /data/logs/diag` then
`asb exec -- sudo cat /data/logs/diag/<stamp>/report.txt`.

The capture covers the failure domains that can strand a sandbox: the guest-IP
channel (`hv-kvp-daemon` unit state, the running kernel's daemon path, the
next-boot kernel check, the KVP dispatcher's own verdict), apt/upgrade provenance,
DHCP/netplan/DNS state, failed units, and bounded kernel/journal tails. It reads
no secret material, rotates the newest 144 captures, and skips when `/data` is
nearly full. Turn it off per sandbox with `asb new --diag-capture=false` (no
measurable cost when on: idle-IO, nice 10, a few hundred KB per capture).

## Commands

Sandbox ids are optional positionals — omitted means "infer from the cwd basename".

| Command | What it does |
|---|---|
| `asb new --profile P --agent A` | Create a sandbox: VM pair + gateway + default workspace (`--name`, sizing overrides, `--diag-capture=false` to disable guest diagnostics, `--nested` to let the sandbox host sandboxes of its own). The guest distro comes from the profile |
| `asb build [--force] [--images k,k] [--distro d] [--nested]` | Check upstream for newer base images, acquire them when published, and build templates (idempotent; content-hash + base-image gated). `--distro` limits the sandbox template to one guest (default: every supported distro) plus the shared gateway; `--images` addresses build-info keys directly. Old base images are reclaimed once no template parents them. `--nested` bakes the KVM/libvirt toolchain into the sandbox template; `asb new --nested` rebuilds automatically when it is missing |
| `asb list [--json]` | List sandboxes (works without Hyper-V) |
| `asb start` / `asb stop [--all]` | Boot / quiesce the VM pair (sandbox first, then gateway) |
| `asb status` | VM states + the seven gateway readiness checks + drift advisories |
| `asb show [--json]` | The sandbox's full record in one view, grouped into identity / network (+ a VM table) / storage / security / workspaces / gateway-services sections on a color tty (flat key/value on a pipe). Covers identity (status, timestamps, profile, agent, nested), the private network (subnet, switch, egress IP), both VMs (name, IP, live state), sizing + workspace disk, CA fingerprint, effective secret names, workspaces / host services / harnesses. Static and gate-free — unlike `status`, it needs no VM runtime (VM states render as Unknown), and a spinner covers the VM snapshot on a tty |
| `asb run [-w ws] [--agent A] [--no-tabs] [--tmux [id]] [-- agent args…]` | Start the pair (if needed) and launch the workspace's agent; `--agent A` rides that one run; tabs are the default (agent + workspace shell in tmux, reattaches to a live session), `--no-tabs` launches the agent alone; `--tmux <id>` attaches an EXTRA tmux session for the same workspace (plain runs share one), so several agent+shell pairs can run side by side; args after `--` pass through verbatim |
| `asb harness <harness> [<id>]` | Install/start a global harness (web UI) and tunnel to it |
| `asb shell` / `asb exec -- cmd…` | Interactive SSH in the workspace / run a captured command as the agent user |
| `asb code` | Open the workspace in VS Code Remote-SSH |
| `asb ssh [--write]` | Print (or upsert) the SSH config block for the sandbox VM |
| `asb sync push\|pull [-w ws] [--full]` | Git-bundle repo sync host↔sandbox, with dirty/divergence gates (`--force` overrides) |
| `asb workspace new\|delete\|list\|set-agent` | Workspaces: one repo/dir per workspace with per-agent homes on its disk; `set-agent` switches the workspace's default agent |
| `asb secret add\|list\|remove` | Encrypted credential store + gateway injection bindings (values never on argv, never printed). Presets: bare `add gh` = this sandbox (overrides global), `add global gh` = every sandbox, `add gh:<owner>` = one GitHub account/org; `list` shows the effective view with each binding's source |
| `asb auth login\|status\|logout` | Host OAuth login and gateway renewal for Claude Code; `login claude --import-local` shares the native host login. See [Claude OAuth](docs/claude-oauth.md) |
| `asb mount` / `asb unmount` | SMB-map the sandbox `/data` share to a host drive letter |
| `asb resize` | Resize a stopped sandbox and grow its guest filesystems; disks are grow-only; cpus/memory move freely |
| `asb delete [--forget] [--delete-disk]` | Tear down (state, CA, workspace disk preserved by default) |
| `asb gateway logs\|shell\|ssh\|diag` | Squid access log stream, gateway inspection, DNS/proxy diagnostics |
| `asb host diag` / `asb host natfix` | Host egress-stack dump / repair (vNIC IP, NetNat); `diag` is read-only and works without Hyper-V, `natfix` is elevated. `diag` also dumps the guest mgmt plane (Default Switch, per-VM IPs as reported via KVP, Key-Value Pair Exchange status) |
| `asb host netreset [--heavy]` | Restart the Default Switch vNIC (guests re-lease DHCP); `--heavy` restarts the hns service (re-creates ALL HNS networks). Elevated. Host-side recovery for the "VMs report no IP after a host reboot" failure mode |
| `asb config set\|show\|pull\|remove` | Centralize profiles/agents/harnesses in a git repo (auto-pulled on every command) |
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
seeded opencode shape points all four XDG bases — config, data, state, cache —
into the workspace's own home, and gives each workspace its own background
service port). Everything lands under `/data`, so sessions survive
`asb delete` + `asb new`.

## Configuration

Two independent, user-owned concepts — neither has defaults beyond the first-install seeds:

- **Profiles** (`~/.asb/profiles/<name>/`) shape the **gateway** and pick the **sandbox
  guest**: the egress allowlist (`networkAllow` groups, port-scoped), opt-in wss grants
  (`webSocketAllow`), gateway-path host services, the direct (non-proxy) egress set
  (`directAllow`), and `distro` (REQUIRED — see below). The seeded `default` profile
  allows a broad toolchain set (Anthropic, GitHub, npm, PyPI, apt, NuGet, Docker
  registries, VS Code update channels, …), no direct egress, and `"distro": "ubuntu"`.
- **Agents** (`~/.asb/agents/<name>/`) shape the **workspace**: an `agent.json` manifest
  (`install` / `run` / `health` commands with `{agentHome}`, `{workspace}`, `{args}`
  tokens) plus a `config/` directory seeded into the workspace's agent home. First run
  seeds `claude`, `codex`, and `opencode` definitions.
- **Harnesses** (`~/.asb/harnesses/<name>/`) are sandbox-global web services (e.g.
  `dsh`): a `harness.json` manifest plus an optional `config/` seed tree pushed into
  the service's home on first `asb harness`.

To share config across machines, point `asb` at a git repo with `agents/`, `profiles/`,
and `harnesses/` folders at its root — every command then re-checks it (cheap
`git ls-remote`) and pulls when `main` moved:

```powershell
asb config set owner/repo     # GitHub shorthand; full URLs + local paths work
asb config show / pull / remove
```

### GitHub credentials per owner

A fine-grained personal access token is owned by **one** user or organization:
GitHub's docs state each token "is limited to access resources owned by a
single user or organization", and the fine-grained limitations include
"access multiple organizations at once". One token therefore cannot cover both
`github.com/nathjw/*` and `github.com/OctopusDeploy/*`.

asb supports one token per top-level owner plus a default:

```bash
asb secret add global gh                 # default token (context-free calls)
asb secret add global gh:nathjw          # token for github.com/nathjw/*
asb secret add global gh:OctopusDeploy   # token for github.com/OctopusDeploy/*
asb secret add mybox gh:nathjw           # sandbox-scoped override
```

The gateway selects the token from the request:

- git/REST paths: `github.com/<owner>/…`, `api.github.com/repos/<owner>/…`,
  `/orgs/<owner>/…`, `/users/<owner>/…`
- `gh` GraphQL: the endpoint is always `/graphql`, so the sandbox-side `gh`
  shim sends a public `asb-gh-owner-<owner>` placeholder in `Authorization`;
  the gateway swaps it for that owner's PAT.
- no owner context (`/user/repos`, `gh repo list`, …): the plain `gh` token.
- an owner without a usable token, including an unknown `gh` placeholder:
  the plain `gh` token, when configured.

Real tokens never enter the sandbox; the shim only handles public
placeholders. A fine-grained token still needs the organization's approval
policy satisfied, and its repository/permission selection is unchanged.


`profile.json` must name the sandbox guest's distro — there is no implicit default:

```json
{ "distro": "ubuntu", "injectGitCredentials": true }
```

| `distro` | Guest | Base image |
|---|---|---|
| `ubuntu` | Ubuntu 24.04 LTS (Noble Numbat) | `noble-server-cloudimg-amd64.img` |
| `kali` | Kali Linux 2026.3 (`current/`) | `kali-linux-<ver>-cloud-genericcloud-amd64.tar.xz` (raw disk inside) |

Both are cloud-init images. The **gateway is not selectable**: it runs asb's own
Squid/dnsmasq stack and always uses Ubuntu.

The distro is recorded on the sandbox at create time, so **editing a profile never
changes a running sandbox** — it shapes the next `asb new` (or a `delete` + `new`
recreate). Each distro gets its own base image and its own sandbox template
(`sandbox` for Ubuntu, `sandbox-<distro>` in build-info), and templates for the other
distro are left alone.

`asb build` builds every supported distro by default; `asb build --distro kali` builds
just that one plus the shared gateway template. `asb new` builds the profile's distro
on demand, so a Kali profile works without a separate build step.

Distro differences live in `spec/artifacts/cloud-init/`: the
`packages.sandbox.<distro>.<provider>.yaml`, `runcmd.sandbox.<distro>.<provider>.yaml`
and `write-files.distro.<distro>.yaml` fragments. The toolchain is ONE shared
`toolchain.yaml`; the few values that differ per distro (vendor apt suite, repo
flavour) are `{{ASB_APT_SUITE}}` / `{{ASB_VENDOR_OS}}` tokens rendered from the
distro definition, so a distro bump cannot leave a stale codename behind. Kali takes
its Hyper-V daemon from Debian's `hyperv-daemons`, its vendor apt suites from Debian
`bookworm` (Kali rolling tracks Debian testing; Docker and HashiCorp publish no `kali`
suite), and its own apt sources from `kali.download` — one host that serves both the
cloud image and the `kali-rolling` repository, instead of the `http.kali.org` mirror
redirector. Everything else — netplan, the egress guard, diagnostics, agent homes — is
shared.

A Kali build needs `kali.download` reachable from the build host (and, in a sandboxed
build host, allow-listed). Ubuntu builds need only the usual toolchain set.

Two more things the Kali guest needs and gets automatically: its cloud image ships no
baked network config, so the seed ISO carries a NoCloud `network-config` (DHCP on
`eth0`, applied by cloud-init's network stage before `systemd-networkd` starts), and —
because Kali's boot-time netplan generator produces nothing on a seedless clone — the
management NIC and the pipeline-pushed private/egress NICs are **systemd-networkd
units**, not netplan. Its Hyper-V daemon comes from `hyperv-daemons` rather than
Ubuntu's `linux-cloud-tools-*`.

The `genericcloud` image is Kali's **minimal** cloud build: it ships no pentest tooling.
The Kali template installs `kali-linux-headless` — every Kali tool that works without a
GUI (metasploit, nmap, sqlmap, impacket, responder, hydra, john, hashcat, …) — so every
Kali sandbox starts with the full toolkit. That roughly triples the template's installed
size and adds ~10 minutes to the build; `kali-linux-large` / `kali-linux-everything`
add GUI apps on top and can be swapped in the Kali packages fragment.

**Ubuntu 26.04 (resolute) is not the default yet.** Its Squid 7.7 aborts under this
gateway config (SMP worker kids: "sslcrtd_program helpers are crashing too rapidly",
then an xcalloc overflow), so the gateway never becomes ready. Porting the gateway to
Squid 7 is its own change; `ubuntu` stays on the validated 24.04 LTS until then.

### Direct (non-HTTP) egress

The proxy is an HTTP/HTTPS proxy: it cannot carry SSH, SMB, a database protocol, or
anything else that does not speak HTTP `CONNECT`. Those destinations are reachable only
through `directAllow` — a per-profile list of host IPs and the TCP ports allowed on each:

```json
{
  "networkAllow": { "github": ["github.com"] },
  "directAllow": [
    { "ip": "192.168.1.50", "ports": [22, 23] },
    { "ip": "192.168.1.51", "ports": [22] }
  ]
}
```

The hypervisor ACL on the sandbox's private NIC admits exactly those `(ip, port)` pairs
(stateful, so replies return) and still drops everything else — root in the guest cannot
widen it. The gateway already forwards and NATs the traffic, so the target sees the
**host's** address, not the sandbox's, and DNS is untouched: targets are IP literals, so
no name ever needs to resolve in the sandbox.

Rules the loader enforces (loud errors, no silent narrowing):

- IPv4 unicast literals only — no hostnames, no CIDR, no IPv6.
- Ports 1–65535, TCP only; `53` and `3128` are refused (the DNS gate REJECTs forwarded
  port 53, and 3128 is the proxy's own port).
- Targets inside `10.42.0.0/16` (the private sandbox network) or `192.168.64.0/24` (the
  shared egress network) are refused: the gateway's control plane and other sandboxes'
  egress addresses are not sandbox-reachable. Reach the **host** with `hostServices`.
- Changing the set is picked up on the next `asb run` (elevated re-apply, same path as a
  `hostServices` change) — no recreate needed.

Two things this deliberately does not do:

- **Credentials.** asb does not seed keys into the sandbox. Generate a keypair in the
  sandbox and authorize it on the target (or add the key to the workspace disk) as a
  separate, per-sandbox step.
- **Nested sandboxes.** An inner sandbox's direct egress crosses the *outer* sandbox's
  private NIC, which only admits the outer gateway's proxy and DNS ports. Direct targets
  are a host-level feature; use the proxy path for nested work.

Note that allowing port 22 to a host also lets the agent open SSH tunnels through it
(`ssh -L`/`-D`) wherever the target itself can reach — the port lock constrains the
transport, not what the target proxies.

### WebSocket (wss)

WebSocket is off by default. Squid drops the `Upgrade` header unless a profile grants a
specific endpoint:

```json
{
  "networkAllow": { "realtime": ["ws.example.com"] },
  "webSocketAllow": [
    { "host": "ws.example.com", "pathPrefix": "/v1/stream", "subprotocols": ["json"] }
  ]
}
```

A grant is deliberately narrow: exact hostname (no wildcards or IP literals), wss only
(port defaults 443; 80 is refused; the render also requires the `https` scheme, so a
cleartext `ws://` request to the same port is refused), a required literal path prefix,
and optional subprotocols. When subprotocols are set, the handshake must offer one of
them. It must be
covered by `networkAllow` — a grant never widens the HTTP/DNS allowlist, it only forwards
the Upgrade on an endpoint that is already reachable. Host services are not eligible for
WebSocket in this version. The gateway checks the handshake (host, scheme, port, path,
subprotocol, GET, and a dot-segment guard) and denies every other Upgrade. `asb show`
lists the grants.

The boundary is the handshake: after `101` Squid is an opaque byte tunnel to that
host:port. Frames are not inspected, secret injection applies to the handshake only, and
there are no per-host frame/connection caps. Only grant endpoints you trust not to relay
or store arbitrary data — a general CDN/SaaS/relay defeats the point. Revocation applies
to new handshakes on the next `asb run`; live tunnels persist until they close or Squid
restarts.

## Development

```powershell
.\build.ps1                 # dev build -> bin\asb.exe + bin\asb-e2e.exe
go vet ./...                # static checks
go test ./... -count=1      # unit + integration
```

```bash
./build.sh                  # same on Linux -> bin/asb + bin/asb-e2e
```

Both build scripts take no options: the version is `0.0.0-dev+<git short SHA>`,
plus `-dirty-<fingerprint>` when the working tree has uncommitted or untracked changes.
The fingerprint hashes the diff against HEAD and the blobs of untracked files, so the
same dirty state always produces the same suffix, staging order is irrelevant, and any
single edit produces a different one.

The repo is **spec-driven**: `spec/` holds the full build specification (start at
`spec/ASB-SPEC-00-overview.md`), including the constants table, host layout, network
model, gateway design, verb contracts, and the three-tier test strategy. `spec/README.md`
is the index; `TASKS.md` tracks work in progress.

Key invariants worth knowing before hacking: cloud-init runs only at template build;
everything per-sandbox is pushed over SSH post-clone; clones are differencing disks off a
stopped template; every Squid include push is validate-before-swap; netplan applies are
detached (`systemd-run`); all in-guest scripts are parameterized positionally.

### Shared DSH configuration

Use the profile’s `globalAgents` mapping with the DSH agent definition to share
one persistent DSH home between its Web service, Orchestrator and direct CLI
launches. See [configuration, migration and validation](docs/dsh-global-config.md).
