# Diagnosis: slow warm refresh after Claude OAuth support

> Archived development record. This is not a current plan or setup guide.
> See the [current documentation](../README.md).

Point-in-time investigation (2026-11-25) of `asb run example-project` spending
minutes in the `refresh` step after `asb auth login claude` was enabled.

Source log: `~/.asb/logs/20261125-232915-run.log`

```
warm-refresh complete
timing step=refresh took=2m23.8s
```

## Breakdown of the 2m23.8s

| Part | Time | Guest ops | Runs when |
|---|---|---|---|
| github-helper | 2.4s | 1 push | every run (unchanged from before OAuth) |
| agent-config (×5 workspaces) | 30.8s | 15 pushes | agent config changed (config-repo commit `eb8ef44` landed 11s before this run) |
| global-agents | 29.9s | ~14 ops | same config change |
| **OAuth (`configureSandboxOAuth`)** | **~80s** | **14 ops × ~5.7s** | **every run, ungated** |

The agent-config and global-agents re-pushes were legitimate: their stamps in
`state.json` match the current host-side content hash, so the next unchanged
run skips them. The OAuth step has no gate and runs on every warm start.

## Regression timeline (refresh step, same sandbox)

| Run | Refresh | Notes |
|---|---|---|
| 16:47 – 22:03 | ~2s | pre-OAuth |
| 22:04, 22:06 | ~20s | OAuth step writes one credentials home |
| 23:12 | 1m20s | no config change — OAuth step alone, now 6 homes |
| 23:16, 23:29 | ~2m25s | OAuth + legitimate agent-config/global-agents re-push |

Commit `f9feb68` ("Configure OAuth for Claude agent aliases and first
launches") extends the OAuth step from `/home/agent/.claude` to every
workspace agent home whose manifest uses the `claude` CLI. With five
workspaces that is 6 homes → 1 profile push + 6 × (mkdir exec + credentials
push) + 1 onboarding python exec = 14 guest operations.

## Why each OAuth guest op costs ~5.7s

### 1. Uncached Hyper-V IP resolution (~3.5s per op)

`configureSandboxOAuth` builds its own adapter:

```go
// internal/app/oauth.go:119
sb := &GuestAdapter{VMName: st.VMS.Sandbox.Name, Key: loadGuestKey(env), ResolveIP: env.ResolveVMIP()}
```

`env.ResolveVMIP()` spawns a PowerShell `Get-VMNetworkAdapter` query
(`internal/hyperv/service.go:226`) on every SSH connect, and `GuestAdapter`
connects once per push/exec. The rest of the warm refresh uses
`r.resolveVMIP`, which is backed by the run's `VMSnapshot` cache.

Evidence from the same log:

- cached resolver, `sudo bash -c mkdir … && chown …` → **115ms**
- uncached resolver, `bash -lc mkdir -p …` → **5.4s**

The same pattern appears in `ActivateOAuthSandbox` (`oauth.go:247`) and
`oauth_worker.go:285`.

### 2. Every login shell runs the egress health probe (~2s per op)

Measured inside the sandbox guest:

```
login-shell 2.41s
login-shell 1.68s
login-shell 1.96s
plain-shell 0.00s

/etc/profile                   2.00s
/etc/profile.d/asb-guard.sh    1.93s   (all other profile scripts < 50ms)
```

`/etc/profile.d/asb-guard.sh` (`spec/artifacts/shared/asb-guard.sh`) runs the
full egress posture check on every login: 4 × `dig` and 2 × `curl` through
the proxy. `dig @8.8.8.8 +time=1` is expected to be dropped, so it always
waits out its full 1s timeout.

Two hot paths use a login shell:

- **Every push finalize** — `PushFile` runs the mkdir/mv/chmod/chown step via
  `DirectAgentArgs` = `bash -lc` (`internal/guest/client.go:274`). This is why
  even cached-resolver pushes take ~2s each, and why the agent-config and
  global-agents re-pushes cost ~60s.
- **`execAgent`** — the OAuth mkdir per home and the onboarding python script.

14 OAuth ops × (3.5s IP lookup + 2s guard) ≈ 80s per run.

## Fixes (largest win first)

1. **Hash-gate the OAuth step.** The sandbox credentials are static
   placeholders; hash (home dirs + credentials + onboarding metadata) and stamp
   it in `st.Refresh` like the other gates. Unchanged warm runs drop from ~80s
   to 0s.
2. **Use the run's cached resolver in `configureSandboxOAuth`** (pass in an
   adapter or resolver instead of `env.ResolveVMIP()`). Saves ~48s whenever the
   step does run. Apply the same to `ActivateOAuthSandbox` and the OAuth worker.
3. **Batch the OAuth writes into one guest script** (profile file, every
   `.credentials.json`, every `.claude.json`) — 1 round trip instead of 14.
4. **Use `bash -c` instead of `bash -lc` for push finalize and plain mkdir
   execs** — they need no login environment. Each push drops from ~2s to
   ~0.1s, which also shrinks agent-config/global-agents re-pushes from ~60s to
   a few seconds. Alternatively `asb-guard.sh` could skip non-interactive
   shells, but it lives in pinned `spec/artifacts` and only reaches a guest on
   recreate, so the host-side change is preferable.

Fixes 1 + 2 alone should bring an unchanged warm refresh back to ~2–3s.
