# ASB-SPEC-25: cobra + fang CLI migration (plan + worklog)

> Archived development record. This is not a current plan or setup guide.
> See the [current documentation](../../README.md).

Goal: rebuild the `asb` command surface on github.com/spf13/cobra with
github.com/charmbracelet/fang on top — flattened command tree (no `vm` group), pflag for
all flags, fang-styled help/usage/errors, auto `completion` + hidden `man` commands, and
automatic `--version`.
The CLI does NOT need to stay argv-compatible (user decision); the only compat surface
kept is a hidden legacy `asb vm …` shim so old muscle memory + the banner examples keep
working during the transition.

## Target command tree (§17 surface, flattened)

```
asb new        --profile <name> --agent <name> [--name <id>] [--cpus N] [--memory <s>] [--disk <s>] [--workspace-disk <s>]
asb build      [--force] [--images <keys>]
asb list       [--json]
asb start [<id>]
asb stop  [<id>] [--all]
asb delete     [<id>] [--force] [--forget] [--delete-disk]
asb status     [<id>]
asb run        [<id>] [-w <name>] [-- <args…>]
asb workspace  new [<id>] -w <name> --agent <name> | delete [<id>] -w <name> [--force] | list [<id>]
asb resize     [<id>] [--cpus N] [--memory <s>] [--disk <s>] [--workspace-disk <s>]
asb shell|code|exec|ssh [<id>] …          (ssh --write)
asb gateway    logs [<id>]
asb sync       push|pull [<id>] [-w <name>] [--force] [--full]
asb secret     add claude|gh | add <scope> <name> … | list [<scope>] [--json] | remove <scope> <name>
asb mount|unmount [<id>] [--drive X:]
asb version
asb vm …       (HIDDEN legacy shim → same tree, deprecation hint)
```

Global: `--debug` (persistent, root). Id resolution unchanged: `<id>` positional,
cwd-basename default, `_global`/`.`/`..` rejected (cli.ResolveID stays).

## Design decisions

1. **Exit codes unchanged** (§01): 0/1/2/3/4/5. Cobra flag/command errors → exit 2
   (fang's styled error handler + a sentinel `exitError{code}` carries verb codes to
   `main`).
2. **Fang front-end** (`fang.Execute(ctx, root, …)`): `WithVersion(cli.Version())`,
   `WithErrorHandler` (exit-code-aware), `WithoutManpage` optional. `--version`/`-v`
   come from fang; the `version` verb stays as a thin alias for muscle memory.
3. **Gating moves to root PersistentPreRunE**: Hyper-V probe (exit 3/4) for every verb
   except the read-only allowlist (`list`, `secret *`, `workspace list`); first-run
   seeding on every verb; inv-log per invocation (`<verb>` = command path, e.g.
   `vm-new` legacy / `new` flat). `version`/`man`/`completion` skip gating + inv-log.
4. **Verb internals go pflag-native**: `splitFlags`/`flagOrEmpty`/`hasFlag`/`idArgsOnly`
   are deleted. Each verb reads `cmd.Flags()`. Post-`--` forwarding (run/exec) uses
   `cmd.Flags().ArgsLenAtDash()`.
5. **`new` keeps friendly required-flag validation** in RunE (exit 2, lists available
   profiles/agents) instead of cobra's MarkFlagRequired — the richer error is a
   discoverability feature (§10/F-26 kept: stray positional → exit 2 via Args validator).
6. **Legacy shim**: hidden `vm` parent attaching the SAME verb constructors; bare
   `asb vm` prints a deprecation hint + exit 2.
7. **e2e harness updated** to the flat surface (strip `"vm",` from every h.Run argv);
   the hidden shim keeps any un-updated invocations working.
8. **Console interop**: fang writes styled output via cobra's Out/Err; the asb console
   (spinners/colours) keeps using its own writers — both honor NO_COLOR conventions.
   Banner/spec text updated (`asb run …` → `asb run …`); §17 amended; §21 changelog.

## Steps

- [x] 1. Deps: `github.com/spf13/cobra v1.10.2` + `github.com/charmbracelet/fang v1.0.0`
- [x] 2. `cmd/asb/root.go` + `commands.go`: root command, exit-code plumbing
      (`exitCode` sentinel + `mapExit`), gating PersistentPreRunE, inv-log, fang
      Execute in `main.go`, hidden legacy `vm` shim
- [x] 3. Verbs rewritten to cobra signatures `func(cmd, args) int` + pflag reads:
      verbs_core (new), verbs_lifecycle (build/list/start/stop/delete/status/resize/workspace),
      verbs_misc (ssh/code/shell/exec/gateway/secret/mount/unmount), verbs_run_sync (run/sync)
- [x] 4. splitFlags/idArgsOnly/flagOrEmpty/hasFlag/forwardedArgs/printUsage/vm.go DELETED;
      internal/app `splitArgs`/`resolveIDFrom`/`posFirst` deleted;
      `app.ResizeSandbox(ctx, env, id, cpus, mem, disk, wsd)` (id resolved by the verb)
- [x] 5. cmd/asb/main_test.go rewritten (drives leaf RunE + `idAndForwarded` + `mapExit`
      + shim-tree shape); F-10/F-21/F-26 regressions kept
- [x] 6. cmd/asb-e2e + internal/e2e argv flattened (stripped `"vm", ` everywhere)
- [x] 7. Build + vet + `go test ./...` green (22 pkgs); live smoke: help/version/unknown
      cmd+flag (2), list/list --json (0), status/run/stop without state (1), exec no-cmd
      (1 state-first), secret add/list/remove (0, stdin value), vm shim (deprecation 2),
      completion + man render, first-run seeding via gating, inv logs named `secret-add` etc.
- [x] 8. Docs: §17 tree amended (flat + shim note), §21 changelog entry, all user-facing
      `asb vm …` strings swept (internal/app, vmfactory, gateway, uninstall.ps1, spec/*.md),
      §23 banner text flat (`asb run`, `asb code`)
- [x] 9. Discoverability: per-command Short/Long help, fang styled errors with
      suggestions (`Unknown command "nope" for "asb" — Did you mean code?`), `completion`
      for pwsh/bash/zsh/fish, hidden `man`

## Worklog

2026-10-06: executed in one pass. Two behavior notes: (a) `--debug` is now a proper
persistent flag — it must appear BEFORE `--` (post-`--` args go to the agent verbatim;
the old scanner also stripped post-`--` occurrences, which leaked into forwarded args);
(b) bare parent commands (`asb secret`, `asb sync`, `asb gateway`, `asb workspace`)
show styled help + exit 0 instead of the old usage-error exit 2 — friendlier and
discoverable; unknown subverbs still exit 2. Exec exit-code contract verified: state
check first (1), then the missing-`--` guard (2).
