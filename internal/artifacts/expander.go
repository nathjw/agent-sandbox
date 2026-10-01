// Package artifacts: template include expansion + substitution tokens
// (ASB-SPEC §cloud-init-templates). The regex + rules are normative.
package artifacts

import (
	"fmt"
	"io/fs"
	"regexp"
	"strings"
)

// IncludeRE is the NORMATIVE directive regex: the directive MUST own its
// whole line (optional leading indent, directive, optional trailing spaces).
var IncludeRE = regexp.MustCompile(`(?m)^([ \t]*)\{\{include:(.+?)\}\}[ \t]*$`)

// HostPubkeyToken is the substitution token for the CLI-managed ed25519
// public key (§cloud-init-templates); replaced BEFORE the content hash.
const HostPubkeyToken = "{{ASB_HOST_SSH_PUBKEY}}"

// Expand replaces every {{include:<path>}} directive with the file's content
// re-indented by the directive's leading whitespace (§cloud-init-templates):
// indent re-applied to every non-empty line; empty source lines stay truly
// empty; the trailing split element (trailing newline) is DROPPED; missing
// include = error (never silently empty).
func Expand(template string, resolve func(path string) ([]byte, error)) (string, error) {
	var missing []string
	out := IncludeRE.ReplaceAllStringFunc(template, func(line string) string {
		m := IncludeRE.FindStringSubmatch(line)
		indent, path := m[1], strings.TrimSpace(m[2])
		body, err := resolve(path)
		if err != nil {
			missing = append(missing, path)
			return line // keep; reported below as a build-time error
		}
		lines := strings.Split(string(body), "\n")
		// trailing newline → trailing empty element → DROPPED (§06)
		if n := len(lines); n > 0 && lines[n-1] == "" {
			lines = lines[:n-1]
		}
		for i, l := range lines {
			if l == "" {
				continue // empty lines stay truly empty (no trailing indent)
			}
			lines[i] = indent + l
		}
		return strings.Join(lines, "\n")
	})
	if len(missing) > 0 {
		return "", fmt.Errorf("unresolved template includes: %s", strings.Join(missing, ", "))
	}
	return out, nil
}

// ExpandFromFS resolves includes against an fs.FS rooted at artifacts/.
func ExpandFromFS(template string, root fs.FS) (string, error) {
	return Expand(template, func(path string) ([]byte, error) {
		return fs.ReadFile(root, path)
	})
}

// SubstitutePubkey replaces the host-pubkey token (one-line pubkey body).
// An EMPTY pubkey leaves the token in place (Render then fails loudly —
// the template cannot ship with an unresolved key).
func SubstitutePubkey(rendered, pubkey string) string {
	if pubkey == "" {
		return rendered
	}
	return strings.ReplaceAll(rendered, HostPubkeyToken, pubkey)
}

// Render is the full render sequence (§06): expand includes → substitute the
// pubkey token. Any unresolved {{include: or {{ASB_HOST_SSH_PUBKEY}} left in
// the output is an error (never silently empty / never shipped unresolved).
func Render(template, hostPubkey string, root fs.FS) (string, error) {
	rendered, err := ExpandFromFS(template, root)
	if err != nil {
		return "", err
	}
	rendered = SubstitutePubkey(rendered, hostPubkey)
	if strings.Contains(rendered, "{{include:") {
		return "", fmt.Errorf("rendered template still contains {{include: directives")
	}
	if strings.Contains(rendered, HostPubkeyToken) {
		return "", fmt.Errorf("rendered template still contains %s", HostPubkeyToken)
	}
	return rendered, nil
}
