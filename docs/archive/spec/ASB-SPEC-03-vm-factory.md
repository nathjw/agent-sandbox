# ASB-SPEC-03: VM Factory (template build, clones, lifecycle)

> Archived development record. This is not a current plan or setup guide.
> See the [current documentation](../../README.md).

Direct-Hyper-V VM management. **This is the PoC-critical spec** —
see §poc for the hardware validation plan; every statement marked **[POC]** must be confirmed on
hardware before the build is considered proven.

## Base image

- Canonical does NOT publish the Noble generic cloud image as a standalone VHDX. Download
  `noble-server-cloudimg-amd64.img` (qcow2 despite the suffix) plus `SHA256SUMS` from
  `https://cloud-images.ubuntu.com/noble/current/`; verify its listed SHA256 before conversion.
- Convert once with `qemu-img convert -p -f qcow2 -O vhdx -o subformat=dynamic <input.img>
  <output.vhdx>` and store the output as `~/.asb/base/noble-server-cloudimg-amd64.vhdx`.
  `qemu-img` is therefore a first-build host prerequisite until the CLI owns an equivalent
  converter. The PoC produced a dynamic 3.5-GiB-virtual VHDX that supports both the 8-GiB
  gateway and 15-GiB sandbox differencing templates. **[POC]**
- Delete both source and converted output on checksum/conversion failure. Resumable download
  (Range) is recommended; simple re-download is acceptable v1.

## Template build (`vm build [--force] [--images <keys>]`)

Triggered explicitly, or automatically by the `templates` step of `vm new` when hashes changed.

Per template spec (sandbox, gateway):

1. Compute the content hash: `sha256("imageKey=<key>\n" + <expanded template>)` where
   `<expanded template>` = template bytes with every `{{include:shared/<file>}}` replaced by the
   included file's content (re-indented per §cloud-init-templates) AND
   `{{ASB_HOST_SSH_PUBKEY}}` replaced by the host's CLI-managed ed25519 public key (the
   templates seed it into the `agent` user so the template build can SSH in for the cloud-init
   wait; clones inherit it, and per-sandbox create additionally runs the idempotent
   authorized_keys install). Nothing else is hashed — regenerating the host SSH key therefore
   rebuilds the templates, which is correct (the baked authorized_keys changed).
