// harness verb tests: usage/validation exits, flag→LoadOptions mapping, and
// the root+shim wiring (no VM, no tunnel path).
package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"asb/internal/app"
	"asb/internal/cli"
	"asb/internal/state"
	"asb/internal/testconfig"
)

// seedDSH writes the fixture dsh manifest into a temp state root's
// harnesses/ dir (harnesses.Load reads only from disk; the available-set
// error text comes from the dir listing).
func seedDSH(t *testing.T, e *app.Env) {
	t.Helper()
	dir := filepath.Join(e.StateRoot, "harnesses", "dsh")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "harness.json"), []byte(testconfig.DSH), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A bare `asb harness` shows help + the usage exit: args[0] is the harness
// name (required), NOT the sandbox id.
func TestVerbHarnessMissingHarnessArgUsageExit(t *testing.T) {
	withEnv(t, testEnv(t))
	c := newHarnessCmd()
	c.SetOut(io.Discard)
	if got := verbHarness(c, nil); got != cli.ExitUsage {
		t.Errorf("harness with no args exit = %d, want %d (usage)", got, cli.ExitUsage)
	}
}

// Positional arity: harness + optional id — a third positional is a cobra
// usage error (exit 2 via mapExit).
func TestVerbHarnessPositionalArity(t *testing.T) {
	c := newHarnessCmd()
	if err := c.Args(c, []string{"dsh", "sbx", "extra"}); err == nil {
		t.Errorf("Args accepted 3 positionals")
	}
	if err := c.Args(c, []string{"dsh"}); err != nil {
		t.Errorf("Args rejected [dsh]: %v", err)
	}
	if err := c.Args(c, []string{"dsh", "sbx"}); err != nil {
		t.Errorf("Args rejected [dsh sbx]: %v", err)
	}
}

// An unknown harness fails BEFORE any VM work; the stderr error names the
// available set (the fixture dsh must appear). The error rides the console's
// error stream, so the capture swaps the CONSOLE's Err (NewConsole binds
// os.Stderr at construction — a global os.Stderr swap after withEnv would
// miss it).
func TestVerbHarnessUnknownHarnessListsAvailable(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	e := testEnv(t)
	seedDSH(t, e)
	e.Console = &cli.Console{Out: io.Discard, Err: w}
	withEnv(t, e)
	c := newHarnessCmd()
	c.SetOut(io.Discard)
	code := verbHarness(c, []string{"nope", "sbx"})
	w.Close()
	out, _ := io.ReadAll(r)
	if code != cli.ExitFailure {
		t.Errorf("unknown harness exit = %d, want %d (failure)", code, cli.ExitFailure)
	}
	if !strings.Contains(string(out), "dsh") {
		t.Errorf("unknown-harness error %q does not list dsh", string(out))
	}
}

// The load flags map onto LoadOptions through a pure helper — the mapping
// is pinned without a VM.
func TestHarnessOptionsFromFlags(t *testing.T) {
	for _, tc := range []struct {
		force, reseed bool
		want          app.LoadOptions
	}{
		{false, false, app.LoadOptions{}},
		{true, false, app.LoadOptions{ForceInstall: true}},
		{false, true, app.LoadOptions{Reseed: true}},
		{true, true, app.LoadOptions{ForceInstall: true, Reseed: true}},
	} {
		if got := harnessOptionsFrom(tc.force, tc.reseed); got != tc.want {
			t.Errorf("harnessOptionsFrom(%v,%v) = %+v, want %+v", tc.force, tc.reseed, got, tc.want)
		}
	}
	// real flag parsing feeds the mapping
	c := newHarnessCmd()
	if err := c.Flags().Parse([]string{"--force-harness-install", "--reseed"}); err != nil {
		t.Fatal(err)
	}
	if got := harnessOptionsFrom(flagBoolOf(c, "force-harness-install"), flagBoolOf(c, "reseed")); !got.ForceInstall || !got.Reseed {
		t.Errorf("parsed flags mapped to %+v, want ForceInstall+Reseed", got)
	}
	for _, name := range []string{"no-tunnel", "force-harness-install", "reseed"} {
		if c.Flags().Lookup(name) == nil {
			t.Errorf("harness is missing --%s", name)
		}
	}
}

