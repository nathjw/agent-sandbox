package secrets

import (
	"asb/internal/state"
)

// Presets (§secrets table): claude = 1 binding; gh = 3 bindings from ONE value.
// Both write to the GLOBAL scope only (they have no scope argument).

// PresetClaude returns the anthropic binding (Authorization, bearer).
func PresetClaude() (logical string, bindings []state.BindingRecord) {
	return "anthropic-auth-token", []state.BindingRecord{{
		LogicalName:       "anthropic-auth-token",
		HeaderName:        "Authorization",
		TargetHostPattern: "api.anthropic.com",
		Scheme:            "bearer",
	}}
}

// PresetGH returns the 3 github bindings from one PAT (§secrets):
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

// MergeBindings merges sandbox-over-global per triple
// (LogicalName, TargetHostPattern, HeaderName) (§secrets).
func MergeBindings(sandbox, global []state.BindingRecord) []state.BindingRecord {
	key := func(b state.BindingRecord) string {
		return b.LogicalName + "|" + b.TargetHostPattern + "|" + b.HeaderName
	}
	out := map[string]state.BindingRecord{}
	for _, b := range global {
		out[key(b)] = b
	}
	for _, b := range sandbox {
		out[key(b)] = b // sandbox wins per triple
	}
	merged := make([]state.BindingRecord, 0, len(out))
	for _, b := range out {
		merged = append(merged, b)
	}
	sortBindings(merged)
	return merged
}

// FilterForProfile drops github-token when the profile has
// injectGitCredentials=false (§secrets: drop from BOTH sets at create AND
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
