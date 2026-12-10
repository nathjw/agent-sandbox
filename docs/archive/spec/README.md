# Historical build specifications

This is an archived record of the original design, mostly written for the
Windows/Hyper-V implementation. ASB now supports Windows/Hyper-V and Linux/KVM;
these documents are not the source of truth for current behaviour, constants or
contribution requirements. Use the [current guides](../../README.md), code and
tests. There is no requirement to update the historical changelog.

The runtime scripts and templates formerly beside these documents have moved to
[`assets/`](../../../assets/). They remain embedded in the executable and covered
by template hash tests.

## Records

- [ASB — Agent Sandbox (Windows/Hyper-V) — SPEC 00: Overview](ASB-SPEC-00-overview.md)
- [ASB-SPEC-01: Constants (single source of truth)](ASB-SPEC-01-constants.md)
- [ASB-SPEC-02: Host Layout & State](ASB-SPEC-02-host-layout.md)
- [ASB-SPEC-03: VM Factory (template build, clones, lifecycle)](ASB-SPEC-03-vm-factory.md)
- [ASB-SPEC-04: Network Model](ASB-SPEC-04-network-model.md)
- [ASB-SPEC-05: Hyper-V Firewall](ASB-SPEC-05-hyperv-firewall.md)
- [ASB-SPEC-06: Cloud-Init Templates](ASB-SPEC-06-cloud-init-templates.md)
- [ASB-SPEC-07: Gateway (Squid, allowlist, secrets, CA, DNS, readiness)](ASB-SPEC-07-gateway.md)
- [ASB-SPEC-08: Sandbox Config (proxy env, htpdate, workspace disk, claude defaults)](ASB-SPEC-08-sandbox-config.md)
- [ASB-SPEC-09: Guest Channel (SSH/SFTP)](ASB-SPEC-09-guest-channel.md)
- [ASB-SPEC-10: Create Pipeline (`vm new`)](ASB-SPEC-10-create-pipeline.md)
- [ASB-SPEC-11: Warm Run & Lifecycle](ASB-SPEC-11-warm-run.md)
- [ASB-SPEC-12: Repo Sync & Workspace Provisioning](ASB-SPEC-12-repo-sync.md)
- [ASB-SPEC-13: Profiles & Agents](ASB-SPEC-13-config-and-agents.md)
- [ASB-SPEC-14: Secrets](ASB-SPEC-14-secrets.md)
- [ASB-SPEC-15: Core Verbs (per-verb contracts)](ASB-SPEC-15-verbs-core.md)
- [ASB-SPEC-16: SMB Mount (`vm mount` / `vm unmount`)](ASB-SPEC-16-verbs-mount.md)
- [ASB-SPEC-17: CLI Shell (command tree, plumbing, console, PowerShell runner)](ASB-SPEC-17-cli.md)
- [ASB-SPEC-18: Desktop (DEFERRED — design kept for post-v1)](ASB-SPEC-18-desktop.md)
- [ASB-SPEC-19: Workspace Disks (DEFERRED — design kept for post-v1)](ASB-SPEC-19-workspace-disks.md)
- [ASB-SPEC-20: PoC Plan (hardware validation — run on the Windows host BEFORE/with the build)](ASB-SPEC-20-poc.md)
- [ASB-SPEC-21: Change Log (append-only)](ASB-SPEC-21-changes.md)
- [ASB-SPEC-22: Test Specification](ASB-SPEC-22-testing.md)
- [ASB-SPEC-23: First Run, Seeds & Output Shapes](ASB-SPEC-23-first-run-and-outputs.md)
- [ASB-SPEC-24: Implementation & Test-Coverage Review (2026-10-04)](ASB-SPEC-24-review-2026-10-04.md)
- [ASB-SPEC-25: cobra + fang CLI migration (plan + worklog)](ASB-SPEC-25-cobra-cli.md)
- [ASB-SPEC-26: Centralized configuration repo (profiles/agents from git)](ASB-SPEC-26-config-repo.md)
- [asb Second-Pass Review Worklog (2026-10-04)](REVIEW2-worklog-2026-10-04.md)

[Archive index](../README.md)
