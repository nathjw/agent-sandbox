package gateway

import (
	"fmt"
	"sort"
	"strings"

	"asb/internal/config"
)

// DNSUpstreams are the fixed public resolvers the gateway's dnsmasq forwards
// allowlisted domains to (egress-NAT path; hard-coding is drift-proof —
// the gateway vNIC IP never changes).
var DNSUpstreams = []string{"1.1.1.1", "8.8.8.8"}

// RenderDNSAllowlistWithUpstreams renders the DNS gate against an explicit
// upstream set. A nested sandbox's gateway cannot reach the public resolvers
// directly (its own egress is the outer proxy/NAT), so the caller passes the
// resolvers that host actually provides — typically the outer gateway's
// resolver. "" entries are dropped; an empty result falls back to
// DNSUpstreams so a misconfiguration degrades to the documented default
// rather than emitting a dnsmasq include with no server= lines (which would
// NXDOMAIN every allowlisted name).
func RenderDNSAllowlistWithUpstreams(entries []string, upstreams []string) (string, error) {
	ups := make([]string, 0, len(upstreams))
	for _, u := range upstreams {
		u = strings.TrimSpace(u)
		if u != "" {
			ups = append(ups, u)
		}
	}
	if len(ups) == 0 {
		ups = DNSUpstreams
	}
	return renderDNSAllowlist(entries, ups)
}

// RenderDNSAllowlist renders the deterministic dnsmasq include (the DNS
// gate): the sandbox resolver (gateway dnsmasq :53) must NOT forward
// arbitrary names upstream — an unfiltered recursive-resolution channel
// bypasses the HTTP allowlist entirely (DNS-tunnel exfil: base32 labels of
// <name>.attacker-ns). The rendered config:
//
//   - `address=/#/` catch-all: everything NOT matched below is NXDOMAIN
//     immediately (fail fast + distinguishable — the health hook and any
//     tunnel-attempt detection key on NXDOMAIN bursts, never timeouts);
//   - `server=/dom/<upstream>` lines forward ONLY allowlisted domains
//     upstream — the SAME merged entry set as the HTTP allowlist (one
//     policy source, two enforcement points). dnsmasq picks the
//     most-specific match, so the domain-scoped servers beat the catch-all;
//   - `log-queries`: every query + verdict lands in the journal (bounded by
//     the baked 200M journald cap) — a tunnel attempt shows up as a burst of
//     NXDOMAIN'd high-entropy subdomains, which is the detection signal;
//   - the host-services name resolves from /etc/hosts (dnsmasq hosts-serving
//     precedes forwarding) and is deliberately EXCLUDED from the render
//     (internal names are never forwarded upstream).
//
// Byte-identical output for identical input = a deterministic push body.
//
// Protocol coverage: dnsmasq applies this config to UDP AND TCP/53 alike.
// The sandbox NIC ACL only permits UDP/53 to the gateway, so TCP DNS from
// the sandbox is dropped upstream of dnsmasq entirely (truncated responses
// that would need TCP fail — accepted: allowlisted A/AAAA answers fit UDP).
//
// Shape notes (dnsmasq(8)):
//   - `server=/dom/…` matches complete labels: /dom/ matches dom AND
//     sub.dom (/.dom/ is equivalent). HTTP wildcard entries (*.h.com, which
//     in Squid shape .h.com matches apex+subs) map to /.h.com/; HTTP exact
//     h.com maps to /h.com/. Resolution breadth ⊇ HTTP breadth is SAFE:
//     HTTP remains the enforcement point for connections; DNS only closes
//     the resolve-arbitrary-names channel.
//   - An exact dominated by a wildcard (apex or subdomain) is dropped,
//     mirroring the Squid render's dedup.
//   - One line per (domain, upstream) — unambiguous config-file form.
//   - DoH/DoT provider domains are REJECTED at render (see
//     validateNoDohDoT): allowing them here or in the HTTP allowlist would
//     hand the arbitrary-resolution channel back over HTTPS.
func RenderDNSAllowlist(entries []string) (string, error) {
	return renderDNSAllowlist(entries, DNSUpstreams)
}

