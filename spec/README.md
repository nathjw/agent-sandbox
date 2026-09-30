# asb (agent sandbox) — Build Specifications

Standalone spec set for building the `asb` Go CLI: per-sandbox Hyper-V VM pairs on Windows
(sandbox + gateway), deny-by-default egress through an allowlisted ssl_bump proxy with
host-side credential injection.

- Start at `ASB-SPEC-00-overview.md` (map + invariants + scope).
- `ASB-SPEC-01-constants.md` is the single source of truth for names/values.
- `artifacts/` holds the embeddable templates + scripts (asb-branded, self-contained).
- `ASB-SPEC-20-poc.md` is the hardware validation plan (run on the Windows host first).
- Test strategy: `ASB-SPEC-22-testing.md` (unit / integration / e2e).
- All edits: append to `ASB-SPEC-21-changes.md`.

Build-from order (suggested): 17 cli shell + 01 constants → 02 host-layout/state → 09
guest-channel → 03 vm-factory (behind 20 PoC) → 04/05 network+firewall → 06/07/08 templates+config
→ 10 create → 11 warm-run → 12 sync → 13/14 config+secrets → 15/16 verbs.
