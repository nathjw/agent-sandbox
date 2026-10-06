package main

import (
	"errors"
	"strings"
	"testing"

	"asb/internal/app"
	"asb/internal/cli"

	"github.com/spf13/cobra"
)

func testEnv(t *testing.T) *app.Env {
	t.Helper()
	return &app.Env{StateRoot: t.TempDir(), Console: cli.NewConsole()}
}

// withEnv swaps the package env for the test (restored on cleanup).
func withEnv(t *testing.T, e *app.Env) {
	t.Helper()
	old := env
	env = e
	t.Cleanup(func() { env = old })
}

// runLeaf executes a verb command with args (no gating — the root
// PersistentPreRunE is bypassed by driving the leaf directly).
func runLeaf(t *testing.T, c *cobra.Command, args ...string) error {
	t.Helper()
	c.SetOut(nil)
	return c.RunE(c, args)
}

// F-10: `secret add <scope>` with one positional must exit 2 (usage), not
// panic on args[1] (the guard only checked len(args) == 0 before).
func TestSecretAddSinglePositionalUsageExit(t *testing.T) {
	withEnv(t, testEnv(t))
	add := findChild(t, newSecretCmd(), "add")
	got := mapExit(runLeaf(t, add, "global"))
	if got != cli.ExitUsage {
		t.Errorf("secret add 1-positional exit = %d, want %d (usage)", got, cli.ExitUsage)
	}
	// zero positionals → usage too
	if got := mapExit(runLeaf(t, add)); got != cli.ExitUsage {
		t.Errorf("secret add 0-positional exit = %d, want %d", got, cli.ExitUsage)
	}
}

func findChild(t *testing.T, c *cobra.Command, name string) *cobra.Command {
	t.Helper()
	for _, sub := range c.Commands() {
		if sub.Name() == name {
			return sub
		}
	}
	t.Fatalf("no %q child of %q", name, c.Name())
	return nil
}

// F-21: post-`--` args are forwarded agent args, never the sandbox id.
// cobra strips the literal `--` before args reach RunE; ArgsLenAtDash gives
// the split point.
func TestIDAndForwardedStripsForwardedArgs(t *testing.T) {
	id, fwd := idAndForwarded([]string{"-c"}, 0)
	if id != "" || len(fwd) != 1 || fwd[0] != "-c" {
		t.Errorf("idAndForwarded(-c, 0) = %q, %v; want \"\", [-c]", id, fwd)
	}
	id, fwd = idAndForwarded([]string{"sbx", "--model", "x"}, 1)
	if id != "sbx" || len(fwd) != 2 || fwd[0] != "--model" || fwd[1] != "x" {
		t.Errorf("idAndForwarded(dash=1) = %q, %v; want sbx, [--model x]", id, fwd)
	}
	id, fwd = idAndForwarded([]string{"sbx"}, -1)
	if id != "sbx" || fwd != nil {
		t.Errorf("no-dash passthrough broken: %q, %v", id, fwd)
	}
	// dash beyond args (defensive): no id, no forward
	id, fwd = idAndForwarded([]string{"sbx"}, 5)
	if id != "" || fwd != nil {
		t.Errorf("out-of-range dash: %q, %v", id, fwd)
	}
}

// F-26: `asb new <positional>` is a usage error (the id comes only from
// --name; the positional was silently dropped and the cwd basename used).
// The cobra NoArgs validator answers BEFORE RunE — the positional path wins
// over the missing --profile/--agent error (both exit 2).
func TestVerbNewRejectsPositional(t *testing.T) {
	c := newNewCmd()
	if err := c.Args(c, []string{"myid"}); err == nil {
		t.Errorf("new positional: Args validator accepted %v", []string{"myid"})
	}
	if err := c.Args(c, nil); err != nil {
		t.Errorf("new no-positionals: Args rejected: %v", err)
	}
}

// cobra surface: unknown command / unknown flag map to usage (2).
func TestMapExitFrameworkErrors(t *testing.T) {
	if got := mapExit(errors.New("unknown flag: --nope")); got != cli.ExitUsage {
		t.Errorf("framework error exit = %d, want %d", got, cli.ExitUsage)
	}
	if got := mapExit(nil); got != cli.ExitOK {
		t.Errorf("nil error exit = %d, want 0", got)
	}
	if got := mapExit(fail(cli.ExitNotElevated)); got != cli.ExitNotElevated {
		t.Errorf("sentinel exit = %d, want 5", got)
	}
}

// The legacy `asb vm …` shim must expose the same verb surface (hidden).
func TestShimCarriesVerbTree(t *testing.T) {
	root := newRoot()
	shim := findChild(t, root, "vm")
	if !shim.Hidden {
		t.Errorf("vm shim should be hidden")
	}
	for _, name := range []string{"new", "list", "run", "sync", "secret", "workspace", "mount", "config"} {
		if findChild(t, shim, name) == nil {
			t.Errorf("shim missing verb %q", name)
		}
	}
	if findChild(t, root, "run") == nil || findChild(t, root, "run") == findChild(t, root, "vm") {
		t.Errorf("root verb tree missing or aliased")
	}
}

// Workspace new/delete missing flags are COBRA usage errors (styled error +
// exit 2 before RunE), not hand-rolled verb errors.
func TestWorkspaceRequiredFlagsCobraEnforced(t *testing.T) {
	ws := newWorkspaceCmd()
	for _, tc := range []struct{ verb, flag string }{
		{"new", "workspace"}, {"new", "agent"}, {"delete", "workspace"},
	} {
		sub := findChild(t, ws, tc.verb)
		if err := sub.ParseFlags([]string{}); err != nil {
			t.Fatalf("%s: %v", tc.verb, err)
		}
		if err := sub.ValidateRequiredFlags(); err == nil {
			t.Errorf("%s: missing --%s accepted", tc.verb, tc.flag)
		} else if !strings.Contains(err.Error(), tc.flag) {
			t.Errorf("%s: error %v does not name --%s", tc.verb, err, tc.flag)
		}
	}
}
