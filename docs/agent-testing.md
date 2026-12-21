# Testing guide for agents working on `asb`

Host prerequisites

- **Apple silicon Mac** with native QEMU, Git, Go and Python 3.11 or newer on
  PATH for guest script tests. Run `./install.sh` as your normal user.

- **Windows host:** the agent runs **unelevated** but is a member of the local
  **Hyper-V Administrators** group. `asb`'s elevation check accepts
  Hyper-V-Admins membership, so every VM verb works unelevated. True
  admin-token operations do **not** work: never trigger a UAC prompt
  (unattended sessions hang), and first-ever host-network setup (`New-NetNat`,
  firewall-rule creation, `Optimize-VHD`) needs a truly elevated shell — ask
  the user.
- **Ubuntu (22.04/24.04) host or VM:** the agent user has **passwordless
  sudo** and is in the **`libvirt` + `kvm`** groups (the `kvm` group is
  required — `/dev/kvm` is `root:kvm 660` and `libvirt` alone does not grant
  it). No other elevation concept.

Guests are Ubuntu 24.04 "Noble" cloud images on **both** stacks; guest-side
provisioning (cloud-init, squid, dnsmasq, CA, netplan push) is shared.

---

## 1. Build

```
go build ./...            # host OS
go vet ./...

# the second build — ALWAYS, and always reset afterwards:
$env:GOOS='linux'; go build ./...; $env:GOOS=''   # Windows (pwsh)
GOOS=linux go build ./...                          # Linux
go env GOOS    # verify the reset
```

`crosscompile_test.go` enforces the linux build inside `go test ./...`
(CG0_ENABLED=0 pinned). `scripts/ci-crosscompile.ps1` runs both builds + vet.
On Linux the native build IS the linux build; the cross direction is
`GOOS=windows` (rarely needed — the Hyper-V backend compiles on linux too).

## 2. Unit tests

```
go test ./... -count=1     # hermetic: no Hyper-V, no libvirt, ~10-15 s
```

- The `internal/virt/virttest` contract suites **skip silently** unless
  `ASB_CONTRACT_TEST=1` — a green default run proves nothing about a live
  hypervisor.
- Known flake: `internal/state TestConcurrentWritersNoTornWrites`
  (Windows `os.Rename` contention) — re-run that package in isolation.
- Template pins: `TestExpandTemplatePinnedHyperVHashes` /
  `TestExpandTemplatePinnedLibvirtHashes`. If these break, you changed
  `assets/**` or the render pipeline. `assets/**` is pinned —
  read AGENTS.md rule 3 before touching it.

## 3. Contract tests (real hypervisor, env-gated)

The `internal/virt/virttest` suite exercises ONE provider end-to-end
(create/clone → lifecycle → disks → grow-only/guards → cleanup). Scratch
resources use the `asb-ct-` prefix and are swept pre-run + cleaned on all
paths — verify no `asb-ct-*` leftovers after (hard-killed runs bypass
`t.Cleanup`; the pre-sweep recovers next run).

**macOS / QEMU** uses an Ubuntu ARM64 qcow2 base acquired by `asb build`.
Choose one base when multiple revisions exist.

```sh
ASB_CONTRACT_TEST=1 ASB_CONTRACT_SOURCE_DISK="$(ls -t "$HOME"/.asb/base/noble-server-cloudimg-arm64-*.vhdx | head -1)" \
  go test ./internal/qemu -run TestProviderContractLive -v -count=1 -timeout 20m
```

**Windows / Hyper-V** (requires a base image under `~/.asb/base/` — the
content-addressed `noble-server-cloudimg-amd64-<sha12>.vhdx`, or the legacy
`noble-server-cloudimg-amd64.vhdx`; `asb build` acquires one):

```
$env:ASB_CONTRACT_TEST='1'
go test ./internal/hyperv/ -run TestProviderContractLive -v -count=1 -timeout 20m
$env:ASB_CONTRACT_TEST=$null
```

**Ubuntu / libvirt** (pool paths are MANDATORY on stock 24.04 — home dirs are
blocked by virt-aa-helper AND DAC):

