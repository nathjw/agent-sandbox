package app

import (
	"strings"
	"testing"
)

// The migration script must: move old→new when the new tree is empty; back
// the old dir aside when the new one has content; and never touch a symlinked
// or absent old dir. Generated with POSIX single quotes (guest-side safety).
func TestAgentHomeMigrationScript(t *testing.T) {
	s := agentHomeMigrationScript("/data/workspace/default/agent-home", "/data/.config/workspace/default/agent-home")
	for _, want := range []string{
		"'/data/workspace/default/agent-home'",
		"'/data/.config/workspace/default/agent-home'",
		"ls -A", "mv", "rootfs-backup-",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("script missing %q:\n%s", want, s)
		}
	}
	// the date +%%s must survive fmt (one literal %s in the output)
	if !strings.Contains(s, "date +%s") {
		t.Errorf("date +%%s mangled by fmt:\n%s", s)
	}
}
