// asb — agent sandbox CLI (ASB-SPEC §cli command tree).
package main

import (
	"fmt"
	"os"

	"asb/internal/app"
	"asb/internal/cli"
	"asb/internal/firstrun"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	// debug surface (§23): --debug anywhere; ASB_DEBUG env in ResolveEnv
	debug := false
	var rest []string
	for _, a := range args {
		if a == "--debug" {
			debug = true
			continue
		}
		rest = append(rest, a)
	}
	env := app.ResolveEnv(debug)

	if len(rest) == 0 || rest[0] == "help" || rest[0] == "--help" || rest[0] == "-h" {
		printUsage(env.Console)
		return cli.ExitOK
	}
	if rest[0] == "version" {
		fmt.Fprintln(env.Console.Out, cli.Version())
		return cli.ExitOK
	}
	if rest[0] != "vm" {
		env.Console.WriteError("unknown command %q — the CLI surface is 'asb vm <verb>'", rest[0])
		printUsage(env.Console)
		return cli.ExitUsage
	}
	// §02 logging: one file log per invocation (<stamp>-<verb>.log under
	// logs/; --debug/ASB_DEBUG raises the level, §23). Nil-safe: a failed
	// open silently disables the file log (console output remains).
	verb := "vm"
	if len(rest) > 1 {
		verb = "vm-" + rest[1]
	}
	invLog := firstrun.OpenInvLog(env.StateRoot, verb)
	if env.Debug {
		invLog.Line("debug=1 state_root=%s", env.StateRoot)
	}
	app.SetInvLog(invLog)
	code := runVM(env, rest[1:])
	app.SetInvLog(nil)
	invLog.Close(code)
	return code
}

func printUsage(c *consoleOut) {
	fmt.Fprint(c.Out, `asb — agent sandbox

  asb vm new      --profile <name> --agent <name> [--name <id>] [--cpus N] [--memory <s>] [--disk <s>] [--workspace-disk <s>]
  asb vm build    [--force] [--images <keys>]
  asb vm list     [--json]
  asb vm start|stop [<id>]        (stop also --all)
  asb vm delete   [<id>] [--force] [--forget] [--delete-disk]
  asb vm status   [<id>]
  asb vm run      [<id>] [-w <name>] [-- <args…>]
                  (--debug anywhere: per-step timing lines on the console)
  asb vm workspace new <id> -w <name> --agent <name> | delete <id> -w <name> [--force] | list [<id>]
  asb vm resize   [<id>] [--cpus N] [--memory <s>] [--disk <s>] [--workspace-disk <s>]
  asb vm shell|code|exec|ssh  [<id>] …
  asb vm gateway  logs [<id>]
  asb vm sync     push|pull [<id>] [-w <name>] [--force] [--full]
  asb vm secret   add|list|remove …
  asb vm mount|unmount  [<id>] [--drive X:]
  asb version
`)
}

// consoleOut aliases the console type (printUsage writes via Out).
type consoleOut = cli.Console