2. Skip when the persisted hash equals it (unless `--force`).
3. Rebuild:
   a. **render** — render template → write cidata ISO (volume label `cidata`) containing:
      `user-data` = rendered template; `meta-data` = `instance-id: <templateLiveName>\nlocal-hostname: <templateLiveName>`.
      The ISO writer MUST emit Rock Ridge names: plain ISO9660 8.3 exposes `user_dat` and
      `meta_dat`, which NoCloud does not recognize. **[POC]**
   b. **disk** — the template VHDX lives at `~/.asb/sandboxes/.templates/<base>.vhdx`
      (created inside `build-template.ps1`, next step — the CLI only computes paths + hash).
   c. **machine** — run `artifacts/scripts/hyperv/build-template.ps1 <liveName> <baseVhdx> <templateVhdx>
      <sizeBytes> <memoryBytes> <cpus> <seedIso>` — one invocation does: differencing VHDX
      (size ≥ parent), Gen-2 VM, fixed memory, cpus, Secure Boot
      **Off** by compatibility policy [POC] (the current Noble image booted under both the
      default Microsoft Windows and Microsoft UEFI CA templates on the PoC host), seed ISO dvd,
      ONE Default-Switch NIC, Time Synchronization integration service on,
      `Start-VM`.
   d. **ssh-wait** — wait SSH (as `agent` — the template seeds the host's CLI-managed public key into the
      user; poll TCP connect to `<liveName>.mshome.net:22` with the CLI-managed private key,
      ~300 s). First boot: the host key is unknown — the template-build SSH client uses
      `InsecureIgnoreHostKey` scoped to this ephemeral connection (the template is CLI-owned).
      Do not gate this step on `Get-VMNetworkAdapter.IPAddresses`: the generic image gets DHCP
      before it has the userspace Hyper-V KVP daemon needed to publish that address. **[POC]**
   e. **cloud-init** — wait cloud-init terminal state: `sudo cloud-init status --wait` → exit 0 = clean;
      **exit 2 = degraded-done → warn + continue** (log `cloud-init status --long` output);
      anything else = failure. On failure ALSO capture last 100 lines of
      `/var/log/cloud-init-output.log` (`sudo tail -n 100`), then
      `Stop-VM -TurnOff`, delete the template VHDX + live VM, and raise
      `TemplateBuildFailed{role, liveName, exitCode, diagnostics}`. **[POC]**
   f. **host-IP gate** — Hyper-V: now that runcmd installed and started the running kernel's
      `hv-kvp-daemon`, require a Default-Switch IPv4 from `Get-VMNetworkAdapter.IPAddresses`
      (bounded ~60 s). Failure message names KVP plus Default-Switch health. **[POC]**
      libvirt: the IP comes from the `asb-mgmt` network's DHCP lease record (bridge-keyed
      `<bridge>.status` on modern libvirt) — no KVP involved.
   g. **finalize** — upload and run `artifacts/scripts/guest/finalize-template.sh` as root.
      It removes cloud-init's template-MAC-pinned `50-cloud-init.yaml`, validates the baked
      name-based netplan with `netplan generate` (never applies it over SSH), asserts KVP active,
      then runs `cloud-init clean --logs --machine-id` and `sync`. This MUST happen only after
      cloud-init reaches a successful terminal state; never put `cloud-init clean` in runcmd.
      **[POC]**
   h. **stop** — stop the VM gracefully and wait Off. Do not use `-TurnOff` after successful
      guest writes. **Invariant: template VMs are always left Stopped** —
      they are clone sources.
   i. **seed** — the cidata ISO is kept for debugging under `sandboxes/.templates/`
      (`<liveName>-seed.iso`); the sweep removes it once its template is no longer
      build-info-current (referenced-but-superseded templates lose the ISO too — the
      VM/VHDX pair is what must survive).
4. Persist build-info: fresh suffixed live name, hash, timestamp, version. The PREVIOUS
   template VM + VHDX is NOT deleted by pointer here any more — `SweepTemplates`
   (`internal/vmfactory/cleanup.go`) is the single cleanup authority, run by `Build` from
   TWO sites only: (a) top of `Build` (recovery — a previous build killed mid-flight left a
   fresh-suffix VM+VHDX+ISO no pointer references), (b) ONCE after build-info SAVES the
   final pointers. NEVER mid-`buildOne`: the sweep must see the caller's IN-MEMORY
   build-info — `Build` saves once at the end, so a sweep that re-loads from disk mid-build
   sees the STALE names as "current" and deletes the just-built templates as orphans (the
   2026-10-09 field failure: `asb build --force` left build-info pointing at a fresh pair
   the mid-build sweep had already removed; the next `asb new` failed at clone with
   `Get-VHD: … is not an existing virtual hard disk file`). `SweepTemplates(ctx, bi)` takes
   the caller's view (nil = load from disk; `SweepAfterDelete` passes nil). Rule: KEEP every
   template VM + VHDX that is either the CURRENT build-info template or the Hyper-V
   `Get-VHD` clone parent of any recorded sandbox (`sandboxes/*/sandbox.vhdx` +
   `gateway.vhdx`); REMOVE everything else under `.templates/` (stale VMs by Stop/Remove,
   stale VHDXs, stale seed ISOs — superseded-but-referenced ISOs go too, no runtime role).
   This fixes three failure modes of the pointer-only delete:
   (1) build-info loss orphaned the old pair forever, (2) a stopped clone whose parent VHDX
   was deleted could never start again (silently bricked by the automatic `templates` step of
   `vm new`), (3) seed ISOs accumulated without bound. Fail-safe: when the clone-parent scan
   cannot run (Hyper-V down, pwsh spawn failure) the sweep aborts WITHOUT deleting anything —
   cleanup prefers fail-safe over fail-fast (§22); a failed sweep never fails the build or
   the delete (best-effort, retried by the next build/delete). Template lineage invariant:
   an existing sandbox's clones keep working across template rebuilds — the superseded
   template pair stays on disk until the LAST referencing sandbox is deleted, then the next
   sweep removes it. Self-heal (§vm-factory): the build's up-to-date check ALSO requires the
   pointed-at VHDX file to exist — a build-info entry referencing a deleted file (sweep bug,
   manual cleanup, interrupted save) REBUILDS instead of skipping, so a poisoned build-info
   recovers on the next `vm build`/`vm new` instead of failing every clone.
