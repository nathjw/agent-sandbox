package secrets

import "asb/internal/state"

// ResolvedBinding is one effective binding with its resolved value. Missing
// marks a binding whose value file is absent (Value is then "").
type ResolvedBinding struct {
	Binding state.BindingRecord
	Value   string
	Missing bool
}

// ResolveEffective merges the global + sandbox binding sets (sandbox wins per
// triple), applies the profile filter, resolves each binding's value
// (sandbox scope first, global fallback), and returns the filtered bindings'
// canonical hash. Values are looked up by logical name; an empty value is
// omitted from the hash input so an absent key renders the "<missing>" marker
// — the create and warm paths must hash byte-identically.
func ResolveEffective(store *Store, sandboxID string, injectGitCredentials bool) ([]ResolvedBinding, []string, string, error) {
	globalList, _ := store.List(GlobalScope)
	sandboxList, _ := store.List(sandboxID)
	merged := MergeBindings(sandboxList, globalList)
	filtered, warnings := FilterForProfile(merged, injectGitCredentials)
	values := map[string]string{}
	var out []ResolvedBinding
	for _, b := range filtered {
		// sandbox-scope value FIRST, global fallback (per-sandbox bindings
		// override global on the triple — the merged BINDING already prefers
		// sandbox; the VALUE lookup must match, or a per-sandbox override of a
		// globally-known logical name renders the global value).
		sec, err := store.Get(sandboxID, b.LogicalName)
		if err != nil {
			return nil, warnings, "", err
		}
		if sec == nil {
			sec, err = store.Get(GlobalScope, b.LogicalName)
			if err != nil {
				return nil, warnings, "", err
			}
		}
		missing := sec == nil
		v := ""
		if !missing {
			v = sec.Reveal()
		}
		if v != "" {
			values[b.LogicalName] = v
		}
		out = append(out, ResolvedBinding{Binding: b, Value: v, Missing: missing})
	}
	return out, warnings, state.SecretCanonicalHash(filtered, values), nil
}
