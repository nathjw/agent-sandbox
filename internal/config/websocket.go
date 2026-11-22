package config

import (
	"fmt"
	"net"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// WebSocketGrant is one opt-in wss grant: an exact host/port/path the sandbox
// may upgrade to WebSocket. A grant NEVER widens the HTTP or DNS allowlist —
// it must be covered by a networkAllow entry — and it is rendered into the
// hot-pushed Squid allowlist include as http_upgrade_request_protocols rules.
//
// The grant controls the HTTP Upgrade handshake only. After 101 the gateway is
// an opaque byte tunnel to the named host:port: frames are not inspected, so
// every grant is a reviewed exception, not a general capability.
type WebSocketGrant struct {
	Host         string   `json:"host"`
	Port         int      `json:"port,omitempty"`
	PathPrefix   string   `json:"pathPrefix"`
	Subprotocols []string `json:"subprotocols,omitempty"`
}

// DefaultWebSocketPort is the wss default. Cleartext ws (80) is rejected:
// a grant is a wss-only capability.
const DefaultWebSocketPort = 443

// webSocketSubprotocolRE is the subprotocol token subset: letters, digits,
// dot, hyphen, underscore, plus. The full RFC 7230 token set also admits
// config-hostile characters (#, ;, quotes, backslash) in an UNQUOTED Squid
// req_header token; the practical WebSocket subprotocol names (graphql-ws,
// json, protobuf, mqtt, ...) all fit this subset.
var webSocketSubprotocolRE = regexp.MustCompile("^[A-Za-z0-9._+-]+$")

// ValidateWebSocketGrantShape normalises one grant's shape (host, port, path,
// subprotocols). It does not check networkAllow coverage; that is
// ValidateWebSocketGrants' job. The renderer calls this too, so a caller that
// bypasses the profile loader still cannot emit a config-injection token.
func ValidateWebSocketGrantShape(g WebSocketGrant) (WebSocketGrant, error) {
	host, err := normalizeWebSocketHost(g.Host)
	if err != nil {
		return WebSocketGrant{}, fmt.Errorf("webSocketAllow: %w", err)
	}
	port, err := normalizeWebSocketPort(g.Port)
	if err != nil {
		return WebSocketGrant{}, fmt.Errorf("webSocketAllow %s: %w", host, err)
	}
	path, err := normalizeWebSocketPath(g.PathPrefix)
	if err != nil {
		return WebSocketGrant{}, fmt.Errorf("webSocketAllow %s:%d: %w", host, port, err)
	}
	subs, err := normalizeWebSocketSubprotocols(g.Subprotocols)
	if err != nil {
		return WebSocketGrant{}, fmt.Errorf("webSocketAllow %s:%d: %w", host, port, err)
	}
	return WebSocketGrant{Host: host, Port: port, PathPrefix: path, Subprotocols: subs}, nil
}

// ValidateWebSocketGrants normalises and validates the profile's opt-in wss
// grants against its networkAllow entries. Every grant must be COVERED by an
// allowlist entry (host + port), so a grant can never widen the HTTP or DNS
// policy; it only permits the Upgrade on an endpoint that is already
// reachable. Duplicates are collapsed and the result is sorted
// deterministically (the warm-run hash input).
func ValidateWebSocketGrants(grants []WebSocketGrant, networkAllow map[string][]string) ([]WebSocketGrant, error) {
	if len(grants) == 0 {
		return []WebSocketGrant{}, nil
	}
	entries := make([]AllowEntry, 0)
	for _, group := range networkAllow {
		for _, raw := range group {
			a, err := ParseAllowEntry(raw)
			if err != nil {
				return nil, fmt.Errorf("networkAllow entry %q: %w", raw, err)
			}
			entries = append(entries, a)
		}
	}
	out := make([]WebSocketGrant, 0, len(grants))
	seen := map[string]bool{}
	for _, g := range grants {
		n, err := ValidateWebSocketGrantShape(g)
		if err != nil {
			return nil, err
		}
		if !webSocketGrantCovered(entries, n.Host, n.Port) {
			return nil, webSocketCoverageError(entries, n)
		}
		key := webSocketGrantKey(n)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, n)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Host != out[j].Host {
			return out[i].Host < out[j].Host
		}
		if out[i].Port != out[j].Port {
			return out[i].Port < out[j].Port
		}
		if out[i].PathPrefix != out[j].PathPrefix {
			return out[i].PathPrefix < out[j].PathPrefix
		}
		return strings.Join(out[i].Subprotocols, ",") < strings.Join(out[j].Subprotocols, ",")
	})
	return out, nil
}

