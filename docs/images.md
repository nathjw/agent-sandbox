# Guest images and template updates

## Base image updates

Ubuntu publishes a fresh Noble cloud image every few weeks at the same
`cloud-images.ubuntu.com/noble/current/` path. `asb build` checks the published
`SHA256SUMS` on **every** run: when the digest differs from every base already on
disk, the new image is downloaded, verified and converted beside the old ones,
and the templates are rebuilt onto it (the base digest is part of the
build-if-changed gate, so no `--force` is needed).

On macOS the image stem ends in `arm64` and the disks are qcow2 even when
the shared path ends in `.vhdx`.

Base disks are content-addressed (`base/noble-server-cloudimg-amd64-<sha12>.vhdx`,
with a `.sha256` provenance sidecar), so acquiring a new one **never touches the
file an existing template parents** — running sandboxes keep working on the base
they were built from. A base is deleted only when no template points at it any
more, which happens on the first `asb build` or `asb delete` after the last
sandbox on that lineage is gone.

`asb run` checks upstream at most once a day (a ~1 KB request, 5 s budget) and,
when the templates are behind the published image, warns:

```text
! a newer Ubuntu base image is available ...
```

After syncing your work back, rebuild and recreate explicitly:

```sh
asb build --distro ubuntu
asb delete sandbox-demo
asb new --name sandbox-demo --profile development --agent claude --cpus 2 --memory 4G
```

Run the recreate from the project's host checkout, using your own sandbox,
profile, agent and sizing. The retained workspace disk is reused.


`asb start` prints the same advisory from the cached observation without any
network access. An offline build falls back to the newest local base instead of
failing.

## Choosing a guest distro

`profile.json` must name the sandbox guest's distro — there is no implicit default:

```json
{ "distro": "ubuntu", "injectGitCredentials": true }
```

| `distro` | Guest | Base image |
|---|---|---|
| `ubuntu` | Ubuntu 24.04 LTS (Noble Numbat) | `noble-server-cloudimg-amd64.img` or `noble-server-cloudimg-arm64.img` on macOS |
| `kali` | Kali Linux 2026.3 (`current/`) | `kali-linux-<ver>-cloud-genericcloud-amd64.tar.xz` (raw disk inside) |

macOS supports only `ubuntu`. The ARM64 sandbox includes Docker but skips
the x86-only SQL Server image and its login hook.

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

Distro differences live in `assets/cloud-init/`: the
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

[Documentation index](README.md) · [Getting started](../README.md)
