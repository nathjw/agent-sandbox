# Startup performance

Warm runs share one provider snapshot for management addresses, check gateway
readiness, and refresh changed configuration before launching the agent.
`--debug` reports each step and the `refresh.oauth` substep. Invocation logs
also report OAuth config changes, guest changes, and the number of file writes.

OAuth setup checks every managed Claude home in one non-login guest exec. It
compares the public credential, login environment override, and managed account
fields against the desired values. Matching files keep their contents, inode,
and modification time. Missing files, changed accounts/scopes, and incorrect
credential permissions are repaired. Project preferences remain local.

`refresh.oauthConfigHash` records the successfully applied configuration,
including the sandbox VM identity and helper version. Real token rotation does
not change the public placeholders. The guest check still runs when this hash
matches so a deleted credential is repaired on the next invocation.

OAuth activation and the renewal worker also share their batch snapshot with
all subsequent SSH operations. File push finalization, failed-upload cleanup,
and persistent-home binding use a plain shell: these operations need no login
environment. Actual agent launches and interactive login shells retain the
guest's environment and egress posture check. These host-side changes apply
to existing guests without changing pinned templates or requiring recreation.

## Measurements

Measurements on the Linux/KVM development host use the existing `agent-sandbox`
VM pair, profile `agent`, and:

```sh
asb run agent-sandbox --agent octopus --no-tabs --debug -- --version
```

| Workload | Before | After |
| --- | ---: | ---: |
| Unchanged warm launch, total | 26.15 s | 5.10–5.30 s |
| Unchanged warm refresh | 22.39 s | 0.97–1.40 s |
| Launch with workspace/global config reseeding, total | 67.50 s | 9.20 s |
| Refresh with config reseeding | 62.21 s | 4.97 s |
| Workspace agent config push | 7.13 s | 1.03 s |
| Global agent config push | 35.97 s | 3.08 s |

The unchanged result covers three optimized launches. The reseed comparison
invalidates only the default workspace's `octopus` config stamp and the global
agent stamp, then lets warm refresh restore both from the same source files.
OAuth verification takes about 200 ms with no guest writes on unchanged runs.

The [other host's diagnostic](archive/diagnosis-oauth-warm-refresh.md) records a separate
Hyper-V workload with more Claude homes. Its per-operation PowerShell lookups
and login-shell probes explain the larger cost there. The Windows build and
tests cross-compile; these measurements describe the Linux host.
