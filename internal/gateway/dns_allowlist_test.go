package gateway

import (
	"strings"
	"testing"
)

// TestRenderDNSAllowlistShape pins the default-deny dnsmasq render (§gateway
// DNS gate): catch-all NXDOMAIN first, per-domain forwards, no bare server=,
// log-queries on.
func TestRenderDNSAllowlistShape(t *testing.T) {
	out, err := RenderDNSAllowlist([]string{"api.example.com", "github.com", "*.wild.com", "sub.wild.com", "api.example.com:8443"})
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if !strings.Contains(out, "address=/#/\n") {
		t.Errorf("missing address=/#/ catch-all (default-deny):\n%s", out)
	}
	if !strings.Contains(out, "log-queries\n") {
		t.Errorf("missing log-queries (tunnel-attempt detection):\n%s", out)
	}
	if !strings.Contains(out, "server=/.wild.com/1.1.1.1\n") {
		t.Errorf("wildcard should render as /.wild.com/ (apex-inclusive):\n%s", out)
	}
	if !strings.Contains(out, "server=/github.com/1.1.1.1\n") {
		t.Errorf("exact render missing:\n%s", out)
	}
	// sub.wild.com covered by the wildcard → dropped; 8443 port collapses to host
	if strings.Contains(out, "server=/sub.wild.com/") {
		t.Errorf("exact covered by wildcard must be dropped:\n%s", out)
	}
	if strings.Count(out, "server=/api.example.com/") != len(DNSUpstreams) {
		t.Errorf("port-scoped 8443 entry should collapse to its host (one line per upstream):\n%s", out)
	}
	// NO bare server= (an unconditional upstream would re-open the channel)
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "server=/") {
			continue
		}
		if strings.HasPrefix(line, "server=") {
			t.Errorf("bare server= line found (re-opens the channel): %q", line)
		}
	}
	// upstreams present
	if !strings.Contains(out, "8.8.8.8") {
		t.Errorf("second upstream missing:\n%s", out)
	}
}

// TestRenderDNSAllowlistHostServicesExcluded: the internal host-services name
// is /etc/hosts-served — it must never be forwarded upstream.
func TestRenderDNSAllowlistHostServicesExcluded(t *testing.T) {
	out, err := RenderDNSAllowlist([]string{HostServicesHostname, "host.agent-sbx.internal:4000", "github.com"})
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "server=") && strings.Contains(line, "agent-sbx.internal") {
			t.Errorf("host-services name leaked into a server= line: %q", line)
		}
	}
	if !strings.Contains(out, "server=/github.com/") {
		t.Errorf("legit entry lost:\n%s", out)
	}
}

// TestRenderDNSAllowlistEmpty: empty allowlist = catch-all only (fail-closed;
// matches the baked placeholder shape).
func TestRenderDNSAllowlistEmpty(t *testing.T) {
	out, err := RenderDNSAllowlist(nil)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if !strings.Contains(out, "address=/#/\n") {
		t.Errorf("catch-all missing:\n%s", out)
	}
	if strings.Contains(out, "server=/") {
		t.Errorf("empty allowlist must render no forwards:\n%s", out)
	}
}

// TestRenderDNSAllowlistDeterministic: byte-identical for equal input sets.
func TestRenderDNSAllowlistDeterministic(t *testing.T) {
	a, _ := RenderDNSAllowlist([]string{"b.com", "a.com", "*.w.com"})
	b, _ := RenderDNSAllowlist([]string{"a.com", "b.com", "*.w.com"})
	if a != b {
		t.Errorf("render not deterministic:\n--- A\n%s\n--- B\n%s", a, b)
	}
}

// TestRenderDNSAllowlistBadEntry: parse errors surface loudly naming the entry.
func TestRenderDNSAllowlistBadEntry(t *testing.T) {
	if _, err := RenderDNSAllowlist([]string{"ok.com", "https://bad.com"}); err == nil {
		t.Fatal("URL-shaped entry must be rejected")
	}
}

// TestDohDotGuard: DoH/DoT providers are rejected in BOTH renders (HTTP and
// DNS) — wildcard forms too (the re-opened channel rides TLS either way).
func TestDohDotGuard(t *testing.T) {
	for _, entry := range []string{"dns.google", "cloudflare-dns.com", "*.cloudflare-dns.com", "one.one.one.one"} {
		if _, err := RenderAllowlist([]string{"github.com", entry}); err == nil {
			t.Errorf("HTTP allowlist accepted DoH entry %q", entry)
		}
		if _, err := RenderDNSAllowlist([]string{"github.com", entry}); err == nil {
			t.Errorf("DNS allowlist accepted DoH entry %q", entry)
		}
	}
	// benign wildcard not hitting the guard
	if _, err := RenderAllowlist([]string{"*.data.mcr.microsoft.com"}); err != nil {
		t.Errorf("benign wildcard rejected: %v", err)
	}
}
