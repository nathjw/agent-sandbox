# ASB-SPEC-03: VM Factory (template build, clones, lifecycle)

Direct-Hyper-V VM management. **This is the PoC-critical spec** —
see §poc for the hardware validation plan; every statement marked **[POC]** must be confirmed on
hardware before the build is considered proven.

## Base image

- Ubuntu 24.04 cloud image for Hyper-V: `noble-server-cloudimg-amd64.vhdx` from
  `https://cloud-images.ubuntu.com/noble/current/` — ships as VHDX, no conversion needed. **[POC]**
- Downloaded once per host to `~/.asb/base/`; verify SHA256 against the published
  `.sha256` file (fetch and compare; mismatch → delete + re-download). Resumable download
  (Range) recommended; simple re-download acceptable v1.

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
      **[POC]** (NoCloud datasource reads this; plain ISO9660 with Rock Ridge or 8.3 names both work).
   b. **disk** — the template VHDX lives at `~/.asb/sandboxes/.templates/<base>.vhdx`
      (created inside `build-template.ps1`, next step — the CLI only computes paths + hash).
   c. **machine** — run `artifacts/scripts/hyperv/build-template.ps1 <liveName> <baseVhdx> <templateVhdx>
      <sizeBytes> <memoryBytes> <cpus> <seedIso>` — one invocation does: differencing VHDX
      (size ≥ parent), Gen-2 VM, fixed memory, cpus, Secure Boot
      **Off** [POC] (Ubuntu images don't boot under the default MS template; MS UEFI CA 2023 on
      newer hosts is a future option), seed ISO dvd, ONE Default-Switch NIC, TimeSync on,
      `Start-VM`.
   d. **boot** — `Start-VM`; wait for the Default-Switch DHCP lease (poll `Get-VMNetworkAdapter … IPAddresses`,
      bounded ~120 s; failure message: "Is Hyper-V's Default Switch healthy?"). **[POC]**
   e. **ssh-wait** — wait SSH (as `agent` — the template seeds the host's CLI-managed public key into the
      user; poll TCP connect to `<liveName>.mshome.net:22` with the CLI-managed private key,
      ~300 s). First boot: the host key is unknown — the template-build SSH client uses
      `InsecureIgnoreHostKey` scoped to this ephemeral connection (the template is CLI-owned).
   f. **cloud-init** — wait cloud-init terminal state: `sudo cloud-init status --wait` → exit 0 = clean;
      **exit 2 = degraded-done → warn + continue** (log `cloud-init status --long` output);
      anything else = failure. On failure ALSO capture last 100 lines of
      `/var/log/cloud-init-output.log` (`sudo tail -n 100`), then
      `Stop-VM -TurnOff`, delete the template VHDX + live VM, and raise
      `TemplateBuildFailed{role, liveName, exitCode, diagnostics}`. **[POC]**
   g. **stop** — stop the VM (`Stop-VM`, wait Off). **Invariant: template VMs are always left Stopped** —
      they are clone sources.
   h. **seed** — delete the cidata ISO (optional) — keep for debugging under `sandboxes/.templates/`.
4. Persist build-info: fresh suffixed live name, hash, timestamp, version. Delete the PREVIOUS
   template VM + VHDX by the previously-persisted name (never by base name).
5. **`vm build` requires elevation** (it drives Hyper-V: `New-VM`/`Start-VM` etc.). All
   Hyper-V-touching verbs require elevation except read-only VM queries that work unelevated;
   keep the §cli elevation matrix.

## Clone (`vm new` step `clone` — see §create-pipeline)

For each of sandbox + gateway (in parallel):

1. Clone VHDX + VM + NICs + start: ALL inside `artifacts/scripts/hyperv/create-vm.ps1` (its
   10-positional contract is in the embedded-scripts list below) — differencing VHDX (size ≥
   parent maximum, grow-only enforced by the script), seconds-fast. **[POC]**
2. `New-VM -Name <new> -Generation 2 … -VHDPath <clone.vhdx>`; fixed memory; cpu count;
   `EnableSecureBoot Off`; `AutomaticCheckpointsEnabled $false`; TimeSync on.
3. Cold-attach NICs BEFORE start (guest enumerates on first boot):
   - both VMs: `Default Switch` (mgmt/eth0) + private vSwitch `asb-net-<id>` (privnet)
   - gateway: + `asb-egress` (egress NIC)
4. Sandbox only: create-if-absent + SCSI-attach the workspace VHDX
   (`ensure-workspace-disk.ps1`).
5. `Start-VM` (wait Running). Clones are SEEDLESS — no cidata ISO; cloud-init sees the template's
   completed instance state and does nothing. **[POC]** (verify `cloud-init status` on first
   clone boot returns clean quickly without re-running modules.)

Embedded scripts (full positional contracts — the CLI passes §constants values):
- `create-vm.ps1 <VmName> <Differencing:true|false> <ParentVhdxPath> <VhdxPath> <SizeBytes>
  <MemoryBytes> <CpuCount> <DefaultSwitchName> <InternalSwitchName> <ExtraSwitchNamesCsv>` —
  the whole clone sequence + start in one invocation: differencing VHDX (size ≥ parent max
  enforced), Gen-2 VM, fixed memory, cpus, Secure Boot Off, cold NICs (mgmt + privnet, plus
  each CSV entry), TimeSync on, `Start-VM` + bounded wait-Running (300 s). Called ONCE per VM
  (no existence guard — a name collision fails loudly).
- `build-template.ps1 <LiveName> <BaseVhdx> <TemplateVhdx> <SizeBytes> <MemoryBytes> <CpuCount>
  <SeedIsoPath>` — template-build `disk`+`machine`+`boot` in one invocation (the build sequence, below).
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
| availability probe | `Get-VMComputerSystem`-style probe (`Get-VM -Name` on a probe query, or `Get-Command Get-VM`); persist positive marker `.hyperv-available.json`; negative results re-probe each run; exit 4 when unavailable |

Concurrent creates: vSwitch names are id-safe; template parents are read-only during clone;
serialize template REBUILDS via the build-info hash gate (two concurrent `vm build` runs race on
the live name — acceptable v1: document "don't run two builds simultaneously"). Two concurrent
`vm new` runs can also race on the CIDR-octet allocation (both scan state before either
checkpoints) — same v1 answer: "don't run two creates simultaneously"; the §host-layout
`.lock` discipline is the mechanism if v2 wants it.

## Template VM storage

`~/.asb/sandboxes/.templates/<base>-<liveSuffix>.vhdx` + optional seed ISO. The `.templates`
dot-dir is skipped by the sandbox-state glob.
