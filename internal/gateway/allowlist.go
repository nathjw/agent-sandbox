// Package gateway: Squid allowlist render, secret include render, per-sandbox
// CA, readiness checks, disk health (ASB-SPEC §gateway).
package gateway

import (
	"fmt"
	"sort"
	"strings"

	"asb/internal/config"
)

// HostServicesHostname is the constant host-services name (§constants).
const HostServicesHostname = "host.agent-sbx.internal"

// RenderAllowlist renders the deterministic allowlist include (§gateway).
// Byte-identical output for identical input = the warm-run hash input.
//
// Merged entries → trim → distinct (ordinal) → sort (ordinal). Bare entry →
// ports 80+443; host:port → that port only. Per port group (default group
// first, then explicit ports ascending): wildcard-vs-wildcard then
// wildcard-vs-exact dedup (Squid FATALs on redundant dstdomain in ONE ACL);
// apex-exclusion suppressed when the apex is listed exactly; UNQUOTED
// dstdomain args (quoted tokens match literally — silently deny everything).
func RenderAllowlist(entries []string) (string, error) {
	// DoH/DoT guard (§gateway DNS gate): a DoH provider on the HTTP allowlist
	// would hand the arbitrary-resolution channel back over TLS. Checked here
	// AND in RenderDNSAllowlist (both consume the same merged set; the guard
	// is cheap and failing loudly at render beats a silent policy hole).
	if err := validateNoDohDoT(entries); err != nil {
		return "", err
	}
	// parse all (loud errors name the entry)
	parsed := make([]config.AllowEntry, 0, len(entries))
	seen := map[string]bool{}
	trimmed := make([]string, 0, len(entries))
	for _, e := range entries {
		e = strings.TrimSpace(e)
		if e == "" || seen[e] {
			continue
		}
		seen[e] = true
		trimmed = append(trimmed, e)
	}
	sort.Strings(trimmed)
	for _, e := range trimmed {
		a, err := config.ParseAllowEntry(e)
		if err != nil {
			return "", err
		}
		parsed = append(parsed, a)
	}

	// port-group: 0 = default group (bare entries); others explicit
	groups := map[int][]config.AllowEntry{}
	for _, a := range parsed {
		groups[a.Port] = append(groups[a.Port], a)
	}
	ports := make([]int, 0, len(groups))
	for p := range groups {
		ports = append(ports, p)
	}
	sort.Ints(ports) // default group (0) first, then ascending

	var sb strings.Builder
	sb.WriteString("# asb allowlist include (generated; rendered by asb run/new)\n")
	sb.WriteString("# The pushed include OWNS the entire access policy; trailing deny all closes it.\n")
	sb.WriteString("# dstdomain args are UNQUOTED (quoted tokens match literally incl. quote chars).\n")
	for _, port := range ports {
		entriesInGroup := groups[port]
		name := "allowlist"
		portsName := "allowlist_ports"
		wildExcl := "wildcard_apex_excluded"
		if port != 0 {
			name = fmt.Sprintf("allowlist_p%d", port)
			portsName = fmt.Sprintf("allowlist_p%d_ports", port)
			wildExcl = fmt.Sprintf("wildcard_apex_excluded_p%d", port)
		}
		body := renderGroup(name, portsName, wildExcl, entriesInGroup, port)
		sb.WriteString(body)
	}
	sb.WriteString("# enforce at BOTH stages: CONNECT (SNI) and the decrypted inner request\n")
	sb.WriteString("http_access deny all\n")
	return sb.String(), nil
}

// wildcardApex returns the apex host for a wildcard entry (".h.com" shape).
func squidDomain(host string, wild bool) string {
	if wild {
		return "." + host
	}
	return host
}

