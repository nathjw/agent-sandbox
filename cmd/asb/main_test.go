package main

import (
	"testing"

	"asb/internal/app"
	"asb/internal/cli"
)

func testEnv(t *testing.T) *app.Env {
	t.Helper()
	return &app.Env{StateRoot: t.TempDir(), Console: cli.NewConsole()}
}

// F-10: `vm secret add <scope>` with one positional must exit 2 (usage), not
// panic on pos[1] (the guard only checked len(pos) == 0 before).
func TestSecretAddSinglePositionalUsageExit(t *testing.T) {
	env := testEnv(t)
	got := func() (code int) {
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("secretAdd panicked on 1 positional: %v", r)
			}
		}()
		return secretAdd(env, nil, []string{"global"})
	}()
	if got != cli.ExitUsage {
		t.Errorf("secretAdd 1-positional exit = %d, want %d (usage)", got, cli.ExitUsage)
	}
	// zero positionals → usage too
	if got := secretAdd(env, nil, nil); got != cli.ExitUsage {
		t.Errorf("secretAdd 0-positional exit = %d, want %d", got, cli.ExitUsage)
	}
}

// F-21: post-`--` args are forwarded agent args, never the sandbox id.
func TestIDArgsOnlyStripsForwardedArgs(t *testing.T) {
	args := []string{"--", "-c"}
	got := idArgsOnly(args)
	if len(got) != 0 {
		t.Errorf("idArgsOnly(-- -c) = %v, want empty", got)
	}
	args = []string{"-w", "default", "sbx", "--", "--model", "x"}
	got = idArgsOnly(args)
	if len(got) != 3 || got[2] != "sbx" {
		t.Errorf("idArgsOnly kept post--- args: %v", got)
	}
	got = idArgsOnly([]string{"sbx"})
	if len(got) != 1 || got[0] != "sbx" {
		t.Errorf("no--- passthrough broken: %v", got)
	}
	// the advertised banner form resolves to the cwd-basename default (empty
	// positional → ResolveID("") infers), not the literal "-c"
	pos, _, _ := splitFlags(idArgsOnly([]string{"--", "-c"}))
	if len(pos) != 0 {
		t.Errorf("splitFlags(idArgsOnly) still yields %v; '-c' would be read as the id", pos)
	}
}

// F-26: `vm new <positional>` is a usage error (the id comes only from
// --name; the positional was silently dropped and the cwd basename used).
// The positional guard must fire before the missing --profile/--agent usage
// error names them (both exit 2; this asserts the positional path answers).
func TestVerbNewRejectsPositional(t *testing.T) {
	env := testEnv(t)
	got := verbNew(env, []string{"myid", "--profile", "p", "--agent", "a"})
	if got != cli.ExitUsage {
		t.Errorf("verbNew positional exit = %d, want %d", got, cli.ExitUsage)
	}
}
