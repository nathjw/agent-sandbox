package main

import (
	"fmt"
	"strings"

	"asb/internal/app"
	"asb/internal/cli"
)

// runVM dispatches the vm verb group (§17 command tree).
func runVM(env *app.Env, args []string) int {
	c := env.Console
	if len(args) == 0 {
		printUsage(c)
		return cli.ExitUsage
	}
	verb, rest := args[0], args[1:]
	// §17 gating: list/secret/workspace-list work WITHOUT Hyper-V; everything
	// else requires the probe (exit 4 when unavailable).
	unelevatedOK := verb == "list" || verb == "secret" || (verb == "workspace" && len(rest) > 0 && rest[0] == "list")
	if !unelevatedOK {
		if err := app.GuardPlatform(); err != nil {
			c.WriteError("%v", err)
			return cli.ExitPlatform
		}
		if err := env.ProbeHyperV(); err != nil {
			c.WriteError("VM runtime not available: %v", err)
			return cli.ExitNoVMRuntime
		}
	}
	// first-run seeding (§23) — implicit on ANY command
	if err := env.EnsureFirstRun(); err != nil {
		c.WriteError("first-run seeding failed: %v", err)
		return cli.ExitFailure
	}
	switch verb {
	case "new":
		return verbNew(env, rest)
	case "build":
		return verbBuild(env, rest)
	case "list":
		return verbList(env, rest)
	case "start", "stop":
		return verbStartStop(env, verb, rest)
	case "delete":
		return verbDelete(env, rest)
	case "status":
		return verbStatus(env, rest)
	case "run":
		return verbRun(env, rest)
	case "workspace":
		return verbWorkspace(env, rest)
	case "resize":
		return verbResize(env, rest)
	case "shell", "code", "exec", "ssh":
		return verbInteractive(env, verb, rest)
	case "gateway":
		return verbGateway(env, rest)
	case "sync":
		return verbSync(env, rest)
	case "secret":
		return verbSecret(env, rest)
	case "mount", "unmount":
		return verbMount(env, verb, rest)
	default:
		c.WriteError("unknown vm verb %q", verb)
		printUsage(c)
		return cli.ExitUsage
	}
}

// splitFlags is a tiny flag splitter (no cobra dependency — the spec surface
// is small and pinned; positional+flag parsing kept explicit).
func splitFlags(args []string) (positional []string, flags map[string]string, flagSet map[string]bool) {
	flags = map[string]string{}
	flagSet = map[string]bool{}
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			positional = append(positional, args[i+1:]...)
			return positional, flags, flagSet
		case strings.HasPrefix(a, "--"):
			name := strings.TrimPrefix(a, "--")
			flagSet[name] = true
			if eq := strings.IndexByte(name, '='); eq >= 0 {
				flags[name[:eq]] = name[eq+1:]
				continue
			}
			if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				flags[name] = args[i+1]
				i++
			} else {
				flags[name] = ""
			}
		case strings.HasPrefix(a, "-") && len(a) == 2 && a != "-":
			name := a[1:]
			flagSet[name] = true
			if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				flags[name] = args[i+1]
				i++
			} else {
				flags[name] = ""
			}
		default:
			positional = append(positional, a)
		}
	}
	return positional, flags, flagSet
}

func flagOrEmpty(fs map[string]string, name string) string { return fs[name] }
func hasFlag(fs map[string]bool, name string) bool         { return fs[name] }

var _ = fmt.Sprintf
