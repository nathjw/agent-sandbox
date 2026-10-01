package gateway

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	"asb/internal/state"
)

// Secret schemes (§secrets).
const (
	SchemeRaw    = "raw"
	SchemeBearer = "bearer"
	SchemeToken  = "token"
	SchemeBasic  = "basic"
)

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
	seenName := map[string]int{}
	for i, b := range src {
		if b.Missing || b.Value == "" {
			warnings = append(warnings, fmt.Sprintf(
				"secret %q has no stored value — binding skipped (len=<n> sha256_8=%s)",
				b.Binding.LogicalName, Fingerprint8(b.Binding.LogicalName)))
			continue
		}
		target := b.Binding.TargetHostPattern
		if b.Binding.TargetPort != 0 {
			target = fmt.Sprintf("%s:%d", target, b.Binding.TargetPort)
		}
		// ACL name: [A-Za-z0-9_] only (others → _), prefix inject_, _<seq> suffix
		base := sanitize(b.Binding.TargetHostPattern) + "_" + sanitize(b.Binding.HeaderName)
		seq := seenName[base]
		seenName[base] = seq + 1
		name := "inject_" + base
		if seq > 0 || true {
			name = fmt.Sprintf("inject_%s_%d", base, i)
		}
		portACL := ""
		if b.Binding.TargetPort != 0 {
			portACL = fmt.Sprintf("_port\nacl %s_port port %d", name, b.Binding.TargetPort)
			portACL = name + "_port"
			lines = append(lines,
				fmt.Sprintf("acl %s dstdomain %s", name, target), // UNQUOTED
				fmt.Sprintf("acl %s port %d", portACL, b.Binding.TargetPort))
		} else {
			lines = append(lines, fmt.Sprintf("acl %s dstdomain %s", name, target))
		}
		rendered, err := RenderHeaderValue(b.Binding.Scheme, b.Binding.BasicUsername, b.Value)
		if err != nil {
			warnings = append(warnings, err.Error())
			// remove the ACL lines just added for this skipped binding
			if b.Binding.TargetPort != 0 {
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
func RenderHeaderValue(scheme, basicUsername, value string) (string, error) {
	switch scheme {
	case SchemeRaw:
		return value, nil
	case SchemeBearer:
		return "Bearer " + value, nil
	case SchemeToken:
		return "token " + value, nil
	case SchemeBasic:
		user := basicUsername
		if user == "" {
			user = "x-access-token"
		}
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
