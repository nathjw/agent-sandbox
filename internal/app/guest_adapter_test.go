package app

import (
	"os/exec"
	"runtime"
	"strings"
	"testing"

	"asb/internal/guest"
)

// The dial target must be the RESOLVED host — the
// resolver hit → the provider-reported mgmt IP (seedless clones never
// register the provider DNS name, and the template clone shares the baked
// host key, so dialing the DNS name there handshakes the WRONG VM);
// resolver nil/miss/error → the provider DNS name (template builds, where
// the hostname IS the VM name).
func TestDialTarget(t *testing.T) {
	// The suffix comes from the process-cached dnsSuffix() (the provider's
	// DNSDomain) — pin the override to THIS host's backend so the
	// expectation is deterministic regardless of the ambient ASB_PROVIDER
	// (the other provider is unconstructable here and dnsSuffix would
	// return ""). The suffix is a provider fact: Hyper-V dials the
	// .mshome.net name; libvirt has NO management suffix (IP-only) and
	// dials the bare VM name.
	wantSuffix := ""
	if runtime.GOOS == "windows" {
		t.Setenv("ASB_PROVIDER", "hyperv")
		wantSuffix = ".mshome.net"
	} else {
		t.Setenv("ASB_PROVIDER", "libvirt")
	}
	// resolver nil → provider DNS name (bare VM name when the provider
	// carries no suffix)
	g := &GuestAdapter{VMName: "asb-sbx-x"}
	host, addr := g.dialTarget("asb-sbx-x")
	if host != "asb-sbx-x"+wantSuffix || addr != "asb-sbx-x"+wantSuffix+":22" {
		t.Errorf("resolver nil: host=%q addr=%q", host, addr)
	}
	// resolver hit → the IP
	gr := &GuestAdapter{ResolveIP: func(string) (string, error) { return "10.42.3.7", nil }}
	host, addr = gr.dialTarget("asb-sbx-x")
	if host != "10.42.3.7" || addr != "10.42.3.7:22" {
		t.Errorf("resolver hit: host=%q addr=%q, want the IP", host, addr)
	}
	// resolver miss (empty IP) → provider DNS name
	ge := &GuestAdapter{ResolveIP: func(string) (string, error) { return "", nil }}
	host, _ = ge.dialTarget("asb-sbx-x")
	if host != "asb-sbx-x"+wantSuffix {
		t.Errorf("resolver empty: host=%q, want the DNS name", host)
	}
	// resolver error → provider DNS name
	gerr := &GuestAdapter{ResolveIP: func(string) (string, error) { return "", errDialTargetFake }}
	host, _ = gerr.dialTarget("asb-sbx-x")
	if host != "asb-sbx-x"+wantSuffix {
		t.Errorf("resolver error: host=%q, want the DNS name", host)
	}
}

var errDialTargetFake = errFake{}

type errFake struct{}

func (errFake) Error() string { return "no ip yet" }

// pushScript body args must ride POSIX single quotes — double quotes
// let $(…)/backticks expand INSIDE the outer `bash -c` parse (root-scope
// injection from operator-controlled origin URLs / git refnames). Assert the
// exact body shape for a hostile arg: the metacharacters stay literal inside
// single quotes, and the outer argv survives the SSH join round-trip.
func TestPushScriptBodyArgQuoting(t *testing.T) {
	args := []string{
		"https://evil$(touch /tmp/pwned)@github.com/x/y.git",
		"feat`id`ure",
		"has 'quote'",
		"", // empty positional (snapshot/origin absent)
	}
	quoted := quoteArgs(args)
	for i, want := range []string{
		`'https://evil$(touch /tmp/pwned)@github.com/x/y.git'`,
		"'feat`id`ure'",
		`'has '\''quote'\'''`,
		"''",
	} {
		if quoted[i] != want {
			t.Errorf("quoteArgs[%d] = %s, want %s", i, quoted[i], want)
		}
	}
	// the joined body fragment is space-joined single-quoted tokens — no
	// double-quoted interpolation window remains
	body := "bash /tmp/asb-script.sh " + strings.Join(quoted, " ")
	if strings.Contains(body, `"`) {
		t.Errorf("body still contains double quotes: %s", body)
	}
	// the full shape-1 argv keeps the body as ONE element (the SSH join layer
	// owns its quoting)
	argv := guest.RootBashScriptInvocation("install-repo-bundle.sh", body)
	if len(argv) != 5 || argv[3] != body || argv[4] != "install-repo-bundle.sh" {
		t.Fatalf("argv shape wrong: %v", argv)
	}
}

