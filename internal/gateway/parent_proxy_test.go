package gateway

import (
	"strings"
	"testing"
)

// TestParentIncludeEmptyIsInert pins the default path: a non-nested sandbox
// renders a comments-only include, so squid.conf's unconditional `include`
// always parses and nothing chains.
func TestParentIncludeEmptyIsInert(t *testing.T) {
	body := RenderParentInclude(ParentProxy{})
	if strings.Contains(body, "cache_peer") || strings.Contains(body, "never_direct") {
		t.Errorf("empty parent include must carry no directives, got:\n%s", body)
	}
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "#") {
			t.Errorf("non-comment line in empty include: %q", line)
		}
	}
}

// TestParentIncludeChains pins the nested shape. Both directives are
// load-bearing: cache_peer names the upstream, and never_direct is what makes
// chaining mandatory (without it squid silently falls back to a direct dial,
// which on a proxy-only host is a blackhole that looks like an allowlist
// denial).
func TestParentIncludeChains(t *testing.T) {
	body := RenderParentInclude(ParentProxy{Host: "10.42.2.2", Port: 3128})
	if !strings.Contains(body, "cache_peer 10.42.2.2 parent 3128 0 no-query default") {
		t.Errorf("missing cache_peer line:\n%s", body)
	}
	if !strings.Contains(body, "never_direct allow all") {
		t.Errorf("missing never_direct (chaining would not be mandatory):\n%s", body)
	}
}

// TestParentIncludeDefaultPort pins the port default (3128 is the asb proxy
// port; an omitted port must not render "parent 0").
func TestParentIncludeDefaultPort(t *testing.T) {
	body := RenderParentInclude(ParentProxy{Host: "proxy.internal"})
	if !strings.Contains(body, "cache_peer proxy.internal parent 3128 0 no-query default") {
		t.Errorf("default port not applied:\n%s", body)
	}
}

// TestParentIncludeCarriesNoPolicy pins the security invariant: the parent
// include must not add http_access rules. Policy lives in allowlist.conf (which
// ends in deny all); a rule here could widen the reachable set.
func TestParentIncludeCarriesNoPolicy(t *testing.T) {
	body := RenderParentInclude(ParentProxy{Host: "10.42.2.2", Port: 3128})
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "http_access") || strings.HasPrefix(line, "acl ") {
			t.Errorf("parent include must not carry access policy, found: %q", line)
		}
	}
}

// TestDNSAllowlistUpstreamOverride pins the nested DNS path: the public
// resolvers are unreachable from inside a sandbox, so the forwarders must be
// replaceable without touching the policy set.
func TestDNSAllowlistUpstreamOverride(t *testing.T) {
	entries := []string{"github.com", "*.npmjs.org"}
	body, err := RenderDNSAllowlistWithUpstreams(entries, []string{"10.42.2.2"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(body, "1.1.1.1") || strings.Contains(body, "8.8.8.8") {
		t.Errorf("override leaked a public resolver:\n%s", body)
	}
	if !strings.Contains(body, "server=/github.com/10.42.2.2") {
		t.Errorf("exact domain not forwarded to the override upstream:\n%s", body)
	}
	if !strings.Contains(body, "server=/.npmjs.org/10.42.2.2") {
		t.Errorf("wildcard not forwarded to the override upstream:\n%s", body)
	}
	// The policy set must be identical to the default render.
	def, err := RenderDNSAllowlist(entries)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(def, "address=/#/") != strings.Count(body, "address=/#/") {
		t.Error("catch-all changed — the policy must not depend on the upstream set")
	}
}

// TestDNSAllowlistEmptyOverrideFallsBack pins the defensive default: an empty
// override must NOT emit an include with no server= lines (every allowlisted
// name would NXDOMAIN).
func TestDNSAllowlistEmptyOverrideFallsBack(t *testing.T) {
	body, err := RenderDNSAllowlistWithUpstreams([]string{"github.com"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, "server=/github.com/1.1.1.1") {
		t.Errorf("empty override did not fall back to DNSUpstreams:\n%s", body)
	}
}
