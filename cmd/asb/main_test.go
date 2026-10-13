package main

import (
	"errors"
	"runtime"
	"sort"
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

// `secret add <scope>` with one positional must exit 2 (usage), not
// panic on args[1] (a len(args) == 0-only guard would not cover it).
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

// Post-`--` args are forwarded agent args, never the sandbox id.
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

// `asb new <positional>` is a usage error (the id comes only from
// --name; a silently dropped positional would fall back to the cwd
// basename). The cobra NoArgs validator answers BEFORE RunE — the positional path wins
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

// Exactly `host diag` + `host natfix` carry the Windows host-OS
// annotation — through the legacy `vm` shim too — and NO other verb is
// marked (everything else must keep working on a future non-Windows host).
// The walk itself: a leaf marked for another OS refuses; a leaf marked for
// THIS OS is a no-op (Windows behavior unchanged); an unmarked verb never
// refuses; and a marked ANCESTOR gates the leaf (the gate can't be dodged
// by nesting).
func TestHostOSVerbMarking(t *testing.T) {
	root := newRoot()
	var marked []string
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		if c.Annotations["hostos"] != "" {
			marked = append(marked, c.CommandPath())
		}
		for _, sub := range c.Commands() {
			walk(sub)
		}
	}
	walk(root)
	sort.Strings(marked)
	want := []string{
		"asb host diag", "asb host natfix",
		"asb vm host diag", "asb vm host natfix",
	}
	if len(marked) != len(want) {
		t.Fatalf("hostos-marked commands = %v, want exactly %v", marked, want)
	}
	for i := range want {
		if marked[i] != want[i] {
			t.Fatalf("hostos-marked commands = %v, want %v", marked, want)
		}
	}

	// A true two-way swap: "other" must differ from THIS host on BOTH
	// platforms (the asymmetric flip left "other" == GOOS on linux).
	other := "linux"
	if runtime.GOOS == "linux" {
		other = "windows"
	}
	leafOther := &cobra.Command{Use: "diag", Annotations: map[string]string{"hostos": other}}
	if !hostOSUnsupported(leafOther) {
		t.Errorf("leaf marked for %q must refuse on %s", other, runtime.GOOS)
	}
	leafSame := &cobra.Command{Use: "diag", Annotations: map[string]string{"hostos": runtime.GOOS}}
	if hostOSUnsupported(leafSame) {
		t.Errorf("leaf marked for %q must NOT refuse on %s (host-OS gate is a no-op here)", runtime.GOOS, runtime.GOOS)
	}
	if hostOSUnsupported(&cobra.Command{Use: "list"}) {
		t.Errorf("unmarked verb must never refuse")
	}
	parent := &cobra.Command{Use: "host", Annotations: map[string]string{"hostos": other}}
	parent.AddCommand(&cobra.Command{Use: "sub"})
	if !hostOSUnsupported(parent.Commands()[0]) {
		t.Errorf("marked ancestor must refuse the leaf")
	}
}
