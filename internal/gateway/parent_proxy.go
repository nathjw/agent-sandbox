package gateway

import (
	"fmt"
	"strings"
)

// ParentProxy is the upstream proxy a nested sandbox's gateway chains to.
// A hosted sandbox (one whose own host is itself an asb sandbox) has no
// direct route to origins: its only egress is the outer proxy. Chaining is
// the only way an inner sandbox can reach the internet at all.
type ParentProxy struct {
	// Host is the upstream proxy's hostname or IP ("" = no parent).
	Host string
	// Port is the upstream proxy's TCP port (0 = default 3128).
	Port int
}

// Enabled reports whether a parent proxy is configured.
func (p ParentProxy) Enabled() bool { return strings.TrimSpace(p.Host) != "" }

// RenderParentInclude renders /etc/squid/parent.conf.
//
// Squid semantics that matter here:
//   - `cache_peer <host> parent <port> 0 no-query default` names the upstream
//     and marks it the default route. `no-query` disables ICP probing (a
//     parent behind a NAT/proxy chain never answers ICP; probing would add a
//     timeout to every request).
//   - `never_direct allow all` is what makes chaining MANDATORY: without it
//     squid falls back to a direct connection whenever the parent is
//     unreachable — which on a proxy-only host is a silent blackhole that
//     looks like an allowlist denial. Failing loudly (parent errors) is
//     strictly better diagnostics than a mystery 403.
//   - The body is comments-only when no parent is configured, so the
//     unconditional `include` in squid.conf always parses.
//
// This include deliberately carries NO access policy: the per-sandbox
// allowlist include already ends in `http_access deny all`, and squid applies
// http_access before peer selection. Chaining therefore cannot widen what a
// sandbox may reach — it only changes where permitted requests are sent.
func RenderParentInclude(p ParentProxy) string {
	if !p.Enabled() {
		return "# asb parent-proxy include — empty (this sandbox dials origins directly)\n"
	}
	port := p.Port
	if port == 0 {
		port = 3128
	}
	var sb strings.Builder
	sb.WriteString("# asb parent-proxy include (generated; rendered by asb new)\n")
	sb.WriteString("# This gateway chains to the host's upstream proxy: the host itself has no\n")
	sb.WriteString("# direct egress, so inner sandboxes reach origins through it.\n")
	sb.WriteString("# Access policy is unchanged: /etc/squid/allowlist.conf runs first and ends\n")
	sb.WriteString("# in `http_access deny all`, so chaining never widens the reachable set.\n")
	sb.WriteString(fmt.Sprintf("cache_peer %s parent %d 0 no-query default\n", p.Host, port))
	sb.WriteString("never_direct allow all\n")
	return sb.String()
}
