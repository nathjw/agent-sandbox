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

// Secret schemes.
const (
	SchemeRaw    = "raw"
	SchemeBearer = "bearer"
	SchemeToken  = "token"
	SchemeBasic  = "basic"
)

// GitHub owner-scoped token constants. A fine-grained PAT is owned by one
// user or organization; the gateway selects the owner from the repo path.
const (
	githubAPIHost     = "api.github.com"
	githubUploadsHost = "uploads.github.com"
	githubWebHost     = "github.com"
	githubCDNHost     = "codeload.github.com"
	// githubOwnerPlaceholderPrefix is public (never a secret): the sandbox-side
	// gh helper sends it as the token value, and the gateway swaps it for the
	// owner's real token. It lets GraphQL calls (endpoint /graphql, owner only
	// in the body) select an owner without Squid inspecting the body.
	githubOwnerPlaceholderPrefix = "asb-gh-owner-"
)

// githubOwnerRE mirrors secrets.ValidateGitHubOwner; renderer-side
// defense-in-depth because the owner rides UNQUOTED into urlpath_regex.
var githubOwnerRE = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,37}[A-Za-z0-9])?$`)

// headerTokenRE is the RFC 7230 token charset. The header name is
// interpolated UNQUOTED into request_header_access/add — a name outside this
// charset (embedded space, quote, newline) is a config-injection vector.
var headerTokenRE = regexp.MustCompile(`^[!#$%&'*+\-.^_` + "`" + `|~0-9A-Za-z]+$`)

// ValidHeaderToken reports whether name is a valid HTTP header field name
// (RFC 7230 token). Enforced at ingest AND render (the name
// rides unquoted into the Squid include).
func ValidHeaderToken(name string) bool { return headerTokenRE.MatchString(name) }

// GitHubOwnerPlaceholder is the public value the sandbox-side gh helper sends
// for owner-scoped GraphQL/REST calls.
func GitHubOwnerPlaceholder(owner string) string {
	return githubOwnerPlaceholderPrefix + strings.ToLower(owner)
}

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
	Value   string // revealed value; "" = missing (warn + skip)
	Missing bool
}

// ownerPlan is one owner's surviving GitHub token bindings.
type ownerPlan struct {
	owner string
	api   map[string]SecretSource // keyed by exact API host
	web   []SecretSource          // github.com / codeload.github.com
}

// hasDefaultGitHubBinding reports whether the ordinary set carries a usable
// unscoped GitHub token (the context-free fallback).
func hasDefaultGitHubBinding(normal []SecretSource) bool {
	for _, b := range normal {
		if b.Missing || b.Value == "" || b.Binding.GitHubOwner != "" || !strings.EqualFold(b.Binding.HeaderName, "Authorization") {
			continue
		}
		switch strings.ToLower(b.Binding.TargetHostPattern) {
		case githubAPIHost, githubUploadsHost, githubWebHost, githubCDNHost:
			return true
		}
	}
	return false
}

