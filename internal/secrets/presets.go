package secrets

import (
	"fmt"
	"regexp"
	"strings"

	"asb/internal/state"
)

// Presets: claude = 1 binding; gh = 3 bindings from ONE value.
// A preset is written into ANY scope: the bare form (`asb secret add gh`)
// targets the CURRENT sandbox (local-only, overriding the global secret);
// `asb secret add global gh` targets the global scope (every sandbox).
//
// `gh:<owner>` stores an owner-scoped GitHub token: one value per personal
// account or organization (e.g. `gh:example-user`, `gh:example-org`). The gateway
// selects it from the repository path, so a fine-grained PAT only ever sees
// the repos it was created for.

// GitHubDefaultLogical is the unscoped/default GitHub token's logical name.
const GitHubDefaultLogical = "github-token"

// githubOwnerRE is the GitHub login charset (user or organization): letters,
// digits and hyphens, not starting/ending with a hyphen, max 39 chars.
var githubOwnerRE = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,37}[A-Za-z0-9])?$`)

// ValidateGitHubOwner validates a top-level GitHub account/org login. The
// owner becomes part of a logical name AND an unquoted Squid regex, so the
// charset is deliberately narrow.
func ValidateGitHubOwner(owner string) error {
	if owner == "" {
		return fmt.Errorf("GitHub owner required (e.g. gh:example-user or gh:example-org)")
	}
	if len(owner) > 39 || !githubOwnerRE.MatchString(owner) {
		return fmt.Errorf("invalid GitHub owner %q: use the account/org login (letters, digits, hyphens; 1-39 chars, not starting/ending with a hyphen)", owner)
	}
	return nil
}

// ParseGitHubOwnerPreset parses the `gh:<owner>` preset form. isPreset is
// true whenever the name starts with "gh:", so an invalid owner surfaces a
// loud error instead of falling through to the generic secret form.
func ParseGitHubOwnerPreset(name string) (owner string, isPreset bool, err error) {
	const prefix = "gh:"
	if !strings.HasPrefix(name, prefix) {
		return "", false, nil
	}
	owner = strings.TrimSpace(strings.TrimPrefix(name, prefix))
	if err := ValidateGitHubOwner(owner); err != nil {
		return "", true, err
	}
	return strings.ToLower(owner), true, nil
}

// PresetGitHubOwner returns the owner-scoped GitHub bindings. The value is
// one fine-grained PAT; the logical name is owner-qualified so global and
// sandbox scopes can hold different owners side by side.
func PresetGitHubOwner(owner string) (string, []state.BindingRecord) {
	owner = strings.ToLower(owner)
	logical := GitHubDefaultLogical + "-" + owner
	return logical, []state.BindingRecord{
		{
			LogicalName:       logical,
			HeaderName:        "Authorization",
			TargetHostPattern: "api.github.com",
			Scheme:            "token",
			GitHubOwner:       owner,
		},
		{
			LogicalName:       logical,
			HeaderName:        "Authorization",
			TargetHostPattern: "github.com",
			Scheme:            "basic",
			BasicUsername:     "x-access-token",
			GitHubOwner:       owner,
		},
		{
			LogicalName:       logical,
			HeaderName:        "Authorization",
			TargetHostPattern: "codeload.github.com",
			Scheme:            "basic",
			BasicUsername:     "x-access-token",
			GitHubOwner:       owner,
		},
	}
}

// PresetClaude returns the anthropic binding (Authorization, bearer).
func PresetClaude() (logical string, bindings []state.BindingRecord) {
	return "anthropic-auth-token", []state.BindingRecord{{
		LogicalName:       "anthropic-auth-token",
		HeaderName:        "Authorization",
		TargetHostPattern: "api.anthropic.com",
		Scheme:            "bearer",
	}}
}

// PresetGH returns the 3 github bindings from one PAT:
// api.github.com `Authorization: token <pat>`; github.com + codeload.github.com
// `Authorization: Basic base64(x-access-token:<pat>)`.
func PresetGH() (logical string, bindings []state.BindingRecord) {
	return GitHubDefaultLogical, []state.BindingRecord{
		{
			LogicalName:       GitHubDefaultLogical,
			HeaderName:        "Authorization",
			TargetHostPattern: "api.github.com",
			Scheme:            "token",
		},
		{
			LogicalName:       GitHubDefaultLogical,
			HeaderName:        "Authorization",
			TargetHostPattern: "github.com",
			Scheme:            "basic",
			BasicUsername:     "x-access-token",
		},
		{
			LogicalName:       GitHubDefaultLogical,
			HeaderName:        "Authorization",
			TargetHostPattern: "codeload.github.com",
			Scheme:            "basic",
			BasicUsername:     "x-access-token",
		},
	}
}

// PresetFor resolves a preset name to its logical name + bindings; ok=false
// for an unknown name (the caller keeps the generic <scope> <name> form).
func PresetFor(name string) (logical string, bindings []state.BindingRecord, ok bool) {
	if owner, isOwner, err := ParseGitHubOwnerPreset(name); isOwner {
		if err != nil {
			return "", nil, false
		}
		logical, bindings = PresetGitHubOwner(owner)
		return logical, bindings, true
	}
	switch name {
	case "claude":
		logical, bindings = PresetClaude()
		return logical, bindings, true
	case "gh":
		logical, bindings = PresetGH()
		return logical, bindings, true
	}
	return "", nil, false
}

// BindingKey is the merge identity of one binding triple.
func BindingKey(b state.BindingRecord) string {
	return b.LogicalName + "|" + b.TargetHostPattern + "|" + b.HeaderName
}

// MergeBindings merges sandbox-over-global per triple
// (LogicalName, TargetHostPattern, HeaderName).
func MergeBindings(sandbox, global []state.BindingRecord) []state.BindingRecord {
	out := map[string]state.BindingRecord{}
	for _, b := range global {
		out[BindingKey(b)] = b
	}
	for _, b := range sandbox {
		out[BindingKey(b)] = b // sandbox wins per triple
	}
	merged := make([]state.BindingRecord, 0, len(out))
	for _, b := range out {
		merged = append(merged, b)
	}
	sortBindings(merged)
	return merged
}

// MergeBindingsSource is MergeBindings plus the winning source per binding
// ("sandbox" when the triple comes from the sandbox set, else "global") —
// the effective-view labelling for `secret list`.
func MergeBindingsSource(sandbox, global []state.BindingRecord) ([]state.BindingRecord, map[string]string) {
	src := map[string]string{}
	for _, b := range global {
		src[BindingKey(b)] = "global"
	}
	for _, b := range sandbox {
		src[BindingKey(b)] = "sandbox"
	}
	return MergeBindings(sandbox, global), src
}

// FilterForProfile drops GitHub tokens when the profile has
// injectGitCredentials=false (drop from BOTH sets at create AND
// warm refresh; explicit per-sandbox binding ALSO dropped — hard block + warn).
// Owner-scoped `gh:<owner>` tokens are GitHub credentials too.
func FilterForProfile(bindings []state.BindingRecord, injectGitCredentials bool) (out []state.BindingRecord, warnings []string) {
	if injectGitCredentials {
		return bindings, nil
	}
	for _, b := range bindings {
		if b.LogicalName == GitHubDefaultLogical || b.GitHubOwner != "" {
			warnings = append(warnings,
				"profile injectGitCredentials=false: "+b.LogicalName+" binding dropped (profile forbids it)")
			continue
		}
		out = append(out, b)
	}
	return out, warnings
}