5. **`vm build` requires elevation** (it drives Hyper-V: `New-VM`/`Start-VM` etc.). All
   Hyper-V-touching verbs require elevation except read-only VM queries that work unelevated;
   keep the §cli elevation matrix.

## Clone (`vm new` step `clone` — see §create-pipeline)

For each of sandbox + gateway (in parallel):

1. Clone VHDX + VM + NICs + start: ALL inside `artifacts/scripts/hyperv/create-vm.ps1` (its
   10-positional contract is in the embedded-scripts list below) — differencing VHDX (size ≥
   parent maximum, grow-only enforced by the script), seconds-fast. **[POC]**
2. `New-VM -Name <new> -Generation 2 … -VHDPath <clone.vhdx>`; fixed memory; cpu count;
   `EnableSecureBoot Off`; `AutomaticCheckpointsEnabled $false`;
   `AutomaticStartAction Nothing` (2026-10-14: a host reboot no longer resurrects the
   pair — the VMs stay Off until `asb start`/`asb run` starts them; a surprise boot-time
   start would re-arm the KVP device-shows-late race with nobody watching); the
   `Time Synchronization` integration service on.
3. Cold-attach NICs BEFORE start (guest enumerates on first boot):
   - both VMs: `Default Switch` (mgmt/eth0) + private vSwitch `asb-net-<id>` (privnet)
   - gateway: + `asb-egress` (egress NIC)
4. Sandbox only: create-if-absent + SCSI-attach the workspace VHDX
   (`ensure-workspace-disk.ps1`).
5. `Start-VM` (wait Running). Clones are SEEDLESS — no cidata ISO; finalization removed the
   template instance state, and ds-identify disables cloud-init because there is no datasource.
   **[POC]** (verify `cloud-init status` reports `disabled`, `/var/lib/cloud/instances` remains
   empty, and no module re-runs.)

Embedded scripts (full positional contracts — the CLI passes §constants values):
- `create-vm.ps1 <VmName> <Differencing:true|false> <ParentVhdxPath> <VhdxPath> <SizeBytes>
  <MemoryBytes> <CpuCount> <DefaultSwitchName> <InternalSwitchName> <ExtraSwitchNamesCsv>` —
  the whole clone sequence + start in one invocation: differencing VHDX (size ≥ parent max
  enforced), Gen-2 VM, fixed memory, cpus, Secure Boot Off, `AutomaticStartAction Nothing`,
  cold NICs (mgmt + privnet, plus
  each CSV entry), `Time Synchronization` integration service on, `Start-VM` + bounded
  wait-Running (300 s). Called ONCE per VM
  (no existence guard — a name collision fails loudly).
- `build-template.ps1 <LiveName> <BaseVhdx> <TemplateVhdx> <SizeBytes> <MemoryBytes> <CpuCount>
  <SeedIsoPath>` — template-build `disk`+`machine`+`boot` in one invocation (the build sequence, below).