```
export ASB_CONTRACT_TEST=1
export ASB_CONTRACT_SOURCE_DISK=/var/lib/libvirt/asb/base/noble-server-cloudimg-amd64.img
export ASB_CONTRACT_DISK_DIR=/var/lib/libvirt/asb/ct
mkdir -p "$ASB_CONTRACT_DISK_DIR"
go test ./internal/libvirt/ -run TestProviderContractLive -v -count=1 -timeout 20m
unset ASB_CONTRACT_TEST ASB_CONTRACT_SOURCE_DISK ASB_CONTRACT_DISK_DIR
```

Always unset the env vars afterwards (they change what the default test run
does). `-timeout 20m` matters: nested-virt boots are slow, and a binary-level
kill bypasses cleanup.

## 4. E2E (`cmd/asb-e2e`)

The harness drives the REAL `asb` binary against a real hypervisor: one
fixture + template cache shared across suites. Suite order:
`core` first (builds the fixture), then `network`, `sync`, `mount`,
`secrets`, `lifecycle`, `config` **last** (owns teardown). The mount suite
checks Windows SMB or macOS SFTP and skips on Linux. Use a dedicated test
state root. On an unconfigured root the harness creates a local Git repo with
its test profile and agents and runs `asb config set` before VM creation.

### macOS

Use a separate state root for the harness. It creates and removes real VM
pairs and exercises Git, secret overrides and network policy. Set a Git
identity for the test project. The optional cache below comes from an
existing `asb build` in the default state root.

```sh
./build.sh
ASB_STATE_ROOT="$(mktemp -d)" E2E_TEMPLATE_CACHE="$HOME/.asb" \
  ./bin/asb-e2e -asb="$PWD/bin/asb" -suite=all -vv
```

Install rclone with `nfsmount` support for the mount suite, which exercises
both host-to-guest and guest-to-host writes. Run just that suite with
`-suite=mount` in a fresh state root. The network suite needs internet
access. The core suite creates a second pair during its disk deletion test.

### Windows

```
go build -o bin\asb-e2e.exe ./cmd/asb-e2e     # STABLE path — see below
.\bin\asb-e2e.exe -suite=all                  # ~40-60 min warm
```

