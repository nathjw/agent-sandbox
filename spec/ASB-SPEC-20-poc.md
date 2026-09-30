# ASB-SPEC-20: PoC Plan (hardware validation — run on the Windows host BEFORE/with the build)

Everything in §vm-factory marked **[POC]** must be confirmed. The PoC is standalone PowerShell
(need not be part of the CLI). Success = all checks green; failure = revise §vm-factory +
§create-pipeline before writing Go against wrong assumptions.

## P1 — Base image boots (foundation)

1. Download `noble-server-cloudimg-amd64.vhdx` (+ .sha256, verify).
2. Build a cidata ISO by hand (volume `cidata`; `user-data` = a MINIMAL cloud-config creating
   user `agent` w/ passwordless sudo + sshd key; `meta-data` = instance-id/local-hostname).
   Try (a) plain ISO9660 8.3 names and (b) Rock Ridge; note which NoCloud accepts.
3. `New-VHD -Differencing` from the base → `New-VM -Generation 2` → `EnableSecureBoot Off` →
   dvd=seed → 1 NIC on Default Switch → Start.
4. PASS = VM acquires a Default-Switch DHCP lease; `agent` exists; sshd accepts the key;
   `cloud-init status --wait` exits 0.

## P2 — Differencing clone is seedless-and-idempotent

1. Stop the P1 VM (this is the "template").
2. Clone: `New-VHD -Differencing -ParentPath <template.vhdx> -SizeBytes ≥ parent max` → `New-VM`
   (no seed ISO) → Start.
3. PASS = clone boots to ssh < ~30 s; `cloud-init status` reports clean/done quickly WITHOUT
   re-running modules (check `/var/lib/cloud/instance` semaphores unchanged; hostname stays the
   template's — acceptable; the CLI sets nothing per-clone via cloud-init).
4. Also verify: clone's NIC enumeration on first boot (cold-attached NICs appear with MACs);
   `Get-VMNetworkAdapter` IP discovery works for the Default-Switch NIC.

## P3 — Secure Boot template alternatives

1. With `EnableSecureBoot On` + default template: confirm boot failure (expected).
2. With `MicrosoftUEFICertificateAuthority` (2023) template on this host: does noble boot?
   Record; if yes, a future `--secure-boot` option is possible. Default stays Off.

## P4 — Fixed memory + cpu + grow-only disk

1. `Set-VMMemory -DynamicMemoryEnabled $false -StartupBytes 2G`; `Set-VMProcessor -Count 8`.
2. `Resize-VHD -SizeBytes` grow on a Stopped clone: PASS; shrink attempt: confirm cmdlet
   refusal → CLI must pre-validate (grow-only).
3. Differencing `-SizeBytes < parent max` → confirm New-VHD error text (for the error message).

## P5 — Workspace VHDX + guest disk detect

1. Create dynamic VHDX (50G) + SCSI-attach to a stopped clone; boot.
2. Run prepare-workspace-disk.sh logic manually: `lsblk` sees an unformatted disk that is NOT
   the root disk and NOT sr0; mkfs + LABEL mount + fstab + `~/.claude` symlink all work.
3. Re-run: idempotent (no reformat).

## P6 — Host NAT stack + Default-Switch lockdown (reuse existing scripts verbatim)

1. `ensure-network.ps1 asb-net-poc asb-egress 192.168.63.1 192.168.63.0/24 asb-egress-nat` →
   both switches + vNIC + IP + NetNat present; re-run = no-op.
2. `reconcile-host-nat.ps1` repairs a hand-broken IP + removes a colliding NAT.
3. Boot a clone; verify internet egress through the NAT (curl via the egress NIC path) once
   MASQUERADE is applied in-guest (P7).

## P6b — Baked eth0 name + deprio (template build assumption)

1. After a template build + one clone boot: confirm the Default-Switch NIC is named `eth0` on
   the clone (`ip -o link` / `/sys/class/net`), and the baked `/etc/netplan/91-eth0-deprio.yaml`
   is applied (eth0 has no default route, no resolver; egress NIC owns the default route).
2. PASS = `ip route show default` shows ONLY the egress route; `resolvectl` shows no eth0 DNS.
3. FAIL → the deprio netplan must move back to post-clone push (revert to the
   sentinel + detached-apply design for this piece only; §network-model note).

## P7 — In-guest network script (gateway role on the sandbox clone for PoC purposes)

1. Attach a second NIC to `asb-egress`; push the NAT egress netplan; run
   `apply-egress-masquerade.sh <mac>`; verify MASQUERADE + INPUT lockdown + persist.
2. PASS = default route via 192.168.63.1 metric 50; MASQUERADE works (guest reaches the
   internet); netfilter-persistent saved rules survive a reboot.

## P8 — Extended ACLs end-to-end

1. Run `apply-firewall.ps1` for a PoC sandbox+gateway pair; then verify from inside the guests:
   inside the guest's perspective: guest can reach `<gw>:3128` + `:53` only on privnet; guest
   CANNOT reach the internet directly; host→guest SSH works (stateful inbound).
2. Re-apply twice: no 0x800700B7 (clear-then-add idempotency).

## P9 — Two concurrent clones from one template (parallel create path)

1. Clone sandbox+gateway in parallel from the same stopped template; both boot; no VHD contention.
2. Record clone wall-clock (expect seconds).

## P10 — Gateway template end-to-end smoke

1. Build the REAL gateway template (template → seed ISO → boot → cloud-init done → stop).
2. Clone; attach privnet + asb-egress NICs; push netplans; run masquerade; push a test
   allowlist include + secret include; restart squid; run the 4-check readiness probe.
3. From a sandbox clone: curl through the proxy to an allowlisted host (200/bumped) and to
   `probe.invalid` (403). PASS = the whole security loop works.

## Output

Write results (pass/fail + measured numbers + deviations) to `~/.asb/poc-results.md` and
fold any corrections back into §vm-factory/§network-model via §changes.
