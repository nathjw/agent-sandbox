# Linux/KVM stack — implementation tasks (docs/plan-linux-kvm-stack.md)

Working checklist for the M1–M5 implementation. Status updated as phases complete.
Verification per task: `go build ./...` + `go vet ./...` + `go test ./... -count=1` all green on Windows AND `GOOS=linux` build green.
Process: implementer sub-agent → orchestrator build/test gate → reviewer sub-agent (fixes directly, reports) → commit → mark done.
Live validation runs on the dev VM (T0) via ssh: sync source → build → run there.

| # | Milestone (plan §10) | Task | Status |
|---|---|---|---|
| T0 | infra | Ubuntu 24.04 dev VM (`devkvm-host`) on this Hyper-V host: nested virt exposed, KVM/libvirt stack, Go toolchain, repo sync helper, ssh access; POC: `kvm-ok`, `virsh -c qemu:///system`, `virsh nwfilter-list`, dir pool, noble qcow2 base in `~/.asb/base`. Fallback if nested virt fails: code-only + user transfers later. | ⬜ |
| T1 | M1 | `internal/libvirt` skeleton: runner (virsh/qemu-img exec, stub-injectable like hyperv), `ID/GuestAgentPackage/DNSDomain/Probe/VMExists/GetVMState/ListVMs/SnapshotVMs/StartVM/StopVM/DestroyVM/TeardownSandbox/CreateVM` (domain XML via go/libvirtxml, qcow2 overlay, deterministic MACs); other methods stubbed loudly. Unit tests w/ scripted stub. | ✅ committed (review APPROVED after 2 fixes: missing-binary misclassified as not-found; LC_ALL=C locale pinning; +3 tests) |
| T2 | M1 | Disk ops + sizing: `PrepareBaseDisk/EnsureWorkspaceDisk/DiskInfo/ResizeDisk/DeleteCloneDisk/ApplySizing`; `var _ virt.Provider` assertion; go.mod dep libvirtxml (+ age later). | ✅ committed (review APPROVED after 3 fixes: memoryBytes KiB-alignment refusal, dir-parent guard in DeleteCloneDisk, DiskInfo contract comment amended per plan §4; setvcpus 2-leg + setmem facts web-verified) |
| T3 | M2 | Networks + nwfilter egress (§3 table, stateful, clean-traffic; match apply-firewall.ps1 effective policy) + `GetVMIP` (lease parse + domifaddr fallback) + `GetNicMAC` + `EnsureNetwork/ReconcileHostNetwork`; env provider wiring (linux default libvirt, cross-OS rejection, marker); `elevation_linux.go` (libvirt group). | ✅ complete (T3a + T3b committed; T3b review APPROVED: 19-class verdict table all IDENTICAL/stricter; `<all/>` proven IPv4-layer-only from libvirt source so I11 v6 drops reachable; fixed dead isNotFound filter wordings + fused-format test; Hyper-V weight order verified vs MS docs) |
| T4 | M2 gate | virttest contract suite LIVE on dev VM (linux wiring test, ASB_CONTRACT_TEST=1) — contract green against local libvirt. | ⬜ |
| T5 | M3 | Create pipeline live on dev VM: `asb template build` + `asb new` end-to-end (seed ISO, netplan push, CA, allowlist, readiness); fix integration seams incl. SweepTemplates `.qcow2` suffix classification (T2 review finding: cleanup.go filters `.vhdx` only). | ⬜ |
| T6a | M4 | age secrets (`secrets/crypto_linux.go`, filippo.io/age, firstrun keygen) + ssh path verify + verb sweep (run/stop/start/sync/exec/status/resize/delete) live. | 🔶 code half committed (review APPROVED, zero defects: age engine/wiring/firstrun/launch all pass; + pre-existing DPAPI empty-value panic FIXED). Live verb sweep folds into T6b. |
| T6b | M4 | e2e harness portable to linux (no icacls/pwsh/.exe assumptions), windows-only suites gated; `asb-e2e` on ASB_PROVIDER=libvirt (dev VM) green (core/network/sync/secrets/lifecycle/config). | ⬜ |
| T7 | M5 | `install.sh` (apt deps, /dev/kvm check, dir pool, libvirt group, binary) + docs + exit-code polish; validate on dev VM. | ⬜ |
| T8 | — | Full plan-vs-implementation review sub-agent (§4 map row-by-row, §7 invariant table, risks §9) + ledger wrap. | ⬜ |