- `finalize-template.sh` — takes the guest-agent package as argv[1] (the builder passes
  `virt.Provider.GuestAgentPackage()` — `hv-kvp-daemon` for Hyper-V; an ABSENT arg keeps the
  legacy default, an explicit EMPTY arg skips the assertion); root-only post-cloud-init
  finalization described in step 3g.
- `teardown-sandbox.ps1 <SandboxVm> <GatewayVm> <PrivateSwitchName> <GraceSeconds>` — delete
  flow VMs+switch in one invocation.
- Clone VHDX deletion is CLI-side: `Get-VHD <clone>.ParentPath` must reference a LIVE template
  VHDX before `Remove-Item` (guard against deleting a template/base/workspace disk).
- These numbered build/clone sequences describe WHAT the scripts do (narrative); the scripts
  are authoritative for HOW.

## Sizing

- Applied at clone time via create-vm.ps1 params (memory bytes, cpus, VHD size).
- `vm resize [--cpus] [--memory] [--disk] [--workspace-disk <s>]` (Stopped-only; both disks
  grow-only via `Resize-VHD`): `Set-VMProcessor -Count`, `Set-VMMemory -StartupBytes` (fixed),
  `Resize-VHD -SizeBytes` on the clone VHDX and/or the workspace VHDX. The workspace disk may
  be resized while the VM is stopped; ext4 grows on the NEXT boot via the LABEL mount (add a
  post-boot `resize2fs /dev/…` in-guest step on the first start after a workspace-disk grow —
  one-shot, detected by comparing `state.config.sizing.workspaceDiskBytes` against the VHD's actual
  size, or simply always run grow-only `resize2fs` at workspace-disk prep).
  Refuse while Running with "VM must be stopped".
- Sizing is persisted in `state.config.sizing` (cpus/memoryBytes/diskBytes — the APPLIED values;
  source of truth for `vm resize` and for the delete→new recreate path, which reuses them when
  the flags are omitted); `Get-VM` reconciliation only in `vm list`.
- Memory strings parsed per §constants grammar → bytes (16G → 17179869184).

## Lifecycle

| Operation | Command sequence |
|---|---|
| start | `Start-VM <name>`; wait `State == Running` (300 s) |
| stop | `Stop-VM <name>` graceful; bounded wait; then `Stop-VM -TurnOff -Force` if lingering (120 s) |
| status/list | `Get-VM <name>` → map Running/Off/Paused/Saved → display Running/Stopped/Paused/Saved |
| delete | `teardown-sandbox.ps1` (graceful→force stop both VMs + private vSwitch); CLI deletes the clone VHDXs (template-parent guard, above) |
| MAC lookup | `get-nic-mac-address.ps1 <vm> <switch>` (single NIC on that switch; '' if none) |
| Default Switch host IP | `get-default-switch-host-ip.ps1` (intrinsic alias `vEthernet (Default Switch)`) |
| availability probe | `Get-VMComputerSystem`-style probe (`Get-VM -Name` on a probe query, or `Get-Command Get-VM`); persist positive marker `.vmruntime.json` (`{"provider": ...}`; a legacy `.hyperv-available.json` is ignored, never read); negative results re-probe each run; exit 4 when unavailable |

Concurrent creates: vSwitch names are id-safe; template parents are read-only during clone;
serialize template REBUILDS via the build-info hash gate (two concurrent `vm build` runs race on
the live name — acceptable v1: document "don't run two builds simultaneously"). Two concurrent
`vm new` runs can also race on the CIDR-octet allocation (both scan state before either
checkpoints) — same v1 answer: "don't run two creates simultaneously"; the §host-layout
`.lock` discipline is the mechanism if v2 wants it.

Do not start a template VM while any differencing clone that references its VHDX is running:
Hyper-V holds the parent open for the clones and rejects the template's writable open. **[POC]**

## Template VM storage

`~/.asb/sandboxes/.templates/<base>-<liveSuffix>.vhdx` + optional seed ISO. The `.templates`
dot-dir is skipped by the sandbox-state glob.
