// Store-input validation: scopes map to directories, logical
// names to files — a hostile one is a filesystem write/read/delete primitive.
// The presets (`claude`/`gh` → global scope) and the mount flow (`__smb`)
// must keep passing.
package secrets

import (
	"runtime"
	"strings"
	"testing"
)

func TestValidateScope(t *testing.T) {
	for _, ok := range []string{GlobalScope, "sbx", "My_Sandbox.1", "team-a", "...dash.9"} {
		if err := ValidateScope(ok); err != nil {
			t.Errorf("scope %q rejected: %v", ok, err)
		}
	}
	for _, bad := range []string{
		"", ".", "..", `..\..`, "../../x", "a/b", "a\\b", "_global",
		"nul", "CON", "aux", "com1", "LPT4", "has space", "x\ny",
	} {
		if err := ValidateScope(bad); err == nil {
			t.Errorf("scope %q accepted", bad)
		}
	}
	// the reserved-dir rejection names the reserved token
	if err := ValidateScope("_global"); err == nil || !strings.Contains(err.Error(), "reserved") {
		t.Errorf("_global: %v", err)
	}
}

func TestValidateLogicalName(t *testing.T) {
	for _, ok := range []string{"gh-token", "anthropic-auth-token", "__smb", "__desktop", "a.b_c-d", "9lives"} {
		if err := ValidateLogicalName(ok); err != nil {
			t.Errorf("logical %q rejected: %v", ok, err)
		}
	}
	for _, bad := range []string{
		"", ".", "..", "x.bin/../y", "a/b", `a\b`, "..\\evil",
		"nul", "Nul.json", "con", "has space", "x\ny", "x\x01y",
	} {
		if err := ValidateLogicalName(bad); err == nil {
			t.Errorf("logical %q accepted", bad)
		}
	}
}

// The store refuses traversal/reserved/device-name inputs on every operation
// (Set/Get/List/Remove) BEFORE any filesystem effect.
func TestStoreRejectsHostileScopeAndName(t *testing.T) {
	root := t.TempDir()
	if runtime.GOOS == "linux" || runtime.GOOS == "darwin" {
		// firstrun does this in production; the store itself fails
		// loudly without the keyfile.
		if _, err := EnsureAgeKey(root); err != nil {
			t.Fatal(err)
		}
	}
	s := NewStore(root)
	if err := s.Set(`..\..`, "x", NewSecret("v"), nil); err == nil {
		t.Error("Set traversal scope accepted")
	}
	if err := s.Set(GlobalScope, `..\evil`, NewSecret("v"), nil); err == nil {
		t.Error("Set traversal logical accepted")
	}
	if err := s.Set(GlobalScope, "nul", NewSecret("v"), nil); err == nil {
		t.Error("Set reserved device name accepted")
	}
	if err := s.Set("_global", "x", NewSecret("v"), nil); err == nil {
		t.Error("Set reserved internal scope accepted")
	}
	if _, err := s.Get(`..\..`, "x"); err == nil {
		t.Error("Get traversal scope accepted")
	}
	if err := s.Remove(`..\..`, "x"); err == nil {
		t.Error("Remove traversal scope accepted")
	}
	if _, err := s.List(`..\..`); err == nil {
		t.Error("List traversal scope accepted")
	}
	// a control-character value is rejected at ingest (a newline in the
	// rendered include is an injection that passes `squid -k parse`)
	if err := s.Set(GlobalScope, "newline", NewSecret("line1\nhttp_access allow all"), nil); err == nil {
		t.Error("control-char value accepted")
	}
	if err := s.Set(GlobalScope, "ok", NewSecret("plain-value"), nil); err != nil {
		t.Errorf("plain value rejected: %v", err)
	}
}
