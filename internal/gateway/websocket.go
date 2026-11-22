package gateway

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"asb/internal/config"
)

// RenderAllowlistWithWebSocket renders the allowlist include plus the opt-in
// WebSocket grant section. With no grants the output is byte-identical to
// RenderAllowlist — the warm-run hash input for every existing sandbox.
//
// The grant section is deliberately strict at the handshake: exact host
// (dstdom_regex, outside Squid's global dstdomain tree), exact port, anchored
// path prefix (urlpath_regex), optional subprotocols (req_header), GET only,
// dot-segment variants denied, OTHER upgrades denied, and a 101 reply gate for
// non-WS hosts. It does NOT make the
// post-101 tunnel inspectable: after 101 Squid is an opaque byte pipe to the
// named host:port. Frame limits and per-host caps need a WebSocket-aware proxy.
func RenderAllowlistWithWebSocket(entries []string, grants []config.WebSocketGrant) (string, error) {
	body, err := RenderAllowlist(entries)
	if err != nil {
		return "", err
	}
	if len(grants) == 0 {
		return body, nil
	}
	ws, err := renderWebSocketGrants(grants)
	if err != nil {
		return "", err
	}
	return body + ws, nil
}

// renderWebSocketGrants renders the WebSocket policy block. The renderer
// re-validates each grant's SHAPE (the profile loader also checks coverage):
// a caller that bypasses the loader still cannot inject a Squid config line
// through a host, path, or subprotocol token.
func renderWebSocketGrants(grants []config.WebSocketGrant) (string, error) {
	normalized := make([]config.WebSocketGrant, 0, len(grants))
	seen := map[string]bool{}
	for _, g := range grants {
		n, err := config.ValidateWebSocketGrantShape(g)
		if err != nil {
			return "", err
		}
		key := webSocketRenderKey(n)
		if seen[key] {
			continue
		}
		seen[key] = true
		normalized = append(normalized, n)
	}
	sort.Slice(normalized, func(i, j int) bool {
		if normalized[i].Host != normalized[j].Host {
			return normalized[i].Host < normalized[j].Host
		}
		if normalized[i].Port != normalized[j].Port {
			return normalized[i].Port < normalized[j].Port
		}
		if normalized[i].PathPrefix != normalized[j].PathPrefix {
			return normalized[i].PathPrefix < normalized[j].PathPrefix
		}
		return strings.Join(normalized[i].Subprotocols, ",") < strings.Join(normalized[j].Subprotocols, ",")
	})

	var sb strings.Builder
	sb.WriteString("\n# --- WebSocket grants (opt-in wss; handshake-scoped) ---\n")
	sb.WriteString("# Each grant enables the HTTP Upgrade for ONE exact host:port/path.\n")
	sb.WriteString("# After 101 Squid is an opaque byte tunnel: frames are not inspected.\n")
	// Dot-segment variants are refused before any allow rule can match. The
	// path-prefix ACL is anchored on the raw path; without this guard a
	// request like /v1/stream/../admin could match the prefix and be
	// normalised by the origin to a different endpoint.
	sb.WriteString("acl ws_bad_path urlpath_regex -i /(\\.\\.|%2e%2e|\\.%2e|%2e\\.)(/|%2f|$)\n")
	// RFC 6455 clients offer the lowercase token "websocket"; Squid compares
	// protocol names case-sensitively (SBuf equality), so this token is fixed.
	sb.WriteString("http_upgrade_request_protocols websocket deny ws_bad_path\n")

	hosts := make([]string, 0, len(normalized))
	seenHost := map[string]bool{}
	for i, g := range normalized {
		n := i + 1
		if !seenHost[g.Host] {
			seenHost[g.Host] = true
			hosts = append(hosts, g.Host)
		}
		// dstdom_regex, NOT dstdomain: the grant host is often a subdomain
		// of an allowlisted wildcard, and Squid's dstdomain tree is global
		// across ACLs (listing .example.com and sub.example.com anywhere is
		// the "'X' is a subdomain of 'Y'" FATAL). The regex ACL is fast and
		// lives outside that tree.
		fmt.Fprintf(&sb, "acl ws%d_host dstdom_regex -i ^%s$\n", n, regexp.QuoteMeta(g.Host))
		// proto https is the TLS guard: a cleartext ws:// request to the same
		// non-443 port has an http:// URL scheme and must not Upgrade.
		fmt.Fprintf(&sb, "acl ws%d_proto proto https\n", n)
		fmt.Fprintf(&sb, "acl ws%d_port port %d\n", n, g.Port)
		fmt.Fprintf(&sb, "acl ws%d_path urlpath_regex %s\n", n, wsPathRegex(g.PathPrefix))
		for _, sub := range g.Subprotocols {
			fmt.Fprintf(&sb, "acl ws%d_sub req_header Sec-WebSocket-Protocol %s\n", n, wsSubprotocolRegex(sub))
		}
		fmt.Fprintf(&sb, "acl ws%d_method method GET\n", n)
		allow := fmt.Sprintf("http_upgrade_request_protocols websocket allow ws%d_host ws%d_proto ws%d_port ws%d_path", n, n, n, n)
		if len(g.Subprotocols) > 0 {
			allow += fmt.Sprintf(" ws%d_sub", n)
		}
		allow += fmt.Sprintf(" ws%d_method\n", n)
		sb.WriteString(allow)
	}
	sb.WriteString("http_upgrade_request_protocols websocket deny all\n")
	sb.WriteString("http_upgrade_request_protocols OTHER deny all\n")
	sort.Strings(hosts)
	for _, h := range hosts {
		// One dstdom_regex line per host (Squid ORs same-name ACL values);
		// same reason as wsN_host: stay out of the global dstdomain tree.
		fmt.Fprintf(&sb, "acl ws_all_hosts dstdom_regex -i ^%s$\n", regexp.QuoteMeta(h))
	}
	sb.WriteString("acl ws_101 http_status 101\n")
	sb.WriteString("http_reply_access deny ws_101 !ws_all_hosts\n")
	// A reply_access rule flips the default for ALL replies; the trailing
	// allow is load-bearing, not cosmetic.
	sb.WriteString("http_reply_access allow all\n")
	return sb.String(), nil
}

// wsPathRegex renders an anchored literal path prefix. A root grant matches
// every absolute path; every other prefix matches itself plus a path or query
// suffix, so /v1/stream does not accidentally admit /v1/streamX.
func wsPathRegex(prefix string) string {
	if prefix == "/" {
		return "^/"
	}
	return "^" + regexp.QuoteMeta(prefix) + "([/?].*)?$"
}

// wsSubprotocolRegex renders the Sec-WebSocket-Protocol match for one token.
// The two alternatives cover the first and later comma-separated offers; the
// whitespace class keeps "json, protobuf" and "protobuf, json" both matched.
// Subprotocol names are case-sensitive tokens, so no -i.
func wsSubprotocolRegex(sub string) string {
	q := regexp.QuoteMeta(sub)
	return "^[[:space:]]*" + q + "[[:space:]]*(,|$)|,[[:space:]]*" + q + "[[:space:]]*(,|$)"
}

// webSocketRenderKey is the renderer's dedup identity (the profile loader
// already dedups; this keeps direct renderer callers deterministic).
func webSocketRenderKey(g config.WebSocketGrant) string {
	return g.Host + "\x00" + fmt.Sprintf("%d", g.Port) + "\x00" + g.PathPrefix + "\x00" + strings.Join(g.Subprotocols, ",")
}
