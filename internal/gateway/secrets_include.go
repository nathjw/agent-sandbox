package gateway

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"asb/internal/config"
	"asb/internal/state"
)

// Secret schemes (§secrets).
const (
	SchemeRaw    = "raw"
	SchemeBearer = "bearer"
	SchemeToken  = "token"
	SchemeBasic  = "basic"
)

// headerTokenRE is the RFC 7230 token charset. The header name is
// interpolated UNQUOTED into request_header_access/add — a name outside this
// charset (embedded space, quote, newline) is a config-injection vector.
var headerTokenRE = regexp.MustCompile(`^[!#$%&'*+\-.^_` + "`" + `|~0-9A-Za-z]+$`)

// ValidHeaderToken reports whether name is a valid HTTP header field name
// (RFC 7230 token). Enforced at ingest AND render (§14 + §gateway: the name
// rides unquoted into the Squid include).
func ValidHeaderToken(name string) bool { return headerTokenRE.MatchString(name) }

// escapeQuoted escapes s for a double-quoted Squid token (Squid honors
// backslash escapes inside quoted tokens): \ → \\ and " → \".
func escapeQuoted(s string) string {
	if !strings.ContainsAny(s, `\"`) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) + 4)
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' || s[i] == '"' {
			b.WriteByte('\\')
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// hasControlChars reports any C0 control (U+0000–U+001F) or DEL — ASCII-byte
// scan is unicode-safe (UTF-8 continuation bytes are ≥ 0x80).
func hasControlChars(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7F {
			return true
		}
	}
	return false
}

// firstControlChar returns the first C0/DEL byte of s as its rune (callers
// have checked hasControlChars first).
func firstControlChar(s string) rune {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7F {
			return rune(s[i])
		}
	}
	return 0
}

// SecretSource is one binding + its revealed value for rendering.
type SecretSource struct {
	Binding state.BindingRecord
	Value   string // revealed value; "" = missing (warn + skip, §gateway)
	Missing bool
}

