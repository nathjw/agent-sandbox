// AgentConfigHash pins: the empty seed hashes the empty canonical form
// (never "") so a zero/absent stamp always differs from it, and the hash is
// deterministic over file names + contents.
package state

import "testing"

func TestAgentConfigHashEmptySeed(t *testing.T) {
	// nil and empty maps are the same seed: a REAL hash (sha256 of the
	// empty canonical form) — a zero stamp ("") must always differ from it
	// so config-less agents still seed once (mkdir + manifest-required
	// files ride the push).
	empty := "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	if got := AgentConfigHash(nil); got != empty {
		t.Errorf("AgentConfigHash(nil) = %q, want %q", got, empty)
	}
	if got := AgentConfigHash(map[string][]byte{}); got != empty {
		t.Errorf("AgentConfigHash(empty) = %q, want %q", got, empty)
	}
}

func TestAgentConfigHashDeterministic(t *testing.T) {
	seed := map[string][]byte{"settings.json": []byte("{}"), "a.txt": []byte("x")}
	if got, want := AgentConfigHash(seed), AgentConfigHash(map[string][]byte{
		"a.txt":         []byte("x"),
		"settings.json": []byte("{}"),
	}); got != want {
		t.Errorf("hash not key-order independent: %q vs %q", got, want)
	}
	if got := AgentConfigHash(seed); got == AgentConfigHash(nil) {
		t.Error("a non-empty seed hashes to the empty-seed hash")
	}
	seed["settings.json"] = []byte("{}\n")
	if got, want := AgentConfigHash(seed), AgentConfigHash(map[string][]byte{
		"a.txt":         []byte("x"),
		"settings.json": []byte("{}"),
	}); got == want {
		t.Error("a content edit did not move the hash")
	}
}
