package secrets

import (
	"fmt"

	"asb/internal/state"
)

// ResolvedBinding is one effective binding with its resolved value. Missing
// marks a binding whose value file is absent (Value is then "").
type ResolvedBinding struct {
	Binding state.BindingRecord
	Value   string
	Missing bool
}

// EffectiveBindings requires both scopes to be readable. A partial list
// could substitute a global credential for a sandbox override.
func (s *Store) EffectiveBindings(sandboxID string) ([]state.BindingRecord, map[string]string, error) {
	global, err := s.List(GlobalScope)
	if err != nil {
		return nil, nil, fmt.Errorf("list global secrets: %w", err)
	}
	local, err := s.List(sandboxID)
	if err != nil {
		return nil, nil, fmt.Errorf("list secrets for %s: %w", sandboxID, err)
	}
	merged, sources := MergeBindingsSource(local, global)
	return merged, sources, nil
}

// ResolveEffective resolves each binding from the scope that supplies its
// metadata. A sandbox can override only some hosts of a global preset.
func ResolveEffective(store *Store, sandboxID string, injectGitCredentials bool) ([]ResolvedBinding, []string, string, error) {
	merged, sources, err := store.EffectiveBindings(sandboxID)
	if err != nil {
		return nil, nil, "", err
	}
	filtered, warnings := FilterForProfile(merged, injectGitCredentials)
	var out []ResolvedBinding
	for _, b := range filtered {
		scope := GlobalScope
		if sources[BindingKey(b)] == "sandbox" {
			scope = sandboxID
		}
		sec, err := store.Get(scope, b.LogicalName)
		if err != nil {
			return nil, warnings, "", err
		}
		r := ResolvedBinding{Binding: b, Missing: sec == nil}
		if sec != nil {
			r.Value = sec.Reveal()
		}
		out = append(out, r)
	}
	return out, warnings, ResolvedHash(out), nil
}

// ResolvedHash hashes the value for each destination, including when a
// logical name spans scopes. Empty values use the missing-value marker.
func ResolvedHash(resolved []ResolvedBinding) string {
	bindings := make([]state.BindingRecord, 0, len(resolved))
	values := make(map[state.BindingRecord]string, len(resolved))
	for _, r := range resolved {
		bindings = append(bindings, r.Binding)
		if !r.Missing && r.Value != "" {
			values[r.Binding] = r.Value
		}
	}
	return state.SecretCanonicalHash(bindings, values)
}
