package secrets

import (
	"asb/internal/state"
)

// Presets: claude = 1 binding; gh = 3 bindings from ONE value.
// A preset is written into ANY scope: the bare form (`asb secret add gh`)
// targets the CURRENT sandbox (local-only, overriding the global secret);
// `asb secret add global gh` targets the global scope (every sandbox).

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
	return "github-token", []state.BindingRecord{
		{
			LogicalName:       "github-token",
			HeaderName:        "Authorization",
			TargetHostPattern: "api.github.com",
			Scheme:            "token",
		},
		{
			LogicalName:       "github-token",
			HeaderName:        "Authorization",
			TargetHostPattern: "github.com",
			Scheme:            "basic",
			BasicUsername:     "x-access-token",
		},
		{
			LogicalName:       "github-token",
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

// FilterForProfile drops github-token when the profile has
// injectGitCredentials=false (drop from BOTH sets at create AND
// warm refresh; explicit per-sandbox binding ALSO dropped — hard block + warn).
func FilterForProfile(bindings []state.BindingRecord, injectGitCredentials bool) (out []state.BindingRecord, warnings []string) {
	if injectGitCredentials {
		return bindings, nil
	}
	for _, b := range bindings {
		if b.LogicalName == "github-token" {
			warnings = append(warnings,
				"profile injectGitCredentials=false: github-token binding dropped (profile forbids it)")
			continue
		}
		out = append(out, b)
	}
	return out, warnings
}
