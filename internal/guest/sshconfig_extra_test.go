package guest

import (
	"runtime"
	"strings"
	"testing"
)

// RenderSSHBlock pins the security-relevant options: known-hosts
// checking off + the null known-hosts file (dial hosts are IPs reused
// across recreates with fresh host keys), the agent user, and the
// identity file.
func TestRenderSSHBlockSecurityPins(t *testing.T) {
	block := RenderSSHBlock("mysbx", "192.0.2.15", `C:\asb\ssh\id_ed25519`)
	for _, want := range []string{
		"Host mysbx",
		"HostName 192.0.2.15",
		"StrictHostKeyChecking no",
		"UserKnownHostsFile " + nullDeviceFor(runtime.GOOS),
		"IdentitiesOnly yes",
		"ServerAliveInterval 30",
		"ServerAliveCountMax 6",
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
	oldBlock := RenderSSHBlock("b", "192.0.2.1", "k")
	newBlock := RenderSSHBlock("b", "192.0.2.2", "k")
	content := "keep-a\n" + oldBlock + "\nkeep-c\n"

	got := replaceBlockForAlias(content, "b", newBlock)
	if !strings.Contains(got, "192.0.2.2") || strings.Contains(got, "192.0.2.1") {
		t.Errorf("replace failed:\n%s", got)
	}
	if !strings.Contains(got, "keep-a") || !strings.Contains(got, "keep-c") {
		t.Errorf("neighbors must survive:\n%s", got)
	}

	// absent alias: nothing changes (Upsert owns appending via the non-empty
	// path; replaceBlockForAlias with an absent marker appends too, but the
	// caller contract is marker-based)
	got2 := replaceBlockForAlias(content, "absent", newBlock)
	if !strings.Contains(got2, "192.0.2.1") {
		t.Errorf("absent alias append lost the old block:\n%s", got2)
	}
}

// hostAliasOf extracts the alias from a rendered block.
func TestHostAliasOf(t *testing.T) {
	block := RenderSSHBlock("alias-x", "192.0.2.3", "k")
	if got := hostAliasOf(block); got != "alias-x" {
		t.Errorf("hostAliasOf = %q, want alias-x", got)
	}
}

// IP-first: the caller's dial host lands VERBATIM in HostName / agent@ -
// no suffix is appended to a resolved mgmt IP (the Default-Switch DNS
// proxy is unreliable; libvirt registers no name at all).
func TestSSHRenderCarriesIPDialHostVerbatim(t *testing.T) {
	block := RenderSSHBlock("asb-sbx-demo", "172.28.144.7", `C:\asb\ssh\id_ed25519`)
	if !strings.Contains(block, "    HostName 172.28.144.7\n") {
		t.Errorf("block HostName not the verbatim IP:\n%s", block)
	}
	if strings.Contains(block, "mshome") {
		t.Errorf("block leaked a DNS suffix into the dial host:\n%s", block)
	}
	one := SSHOneLiner("172.28.144.7", `C:\asb\ssh\id_ed25519`)
	if !strings.HasSuffix(one, "agent@172.28.144.7") {
		t.Errorf("one-liner dial host not the verbatim IP: %s", one)
	}
}
