// Package artifacts: template include expansion + substitution tokens for
// the embedded cloud-init templates. The regex + rules below are normative.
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
// public key; replaced BEFORE the content hash.
const HostPubkeyToken = "{{ASB_HOST_SSH_PUBKEY}}"

// ProviderToken is the provider-selection token: the Builder replaces it
// with the backend's virt.Provider.ID() BEFORE
// Render — the token rides include PATHS
// ({{include:cloud-init/packages.sandbox.{{ASB_PROVIDER}}.yaml}}), so the
// two-stage render is load → substitute provider → expand → substitute
// pubkey → hash. An UNRESOLVED token breaks its include path, which Expand
// reports loudly (never silently empty).
const ProviderToken = "{{ASB_PROVIDER}}"

// DistroToken marks the sandbox guest distribution in fragment include paths
// (cloud-init/toolchain.{{ASB_DISTRO}}.yaml). The BUILDER substitutes it before
// includes expand; a survivor is an error like an unresolved provider token.
const DistroToken = "{{ASB_DISTRO}}"

// SubstituteDistro replaces the distro token with the resolved distro id.
func SubstituteDistro(template, distroID string) string {
	return strings.ReplaceAll(template, DistroToken, distroID)
}

// NestedPackagesToken marks where a build-option-gated package block belongs.
// The BUILDER resolves it (a build flag, not a provider choice); Render
// treats a survivor as an error so a caller that forgot the expansion cannot
// ship a literal `{{ASB_NESTED_PKGS}}` YAML key.
const NestedPackagesToken = "{{ASB_NESTED_PKGS}}"

// Expand replaces every {{include:<path>}} directive with the file's content
// re-indented by the directive's leading whitespace:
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
		// trailing newline → trailing empty element → DROPPED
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

// SubstituteProvider replaces the provider token (two-stage render:
// MUST run before Expand — the token selects include paths). An EMPTY
// provider id leaves the token in place (the include then fails to resolve
// and Render fails loudly — the same discipline as an empty pubkey).
func SubstituteProvider(rendered, providerID string) string {
	if providerID == "" {
		return rendered
	}
	return strings.ReplaceAll(rendered, ProviderToken, providerID)
}

// Render is the full render sequence: expand includes → substitute the
// pubkey token. Provider-parameterized templates are pre-processed by
// the CALLER with SubstituteProvider BEFORE this runs (the token selects
// include paths); any unresolved {{include:, {{ASB_HOST_SSH_PUBKEY}} or
// {{ASB_PROVIDER}} left in the output is an error (never silently empty /
// never shipped unresolved).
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
	// A surviving provider token means the Builder never substituted it
	// — same loud-failure discipline as an unresolved pubkey: the template
	// cannot ship with a provider-agnostic guest agent.
	if strings.Contains(rendered, ProviderToken) {
		return "", fmt.Errorf("rendered template still contains %s", ProviderToken)
	}
	if strings.Contains(rendered, DistroToken) {
		return "", fmt.Errorf("rendered template still contains %s", DistroToken)
	}
	// The nested-package token is resolved by the BUILDER (it is a build
	// option, not a provider choice). A survivor means the caller used the
	// plain Render path, which cannot know the flag — fail loudly rather than
	// shipping `{{ASB_NESTED_PKGS}}` as a YAML key.
	if strings.Contains(rendered, NestedPackagesToken) {
		return "", fmt.Errorf("rendered template still contains %s", NestedPackagesToken)
	}
	return rendered, nil
}