// renderDNSAllowlist is the shared body: the upstream set is the only
// difference between the default and the explicit-upstreams entry points.
func renderDNSAllowlist(entries []string, upstreams []string) (string, error) {
	if err := validateNoDohDoT(entries); err != nil {
		return "", err
	}
	// merge: trim → distinct (ordinal) → sort (ordinal) — same as Squid render
	trimmed := make([]string, 0, len(entries))
	seen := map[string]bool{}
	for _, e := range entries {
		e = strings.TrimSpace(e)
		if e == "" || seen[e] {
			continue
		}
		seen[e] = true
		trimmed = append(trimmed, e)
	}
	sort.Strings(trimmed)

	// parse (loud errors name the entry) and collect DOMAINS not port groups:
	// DNS is port-agnostic — a host reachable on :8443 needs its name
	// resolvable to be reachable at all, so port-scoped HTTP entries collapse
	// to their bare host.
	wilds, exacts := map[string]bool{}, map[string]bool{}
	for _, e := range trimmed {
		a, err := config.ParseAllowEntry(e)
		if err != nil {
			return "", err
		}
		if a.Host == HostServicesHostname {
			continue // /etc/hosts-served; never forwarded upstream
		}
		d := strings.ToLower(a.Host)
		if a.Wild {
			wilds[d] = true
		} else {
			exacts[d] = true
		}
	}

	// drop exacts covered by a wildcard (apex or subdomain)
	keptExact := []string{}
	for d := range exacts {
		covered := false
		for w := range wilds {
			if strings.HasSuffix("."+d, "."+w) {
				covered = true
				break
			}
		}
		if !covered {
			keptExact = append(keptExact, d)
		}
	}
	keptWild := make([]string, 0, len(wilds))
	for w := range wilds {
		keptWild = append(keptWild, w)
	}
	sort.Strings(keptWild)
	sort.Strings(keptExact)

	var sb strings.Builder
	sb.WriteString("# asb DNS allowlist (generated; rendered + pushed by asb new/run)\n")
	sb.WriteString("# Default-deny DNS gate: the sandbox resolver may\n")
	sb.WriteString("# forward ONLY the domains below — the SAME merged entry set that renders\n")
	sb.WriteString("# /etc/squid/allowlist.conf, so HTTP and DNS policy cannot drift apart.\n")
	sb.WriteString("# Everything else hits the address=/#/ catch-all: NXDOMAIN, fast.\n")
	sb.WriteString("# (Recursive resolution of arbitrary names was the allowlist-bypass\n")
	sb.WriteString("# exfil channel this include closes.)\n")
	sb.WriteString(fmt.Sprintf("# rendered domains: %d wildcard + %d exact (wildcards apex-inclusive; port-scoped HTTP entries collapse to their host; host.agent-sbx.internal is /etc/hosts-served and excluded)\n",
		len(keptWild), len(keptExact)))
	sb.WriteString("# diff audit: compare against /etc/squid/allowlist.conf (same source set).\n")
	sb.WriteString("# DoH/DoT providers are rejected at render — allowing them (here OR in the\n")
	sb.WriteString("# HTTP allowlist) would hand the arbitrary-resolution channel back over TLS.\n")
	sb.WriteString("address=/#/\n")
	sb.WriteString("log-queries\n")
	for _, w := range keptWild {
		for _, u := range upstreams {
			sb.WriteString(fmt.Sprintf("server=/.%s/%s\n", w, u))
		}
	}
	for _, d := range keptExact {
		for _, u := range upstreams {
			sb.WriteString(fmt.Sprintf("server=/%s/%s\n", d, u))
		}
	}
	return sb.String(), nil
}