// normalizeWebSocketHost enforces an exact, bare hostname. Wildcards, IP
// literals, URL-shaped values, ports in the host, and loopback names are
// rejected: a grant is a single reviewed endpoint, not a pattern.
func normalizeWebSocketHost(raw string) (string, error) {
	h := strings.TrimSpace(raw)
	if h == "" {
		return "", fmt.Errorf("host is required")
	}
	if h != raw {
		return "", fmt.Errorf("host %q must not have leading/trailing whitespace", raw)
	}
	if strings.Contains(h, "*") {
		return "", fmt.Errorf("host %q: exact hostname required (wildcards are not allowed for WebSocket grants)", raw)
	}
	if strings.Contains(h, ":") {
		return "", fmt.Errorf("host %q: put the port in the \"port\" field, not in the host", raw)
	}
	if strings.ContainsAny(h, "/?#") {
		return "", fmt.Errorf("host %q: bare hostname only (no URL or path)", raw)
	}
	if net.ParseIP(h) != nil {
		return "", fmt.Errorf("host %q: IP literals are not allowed (WebSocket grants need Host/SNI policy); use a hostname", raw)
	}
	if strings.HasSuffix(h, ".") {
		return "", fmt.Errorf("host %q: trailing dot is not allowed", raw)
	}
	if !ValidHostname(h) {
		return "", fmt.Errorf("host %q: invalid hostname", raw)
	}
	h = strings.ToLower(h)
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return "", fmt.Errorf("host %q: loopback names are not allowed (WebSocket grants are for egress hosts)", raw)
	}
	return h, nil
}

// normalizeWebSocketPort defaults to wss/443 and refuses the control-plane
// ports. Port 80 is refused outright: a cleartext ws tunnel is exactly the
// exposure the grant is meant to bound.
func normalizeWebSocketPort(port int) (int, error) {
	if port == 0 {
		port = DefaultWebSocketPort
	}
	if port < 1 || port > 65535 {
		return 0, fmt.Errorf("port %d out of range 1-65535", port)
	}
	switch port {
	case 80:
		return 0, fmt.Errorf("port 80 is cleartext ws; WebSocket grants are wss-only (use 443 or an explicit TLS port)")
	case 53, 3128:
		return 0, fmt.Errorf("port %d is reserved (DNS/proxy control plane)", port)
	}
	return port, nil
}

// normalizeWebSocketPath enforces a literal path prefix. The prefix is
// rendered as an anchored urlpath_regex, so metacharacters are quoted by the
// renderer; the profile grammar stays deliberately narrow.
func normalizeWebSocketPath(raw string) (string, error) {
	if raw == "" {
		return "", fmt.Errorf("pathPrefix is required (use \"/\" to allow the whole host)")
	}
	if raw != strings.TrimSpace(raw) {
		return "", fmt.Errorf("pathPrefix %q must not have leading/trailing whitespace", raw)
	}
	if !strings.HasPrefix(raw, "/") {
		return "", fmt.Errorf("pathPrefix %q must start with '/'", raw)
	}
	for _, r := range raw {
		ok := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' ||
			r == '/' || r == '-' || r == '.' || r == '_'
		if !ok {
			return "", fmt.Errorf("pathPrefix %q has invalid character %q (allowed: letters, digits, / - . _)", raw, string(r))
		}
	}
	if strings.Contains(raw, "..") {
		return "", fmt.Errorf("pathPrefix %q must not contain '..'", raw)
	}
	if strings.Contains(raw, "//") {
		return "", fmt.Errorf("pathPrefix %q must not contain '//'", raw)
	}
	p := strings.TrimRight(raw, "/")
	if p == "" {
		p = "/"
	}
	return p, nil
}