// The --no-tunnel one-liner is copy-pasteable: the forward shape rides
// -N -L <host>:127.0.0.1:<guest>, the key path rides DOUBLE-QUOTED
// (PowerShell treats backslashes as literal; the SSHOneLiner convention),
// the option set rides verbatim from app.SSHInteractiveOpts, and the dial
// target lands last (agent@<target>) where ssh expects it.
func TestSSHForwardOneLiner(t *testing.T) {
	got := sshForwardOneLiner(3080, 3080, `C:\Users\n\.asb\ssh\id_ed25519`, "192.168.1.5")
	want := `ssh -N -L 3080:127.0.0.1:3080 -i "C:\Users\n\.asb\ssh\id_ed25519" ` +
		strings.Join(app.SSHInteractiveOpts(), " ") + " agent@192.168.1.5"
	if got != want {
		t.Errorf("one-liner =\n  %s\nwant\n  %s", got, want)
	}
	if !strings.Contains(got, `-i "C:\Users\n\.asb\ssh\id_ed25519"`) {
		t.Errorf("key path not double-quoted: %s", got)
	}
	// a rewritten host port rides the forward's host side only
	if rewritten := sshForwardOneLiner(3081, 3080, "k", "h"); !strings.Contains(rewritten, "-L 3081:127.0.0.1:3080") {
		t.Errorf("host-port rewrite missing from: %s", rewritten)
	}
}

