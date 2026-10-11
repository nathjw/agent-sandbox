// §14 ingest guards (audit 2026-10-10): the scope is a directory name, the
// logical name a filename, the header name an UNQUOTED Squid token — all
// rejected at the CLI with a usage error BEFORE any store/stdin effect.
package main

import (
	"testing"

	"asb/internal/cli"
)

func TestSecretAddRejectsTraversalScope(t *testing.T) {
	withEnv(t, testEnv(t))
	add := findChild(t, newSecretCmd(), "add")
	for _, scope := range []string{`..\..`, "../../x", "_global", "nul"} {
		if got := mapExit(runLeaf(t, add, scope, "name")); got != cli.ExitUsage {
			t.Errorf("add scope %q exit = %d, want %d", scope, got, cli.ExitUsage)
		}
	}
}

func TestSecretAddRejectsTraversalLogical(t *testing.T) {
	withEnv(t, testEnv(t))
	add := findChild(t, newSecretCmd(), "add")
	for _, name := range []string{`..\evil`, "a/b", "nul", ".", ".."} {
		if got := mapExit(runLeaf(t, add, "sbx", name)); got != cli.ExitUsage {
			t.Errorf("add logical %q exit = %d, want %d", name, got, cli.ExitUsage)
		}
	}
}

// The header name rides UNQUOTED into the Squid include (§gateway) — an
// RFC 7230 token is enforced at ingest. Flags are parsed first (runLeaf does
// not parse); the rejection fires before the stdin read.
func TestSecretAddRejectsInvalidHeader(t *testing.T) {
	withEnv(t, testEnv(t))
	add := findChild(t, newSecretCmd(), "add")
	for _, hdr := range []string{"X\nAllow", "bad header", `X"Y`} {
		if err := add.ParseFlags([]string{"--host", "x.com", "--header", hdr}); err != nil {
			t.Fatalf("parse flags: %v", err)
		}
		if got := mapExit(runLeaf(t, add, "sbx", "tok")); got != cli.ExitUsage {
			t.Errorf("add header %q exit = %d, want %d", hdr, got, cli.ExitUsage)
		}
	}
}

func TestSecretRemoveRejectsTraversal(t *testing.T) {
	withEnv(t, testEnv(t))
	rm := findChild(t, newSecretCmd(), "remove")
	for _, tc := range [][]string{{`..\..`, "name"}, {"global", `..\evil`}, {"global", "con"}} {
		if got := mapExit(runLeaf(t, rm, tc...)); got != cli.ExitUsage {
			t.Errorf("remove %v exit = %d, want %d", tc, got, cli.ExitUsage)
		}
	}
}

// The binding target rides UNQUOTED into `acl … dstdomain <target>` (§gateway)
// — the same injection vector as the header name, validated through the
// allowlist entry parser. Rejection fires before the stdin read.
func TestSecretAddRejectsInvalidHost(t *testing.T) {
	withEnv(t, testEnv(t))
	add := findChild(t, newSecretCmd(), "add")
	for _, tc := range []struct{ host string }{
		{"x y.com"},      // space (charset)
		{"x.com\nallow"}, // newline (injection)
		{`x"com`},        // quote (charset)
		{"*.x.com"},      // wildcard unsupported for bindings
		{"x.com:99999"},  // port out of range
		{""},             // empty host
	} {
		if err := add.ParseFlags([]string{"--header", "Authorization", "--host", tc.host}); err != nil {
			t.Fatalf("parse flags (--host %q): %v", tc.host, err)
		}
		if got := mapExit(runLeaf(t, add, "sbx", "tok")); got != cli.ExitUsage {
			t.Errorf("add --host %q exit = %d, want %d", tc.host, got, cli.ExitUsage)
		}
	}
	// a --port that conflicts with the port carried in --host is a usage error
	if err := add.ParseFlags([]string{"--header", "Authorization", "--host", "x.com:443", "--port", "8080"}); err != nil {
		t.Fatalf("parse flags: %v", err)
	}
	if got := mapExit(runLeaf(t, add, "sbx", "tok")); got != cli.ExitUsage {
		t.Errorf("conflicting --port/--host exit = %d, want %d", got, cli.ExitUsage)
	}
}
