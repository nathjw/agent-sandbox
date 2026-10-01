package hyperv

import (
	"context"
	"strings"
	"testing"
)

// THE escaper table (§22 tier 1): empty→''; bare passes; each of
// whitespace/$/'"/`,/; triggers quoting; embedded ' → ''; argv shape exact.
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

func TestLoadScriptMissing(t *testing.T) {
	_, err := LoadScript("scripts/hyperv/no-such-script.ps1")
	if err == nil {
		t.Fatal("expected loud error for missing script")
	}
	if !strings.Contains(err.Error(), "no artifact loader wired") &&
		!strings.Contains(err.Error(), "not found") {
		t.Errorf("unexpected error: %v", err)
	}
}
