# Troubleshooting

## Start with the command output

Use `asb status ID` for VM/gateway readiness and `asb show ID` for configuration.
Add `--debug` for timing details. Per-invocation logs are under `~/.asb/logs`.
Inspect logs locally and redact credentials or tokenized service URLs before
sharing them.

| Symptom | Check |
|---|---|
| `asb` not found | New terminal, installer output and PATH; see [installation](installation.md) |
| Missing profile/agent | Run `asb config show`, then `asb config pull`; choose names present in the selected repo |
| Config repo missing a folder/main | Commit all three root directories and a `main` branch |
| KVM permission denied | `/dev/kvm`, `kvm` and `libvirt` memberships; log out and back in |
| Linux storage denied | Rerun installer; disks must be under the configured AppArmor-compatible pool |
| VM cannot allocate memory | Reduce `--memory`; both sandbox and gateway need RAM |
| First creation is slow | Base download, cloud-init and toolchain installation happen once per template version |
| HTTP 403 / blocked package download | Check `networkAllow` for the actual destination/CDN, then refresh with `asb run` |
| Provider login fails | [Authentication](authentication.md); credentials and allowed endpoints are separate requirements |
| Sync refuses | Preserve local changes and inspect both histories; see [sync](workspaces.md#repository-sync) |
| DSH does not start | [Harness diagnostics](harnesses.md#operations) and its provider/network setup |

`asb gateway logs ID` and `asb gateway diag ID` help inspect proxy/DNS failures.
Avoid widening the allowlist indiscriminately: identify the destination needed
by the command first. Windows-specific host diagnostics and recovery commands
are listed in the [command reference](commands.md).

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

[Documentation index](README.md) · [Getting started](../README.md)