// RenderSecretInclude renders the single-pass secret include from the FULL
// merged set. Sandbox source IP ACL once before the first surviving binding;
// target UNQUOTED; header VALUE QUOTED; trailing asb_src scopes injection to
// THIS sandbox. Missing credential → warn + skip (fingerprint only).
// Deterministic order.
//
// GitHub owner-scoped tokens add a second selection axis: a repo path
// (github.com/<owner>/…, api.github.com/repos/<owner>/…) picks that owner's
// token, while a public owner placeholder in Authorization picks it for
// GraphQL (where the owner is only in the POST body). A plain github-token
// binding remains the fallback when no owner matches.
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

	// Partition GitHub owner-scoped bindings from the ordinary set.
	ownerGroups := map[string][]SecretSource{}
	normal := make([]SecretSource, 0, len(src))
	for _, b := range src {
		if b.Binding.GitHubOwner != "" {
			owner := strings.ToLower(b.Binding.GitHubOwner)
			ownerGroups[owner] = append(ownerGroups[owner], b)
			continue
		}
		normal = append(normal, b)
	}
	owners := make([]string, 0, len(ownerGroups))
	for o := range ownerGroups {
		owners = append(owners, o)
	}
	sort.Strings(owners)

	plans := make([]ownerPlan, 0, len(owners))
	for _, owner := range owners {
		if !githubOwnerRE.MatchString(owner) {
			warnings = append(warnings, fmt.Sprintf(
				"secret owner %q is not a valid GitHub account/org — owner bindings skipped", owner))
			continue
		}
		group := ownerGroups[owner]
		// The API, git and archive bindings share one token. Uploads can
		// come from a different scope when only one preset includes it.
		var sharedValue string
		api := make(map[string]SecretSource)
		var web []SecretSource
		for _, b := range group {
			if !strings.EqualFold(b.Binding.HeaderName, "Authorization") {
				warnings = append(warnings, fmt.Sprintf(
					"secret %q: GitHub owner binding header %q is not Authorization — binding skipped",
					b.Binding.LogicalName, b.Binding.HeaderName))
				continue
			}
			if b.Missing || b.Value == "" {
				continue
			}
			host := strings.ToLower(b.Binding.TargetHostPattern)
			if host == githubUploadsHost {
				if prior, ok := api[host]; ok && prior.Value != b.Value {
					return "", nil, fmt.Errorf("GitHub owner %q has conflicting uploads tokens", owner)
				}
			} else {
				if sharedValue != "" && b.Value != sharedValue {
					return "", nil, fmt.Errorf(
						"GitHub owner %q has conflicting token values across bindings — store one token per owner", owner)
				}
				sharedValue = b.Value
			}
			switch host {
			case githubAPIHost, githubUploadsHost:
				api[host] = b
			case githubWebHost, githubCDNHost:
				web = append(web, b)
			default:
				warnings = append(warnings, fmt.Sprintf(
					"secret %q: GitHub owner binding target %q is not a supported GitHub host — binding skipped",
					b.Binding.LogicalName, b.Binding.TargetHostPattern))
			}
		}
		if len(api) == 0 && len(web) == 0 {
			warnings = append(warnings, fmt.Sprintf(
				"secret %q has no usable GitHub owner bindings — owner %q skipped (len=<n> sha256_8=%s)",
				group[0].Binding.LogicalName, owner, Fingerprint8(group[0].Binding.LogicalName)))
			continue
		}
		plans = append(plans, ownerPlan{owner: owner, api: api, web: web})
	}
	if len(plans) > 0 && !hasDefaultGitHubBinding(normal) {
		warnings = append(warnings, "GitHub owner tokens are configured without a plain github-token default; context-free GitHub calls will be unauthenticated (add `asb secret add global gh`)")
	}

	// Each API host has its own owner set. A stored API-only binding must
	// neither send a token to uploads nor suppress the uploads default.
	apiHosts := []struct {
		host, domainACL, ownerACL, knownACL string
	}{
		{githubAPIHost, "gh_api", "gh_owner_api", "gh_ph_known"},
		{githubUploadsHost, "gh_uploads", "gh_owner_uploads", "gh_ph_known_uploads"},
	}

	// Owner ACLs (only when at least one owner survives). The alternation is
	// built from validated owner logins, so it cannot inject regex syntax.
	if len(plans) > 0 {
		var webOwners []string
		for i, p := range plans {
			if len(p.web) > 0 {
				webOwners = append(webOwners, p.owner)
			}
			lines = append(lines,
				fmt.Sprintf("acl gh_owner_%s_%d_api urlpath_regex -i ^/repos/%s(/|$) ^/orgs/%s(/|$) ^/users/%s(/|$)",
					sanitize(p.owner), i, p.owner, p.owner, p.owner),
				fmt.Sprintf("acl gh_owner_%s_%d_web urlpath_regex -i ^/%s(/|$)",
					sanitize(p.owner), i, p.owner),
				fmt.Sprintf("acl gh_ph_%s_%d req_header Authorization ^(Bearer[[:space:]]+|token[[:space:]]+)?%s$",
					sanitize(p.owner), i, GitHubOwnerPlaceholder(p.owner)),
			)
		}
		hosts := []string{githubWebHost, githubCDNHost}
		for _, target := range apiHosts {
			var apiOwners []string
			for _, p := range plans {
				if _, ok := p.api[target.host]; !ok {
					continue
				}
				apiOwners = append(apiOwners, p.owner)
				lines = append(lines, fmt.Sprintf("acl %s req_header Authorization ^(Bearer[[:space:]]+|token[[:space:]]+)?%s$", target.knownACL, GitHubOwnerPlaceholder(p.owner)))
			}
			if len(apiOwners) == 0 {
				// No owner matches this host. Keep the default fallback ACLs defined.
				lines = append(lines,
					"acl "+target.knownACL+" req_header Authorization ^$",
					"acl "+target.ownerACL+" urlpath_regex ^$",
				)
				continue
			}
			hosts = append(hosts, target.host)
			lines = append(lines,
				fmt.Sprintf("acl %s urlpath_regex -i ^/(repos/|orgs/|users/)(%s)(/|$)", target.ownerACL, strings.Join(apiOwners, "|")),
				"acl "+target.domainACL+" dstdomain "+target.host,
			)
		}
		lines = append(lines,
			fmt.Sprintf("acl gh_owner_web urlpath_regex -i ^/(%s)(/|$)", strings.Join(webOwners, "|")),
			"acl gh_web dstdomain "+githubWebHost+" "+githubCDNHost,
			"acl ghhosts dstdomain "+strings.Join(hosts, " "),
			// Placeholders select an owner before path matching. Unknown owners
			// use the default token when one is available.
			"acl gh_ph_prefix req_header Authorization "+githubOwnerPlaceholderPrefix,
			"request_header_access Authorization deny ghhosts",
		)
	}

	// Owner-specific injection. The path line yields to a matching owner
	// placeholder; the placeholder line is the GraphQL path.
	for i, p := range plans {
		for _, target := range apiHosts {
			b, ok := p.api[target.host]
			if !ok {
				continue
			}
			rendered, err := RenderHeaderValue(b.Binding.Scheme, b.Binding.BasicUsername, b.Value)
			if err != nil {
				warnings = append(warnings, fmt.Sprintf("secret %q: %v — owner binding skipped", b.Binding.LogicalName, err))
			} else {
				lines = append(lines, fmt.Sprintf(
					`request_header_add Authorization "%s" %s gh_owner_%s_%d_api !gh_ph_prefix asb_src`,
					rendered, target.domainACL, sanitize(p.owner), i))
				lines = append(lines, fmt.Sprintf(
					`request_header_add Authorization "token %s" %s gh_ph_%s_%d asb_src`,
					escapeQuoted(b.Value), target.domainACL, sanitize(p.owner), i))
			}
		}
		if len(p.web) > 0 {
			b := p.web[0]
			rendered, err := RenderHeaderValue(b.Binding.Scheme, b.Binding.BasicUsername, b.Value)
			if err != nil {
				warnings = append(warnings, fmt.Sprintf("secret %q: %v — owner binding skipped", b.Binding.LogicalName, err))
				continue
			}
			lines = append(lines, fmt.Sprintf(
				`request_header_add Authorization "%s" gh_web gh_owner_%s_%d_web asb_src`,
				rendered, sanitize(p.owner), i))
		}
	}

	// Ordinary bindings (default GitHub token + all non-GitHub secrets).
	emitted := len(plans)
	for i, b := range normal {
		if b.Missing || b.Value == "" {
			warnings = append(warnings, fmt.Sprintf(
				"secret %q has no stored value — binding skipped (len=<n> sha256_8=%s)",
				b.Binding.LogicalName, Fingerprint8(b.Binding.LogicalName)))
			continue
		}
		// The header name rides UNQUOTED into request_header_access/add —
		// reject anything outside the RFC 7230 token charset before any line
		// is emitted for this binding.
		if !ValidHeaderToken(b.Binding.HeaderName) {
			warnings = append(warnings, fmt.Sprintf(
				"secret %q: header name %q is not a valid HTTP token (RFC 7230) — binding skipped",
				b.Binding.LogicalName, b.Binding.HeaderName))
			continue
		}
		target := b.Binding.TargetHostPattern
		port := b.Binding.TargetPort
		// defense-in-depth: a stored pattern carrying `host:port` splits
		// here — a host:port value in dstdomain never matches (Squid
		// dstdomain is hostname-only).
		if port == 0 {
			if idx := strings.LastIndexByte(target, ':'); idx >= 0 {
				if p, err := strconv.Atoi(target[idx+1:]); err == nil && p >= 1 && p <= 65535 {
					port = p
					target = target[:idx]
				}
			}
		}
		// ACL name: [A-Za-z0-9_] only (others → _), prefix inject_; the loop
		// index disambiguates same-name ACLs (the suffix is always the index)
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
			// Host/URI. Host scoping rides dstdomain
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
			// the error names the BINDING (the value never prints)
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
		// Limit the ChatGPT bearer to the Codex, workspace discovery, usage and plugins.
		if b.Binding.LogicalName == "oauth-codex" && target == "chatgpt.com" {
			lines = append(lines, fmt.Sprintf("acl %s_path urlpath_regex ^/backend-api/codex/ ^/backend-api/wham/(accounts/check|usage)([?]|$) ^/backend-api/ps/plugins/", name))
			matchACL += " " + name + "_path"
		}
		// Owner rules replace only Authorization. Other headers still
		// apply on owner paths and requests with owner placeholders.
		extra, knownACL := "", ""
		if len(plans) > 0 && strings.EqualFold(b.Binding.HeaderName, "Authorization") {
			for _, api := range apiHosts {
				if strings.EqualFold(target, api.host) {
					extra = " !" + api.ownerACL + " !gh_ph_prefix"
					knownACL = api.knownACL
				}
			}
			switch strings.ToLower(target) {
			case githubWebHost, githubCDNHost:
				extra = " !gh_owner_web"
			}
		}
		lines = append(lines,
			fmt.Sprintf("request_header_access %s deny %s", b.Binding.HeaderName, matchACL),
			fmt.Sprintf("request_header_add %s \"%s\" %s%s asb_src", b.Binding.HeaderName, rendered, matchACL, extra))
		if knownACL != "" {
			lines = append(lines, fmt.Sprintf("request_header_add Authorization \"%s\" %s gh_ph_prefix !%s asb_src", rendered, matchACL, knownACL))
		}
		emitted++
	}
	if emitted == 0 {
		lines = append(lines, "# no bindings had stored values; include is policy-inert")
	}
	return strings.Join(lines, "\n") + "\n", warnings, nil
}

// RenderHeaderValue maps scheme → header value: raw → value;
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

// Fingerprint8: len never leaks, hash prefix only.
func Fingerprint8(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:8])
}