**Never `go run ./cmd/asb-e2e` on Windows.** The harness hosts an in-process
HTTP sink (`net.Listen(":0")`) that guests dial through the gateway; a
`go run` temp-path binary has no Windows-Firewall allow rule, the sink is
unreachable, and the network+secrets suites fail with sink-hop timeouts. The
repo-root `asb-e2e.exe` and `bin\asb-e2e.exe` paths are firewall-ruled
(`bin\` is gitignored). A NEW binary path triggers an unanswerable UAC-style
prompt in unattended sessions.

Options: `-keep` (retain the fixture), `-vv` (stream asb output), `-asb
<path>` (test a specific binary), `-suite=<name>` (suites other than `core`
need the core fixture — run `-suite=all` or `core` first).

Afterwards: `Get-VM | Where-Object Name -like 'asb-e2e-*'` → empty (the
harness cleans; a killed run leaves strays for the next run's pre-sweep).

### Ubuntu

```
export ASB_STATE_ROOT="$HOME/e2e-state"
export ASB_DISK_ROOT=/var/lib/libvirt/asb/e2e   # MUST sit under the AppArmor-allowed pool prefix
export E2E_TEMPLATE_CACHE="$HOME/cache"          # optional: skip the ~8 min template build
go build -o ~/bin/asb ./cmd/asb
go build -o ~/bin/asb-e2e ./cmd/asb-e2e
~/bin/asb-e2e -suite=all                         # ~20 min warm / ~30+ cold
```

`mount` prints SKIP by design. The sink needs no firewall config on stock
Ubuntu. Prerequisites come from `install.sh` (groups, pool, AppArmor rules,
git-identity check). After a hard-killed run: `virsh list --all` +
`virsh net-list --all` → no `asb-e2e-*`.

## 5. Manual tests (quickstart per stack)

```
asb config set nathjw/agent-sandbox-config-example  # on a fresh installation
asb build                          # template pair (cold: ~8 min Ubuntu, longer Windows)
asb new --profile development --agent claude --name demo
asb status demo                    # both VMs Running + all [ok] readiness lines
asb shell demo                     # interactive shell in the sandbox
```

In-guest probes (inside the sandbox via ssh) — the egress gate is the product:

```
curl -s -o /dev/null -w '%{http_code}' -x 10.42.<N>.2:3128 https://github.com   # 200 (bumped, allowlisted)
curl -s -o /dev/null -w '%{http_code}' -x 10.42.<N>.2:3128 https://example.com  # 403 (deny)
env -i curl -s https://github.com                                               # hangs/blocked (no direct egress)
```

Then `asb sync push demo` / `asb sync pull demo`, `asb exec demo -- <cmd>`, and
`asb delete demo` (verify no hypervisor leftovers). Check `asb mount` and
`asb unmount` on macOS or Windows. Linux uses sync or SSH. Only Windows
supports `asb host diag` and `asb host natfix`.

### dsh global harness (the harness verb)

`asb harness dsh` starts a **global harness** — a sandbox-wide web service, not
workspace-bound. dsh serves its UI on the guest loopback only; the verb opens
a foreground SSH local forward to it and prints the tokenized launch URL once
(stdout only — the token never lands in the invocation log). Ctrl-C closes
the tunnel; the harness keeps running in the sandbox.

Prerequisites:

- Node 24 in the guest — template-baked, nothing to do.
- A config repo whose root carries `harnesses/` — required on every sync
  (even harness-free repos). The dsh seed tree `harnesses/dsh/config/`
  (portable settings only; no credentials) rides the same repo; without a seed dsh boots
  with its own defaults. Include `harnesses/dsh/harness.json` in your
  configuration repo to run DSH.

The `.gitkeep` trap: a repo predating the `harnesses/` synced dir fails its
next sync naming the missing folder — and a bare `mkdir harnesses` + push
fixes nothing (git won't track an empty dir). Add a file:

```
mkdir harnesses && touch harnesses/.gitkeep
git add harnesses/.gitkeep && git commit -m "add harnesses dir" && git push
```

The harness name is required (a bare `asb harness` prints help); the sandbox id
defaults to the cwd basename:

```
asb harness dsh [<id>]                        # install + seed + start + tunnel
asb harness dsh <id> --no-tunnel              # print the URL + ssh one-liner, exit
asb harness dsh <id> --force-harness-install  # re-run install even when stamped
asb harness dsh <id> --reseed                 # re-push the config seed + first-boot dance
```

One invocation, in order:

1. Starts the VM pair + warm refresh (allowlist re-push).
2. Install — skipped while the sandbox state stamps the harness onto the
   live sandbox VM (a recreate mints a new VM name, so it re-runs). ONE
   exec, 10-min budget; failure exits 41 (carries the install stderr).
   Health is verified AFTER the start (step 5) — the stamp is written only
   once that poll passes.
3. Config seed — pushed once, presence-checked in the dsh home
   (`/data/.config/harness/dsh`); `--reseed` forces it. A fresh seed runs
   the **first-boot dance**: boot once → stop → re-push the pristine seed
   (dsh's first boot rewrites the seeded profile patch).
4. `/etc/systemd/system/asb-harness-dsh.service` re-pushed + daemon-reload
   (every harness invocation).
5. `web.log` truncated + restart — a fresh token each harness run (prior
   browser sessions are invalidated); health polls for ~60 s.
6. The `dsh web:` line is captured from web.log, its host:port rewritten to
   the picked host port (3080, else the next free), and the foreground
   tunnel holds.

The flow itself is harness-generic: the manifest's `home`/`logFile`/
`urlPattern` fields drive the config-seed gate, the log capture, and the
URL extraction — no harness name is hardcoded in it (dsh's own values ride
its `harness.json`).

Recreate story: `/data` survives, so sessions, credentials and the seeded
profile stay intact; the rootfs pieces (npm package, systemd unit) are
redone on the next harness run.

Troubleshooting (the agent user has passwordless sudo):

| Symptom | Look at |
|---|---|
| harness not up | `asb exec <id> -- tail -40 /data/.config/harness/dsh/web.log` and `asb exec <id> -- sudo journalctl -u asb-harness-dsh --no-pager -n 40` |
| install failed (`exit 41`) | the profile's `networkAllow` covers `registry.npmjs.org` (the example development profile does), then re-run with `--force-harness-install` |
| not healthy after a load | the stderr/journal excerpt the error carries (web.log/journalctl); confirm the selected provider endpoints are allowlisted |
| token lost | `asb harness dsh` again — every start mints a fresh token (prior browser sessions are invalidated) |
| `InvalidURL: Invalid port ':1]'` (or `[::1]` appearing in `no_proxy`) | dsh itself: its `dsh-http-proxy` boot rewrites `process.env` `no_proxy`/`NO_PROXY`, always appending `localhost,127.0.0.1,::1,[::1]` (deliberate — undici's matcher needs the bracketed form). asb's provisioned env stays clean (`localhost,127.0.0.1`); a consumer that chokes on the bracketed entry is outside dsh's own stack — fix it there (strip brackets before parsing). Verified in-sandbox: a headless model round-trip runs clean through the proxy |
| stop it | `asb exec <id> -- sudo systemctl stop asb-harness-dsh` |

Verify on a fresh sandbox (once per template/manifest change):

1. `asb harness dsh` — the install pass runs; native addons (dsh-pty) build on
   Ubuntu 24.04 / Node 24.
2. `asb exec <id> -- tail -5 /data/.config/harness/dsh/web.log` ends with a
   fresh `dsh web:` line (the systemd `append:` capture works).
3. Occupy host 3080 (e.g. `python -m http.server 3080`) and re-run (wrap a
   scripted run in `timeout 40` — the pre-tunnel prelude alone is ~14 s, so
   a shorter budget kills a healthy harness run before the URL prints): the
   printed URL rewrites to 3081 with path + token kept.
4. The web UI directory picker lists `/data/workspace/*`.
5. `asb delete <id>` → `asb new …` → `asb harness dsh <id>`: the dsh home
   survives; install re-runs (stamp invalidated by the new VM name).
6. DSH model traffic reaches the chosen provider in the profile's
   `networkAllow`.

## 6. Cross-OS testing via a VM (the dev-VM pattern)

The proven setup: a **nested-KVM Ubuntu VM on the Windows host**, used as the
Linux test bench. `scripts/devvm/vm.ps1` manages it:

```
.\scripts\devvm\vm.ps1 ip        # current mgmt IP (KVP)
.\scripts\devvm\vm.ps1 sync      # tar → scp → untar repo into ~/asb-src (minus .git/.e2e-*/bin)
.\scripts\devvm\vm.ps1 exec "cd ~/asb-src && go build ./..."
.\scripts\devvm\vm.ps1 ssh       # interactive; ssh -i .e2e-run\devvm\id_ed25519 asb@devkvm-host.mshome.net
.\scripts\devvm\vm.ps1 health    # kvm-ok, virsh uri, nwfilter-list, pools
```

The helper defaults to VM `devkvm-host`, SSH user `asb`, key
`.e2e-run/devvm/id_ed25519` under the checkout, and this checkout as the sync
source. Override `-VmName`, `-User`, `-Key` or `-RepoRoot` for your setup:

```powershell
./scripts/devvm/vm.ps1 -VmName linux-dev -User developer -Key "$HOME/.ssh/asb-dev" ip
```

The `ip` command does not require an SSH key. Other commands require the private
key matching the public key installed in the guest. The helper connects to an
existing VM; it does not provision one. After code changes on Windows, sync and
rebuild before testing in the VM. Contract/e2e runs follow the Ubuntu sections above.

**Creating a new dev VM from scratch** (the recipe that works):

1. Copy the newest `~/.asb/base/noble-server-cloudimg-amd64*.vhdx` → 64 GB dynamic disk
   (cloud-init `growpart` expands rootfs on first boot).
2. Hyper-V: **Generation 2**, Secure Boot **off**, **8 vCPU**,
   **16 GB fixed memory** (dynamic memory off),
   **`Set-VMProcessor -ExposeVirtualizationExtensions $true`** (VM off),
   **`Set-VMNetworkAdapter -MacAddressSpoofing On`** (required for nested
   guest networking), static MACs, NIC on **Default Switch** (DHCP + internet).
3. Seed ISO: NoCloud `user-data`/`meta-data` (+ network-config) built with
   `go run ./cmd/mkisotool`; user with passwordless sudo + your pubkey,
   packages per `install.sh`, `usermod -aG libvirt,kvm`.
4. Boot, then **`sudo kvm-ok` MUST pass before investing more setup** — if
   nested virt is unavailable, stop and use a real Ubuntu host instead.

Keep the generated seed files and private key outside Git. The default
`.e2e-run/devvm/` scratch directory is ignored; alternatively use your own SSH key
path with `-Key`. No local VM-creation script is required by this helper.

**Gotchas learned the hard way:**

- Name dev VMs **without the `asb-` prefix** — the Windows-side `asb`
  (Hyper-V backend) sweeps `asb-*` objects.
- Do NOT give the dev VM an outer NIC on `192.168.64.0/24` — the inner
  libvirt egress network uses that subnet (route conflict). Default Switch
  only.
- The dynamic VHDX grows ~5-7 GB per e2e run; watch host `C:` free space and
  compact (`Optimize-VHD`, VM off) when needed.
- `qemu64` CPU model spins cloud-init installers forever (no SSE4.2) — the
  backend uses `<cpu mode='host-passthrough'/>`; don't "optimize" it away.
- Clones DHCP on `eth0`; virtio NICs enumerate as `ensX` — the libvirt
  cloud-init fragments bake `net.ifnames=0` at template build. If guest
  networking breaks after fragment changes, REBUILD templates.

## 6b. Nested sandboxes (running asb inside a sandbox)

An asb sandbox can itself be a host: `asb new --nested` gives the guest
hardware virtualization extensions plus MAC spoofing, so it can run `asb
build` + `asb new` and test asb on the same platform the product targets.

**Host prerequisites (the inner hypervisor cannot work without these):**

- **Hyper-V host:** VT-x/EPT, Windows 10/Server 2016+, VM config version >= 8.0.
  The guest VM must be **OFF** for the processor change:
  `Set-VMProcessor -VMName <vm> -ExposeVirtualizationExtensions $true`.
  Dynamic memory must be **off** (`Set-VMMemory -VMName <vm>
  -DynamicMemoryEnabled $false`) — it is incompatible with nested virt.
  Networking needs MAC spoofing (`Get-VMNetworkAdapter -VMName <vm> |
  Set-VMNetworkAdapter -MacAddressSpoofing On`); asb sets this itself on the
  sandboxes it creates with `--nested`, but an operator-managed host VM needs it
  set by hand.
- **libvirt host:** `/dev/kvm` must exist and be usable; nested guests inherit
  VMX/SVM through host-passthrough.

Verify inside the sandbox: `grep -cE 'vmx|svm' /proc/cpuinfo` > 0 and
`sudo kvm-ok` passes, plus `command -v virsh qemu-img` and
`sudo virsh -c qemu:///system uri`.