// End-to-end through a real bash: the body pushScript builds (with
// a hostile arg and empty args) must deliver LITERAL values and EMPTY
// positionals (a double-quote join would expand $(…); a literal `”` empty
// value would arrive as the two-char string "”", making
// `[ -n "$origin_url" ]` true (`git remote set-url origin "”"` on every
// origin-less repo) and `cherry-pick -n "”"` fail with bad revision).
// Windows bash.exe mangles `bash -c <string>` args, so the body rides a
// script file — the same file-parse the guest-side inner script gets.
func TestPushScriptArgsEndToEnd(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not on PATH")
	}
	args := []string{"evil$(echo INJECTED)", "", "main", "abc", "has'space", ""}
	// the exact body pushScript builds for a script echoing its positionals
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = guest.POSIXSingleQuote(a)
	}
	inner := "f(){ printf '[1=%s][2=%s][3=%s][4=%s][5=%s][6=%s]\\n' \"$1\" \"$2\" \"$3\" \"$4\" \"$5\" \"$6\"; }\n" +
		"bash /tmp/nonexistent-helper " + strings.Join(quoted, " ") + "\n"
	// emulate: the outer bash -c parse sees the body; the inner line runs the
	// helper (absent → shadow with a function) — simpler: replace the inner
	// call with the function call itself, same parse semantics.
	body := "f(){ printf '[1=%s][2=%s][3=%s][4=%s][5=%s][6=%s]\\n' \"$1\" \"$2\" \"$3\" \"$4\" \"$5\" \"$6\"; }\n" +
		"f " + strings.Join(quoted, " ") + "\n"
	_ = inner
	dir := t.TempDir()
	_ = dir // (Windows WSL bash mangles Windows path args; stdin needs no file)
	// WSL bash (the common Windows bash.exe) eats backslashes in argv paths —
	// feed the body on STDIN; bash executes stdin identically (same parse).
	cmd := exec.Command("bash")
	cmd.Stdin = strings.NewReader(body)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("bash (stdin): %v", err)
	}
	got := strings.TrimSpace(string(out))
	want := "[1=evil$(echo INJECTED)][2=][3=main][4=abc][5=has'space][6=]"
	if got != want {
		t.Errorf("args end-to-end:\n got %q\nwant %q", got, want)
	}
}

// The value-delivery contract install-repo-bundle.sh relies on: empty origin
// must NOT be truthy (no bogus `git remote set-url origin "”"`).
func TestPushScriptEmptyOriginNotTruthy(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not on PATH")
	}
	body := `origin_url=` + guest.POSIXSingleQuote("") + `
if [ -n "$origin_url" ]; then echo TRUTHY; else echo EMPTY-OK; fi
snapshot=` + guest.POSIXSingleQuote("") + `
head=abc123
if [ "$snapshot" != "$head" ]; then echo REPLAY; else echo SKIP; fi`
	// WSL bash eats backslash paths in argv — body rides stdin instead.
	cmd := exec.Command("bash")
	cmd.Stdin = strings.NewReader(body)
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	got := strings.TrimSpace(string(out))
	if got != "EMPTY-OK\nREPLAY" {
		t.Errorf("got %q, want EMPTY-OK + REPLAY", got)
	}
}
