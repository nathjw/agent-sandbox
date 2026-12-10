# ASB-SPEC-20: PoC Plan (hardware validation — run on the Windows host BEFORE/with the build)

> Archived development record. This is not a current plan or setup guide.
> See the [current documentation](../../README.md).

## Why, when, and what you get

Every statement in §vm-factory marked **[POC]** is a design assumption that paper cannot prove.
The PoC validates them on real hardware so the Go build does not encode wrong assumptions.
Run it BEFORE writing the vm-factory Go code (or alongside the skeleton — everything except
P10 needs only Hyper-V + PowerShell + ssh).

**Materials to pick up:**
- A Windows 11 host with Hyper-V enabled, running ELEVATED PowerShell.
- `artifacts/scripts/hyperv/*.ps1` (copy the folder anywhere; the PoC drives the REAL scripts).
- `artifacts/scripts/guest/{finalize-template,prepare-disks,apply-egress-masquerade}.sh`,
  both `artifacts/*.user-data.yaml.template` files, and `artifacts/shared/*`
  (P2/P5/P7/P10 drive their real logic).
- `go build ./cmd/mkisotool` for the real cidata writer under test (`internal/iso9660`).
- The Ubuntu generic cloud image:
  `https://cloud-images.ubuntu.com/noble/current/noble-server-cloudimg-amd64.img` plus
  `SHA256SUMS`; `qemu-img` to convert qcow2 → dynamic VHDX (Canonical does not publish the
  standalone Noble VHDX assumed by the original plan).
- An SSH keypair (`ssh-keygen -t ed25519 -f ~/.asb/poc-key -N ""`).
- `~/.asb/poc/` as the PoC working dir (VHDXs, ISOs, results).

**Outcomes and what to do with them:**
- Record every PoC as `PASS`/`FAIL` + measured numbers + deviations in `~/.asb/poc-results.md`
  (format: `## P<n> — <title>` then `PASS|FAIL`, timings, notes).
- ALL PASS → build per §vm-factory as written.
- Any FAIL → revise §vm-factory/§network-model FIRST (via §changes), then build. Each PoC lists
  its specific fallback below. Do not write Go against a failed assumption.

The PoC is standalone PowerShell (not part of the CLI). PoC snippets use the PS runner pattern
from §cli (`-NoProfile -NonInteractive -ExecutionPolicy Bypass -Command "& { … }" -- args`).

## P1 — Base image boots (foundation)

1. Download the `.img` into `~/.asb/poc/base/`, verify it against `SHA256SUMS`, then run
   `qemu-img convert -p -f qcow2 -O vhdx -o subformat=dynamic <image.img> <base.vhdx>`.
2. Write `user-data` (create user `agent`, passwordless sudo,
   `ssh_authorized_keys: [<poc-key.pub>]`, plus the same running-kernel KVP install/start block
   used by the real templates) and `meta-data` (`instance-id: poc-template`,
   `local-hostname: poc-template`). Build a cidata ISO (volume label `cidata`) TWO ways:
   (a) plain ISO9660 8.3 names, (b) Rock Ridge. The PoC decision is normative: this writer's
   plain form exposes `user_dat`/`meta_dat` and NoCloud ignores it; use Rock Ridge.
3. Run: `build-template.ps1 poc-template <base.vhdx> <template.vhdx> <size≥base> 2G 2 <iso>`
   (this IS the merged script — it doubles as its PoC).
4. **PASS** = VM acquires a Default-Switch DHCP lease (`Get-VMNetworkAdapter poc-template`);
   sshd accepts the poc key (ssh as `agent@poc-template.mshome.net`);
   `sudo cloud-init status --wait` exits 0.
5. **FAIL fallbacks**: no lease → Default Switch unhealthy (fix host networking first);
   cloud-init non-zero → inspect `/var/log/cloud-init-output.log` (capture per §vm-factory
   `cloud-init` anchor); ISO not seen → try the other ISO form (record in results — this is a
   real decision the Go ISO writer depends on).

## P2 — Differencing clone is seedless-and-idempotent

1. After P1's cloud-init wait, run `finalize-template.sh` as root; stop `poc-template`
   gracefully and wait Off.