// RenderSecretInclude renders the single-pass secret include from the FULL
// merged set (§gateway). Sandbox source IP ACL once before the first
// surviving binding; target UNQUOTED; header VALUE QUOTED; trailing asb_src
// scopes injection to THIS sandbox. Missing credential → warn + skip
// (fingerprint only). Deterministic order.
func RenderSecretInclude(bindings []SecretSource, sandboxIP string) (string, []string, error) {
	if strings.TrimSpace(sandboxIP) == "" {
		return "", nil, fmt.Errorf("sandbox IP required for source-scoped injection")
	}
	// deterministic order: (LogicalName, TargetHostPattern, HeaderName)
	src := make([]SecretSource, len(bindings))
	copy(src, bindings)
	sort.Slice(src, func(i, j int) bool {
		a, b := src[i].Binding, src[j].Binding
		if a.LogicalName != b.LogicalName {
			return a.LogicalName < b.LogicalName
		}
		if a.TargetHostPattern != b.TargetHostPattern {
			return a.TargetHostPattern < b.TargetHostPattern
		}
		return a.HeaderName < b.HeaderName
	})

	var warnings []string
	lines := []string{
		"# asb secret include (generated; injected into matching proxied requests)",
		fmt.Sprintf("acl asb_src src %s", sandboxIP),
	}
	emitted := 0
	for i, b := range src {
		if b.Missing || b.Value == "" {
			warnings = append(warnings, fmt.Sprintf(
				"secret %q has no stored value — binding skipped (len=<n> sha256_8=%s)",
				b.Binding.LogicalName, Fingerprint8(b.Binding.LogicalName)))
			continue
		}
		// The header name rides UNQUOTED into request_header_access/add —
		// reject anything outside the RFC 7230 token charset before any line
		// is emitted for this binding (§gateway).
		if !ValidHeaderToken(b.Binding.HeaderName) {
			warnings = append(warnings, fmt.Sprintf(
				"secret %q: header name %q is not a valid HTTP token (RFC 7230) — binding skipped",
				b.Binding.LogicalName, b.Binding.HeaderName))
			continue
		}
		target := b.Binding.TargetHostPattern
		port := b.Binding.TargetPort
		// defense-in-depth: a stored pattern carrying `host:port` (records
		// written before the secret-add ingest split) splits here — a
		// host:port value in dstdomain never matches (Squid dstdomain is
		// hostname-only).
		if port == 0 {
			if idx := strings.LastIndexByte(target, ':'); idx >= 0 {
				if p, err := strconv.Atoi(target[idx+1:]); err == nil && p >= 1 && p <= 65535 {
					port = p
					target = target[:idx]
				}
			}
		}
		// ACL name: [A-Za-z0-9_] only (others → _), prefix inject_; the loop
		// index disambiguates same-name ACLs (F-14: the seenName bookkeeping
		// was dead — the suffix is always the index)
		// Defense-in-depth: the target rides UNQUOTED into dstdomain — a
		// stored pattern outside the hostname charset is skipped loudly
		// rather than emitted (same policy as the header name above).
		if !config.ValidHostname(target) {
			warnings = append(warnings, fmt.Sprintf(
				"secret %q: target host %q is not a valid hostname — binding skipped",
				b.Binding.LogicalName, target))
			continue
		}
		base := sanitize(b.Binding.TargetHostPattern) + "_" + sanitize(b.Binding.HeaderName)
		name := fmt.Sprintf("inject_%s_%d", base, i)
		portACL := ""
		if port != 0 {
			// dstdomain matches HOSTNAMES only — a `host:port` value in
			// dstdomain is a literal string that never matches a parsed
			// Host/URI (e2e-verified 2026-10-07: the port-scoped header
			// injection silently never fired). Host scoping rides dstdomain
			// with the BARE host; port scoping rides the separate port ACL.
			portACL = name + "_port"
			lines = append(lines,
				fmt.Sprintf("acl %s dstdomain %s", name, target), // UNQUOTED, bare host
				fmt.Sprintf("acl %s port %d", portACL, port))
		} else {
			lines = append(lines, fmt.Sprintf("acl %s dstdomain %s", name, target))
		}
		rendered, err := RenderHeaderValue(b.Binding.Scheme, b.Binding.BasicUsername, b.Value)
		if err != nil {
			// the error names the BINDING (the value never prints — §host-layout)
			warnings = append(warnings, fmt.Sprintf(
				"secret %q: %v — binding skipped", b.Binding.LogicalName, err))
			// remove the ACL lines just added for this skipped binding
			if port != 0 {
				lines = lines[:len(lines)-2]
			} else {
				lines = lines[:len(lines)-1]
			}
			continue
		}
		matchACL := name
		if portACL != "" {
			matchACL = name + " " + portACL
		}
		lines = append(lines,
			fmt.Sprintf("request_header_access %s deny %s", b.Binding.HeaderName, matchACL),
			fmt.Sprintf("request_header_add %s \"%s\" %s asb_src", b.Binding.HeaderName, rendered, matchACL))
		emitted++
	}
	if emitted == 0 {
		lines = append(lines, "# no bindings had stored values; include is policy-inert")
	}
	return strings.Join(lines, "\n") + "\n", warnings, nil
}

// RenderHeaderValue maps scheme → header value (§gateway): raw → value;
// bearer → "Bearer <v>"; token → "token <v>"; basic →
// "Basic base64(<user>:<v>)" (default user x-access-token).
//
// The result rides INSIDE a double-quoted Squid token: the scheme prefix is
// applied first, then the value is backslash/quote escaped (never the
// prefix); values carrying control characters are REJECTED — an embedded
// newline would start a NEW config line (an injection that still PASSES
// `squid -k parse`, so validate-before-swap cannot catch it).
func RenderHeaderValue(scheme, basicUsername, value string) (string, error) {
	if hasControlChars(value) {
		return "", fmt.Errorf(
			"value contains a control character (U+%04X): reject at ingest ('asb secret add'); newlines in the rendered include are a config-injection vector",
			firstControlChar(value))
	}
	switch scheme {
	case SchemeRaw:
		return escapeQuoted(value), nil
	case SchemeBearer:
		return "Bearer " + escapeQuoted(value), nil
	case SchemeToken:
		return "token " + escapeQuoted(value), nil
	case SchemeBasic:
		user := basicUsername
		if user == "" {
			user = "x-access-token"
		}
		// base64 output is escape-free by construction
		return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+value)), nil
	default:
		return "", fmt.Errorf("unknown secret scheme %q", scheme)
	}
}

func sanitize(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_':
			b.WriteRune(r)
		default:
			b.WriteRune('_')
		}
	}
	return b.String()
}

// Fingerprint8: len never leaks, hash prefix only (§host-layout).
func Fingerprint8(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:8])
}
