# Plan: Charm TUI components for the asb CLI

> Archived development record. This is not a current plan or setup guide.
> See the [current documentation](../README.md).

## Context

asb is a cobra + **fang** CLI (already charmbracelet). Today it has:

| Area | Today | Where |
|---|---|---|
| Banner | hand-formatted `fmt.Fprintf` block (`printBanner`, cmd/asb/verbs_core.go) | `asb new` completion |
| Spinner | hand-rolled `\r`-rewrite loop, `|/-\` frames, on stderr (internal/cli/console.go) | `Console.Spin` (long ops) |
| Progress | status lines like `downloading 300/600 MiB (50%)` every 2s (internal/vmfactory/baseimage.go) | base-image download + qemu-img convert |
| Steps | `[step-id] description` lines (internal/create/pipeline.go) | create pipeline |

Ecosystem status (verified 2026-10-06): **v2 is GA** (charm.land blog, 2026-02-23) —
`bubbletea/v2` v2.0.10, `bubbles/v2` v2.0.0, `lipgloss/v2` v2.0.0. We already pull
`lipgloss/v2` (beta pin) via fang. Bubbles v2 components relevant to us:
**spinner**, **progress** (animated, spring-based), plus full-window TUI if we ever want it.

## What we could use (candidates, ranked)

1. **bubbles/v2/progress** — real animated progress bar for the base-image download
   (we already know total size from Content-Length; feed percent from the read loop).
2. **bubbles/v2/spinner** — replace the hand-rolled `\r` loop in `Console` with a
   bubbletea inline program; keeps the `Spin(label, fn(set))` API, better frames + colors.
3. **lipgloss/v2 styling for the banner** — bordered, colored, aligned "sandbox ready"
   panel (labels/keys aligned via lipgloss instead of hand-spaced strings).
4. **Inline bubbletea program for the create pipeline** — a step checklist
   (✓ done / ● active / ○ pending per §10 step) rendered in-place; `ConsoleDeps`
   already has the right seam (`Step` + `Info`).
5. Not now: textinput/list/huh-style interactive prompts (git identity prompt) —
   fine candidates later, bigger API change.

## Constraints

- Non-TTY / piped / e2e: must degrade to plain lines (current code already does this
  for the spinner; must preserve). `NO_COLOR` respected.
- Windows: bubbletea v2 supports Windows terminals natively (crush runs on it).
- Exit-code contract + fang unaffected — TUI only touches output rendering.

## PoC (this change)

New throwaway demo cmd `cmd/asb-poc-tui` exercising, in one run:
1. spinner (bubbles/v2/spinner) animating a fake "wait for SSH" task
2. progress bar (bubbles/v2/progress) driven by a fake download with real percent
3. lipgloss-v2 styled "sandbox ready" banner (mock of printBanner data)
4. all auto-terminating so we can run it and capture output

### PoC results (2026-10-06) — WORKS

- Modules: `charm.land/bubbletea/v2 v2.0.10`, `charm.land/bubbles/v2 v2.2.1`,
  `charm.land/lipgloss/v2 v2.0.5` (v2 moved to charm.land vanity imports; GA).
- API note: bubbletea v2 `Model.View()` returns `tea.View` — wrap with `tea.NewView(s)`.
- Verified: real console window (Start-Process) ran spinner 1.5s → download bar 3s
  (spring-animated, pct logged to 0.96) → banner → exit 0; log confirmed phase
  transitions. Piped mode falls back to plain lines + styled banner (NO_COLOR-safe
  to wire).
- `go build ./...` + cli/cmd/create tests green after dep upgrades.

### Graduation path (recommended order)

1. **Banner** (lowest risk): port `printBanner` to lipgloss/v2 key-value panel in
   `internal/cli` (e.g. `cli.Banner(...)`); byte-for-byte plain fallback when
   `NO_COLOR`/non-tty for e2e stability. Spec §23 layout may need an amendment.
2. **Spinner**: reimplement `Console.Spin` on bubbletea inline mode; keep the exact
   `Spin(label, fn(set))` signature and the non-tty single-line fallback. Frames from
   `bubbles/v2/spinner` presets.
3. **Progress bar**: wire `bubbles/v2/progress` into `downloadToPart` status reporting
   (it already emits percent every 2s — feed `SetPercent` instead). Needs a tiny
   "renderer" seam on Console so vmfactory keeps emitting plain strings.
4. Later: step checklist for the create pipeline (full-window/inline TUI over the 11
   §10 steps), `huh`-style forms for the git-identity prompt.

Keep `cmd/asb-poc-tui` until each piece graduates, then delete.

### Graduated (2026-10-06, round 1)

- **`internal/cli/tui.go`** — `Console.Task(label, fn)`: bubbletea v2 program with
  `bubbles/v2/spinner` (MiniDot) + `bubbles/v2/progress` (spring-animated) + rolling
  status lines. Percent-bearing status lines ("downloading N/M MiB (P%)", qemu-img
  "(NN.NN/100%)") are parsed at the console boundary into bar updates — vmfactory
  keeps emitting plain strings (no API change, no import coupling). Plain mode
  (non-tty stderr): label + throttled 2s percent lines, exactly like before.
- **`internal/cli/banner.go`** — `RenderBanner(BannerData, plain)` + `Console.Banner`:
  lipgloss key/value panel on a color tty; byte-identical §23 plain layout otherwise.
  `printBanner` (cmd/asb) now feeds `BannerData`.
- **Colored step ids** in `Console.Step` on a color tty.
- Wiring: `asb new` (ensureTemplates) + `asb build` run through `runTemplateTask`;
  qemu-img convert now streams its `-p` percent frames through `status` (throttled).
- Console `WriteLine`/`WriteWarning` route into the active task view; warnings keep
  the "warning: " prefix. Errors stay raw on stderr (they terminate).
- Gotchas fixed: double-Sprintf of pre-formatted strings (`%!)(MISSING)`), channel
  send after quit (non-blocking sends), `%s` format-verb vet complaints.
- Tests: parseStatusLine, plain-mode Task contract (label once, throttled progress,
  error passthrough), error identity, plain banner layout — `go build ./...` + full
  `go test ./...` + vet green; live console-window runs verified TUI + banner.

Remaining ideas (not done): step checklist TUI for the create pipeline, `huh` forms
for the git-identity prompt, list/status table restyling, legacy `Spin`/`StartSpin`
(retained for API compat; superseded by Task).

### Round 2 (2026-10-06)

- `asb run` — `RunInteractive` wrapped in `Console.Task` ("Preparing sandbox '<id>'");
  the flow's [step-id] lines render as live status on a tty.
- `asb delete` — Task-wrapped ("Deleting sandbox '<id>'").
- `asb status` — `[ok]`/`[FAIL]` readiness marks green/red on a color tty (plain text
  preserved; e2e asserts `[ok] <check>`); `cli.IsTTY` exported for verb-layer styling.
- Legacy `Spin`/`StartSpin`/`StopSpin` (hand-rolled `\r` loop) DELETED — zero callers,
  superseded by Task; Console struct slimmed. Spec §17 Console UX section amended
  (Task semantics documented; Spin noted as removed).
