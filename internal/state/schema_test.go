package state

import "testing"

// Stamp reads on a nil map return the zero value; SetStamp initializes the
// map on first write and preserves sibling stamps.
func TestStampNilMapSafety(t *testing.T) {
	ws := Workspace{Name: "w", Agent: "claude"}
	if s := ws.Stamp("claude"); s != (AgentStamp{}) {
		t.Fatalf("nil-map stamp = %+v, want zero", s)
	}
	ws.SetStamp("claude", AgentStamp{ConfigHash: "h"})
	if ws.Agents == nil || ws.Agents["claude"].ConfigHash != "h" {
		t.Fatalf("SetStamp did not initialize the map: %+v", ws.Agents)
	}
	ws.SetStamp("codex", AgentStamp{InstalledVM: "vm"})
	if ws.Stamp("claude") != (AgentStamp{ConfigHash: "h"}) || ws.Stamp("codex").InstalledVM != "vm" {
		t.Fatalf("stamps clobbered: %+v", ws.Agents)
	}
	if s := ws.Stamp("never"); s != (AgentStamp{}) {
		t.Fatalf("unknown agent = %+v, want zero", s)
	}
}

func TestAgentHomePaths(t *testing.T) {
	ws := Workspace{Name: "feature-x", InVmPath: "/data/workspace/feature-x"}
	if got, want := ws.AgentHomePath("claude"), "/data/.config/workspace/feature-x/agent-home/claude"; got != want {
		t.Errorf("AgentHomePath = %q, want %q", got, want)
	}
	if got, want := ws.AgentHomeRoot(), "/data/.config/workspace/feature-x/agent-home"; got != want {
		t.Errorf("AgentHomeRoot = %q, want %q", got, want)
	}
	// path-derived variant: the workspace NAME is the path basename
	if got, want := AgentHomeForWorkspacePath("/data/workspace/feature-x/", "codex"), "/data/.config/workspace/feature-x/agent-home/codex"; got != want {
		t.Errorf("AgentHomeForWorkspacePath = %q, want %q", got, want)
	}
}
