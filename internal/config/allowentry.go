package config

import (
	"fmt"
	"strconv"
	"strings"
)

// AllowEntry is one parsed allowlist entry (§gateway render input).
type AllowEntry struct {
	Host string // bare host, possibly leading *. for wildcard
	Wild bool   // host began with *.
	Port int    // 0 = bare entry (ports 80+443); else explicit port
}

// ParseAllowEntry parses `host` / `*.host` / `host:port` (§gateway):
// reject URLs, bare *, mid-pattern *, spaces, >1 colon, port range 1-65535 —
// loud errors naming the entry.
func ParseAllowEntry(entry string) (AllowEntry, error) {
	e := strings.TrimSpace(entry)
	if e == "" {
		return AllowEntry{}, fmt.Errorf("empty entry")
	}
	// URL-shaped rejections (scheme://, path separators)
	if strings.Contains(e, "://") {
		return AllowEntry{}, fmt.Errorf("%q: URL-shaped entry (bare host or host:port only)", entry)
	}
	if strings.ContainsAny(e, "/?#") {
		return AllowEntry{}, fmt.Errorf("%q: path/fragment characters are not allowed (bare host or host:port only)", entry)
	}
	if strings.ContainsAny(e, " \t") {
		return AllowEntry{}, fmt.Errorf("%q: whitespace not allowed", entry)
	}
	if strings.Count(e, ":") > 1 {
		return AllowEntry{}, fmt.Errorf("%q: more than one colon", entry)
	}
	// wildcard shape
	wild := false
	host := e
	if strings.HasPrefix(host, "*.") {
		wild = true
		host = host[2:]
	} else if strings.Contains(host, "*") {
		// bare * or mid-pattern * (a '*' anywhere else)
		if host == "*" {
			return AllowEntry{}, fmt.Errorf("%q: bare '*' is not allowed", entry)
		}
		return AllowEntry{}, fmt.Errorf("%q: mid-pattern '*' is not allowed (leading *. only)", entry)
	}
	if host == "" {
		return AllowEntry{}, fmt.Errorf("%q: empty host", entry)
	}
	// port split (after wildcard prefix strip; at most one colon by now)
	port := 0
	if i := strings.LastIndexByte(host, ':'); i >= 0 {
		p, err := strconv.Atoi(host[i+1:])
		if err != nil {
			return AllowEntry{}, fmt.Errorf("%q: port %q is not a number", entry, host[i+1:])
		}
		if p < 1 || p > 65535 {
			return AllowEntry{}, fmt.Errorf("%q: port %d out of range 1-65535", entry, p)
		}
		port = p
		host = host[:i]
		if host == "" {
			return AllowEntry{}, fmt.Errorf("%q: empty host before port", entry)
		}
	}
	// hostname charset sanity (letters/digits/dots/hyphen; no spaces already)
	for _, r := range host {
		ok := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-'
		if !ok {
			return AllowEntry{}, fmt.Errorf("%q: invalid hostname character %q", entry, string(r))
		}
	}
	return AllowEntry{Host: host, Wild: wild, Port: port}, nil
}

// ValidHostname reports whether host is a bare hostname — the charset the
// allowlist parser enforces after the wildcard-prefix and port split. Used
// as the render-time guard for secret binding target hosts (§gateway: they
// ride UNQUOTED into dstdomain, so a hostile stored pattern must never be
// emitted).
func ValidHostname(host string) bool {
	if host == "" {
		return false
	}
	for _, r := range host {
		ok := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-'
		if !ok {
			return false
		}
	}
	return true
}