// normalizeWebSocketSubprotocols validates the optional Sec-WebSocket-Protocol
// allowlist: the safe token subset only, deduplicated and sorted.
func normalizeWebSocketSubprotocols(in []string) ([]string, error) {
	if len(in) == 0 {
		return nil, nil
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, raw := range in {
		if raw == "" {
			return nil, fmt.Errorf("subprotocol entries must not be empty")
		}
		if raw != strings.TrimSpace(raw) {
			return nil, fmt.Errorf("subprotocol %q must not have leading/trailing whitespace", raw)
		}
		if !webSocketSubprotocolRE.MatchString(raw) {
			return nil, fmt.Errorf("subprotocol %q is not a valid WebSocket subprotocol token (letters, digits, . - _ +)", raw)
		}
		if seen[raw] {
			continue
		}
		seen[raw] = true
		out = append(out, raw)
	}
	sort.Strings(out)
	return out, nil
}

// webSocketGrantCovered reports whether an HTTP allowlist entry already
// reaches host:port. A bare entry (Port 0) renders in the 80+443 port group,
// so it covers only those two ports — wildcards included. An explicit entry
// covers exactly its port. Wildcards cover subdomains only (the renderer
// excludes their apex unless the apex is listed exactly).
func webSocketGrantCovered(entries []AllowEntry, host string, port int) bool {
	h := strings.ToLower(host)
	for _, e := range entries {
		eh := strings.ToLower(e.Host)
		if e.Wild {
			if h == eh || !strings.HasSuffix(h, "."+eh) {
				continue
			}
			if allowEntryCoversPort(e.Port, port) {
				return true
			}
			continue
		}
		if eh != h {
			continue
		}
		if allowEntryCoversPort(e.Port, port) {
			return true
		}
	}
	return false
}

// webSocketHostListed reports whether any allowlist entry names the host at
// any port (wildcards cover subdomains only). It separates "the host is not
// allowlisted at all" from "the host is allowlisted, but not on this port" so
// the coverage error can name the right fix.
func webSocketHostListed(entries []AllowEntry, host string) bool {
	h := strings.ToLower(host)
	for _, e := range entries {
		eh := strings.ToLower(e.Host)
		if e.Wild {
			if h != eh && strings.HasSuffix(h, "."+eh) {
				return true
			}
			continue
		}
		if eh == h {
			return true
		}
	}
	return false
}

// allowEntryCoversPort reports whether an allowlist entry's port scope admits
// the given port. A bare entry (Port 0) is rendered in the 80+443 port group,
// so it covers only those two; an explicit entry covers exactly its port.
// This mirrors RenderAllowlist's grouping, so a grant can never pass coverage
// while the HTTP policy's trailing deny rejects the CONNECT first.
func allowEntryCoversPort(entryPort, port int) bool {
	if entryPort == 0 {
		return port == 80 || port == 443
	}
	return entryPort == port
}

// webSocketCoverageError names the missing allowlist entry and calls out the
// wildcard-apex trap (a wildcard does not cover its own apex in the Squid
// render, so an apex grant needs the apex listed exactly).
func webSocketCoverageError(entries []AllowEntry, g WebSocketGrant) error {
	target := fmt.Sprintf("%s:%d", g.Host, g.Port)
	hint := fmt.Sprintf("add %q to networkAllow first", target)
	if g.Port == DefaultWebSocketPort {
		hint = fmt.Sprintf("add %q (or %q) to networkAllow first", g.Host, target)
	}
	// Name every reason the existing entries fall short, so a wildcard apex
	// combined with a port mismatch is not reported as an apex problem alone.
	apexWildcard := false
	for _, e := range entries {
		if e.Wild && strings.EqualFold(e.Host, g.Host) {
			apexWildcard = true
			break
		}
	}
	if apexWildcard {
		hint += fmt.Sprintf(" — a wildcard entry does not cover its apex %q; list the apex exactly", g.Host)
	}
	if g.Port != DefaultWebSocketPort && (apexWildcard || webSocketHostListed(entries, g.Host)) {
		// The host is named by the allowlist (directly, or as an excluded
		// wildcard apex), but a bare entry only reaches 80+443 — so this grant
		// still needs an explicit host:port entry. Skipped for a wholly
		// unlisted host: the add-the-host hint above already covers that.
		hint += fmt.Sprintf(" — a bare entry only covers 80+443, so port %d needs an explicit %q entry", g.Port, target)
	}
	return fmt.Errorf("webSocketAllow %s:%d (%s) is not covered by networkAllow: %s; a WebSocket grant only enables the Upgrade on an endpoint the HTTP allowlist already reaches",
		g.Host, g.Port, g.PathPrefix, hint)
}

// webSocketGrantKey is the dedup identity of a normalised grant.
func webSocketGrantKey(g WebSocketGrant) string {
	return g.Host + "\x00" + strconv.Itoa(g.Port) + "\x00" + g.PathPrefix + "\x00" + strings.Join(g.Subprotocols, ",")
}