// A harness with a captured credential prints the address + pairing code
// (stdout-only surface); the browser-style harness keeps the Open: banner.
func TestHarnessResultText(t *testing.T) {
	desktop := app.LoadResult{
		Harness:    "orchestrator",
		URL:        "http://127.0.0.1:3011",
		Credential: "ABC123",
		HostPort:   3011,
		GuestPort:  3011,
	}
	got := harnessResultText(desktop, "sbx")
	for _, want := range []string{
		"orchestrator is up. Connect:",
		"Address: http://127.0.0.1:3011",
		"Pairing code: ABC123",
		"asb harness orchestrator sbx",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("credential banner missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "Open:") {
		t.Errorf("credential banner must not use the browser Open: label:\n%s", got)
	}
	browser := app.LoadResult{Harness: "dsh", URL: "http://127.0.0.1:3080/?token=t", HostPort: 3080, GuestPort: 3080}
	got = harnessResultText(browser, "sbx")
	if !strings.Contains(got, "dsh is up. Open:") || !strings.Contains(got, "http://127.0.0.1:3080/?token=t") {
		t.Errorf("browser banner:\n%s", got)
	}
	if strings.Contains(got, "Pairing code") {
		t.Errorf("browser banner must not print a pairing code:\n%s", got)
	}
}

// harness rides the root verb tree (the legacy vm shim is gone).
func TestHarnessWired(t *testing.T) {
	root := newRoot()
	if findChild(t, root, "harness") == nil {
		t.Errorf("root is missing the harness verb")
	}
}

func TestUpdateCheckDoesNotMutatePinnedSandbox(t *testing.T) {
	e := testEnv(t)
	withEnv(t, e)
	seedDSH(t, e)
	dir := filepath.Join(e.StateRoot, "harnesses", "orchestrator")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	manifest := `{"release":{"repository":"org/repo","target":"daemon-linux-x64","access":"private","policy":"stable"},"bundle":{"root":"/home/agent/.ao/host","executable":"resources/daemon/ao","verify":"true"},"home":"/data/.config/harness/orchestrator","env":{"AO_DATA_DIR":"/data/.config/harness/orchestrator/data"},"serve":"true","health":"true","urlPattern":"url","port":3011}`
	if err := os.WriteFile(filepath.Join(dir, "harness.json"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	store := state.NewStore(e.SandboxDir("dev"))
	if err := store.Save(&state.State{ID: "dev", SchemaVersion: state.SchemaVersion, HarnessBundles: map[string]state.HarnessBundle{"orchestrator": {Current: "local"}}}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(store.Path())
	if err != nil {
		t.Fatal(err)
	}
	cmd := newUpdateCmd()
	if err := cmd.Flags().Parse([]string{"dev", "--check"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())
	if code := verbUpdate(cmd, cmd.Flags().Args()); code != cli.ExitOK {
		t.Fatal(code)
	}
	after, err := os.ReadFile(store.Path())
	if err != nil || string(before) != string(after) {
		t.Fatal("check changed sandbox", err)
	}
	if code := verbUpdate(newUpdateCmd(), []string{"dev"}); code != cli.ExitUsage {
		t.Fatal(code)
	}
}

func TestBulkConfirmationAndPartialFailure(t *testing.T) {
	e := testEnv(t)
	withEnv(t, e)
	cmd := newUpdateCmd()
	plans := make([]app.SoftwarePlan, 4)
	plans[0].Action = "update"
	plans[1].Action = "pinned"
	plans[2].Action = "update"
	plans[3].Action = "unmanaged"
	calls := 0
	apply := func(p app.SoftwarePlan) (string, error) {
		calls++
		if calls == 1 {
			return "", os.ErrNotExist
		}
		return "updated", nil
	}
	for _, reply := range []string{"", "n\n", "yes\n"} {
		cmd.SetIn(strings.NewReader(reply))
		check := reply == "yes\n"
		if code := executePlans(cmd, plans, check, true, apply); code != cli.ExitOK || calls != 0 {
			t.Fatal(code, calls)
		}
	}
	cmd.SetIn(strings.NewReader("y\n"))
	if code := executePlans(cmd, plans, false, true, apply); code != cli.ExitFailure || calls != 2 {
		t.Fatal(code, calls)
	}
	plans[0].Err = os.ErrNotExist
	if code := executePlans(cmd, plans, true, false, apply); code != cli.ExitFailure || calls != 2 {
		t.Fatal(code, calls)
	}
}

func TestUpdateSelectors(t *testing.T) {
	for _, flag := range []string{"schedule", "schedule-binding", "schedule-root", "stable"} {
		if newUpdateCmd().Flags().Lookup(flag) != nil {
			t.Fatalf("retired flag %s", flag)
		}
	}

	for _, args := range [][]string{{"--agent", "codex", "--all"}, {"--agent", "codex", "--harness", "dsh"}, {"--adopt", "--all"}} {
		cmd := newUpdateCmd()
		if err := cmd.Flags().Parse(args); err != nil {
			t.Fatal(err)
		}
		if cmd.ValidateFlagGroups() == nil {
			t.Fatalf("accepted %v", args)
		}
	}
}

func TestSoftwarePlanApproval(t *testing.T) {
	e := testEnv(t)
	withEnv(t, e)
	plans := make([]app.SoftwarePlan, 2)
	plans[0].Action = "update"
	plans[0].Available = "2.0.0"
	plans[1].Action = "pinned"
	calls := 0
	apply := func(app.SoftwarePlan) (string, error) { calls++; return "updated", nil }
	if code := executeJSONPlans("dev", plans, "", apply); code != cli.ExitOK || calls != 0 {
		t.Fatal(code, calls)
	}
	approval := app.SoftwarePlanID("dev", plans)
	if code := executeJSONPlans("other", plans, approval, apply); code != cli.ExitFailure || calls != 0 {
		t.Fatal("accepted a different sandbox")
	}
	plans[0].Available = "2.0.1"
	if code := executeJSONPlans("dev", plans, approval, apply); code != cli.ExitFailure || calls != 0 {
		t.Fatal("accepted a stale plan")
	}
	if code := executeJSONPlans("dev", plans, app.SoftwarePlanID("dev", plans), apply); code != cli.ExitOK || calls != 1 {
		t.Fatal(code, calls)
	}
	for _, args := range [][]string{{"--json", "--all"}, {"--confirm-plan", "bogus", "--all"}, {"--check", "--json", "--confirm-plan", "bogus"}} {
		cmd := newUpdateCmd()
		if err := cmd.Flags().Parse(args); err != nil {
			t.Fatal(err)
		}
		if code := verbUpdate(cmd, []string{"dev"}); code != cli.ExitUsage {
			t.Fatal(args, code)
		}
	}
}