Nested builds are slow by nature: the inner template is a full cloud-init
install running two virtualisation layers deep. Budget ~25 minutes for
`asb build --nested` inside a sandbox; the template VM's cloud-init is the long
pole.

**Egress.** A sandbox has no direct route out — its only path is its gateway
proxy. A gateway created inside a sandbox therefore CHAINS to that proxy, which
asb detects automatically from the guest's own proxy environment (override with
`ASB_PARENT_PROXY`, `ASB_PARENT_PROXY_CA`, `ASB_PARENT_DNS`). Two consequences
worth knowing:

- The host's allowlist is the outer bound: an inner sandbox can reach a host
  only if BOTH allowlists permit it. `cloud-images.ubuntu.com` must be on the
  outer host's allowlist or `asb build` cannot fetch the base image.
- The inner gateway must trust the outer CA (asb installs it) because the inner
  squid is a TLS client of the outer MITM proxy.

**Sizing.** The sandbox defaults to one fewer logical CPU than the host,
half the host's RAM rounded down to whole GiB and a 50 GiB disk. For
reproducible tests inside a dev VM, pass explicit flags, e.g.
`asb new --profile development --agent claude --nested --cpus 4 --memory 6G --disk 30G --workspace-disk 30G`.
A nested sandbox needs the KVM/libvirt toolchain baked into the template:
`asb build --nested` (or just `asb new --nested`, which rebuilds the template
when the content hash says it lacks the toolchain).

