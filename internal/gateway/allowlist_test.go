package gateway

import (
	"strings"
	"testing"
)

// Port grouping: bare=80+443; explicit port (§22). Byte-exact determinism.
func TestRenderAllowlistGroups(t *testing.T) {
	out, err := RenderAllowlist([]string{"api.example.com", "api.example.com:8443"})
	if err != nil {
		t.Fatal(err)
	}
	// default group first with ports 80 443; then p8443
	if !strings.Contains(out, "acl allowlist_ports port 80 443") {
		t.Errorf("default ports line missing:\n%s", out)
	}
	if !strings.Contains(out, "acl allowlist_p8443_ports port 8443") {
		t.Errorf("port group missing:\n%s", out)
	}
	if strings.Index(out, "port 80 443") > strings.Index(out, "port 8443") {
		t.Errorf("default group must render first:\n%s", out)
	}
	if !strings.Contains(out, "http_access deny all") {
		t.Errorf("trailing deny missing")
	}
}

func TestRenderAllowlistDeterministic(t *testing.T) {
	in := []string{"z.example.com", "a.example.com:8443", "*.wild.com", "b.example.com"}
	o1, _ := RenderAllowlist(in)
	o2, _ := RenderAllowlist([]string{"b.example.com", "*.wild.com", "a.example.com:8443", "z.example.com"})
	if o1 != o2 {
		t.Error("same input set must render byte-identical output")
	}
}

// Wildcard + its apex exact listed together: Squid dstdomain ".d.com" matches
// the apex ITSELF + subdomains, and listing both anywhere in the config is a
// FATAL ("'X' is a subdomain of 'Y'" — global domain tree, even across
// different ACL names). The apex exact must be DROPPED (wildcard covers it)
// and the apex exclusion suppressed (apex stays allowed).
func TestRenderAllowlistApexExactDropped(t *testing.T) {
	out, err := RenderAllowlist([]string{"*.digicert.com", "digicert.com", "example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "acl allowlist dstdomain .digicert.com\n") ||
		!strings.Contains(out, "acl allowlist dstdomain example.com\n") {
		t.Errorf("wildcard+plain exact ACL wrong:\n%s", out)
	}
	if strings.Contains(out, " digicert.com") && !strings.Contains(out, "digicert.com\"") {
		// the only digicert token allowed is .digicert.com on the wildcard line
		for _, line := range strings.Split(out, "\n") {
			if strings.Contains(line, "digicert.com") && !strings.Contains(line, ".digicert.com") {
				t.Errorf("apex exact survived:\n%s\nin:\n%s", line, out)
			}
		}
	}
	if strings.Contains(out, "wildcard_apex_excluded dstdomain digicert.com") {
		t.Errorf("apex exclusion must be suppressed when apex listed:\n%s", out)
	}
}

func TestRenderAllowlistWildcardApex(t *testing.T) {
	// wildcard alone → apex exclusion emitted
	out, err := RenderAllowlist([]string{"*.wild.com"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "acl wildcard_apex_excluded dstdomain wild.com") {
		t.Errorf("apex exclusion missing:\n%s", out)
	}
	if !strings.Contains(out, "http_access deny wildcard_apex_excluded allowlist_ports") {
		t.Errorf("apex deny rule missing:\n%s", out)
	}
	// apex listed exactly → SUPPRESSED
	out, err = RenderAllowlist([]string{"*.wild.com", "wild.com"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "wildcard_apex_excluded dstdomain") {
		t.Errorf("apex exclusion must be suppressed when apex listed:\n%s", out)
	}
}

func TestRenderAllowlistDedup(t *testing.T) {
	// wildcard-vs-wildcard: *.a.b.com dominated by *.b.com
	out, err := RenderAllowlist([]string{"*.a.b.com", "*.b.com"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, ".a.b.com") {
		t.Errorf("dominated wildcard must be deduped:\n%s", out)
	}
	// wildcard-vs-exact: exact covered by wildcard
	out, err = RenderAllowlist([]string{"*.b.com", "x.b.com"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "dstdomain x.b.com") {
		t.Errorf("covered exact must be deduped:\n%s", out)
	}
	// in-group duplicates
	out, err = RenderAllowlist([]string{"dup.com", "dup.com"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(out, "dup.com") > 1 {
		t.Errorf("in-group dup not collapsed:\n%s", out)
	}
}

func TestRenderAllowlistEmptyGroupDeclared(t *testing.T) {
	// entries that produce no wildcard hosts still declare the ACL (empty)
	out, err := RenderAllowlist([]string{"only.exact.com:8443"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "acl allowlist_p8443 dstdomain \n") {
		t.Errorf("empty-group declaration missing:\n%s", out)
	}
}

func TestRenderAllowlistUnquotedDstdomain(t *testing.T) {
	out, err := RenderAllowlist([]string{"api.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, `"`) {
		t.Errorf("dstdomain args must be UNQUOTED (quoted tokens silently deny):\n%s", out)
	}
	if !strings.Contains(out, "acl allowlist dstdomain api.example.com") {
		t.Errorf("host missing:\n%s", out)
	}
}

func TestRenderAllowlistRejectsBadEntries(t *testing.T) {
	for _, bad := range []string{"https://x.com", "*", "a*c.com", "x.com:0"} {
		if _, err := RenderAllowlist([]string{"ok.com", bad}); err == nil {
			t.Errorf("entry %q must be rejected loudly", bad)
		}
	}
}

func TestRenderAllowlistSquidShape(t *testing.T) {
	// *.host → ".host" (leading dot = subdomains only, apex excluded)
	out, err := RenderAllowlist([]string{"*.host.com"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, ".host.com") {
		t.Errorf("wildcard → .host rewrite missing:\n%s", out)
	}
}
