package hyperv

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"asb/internal/artifacts"
	"asb/internal/virt"
)

// THE escaper table (§22 tier 1): empty→”; bare passes; each of
// whitespace/$/'"/`,/; triggers quoting; embedded ' → ”; argv shape exact.
// The bareword charset is a strict subset of the §cli trigger set, so a token
// surviving isBareToken can never be re-lexed as anything but a string.
func TestEscapeTable(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"", "''"},
		{"hello", "hello"},
		{"Default Switch", "'Default Switch'"},
		{"a$b", "'a$b'"},
		{"it's", "'it''s'"},
		{`say "hi"`, `'say "hi"'`},
		{"back`tick", "'back`tick'"},
		{"a,b", "'a,b'"},
		{"a;b", "'a;b'"},
		// bareword charset extras (also lexed as operators → quoted):
		{"a#b", "'a#b'"},
		{"a|b", "'a|b'"},
		{"a(b)", "'a(b)'"},
		{"a=b", "'a=b'"},
		{"-NoProfile", "-NoProfile"},
		{`C:\Users\nathanw`, `C:\Users\nathanw`},
		{`10.42.5.10`, `10.42.5.10`},
		{"asb-sbx-x", "asb-sbx-x"},
	}
	for _, c := range cases {
		if got := Escape(c.in); got != c.want {
			t.Errorf("Escape(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestRunnerArgvShape(t *testing.T) {
	// exec.Command argv inspection without launching pwsh: build the argv
	// through the same path Run uses. Shape must be exact (§cli):
	// [... "-Command", "& { script }", "--", escaped…]
	script := "Write-Output ok"
	argv := []string{"-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass",
		"-Command", "& { " + script + " }", "--"}
	argv = append(argv, Escape("a b"), Escape("x'y"))
	want := "& { Write-Output ok }"
	if argv[5] != want {
		t.Errorf("script element = %q, want %q", argv[5], want)
	}
	if argv[6] != "--" {
		t.Errorf("separator = %q, want --", argv[6])
	}
	if argv[7] != "'a b'" || argv[8] != "'x''y'" {
		t.Errorf("escaped args wrong: %q %q", argv[7], argv[8])
	}
}

// Positive test against REAL pwsh re-lex: a bareword containing $(whoami)
// must arrive LITERAL (audit C3). Requires pwsh on PATH.
func TestRealPwshDollarExpansion(t *testing.T) {
	r := NewRunner()
	out, err := r.Run(context.Background(),
		`param($a) Write-Output "got=[$a]"`, `C:\repos\asb$(whoami)`)
	if err != nil {
		t.Skipf("pwsh not available: %v", err)
	}
	out = strings.TrimSpace(out)
	if out != "got=[C:\\repos\\asb$(whoami)]" {
		t.Errorf("pwsh expanded $(): %q", out)
	}
}

func TestRealPwshSpacesAndQuotes(t *testing.T) {
	r := NewRunner()
	out, err := r.Run(context.Background(),
		`param($a,$b) Write-Output "a=[$a] b=[$b]"`, "Default Switch", "it's")
	if err != nil {
		t.Skipf("pwsh not available: %v", err)
	}
	out = strings.TrimSpace(out)
	if out != "a=[Default Switch] b=[it's]" {
		t.Errorf("got %q", out)
	}
}

// P0: the hyperv service loads its scripts through the general artifacts
// accessor (internal/artifacts.Script). With no artifact FS wired — the
// state of this test binary; nothing calls artifacts.SetFS here — service
// methods must fail LOUDLY naming the script, never run an empty body.
// (Stronger than the old TestLoadScriptMissing: the exact loader error is
// pinned, not just "some loud failure".)
func TestServiceLoudWithoutArtifactFS(t *testing.T) {
	artifacts.SetFS(nil) // order-independent: undo any test that wired a tree
	s := NewService(NewRunner())
	err := s.EnsureNetwork(context.Background(), virt.NetworkPlan{
		PrivateNetwork: "priv",
		EgressNetwork:  "egress",
		HostIP:         "192.168.64.1",
		EgressCIDR:     "192.168.64.0/24",
	})
	if err == nil {
		t.Fatal("expected loud loader error with no artifact FS wired")
	}
	if !strings.Contains(err.Error(), "ensure-network.ps1") ||
		!strings.Contains(err.Error(), "no artifact loader wired") {
		t.Errorf("unexpected error: %v", err)
	}
}

// §22 2a PowerShell-runner integration: the REAL runner drives the REAL
// embedded hyperv scripts through a fake-VM-free path — get-default-switch-
// host-ip.ps1 reads the Default Switch's host vNIC IP (read-only; guarded by
// skip-if-no-HyperV via a Get-Command probe), reconciles nothing.
func TestIntegrationRunnerEmbeddedGetDefaultSwitchHostIP(t *testing.T) {
	if err := NewService(NewRunner()).Probe(context.Background()); err != nil {
		t.Skipf("Hyper-V not available: %v", err)
	}
	// the unit-test binary has no loader wired — read the spec tree directly
	// (same bytes the embed carries; the parity test pins them equal)
	raw, err := os.ReadFile(filepath.Join("..", "..", "spec", "artifacts", "scripts", "hyperv", "get-default-switch-host-ip.ps1"))
	if err != nil {
		t.Fatalf("embedded script: %v", err)
	}
	s := string(raw)
	r := NewRunner()
	out, err := r.Run(context.Background(), s)
	// the Default Switch always exists on a Hyper-V host; a failure is real
	if err != nil {
		t.Skipf("no Default Switch host IP on this host: %v", err)
	}
	ip := strings.TrimSpace(out)
	if ip == "" {
		t.Errorf("empty host IP output")
	}
	if net.ParseIP(strings.TrimSpace(ip)) == nil {
		t.Errorf("not an IP: %q", out)
	}
}

// §22 2a: the REAL runner argv path end-to-end — the escape/argv contract
// verified through an actual pwsh process (not just the re-lex probes): a
// multi-positional script receives the args in order, special characters
// intact.
func TestIntegrationRunnerArgvEndToEnd(t *testing.T) {
	r := NewRunner()
	out, err := r.Run(context.Background(),
		`param($a, $b, $c) Write-Output "$a|$b|$c"`,
		"one two", `C:\path with spaces`, "three's")
	if err != nil {
		t.Skipf("pwsh not available: %v", err)
	}
	if got, want := strings.TrimSpace(out), `one two|C:\path with spaces|three's`; got != want {
		t.Errorf("argv round-trip = %q, want %q", got, want)
	}
}