func renderGroup(name, portsName, wildExclName string, entries []config.AllowEntry, port int) string {
	var sb strings.Builder
	portList := "80 443"
	if port != 0 {
		portList = fmt.Sprintf("%d", port)
	}

	// dedup within the group, wildcard-vs-wildcard first, then wildcard-vs-exact.
	// Overlap test on Squid shape (".host.com") suffix, case-insensitive.
	type dom struct {
		squid string // ".h.com" or "h.com"
		orig  config.AllowEntry
	}
	wildcards, exacts := []dom{}, []dom{}
	for _, e := range entries {
		d := dom{squid: strings.ToLower(squidDomain(e.Host, e.Wild)), orig: e}
		if e.Wild {
			wildcards = append(wildcards, d)
		} else {
			exacts = append(exacts, d)
		}
	}
	// wildcard-vs-wildcard: drop wc dominated by another wc
	keptW := []dom{}
	for i, w := range wildcards {
		dominated := false
		for j, o := range wildcards {
			if i == j || o.squid == w.squid {
				continue
			}
			if strings.HasSuffix(w.squid, o.squid) {
				dominated = true // ".a.b.com" under ".b.com"
				break
			}
		}
		if !dominated {
			keptW = append(keptW, w)
		}
	}
	// exact-vs-everything: drop exacts covered by a wildcard, and dups.
	// Squid dstdomain semantics: ".d.com" matches d.com ITSELF + all
	// subdomains (wiki/definitive guide). So an exact that IS a listed
	// wildcard's apex is fully covered — and listing both anywhere in the
	// config is a FATAL ("'X' is a subdomain of 'Y'", global domain tree,
	// even across different ACL names). Drop the apex exact; the wildcard
	// keeps apex coverage, and apex exclusion below is suppressed for it.
	keptE := []dom{}
	seenExact := map[string]bool{}
	apexDropped := map[string]bool{} // apex exacts dropped in favor of a wildcard
	for _, e := range exacts {
		if seenExact[e.squid] {
			continue
		}
		covered := false
		for _, w := range keptW {
			if strings.HasSuffix("."+e.squid, w.squid) {
				covered = true
				if strings.TrimPrefix(w.squid, ".") == e.squid {
					apexDropped[e.squid] = true
				}
				break
			}
		}
		if !covered {
			seenExact[e.squid] = true
			keptE = append(keptE, e)
		}
	}

	// apex-exclusion: for each wildcard whose apex is NOT listed exactly,
	// emit the apex into the exclusion ACL; suppressed otherwise.
	excl := []string{}
	wildHosts := []string{}
	exactHosts := []string{}
	exactSet := map[string]bool{}
	for _, e := range keptE {
		exactSet[e.squid] = true
	}
	for _, w := range keptW {
		wildHosts = append(wildHosts, w.squid)
		apex := strings.TrimPrefix(w.squid, ".")
		if !exactSet[apex] && !apexDropped[apex] {
			excl = append(excl, apex)
		}
	}
	for _, e := range keptE {
		exactHosts = append(exactHosts, e.squid)
	}

	// declare ACLs even when empty (§gateway)
	sb.WriteString(fmt.Sprintf("# port group %s\n", portList))
	sb.WriteString(fmt.Sprintf("acl %s dstdomain %s\n", name, strings.Join(wildHosts, " ")))
	if len(excl) > 0 {
		sb.WriteString(fmt.Sprintf("acl %s dstdomain %s\n", wildExclName, strings.Join(excl, " ")))
	}
	if len(exactHosts) > 0 {
		sb.WriteString(fmt.Sprintf("acl %s dstdomain %s\n", name, strings.Join(exactHosts, " ")))
	}
	sb.WriteString(fmt.Sprintf("acl %s port %s\n", portsName, portList))

	if len(excl) > 0 {
		sb.WriteString(fmt.Sprintf("http_access deny %s %s\n", wildExclName, portsName))
	}
	if len(wildHosts) > 0 {
		sb.WriteString(fmt.Sprintf("http_access allow %s %s\n", name, portsName))
	}
	if len(exactHosts) > 0 {
		sb.WriteString(fmt.Sprintf("http_access allow %s %s\n", name, portsName))
	}
	return sb.String()
}