2. Run
   `create-vm.ps1 poc-clone true <template.vhdx> <clone.vhdx> <size> 2147483648 2 "Default Switch"
   asb-net-poc ""` — the script's 10-position contract is
   `VmName Differencing("true"/"false") ParentVhdxPath VhdxPath SizeBytes MemoryBytes CpuCount
   DefaultSwitchName InternalSwitchName ExtraSwitchNames` (§vm-factory).
3. **PASS** = clone boots to ssh < ~30 s; `cloud-init status` reports `disabled` WITHOUT
   re-running modules (`/var/lib/cloud/instances` stays empty; hostname stays the template's —
   acceptable, the CLI sets nothing per-clone via cloud-init); cold-attached NICs enumerate
   with MACs; `Get-VMNetworkAdapter` IP discovery works.
4. **FAIL fallback**: cloud-init re-runs → per-instance state must be neutralised in the
   template before stop (e.g. `cloud-init clean` semantics decision — record what you did;
   §vm-factory gains a template-build finalization step).

## P3 — Secure Boot alternatives

1. `Set-VMFirmware -EnableSecureBoot On` (default Microsoft Windows template) on a throwaway
   clone: record whether the current Noble image boots (it did on the validated host).
2. `Set-VMFirmware -SecureBootTemplate MicrosoftUEFICertificateAuthority`: does noble boot?
   **PASS either way** — record for a possible future `--secure-boot` option. Default stays Off.

## P4 — Fixed memory + cpu + grow-only disk

1. `Set-VMMemory -DynamicMemoryEnabled $false -StartupBytes 2G`; `Set-VMProcessor -Count 8` on
   the stopped clone; boot; confirm inside the guest (`nproc`, MemTotal).
2. `Resize-VHD -SizeBytes` grow on the Stopped clone: PASS. Shrink attempt: confirm the cmdlet
   refusal text (the CLI pre-validates grow-only — capture the exact error for the message).
3. `New-VHD -Differencing -SizeBytes < parent max` → capture New-VHD's error text (the CLI
   reproduces this check earlier with its own message).

## P5 — Workspace VHDX + guest disk detect + resize2fs

1. Create a dynamic VHDX (50G) + `ensure-workspace-disk.ps1` attach to a stopped clone; boot.
2. Run `prepare-disks.sh asb-data /data /etc/fstab /data/workspace agent:agent` as
   root (sudo bash -c pattern, §guest-channel shape 1).
3. **PASS** = `lsblk` shows an unformatted disk that is NOT the root disk and NOT sr0; mkfs +
   LABEL mount + fstab entry work; `df /data` shows the new fs.
4. Grow test: stop VM, `Resize-VHD` +20G, boot, re-run the script → `resize2fs` grows the fs
   (idempotent re-run: no-op). **FAIL fallback** → resize2fs needs the device form
   (`/dev/sdX`) instead of the mount point — record which works.

## P6 — Host NAT stack (the REAL ensure-network.ps1)

1. `ensure-network.ps1 asb-net-poc asb-egress 192.168.64.1 192.168.64.0/24 asb-egress-nat` →
   both switches + `vEthernet (asb-egress)` + IP 192.168.64.1 + NetNat present; **re-run =
   no-op**.
2. Hand-break the vNIC IP (`Remove-NetIPAddress`); run `reconcile-host-nat.ps1` → repaired;
   create a colliding NetNat → reconcile removes it.
3. Internet egress through the NAT verified in P7 step 3.

## P6b — Baked eth0 name + deprio (template assumption)

1. On a clone of the real gateway template (build it early or validate this during P10), run
   `ip -o link` — the
   Default-Switch NIC is named `eth0`; the baked `/etc/netplan/01-asb-gateway.yaml` applied:
   eth0 has NO default route and NO resolver.
2. **PASS** = `ip route show default` shows ONLY the egress route (added in P7);
   `resolvectl` shows no eth0 DNS.
3. **FAIL fallback** → the deprio netplan moves back to post-clone push (sentinel +
   detached-apply design for this piece only; §network-model note). Record the actual NIC name.

## P7 — In-guest network script (gateway role, on a PoC clone)