## 7. Common failure signatures

| Symptom | Cause | Fix |
|---|---|---|
| Windows e2e: `stdout missing "200"` / `sink received no request` | harness binary firewall-blocked (`go run` temp path) | build to `bin\asb-e2e.exe` |
| `no mgmt IP ... KVP daemon not running?` after a host restart, gateway fine, `hv vm show` → KVP "No Contact" | guest booted a kernel with no `hv_kvp_daemon` (a guest self-upgrade installed a newer kernel image; the dispatcher resolves the daemon by `uname -r`) | fixed in-template (self-upgrades off + `linux-cloud-tools-virtual`); for an existing sandbox, read `/data/logs/diag` on the recreate and rebuild the template |
| libvirt: `Cannot access storage file` / `apparmor="DENIED" ... virt-aa-helper` | disk path outside the pool | use `/var/lib/libvirt/asb/**` (install.sh) |
| libvirt create: `/dev/kvm ... permission denied` | `kvm` group missing (libvirt group is NOT enough) | `usermod -aG kvm $USER` + re-login |
| cloud-init hangs 30 min at 100% CPU in-guest | CPU model lacking SSE4.2 (e.g. `qemu64`) | `<cpu mode='host-passthrough'/>` (default in the backend) |
| clone gets no DHCP lease; netplan targets `eth0` | NIC named `ensX` (virtio naming) | libvirt fragments bake `net.ifnames=0` — rebuild templates |
| `finalize: no artifact loader wired` | libvirt Service constructed without artifact FS | use the app's construction path (env.go wires it) |
| sync push "destination has uncommitted changes" forever | no git identity on the host → silent hostGit failure | `git config --global user.name/email` (install.sh warns) |

