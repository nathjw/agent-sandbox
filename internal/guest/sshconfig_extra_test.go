package guest

import (
	"runtime"
	"strings"
	"testing"
)

// RenderSSHBlock pins the security-relevant options (§04): known-hosts
// checking off (seedless clones keep a template hostname), the agent user,
// and the identity file.
func TestRenderSSHBlockSecurityPins(t *testing.T) {
	block := RenderSSHBlock("mysbx", "asb-sbx-mysbx-abc123", `C:\asb\ssh\id_ed25519`, ".mshome.net")
	for _, want := range []string{
		"Host mysbx",
		"asb-sbx-mysbx-abc123",
		"StrictHostKeyChecking no",
		"UserKnownHostsFile " + nullDeviceFor(runtime.GOOS),
		"User agent",
		"IdentityFile",
	} {
		if !strings.Contains(block, want) {
			t.Errorf("block missing %q:\n%s", want, block)
		}
	}
}

// shellQuote: ssh_config-level DOUBLE quoting (ssh config syntax, not POSIX
// shell) with embedded-quote escaping.
func TestShellQuote(t *testing.T) {
	if got := shellQuote("plain"); got != `"plain"` {
		t.Errorf("shellQuote(plain) = %q", got)
	}
	if got := shellQuote(""); got != `""` {
		t.Errorf("shellQuote(empty) = %q", got)
	}
	if got := shellQuote(`has "quote"`); got != `"has \"quote\""` {
		t.Errorf("embedded quote escaping broken: %q", got)
	}
	// the result must not terminate the quote early for hostile input
	if got := shellQuote(`x" ; bad`); !strings.HasPrefix(got, `"x\"`) {
		t.Errorf("quote-termination injection possible: %q", got)
	}
}

// randHex: n lowercase hex chars.
func TestRandHex(t *testing.T) {
	s := randHex(6)
	if len(s) != 12 { // hex-encodes 6 BYTES = 12 chars (the randHex6 staging names)
		t.Fatalf("len = %d, want 12", len(s))
	}
	for _, c := range s {
		if !strings.ContainsRune("0123456789abcdef", c) {
			t.Errorf("non-hex char %q in %q", c, s)
		}
	}
}

// replaceBlockForAlias: marker-delimited blocks are replaced by alias and
// neighbors survive; an absent alias appends the new block.
func TestReplaceBlockForAlias(t *testing.T) {
	oldBlock := RenderSSHBlock("b", "vm-b-old", "k", ".mshome.net")
	newBlock := RenderSSHBlock("b", "vm-b-new", "k", ".mshome.net")
	content := "keep-a\n" + oldBlock + "\nkeep-c\n"

	got := replaceBlockForAlias(content, "b", newBlock)
	if !strings.Contains(got, "vm-b-new") || strings.Contains(got, "vm-b-old") {
		t.Errorf("replace failed:\n%s", got)
	}
	if !strings.Contains(got, "keep-a") || !strings.Contains(got, "keep-c") {
		t.Errorf("neighbors must survive:\n%s", got)
	}

	// absent alias: nothing changes (Upsert owns appending via the non-empty
	// path; replaceBlockForAlias with an absent marker appends too, but the
	// caller contract is marker-based)
	got2 := replaceBlockForAlias(content, "absent", newBlock)
	if !strings.Contains(got2, "vm-b-old") {
		t.Errorf("absent alias append lost the old block:\n%s", got2)
	}
}

// hostAliasOf extracts the alias from a rendered block.
func TestHostAliasOf(t *testing.T) {
	block := RenderSSHBlock("alias-x", "vm-x", "k", ".mshome.net")
	if got := hostAliasOf(block); got != "alias-x" {
		t.Errorf("hostAliasOf = %q, want alias-x", got)
	}
}
