package app

import (
	"strings"
	"testing"
)

// The migration script must: move old→new wholesale when the new tree is
// empty; selectively MERGE when the new one has content (state dirs arrive,
// already-reseeded files stay); and never touch a symlinked or absent old
// dir. Generated with POSIX single quotes (guest-side safety).
func TestAgentHomeMigrationScript(t *testing.T) {
	s := agentHomeMigrationScript("/data/workspace/default/agent-home", "/data/.config/workspace/default/agent-home")
	for _, want := range []string{
		"'/data/workspace/default/agent-home'",
		"'/data/.config/workspace/default/agent-home'",
		"ls -A", "mv", "basename", "rm -rf",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("script missing %q:\n%s", want, s)
		}
	}
}
