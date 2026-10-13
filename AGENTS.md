# AGENTS.md — guide for coding agents working on `asb`

`asb` runs coding-agent workloads in disposable VM pairs (sandbox + gateway) with
hypervisor-enforced deny-by-default egress. It is **dual-platform**: Windows/Hyper-V
and Linux/KVM-libvirt (`internal/libvirt`), selected per host OS (or `ASB_PROVIDER`).
Guests are Ubuntu 24.04 "Noble" cloud images on both stacks, so guest-side
provisioning is shared.

## The five rules

1. **Both builds green, always.** `go build ./...` on the host OS *and*
   `GOOS=linux go build ./...` (reset `GOOS` after!) plus `go vet ./...` and
   `go test ./... -count=1`. Nothing lands red.
2. **Comments and user-facing strings are present-tense, spec-free.** Git holds
   history; the code is the authoritative spec. Never edit string literals to
   "fix" a comment problem — tests pin them.
3. **`spec/artifacts/**` is pinned.** Embedded scripts/templates with hash
   drift-guards (`TestExpandTemplatePinnedHyperVHashes` and friends). Do not
   edit without understanding the pin; never weaken a test to pass.
4. **The two backends are peers.** New concepts go on `internal/virt.Provider`
   or both backends — no `if provider == X` branching in shared code for
   something both can populate (see `Builder.DiskRoot` history for the pattern
   to avoid). Platform-axis differences (elevation, locking, mount) are
   build-tagged and legitimate.
5. **Commit as you go** with messages that say what changed and why.

## Where things live

| Path | What |
|---|---|
| `internal/virt` | The provider contract (`Provider` interface + neutral types). Leaf package. |
| `internal/hyperv`, `internal/libvirt` | The two backends (PowerShell / `virsh`+`qemu-img`). Each implements `virt.Provider` (compile-time asserted). |
| `internal/vmfactory` | Templates, clones, sweeps, disk roots (shared by both backends). |
| `internal/app` | Orchestration, provider selection, verbs' implementations. |
| `internal/create` | The create pipeline (provider-neutral steps). |
| `cmd/asb`, `cmd/asb-e2e` | The CLI; the tier-3 e2e harness. |
| `spec/artifacts` | Embedded scripts, cloud-init templates + per-provider fragments. **Pinned.** |
| `docs/plan-*.md`, `spec/ASB-SPEC-*.md` | Historical plans/specs — point-in-time snapshots, not maintained truth. |

## Testing at a glance

- **Unit** (`go test ./... -count=1`): hermetic, no hypervisor needed, ~45 s wall.
- **Contract** (per-backend, env-gated `ASB_CONTRACT_TEST=1`): the
  `internal/virt/virttest` suite against a real hypervisor — see
  `docs/agent-testing.md` for the exact invocations on each stack.
- **E2E** (`cmd/asb-e2e -suite=all`): drives the real binary end-to-end
  (~40–60 min Windows, ~20 min on the dev VM). **On Windows, build the harness
  to a stable path first** (`bin\asb-e2e.exe`) — a `go run` temp binary has no
  firewall rule and the sink-hop suites will fail.
- **Manual**: quickstart per stack in `docs/agent-testing.md`.

## Detailed testing guide

See **`docs/agent-testing.md`** — build, unit/contract/e2e/manual testing for
both stacks, cross-OS testing via the dev VM, and the agent-environment
assumptions (Windows: Hyper-V-Admins-but-un-elevated; Ubuntu: passwordless
sudo, `libvirt`+`kvm` groups).