1. Stop the clone; attach a second NIC to `asb-egress`; boot; push the NAT egress netplan
   (NOTE: record whether the NIC surfaces on first boot or needs `optional: true` in netplan —
   the create flow attaches NICs cold, so the interface exists at boot; if it does not,
   netplan's `optional: true` on egress is the fix and §network-model gains a note)
   (§network-model static shape, via the P1 SSH channel, DETACHED apply; re-resolve the
   management IP from Hyper-V KVP before the route poll because the DHCP lease may change);
   run `apply-egress-masquerade.sh <egress-mac>`.
2. **PASS** = `ip route show default` → via 192.168.64.1 metric 50; guest reaches the internet
   (`curl -sI https://cloud-images.ubuntu.com` through the MASQUERADE); saved iptables rules
   survive a VM reboot (`netfilter-persistent` re-applies).
3. **FAIL fallbacks**: no route → the detached-apply/poll didn't settle (capture `ip route`);
   no internet → NetNat not forwarding (check `Get-NetNat`, host firewall).

## P8 — Extended ACLs end-to-end (the REAL apply-firewall.ps1)

1. With the P7 pair up (clone on privnet + egress as gateway stand-in), run
   `apply-firewall.ps1 <sandbox> <gateway> <privnet-switch> 10.42.<N>.2 asb-egress
   192.168.64.0/24 192.168.64.1 ''` — the trailing `''` is the DELIBERATE empty-argv sentinel
   (the escaper emits `''`, the script splits on `,-ne ''` = no host-service ports; §cli).
2. **PASS** = from the sandbox-stand-in: `<gw>:3128`/`:53` reachable on privnet (install squid
   manually or just check the privnet ACLs allow only those ports);
   direct internet blocked (the privnet deny); host→guest SSH still works (stateful inbound).
3. Re-run the script twice: no `0x800700B7` (clear-then-add idempotency).
4. Inspect with `Get-VMNetworkAdapterExtendedAcl` — rule set matches §hyperv-firewall's tables.

## P9 — Two concurrent clones from one template

1. Run `create-vm.ps1` twice in parallel (different names) from the same stopped template.
2. **PASS** = both boot; no VHD contention/errors. Record clone wall-clock (expect seconds) —
   this number justifies the differencing-clone design.

## P10 — Gateway template end-to-end smoke (the whole security loop)

1. Build the REAL gateway template: render
   `artifacts/gateway-template.user-data.yaml.template` (substitute
   `{{ASB_HOST_SSH_PUBKEY}}`; the gateway template has NO includes — the sandbox template's
   three `{{include:shared/…}}` are exercised by the sandbox build) → Rock Ridge cidata
   ISO → `build-template.ps1` → ssh-wait → cloud-init wait → `finalize-template.sh` →
   graceful stop.
2. Clone it; attach privnet (`asb-net-poc`) + egress (`asb-egress`) NICs; push both netplans;
   generate the per-sandbox CA, install its combined cert+key on the gateway and public cert
   in the sandbox trust store; push an allowlist that permits `api.github.com:443`; run the
   masquerade script; restart squid; verify the 4 readiness checks (§gateway probe; the deny
   curl uses `--cacert /etc/squid/ssl_cert/asb-ca.pem`).
   EXPECTED: the fail-closed placeholder allowlist (with its EMPTY `acl … dstdomain` lines)
   must parse — if squid rejects zero-arg dstdomain ACLs, record it: the renderer's "declare
   even when empty" rule changes to comment-only placeholder groups.
3. From a sandbox clone: `curl -x http://<gw-privnet-ip>:3128 https://api.github.com` → 200
   (bumped, allowlisted) and `curl -x … https://probe.invalid/` → **403** (deny fires).
4. Reboot the gateway and repeat readiness plus the proxy checks; this proves the saved
   netfilter rules, netplans, and enabled services survive.
5. **PASS** = the full security loop works end to end. This is the gate before writing the
   gateway Go code. A fast diagnostic run may omit the sandbox template's heavyweight
   developer-tool runcmd tail, but the final gate MUST rebuild the unmodified full template
   and verify Docker, the SQL image, Claude, .NET, Node, Terraform, gh, pnpm, uv, PowerShell,
   and CSharpier from its seedless clone.

## Order & time budget

P1 → P2 → P3..P5 (parallel-able) → P6/P6b → P7 → P8 → P9 → P10. Expect ~half a day total,
dominated by the image download/conversion and the final full sandbox toolchain build.
