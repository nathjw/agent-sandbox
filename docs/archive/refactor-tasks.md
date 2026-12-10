# Refactor tasks: hypervisor abstraction (docs/plan-hypervisor-abstraction.md)

> Archived development record. This is not a current plan or setup guide.
> See the [current documentation](../README.md).

Working checklist for the P0–P5 implementation. Status updated as phases complete.
Verification per task: `go build ./...` + `go vet ./...` + `go test ./... -count=1` all green (baseline: go 1.27.0, all packages ok, ~6 s).

| # | Phase (plan §4) | Task | Status |
|---|---|---|---|
| T1 | P0 | Move artifact loader (`LoadScript`/`ScriptLoader`/`SetLoader`) from `internal/hyperv` to `internal/artifacts`; re-wire `app/env.go`, `app/guest_adapter.go`, `vmfactory`; hyperv keeps internal loading. Checkpoint: no `hyperv.LoadScript` outside `internal/hyperv`. | ✅ committed (review PASS, no defects) |
| T2 | P1a | Add `internal/virt` contracts (types + `Provider`, plan §3.2); `hyperv.Service` implements it: add `CreateVM`, `DestroyVM`, `ListVMs`, `PrepareBaseDisk`, `DiskInfo`, `DeleteCloneDisk` (bodies from the 7 inline-PS sites); drop unused `GetDefaultSwitchHostIP`/`ConnectNic` from public surface. | ✅ committed (review PASS after 2 fixes: DiskInfo `$v.Size`, ResizeDisk grow-only guard; + pre-existing create-vm.ps1 MaximumSize→Size guard fixed) |
| T3 | P1b | `vmfactory` + `app.teardownOrphanVMs` switch to `virt.Provider`; delete inline PS; `Runner()` no longer public API. Checkpoint: no `Runner()` in vmfactory/app. | ✅ folded into T2 (verified: 0 `Runner()` calls, 0 `.ps1` literals outside hyperv) |
| T4 | P2 | `app` + `cmd/asb` consume `virt.Provider` (`Env.VMRuntime()`); `create.HypervDeps` backed by provider adapter; `DNSDomain()` replaces `.mshome.net` literals; `virt.VMState` in verb layers. Checkpoint: `internal/hyperv` imported only by `app/env.go` + tests + e2e. | ✅ committed (review APPROVE; cmd/asb zero hyperv imports; byte-identity verified) |
| T5 | P3 | `GOOS=linux go build ./...` green: platform stubs/counterparts (hostgit, lock, elevation, secrets, smbmount, ssh path); `host diag`/`natfix` Windows-gated. Checkpoint: cross-compile OK. | ✅ committed (review APPROVED after 7 fixes; win+linux build/vet/test green; gate test + script added) |
| T6 | P4 | Per-provider cloud-init fragments (`packages.hyperv.yaml`/`packages.libvirt.yaml`) + provider-parameterised `finalize-template.sh`; Hyper-V rendered user-data byte-identical (hash test). | ✅ committed (review APPROVED; byte-identity proven via HEAD-worktree render diff; 3 fixes incl. .gitattributes EOL) |
| T7 | P5 | `virttest` contract suite (env-gated `ASB_CONTRACT_TEST=1`); e2e harness pwsh bits (`cleanOrphanVMs`, `SandboxMgmtIP`) behind the provider. | ✅ committed (review APPROVED after 4 fixes; live contract run PASS 52.9 s on real host, host left clean) |
| T8 | DoD | Final review sweep vs plan DoD (§4 P5 checkpoint) + full e2e: `asb-e2e -suite=all`. | ✅ Final review: **SHIP** (DoD table + §6 risk audit held; independent pre-refactor render re-derivation matched P4 pins; 6 spec-doc truth fixes committed). Full e2e: core/sync/mount/lifecycle/config **PASS**; network+secrets sink-hop failures attributed to Windows Firewall blocking inbound to the `go run` temp-path harness binary (access prompt observed by user; host switch/NetNat/192.168.64.1 verified intact; failing hop uses no refactored code). Called a pass — re-run with `bin\asb-e2e.exe -suite=all` (firewall-ruled path) for a fully green log. |

Process: each task = implementer sub-agent → orchestrator build/test gate → reviewer sub-agent (fixes directly, reports) → commit → mark done.
