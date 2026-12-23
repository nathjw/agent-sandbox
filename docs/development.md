# Development

```powershell
.\build.ps1                 # dev build -> bin\asb.exe + bin\asb-e2e.exe
go test ./... -count=1      # unit + integration
```

```bash
./build.sh                  # same on Linux and macOS -> bin/asb + bin/asb-e2e
```

Both build scripts take no options: the version is `0.0.0-dev+<git short SHA>`,
plus `-dirty-<fingerprint>` when the working tree has uncommitted or untracked changes.
The fingerprint hashes the diff against HEAD and the blobs of untracked files, so the
same dirty state always produces the same suffix, staging order is irrelevant, and any
single edit produces a different one.

The code and tests are authoritative. [Archived design records](archive/README.md)
are historical context, not current requirements or an active backlog.
See [the testing guide](agent-testing.md) for unit, contract and live VM checks.

## Pull request checks

Pull requests and pushes to `main` build, vet and smoke-test Linux and Windows x64
and macOS arm64 binaries, run the full Go suite on Linux and macOS and exercise Windows installation and upgrades
natively. Pull requests also check Go formatting and run the suite with the
race detector on Linux. A new push to a PR cancels its previous checks.

To reproduce the extra checks locally, `gofmt -l .` should print nothing and
`go test -race -count=1 -timeout=10m ./...` should pass with cgo enabled.

## Publish a release

Before the first release, enable **Settings → General → Releases → Enable release immutability**.
Protect `main` and create a `release` environment under **Settings → Environments**.
Allow only the `main` branch to deploy, require a trusted reviewer and restrict
who can change release workflows or move version tags. Allow the workflow to
create new tags. Verify the repository plan supports artifact attestations.

In [Actions → Build and release asb](https://github.com/nathjw/agent-sandbox/actions/workflows/build.yml),
choose **Run workflow**, select protected `main` and enter a new stable tag such as
`v1.2.3`. Use a version higher than the last stable release. Leave **Skip macOS
ARM64 CLI and desktop builds** unchecked to release all three platforms. Check it
to release only Linux and Windows. The release still becomes the latest stable
version, so macOS installs and updates that use `latest` cannot download a build
until a later release includes macOS. Approve deployment after checking the
commit and builds.

Only the publisher has signing and release permissions. It attests the CLI binary,
desktop archive and checksums for each selected platform along with `VERSION`,
`install.sh` and `install.ps1`. It verifies each signed digest against the workflow,
ref and source commit and compares draft digests before publication.

The read-only **Verify published release** job retries for about two minutes if
GitHub hasn't made the release attestation available yet. Other errors fail
immediately. If the attestation is still pending, use **Re-run failed jobs**
on the original run to repeat verification without publishing again.
Use a fresh tag for corrections.

The README command needs a new immutable stable release with the installers.
Publish Orchestrator first for Sandbox’s Orchestrator install and update paths.
Public installs and updates trust GitHub’s HTTPS release API, require immutability
and compare digests before execution. They do not require GitHub CLI or verify
the signed provenance locally. For independent verification with a current GitHub
CLI, substitute the actual tag and downloaded filename.

```sh
gh release verify-asset v1.2.3 install.sh -R nathjw/agent-sandbox
gh attestation verify install.sh -R nathjw/agent-sandbox --signer-workflow nathjw/agent-sandbox/.github/workflows/build.yml
```

## Repository layout

| Path | Purpose |
|---|---|
| `cmd/asb/`, `internal/` | CLI and implementation |
| `assets/` | Embedded runtime scripts, templates and cloud-init fragments |
| `docs/` | Current user and contributor guides |
| `docs/archive/` | Historical plans, task journals, investigations and specs |
| `scripts/` | Host-side development utilities; not embedded in ASB |

The runtime loads files relative to the root of `assets/`. Template hashes and
guest line endings are pinned by tests and `.gitattributes`; moving documentation
does not require changing these assets or their hashes.

## Developer tools

Run these from the repository root. Go tools use the same implementation and
embedded assets as the CLI.

| Tool | Purpose |
|---|---|
| `./build.sh` / `./build.ps1` | Build the CLI and e2e harness into `bin/` |
| `go run ./cmd/tplcheck` | Render and parse templates for both providers and nested modes |
| `go run ./cmd/dnsprobe readiness <gatewayIP>` | Print the gateway readiness script for manual diagnosis |
| `go run ./cmd/mkisotool -o seed.iso user-data=path/to/user-data meta-data=path/to/meta-data` | Build a NoCloud seed ISO for a development VM |
| `cmd/asb-e2e` | Run live VM checks; see [testing](agent-testing.md#4-e2e-cmdasb-e2e) |
| `pwsh ./scripts/ci-crosscompile.ps1` | Build and vet Windows and Linux targets |
| `scripts/devvm/vm.ps1` | Connect to and sync a separately provisioned Hyper-V development VM; see [setup](agent-testing.md#6-cross-os-testing-via-a-vm-the-dev-vm-pattern) |
| `scripts/dev/fix-firewall-blocks.ps1` | Repair Windows development-binary firewall rules; see below |

For product egress problems on Windows, use `asb host diag` and, from an elevated
shell, `asb host natfix`. These are the supported diagnostics and repair commands.

### Windows development firewall rules

If a dismissed Windows Firewall prompt blocks e2e guest-to-host connections,
preview the development helper from PowerShell:

```powershell
./scripts/dev/fix-firewall-blocks.ps1 -WhatIf
```

Run the same command without `-WhatIf` in an elevated shell to apply it. By
default it targets only this checkout's `bin/asb.exe` and `bin/asb-e2e.exe`,
allows TCP from the ASB egress subnet (`192.168.64.0/24`), and removes only
automatic `TCP Query User` inbound block rules for those exact programs.
Custom block rules are left in place. Re-running updates the same named allow
rules. It does not clean up rules made by older versions of this helper.

For a test listener in another executable, explicitly supply its absolute path
with `-Program`; this replaces the default program list. Use `-RemoteAddress`
to select a different test-network CIDR. Python and PowerShell are never added
automatically. Preview these overrides with `-WhatIf` before applying them.

Key invariants worth knowing before hacking: cloud-init runs only at template build;
everything per-sandbox is pushed over SSH post-clone; clones are differencing disks off a
stopped template; every Squid include push is validate-before-swap; netplan applies are
detached (`systemd-run`); all in-guest scripts are parameterized positionally.

[Documentation index](README.md) · [Getting started](../README.md)
