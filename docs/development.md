# Development

```powershell
.\build.ps1                 # dev build -> bin\asb.exe + bin\asb-e2e.exe
go test ./... -count=1      # unit + integration
```

```bash
./build.sh                  # same on Linux -> bin/asb + bin/asb-e2e
```

Both build scripts take no options: the version is `0.0.0-dev+<git short SHA>`,
plus `-dirty-<fingerprint>` when the working tree has uncommitted or untracked changes.
The fingerprint hashes the diff against HEAD and the blobs of untracked files, so the
same dirty state always produces the same suffix, staging order is irrelevant, and any
single edit produces a different one.

The code and tests are authoritative. [`spec/`](../spec/README.md), `docs/plan-*`
and task lists are historical design notes; they are not the current user guide.
See [the testing guide](agent-testing.md) for unit, contract and live VM checks.

Key invariants worth knowing before hacking: cloud-init runs only at template build;
everything per-sandbox is pushed over SSH post-clone; clones are differencing disks off a
stopped template; every Squid include push is validate-before-swap; netplan applies are
detached (`systemd-run`); all in-guest scripts are parameterized positionally.

[Documentation index](README.md) · [Getting started](../README.md)