### Template build diagnostics

`asb build` reports template stages and elapsed time. While cloud-init runs,
normal output includes a provisioning update every 15 seconds with the latest
installer activity. `--debug` prints the live cloud-init output and provider
command timings.

Every build records stages and provisioning output in `~/.asb/logs/*-build.log`.
Before the template is finalized or a failed VM is removed, the host also saves
complete `<template-vm>-cloud-init-output.log` and `<template-vm>-cloud-init.log`
files in that directory. These captures use mode 0600 and do not require
`--debug`. Capture failures appear in the invocation log.

The sandbox installs PowerShell from the 7.6 release line to match its .NET 10
SDK. Update that compatibility bound together with the SDK channel; retries
handle transient downloads, not an incompatible tool package.

### Guest diagnostics (wedge forensics)

A wedged guest cannot be reached over SSH, so every sandbox writes bounded
diagnostic captures to its **persistent workspace disk**: `/data/logs/diag/<utc>/report.txt`
(boot + every 15 min). After `asb delete` + `asb new` (same id, workspace disk
preserved) read them with `asb exec -- sudo ls /data/logs/diag`. The capture
contains the KVP/dispatcher verdict, the next-boot kernel check, apt/upgrade
provenance, DHCP/netplan/DNS state, failed units and journal tails. Disable per
sandbox with `asb new --diag-capture=false`. The collector's own contract is
pinned by `TestDiagCaptureScriptContract` / `TestRenderedDiagScriptRoundTrips`.
