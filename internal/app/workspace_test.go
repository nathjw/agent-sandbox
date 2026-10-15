// WorkspaceSetAgent: the pure state op (dial-free default swap) — the
// default swap + save round-trip, stamp preservation, and the error paths.
package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"asb/internal/state"
)

// seedAgentDir writes a minimal valid agent manifest (agents.Load needs
// run + health) so WorkspaceSetAgent's validation passes.
func seedAgentDir(t *testing.T, root, name string) {
	t.Helper()
	dir := filepath.Join(root, "agents", name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := `{"name": "` + name + `", "run": "` + name + ` {args}", "health": "` + name + ` --version"}`
	if err := os.WriteFile(filepath.Join(dir, "agent.json"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
}

// seedWorkspaceState persists a fixture sandbox with two workspaces: the
// default on claude (provisioned, stamped) and w2 (never provisioned).
func seedWorkspaceState(t *testing.T, root string) {
	t.Helper()
	st := &state.State{
		SchemaVersion: state.SchemaVersion,
		ID:            "sbx",
		Status:        state.StatusReady,
		Workspaces: []state.Workspace{
			{Name: "default", InVmPath: "/data/workspace/default", Agent: "claude",
				Agents: map[string]state.AgentStamp{"claude": {ConfigHash: "h1", InstalledVM: "vm-1"}}},
			{Name: "w2", InVmPath: "/data/workspace/w2", Agent: "claude"},
		},
	}
	if err := state.NewStore(filepath.Join(root, "sandboxes", "sbx")).Save(st); err != nil {
		t.Fatal(err)
	}
}

func TestWorkspaceSetAgentSwapsDefault(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	env := &Env{StateRoot: root}
	seedAgentDir(t, root, "codex")
	seedWorkspaceState(t, root)

	if err := WorkspaceSetAgent(ctx, env, "sbx", "default", "codex"); err != nil {
		t.Fatalf("WorkspaceSetAgent: %v", err)
	}
	loaded, err := state.NewStore(env.SandboxDir("sbx")).Load()
	if err != nil {
		t.Fatal(err)
	}
	ws := loaded.WorkspaceByName("default")
	if ws.Agent != "codex" {
		t.Errorf("default agent = %q, want codex", ws.Agent)
	}
	// the map entry was ensured with empty stamps (the warm path provisions
	// from scratch on the next run) ...
	if ws.Stamp("codex") != (state.AgentStamp{}) {
		t.Errorf("codex stamp = %+v, want the zero value", ws.Stamp("codex"))
	}
	// ... and the previous default's stamps survived untouched
	if got := ws.Stamp("claude"); got != (state.AgentStamp{ConfigHash: "h1", InstalledVM: "vm-1"}) {
		t.Errorf("claude stamp clobbered: %+v", got)
	}
	// the other workspace is untouched
	if got := loaded.WorkspaceByName("w2"); got.Agent != "claude" || got.Stamp("codex") != (state.AgentStamp{}) {
		t.Errorf("w2 mutated: agent=%q stamp=%+v", got.Agent, got.Stamp("codex"))
	}
}

// An already-provisioned agent keeps its stamps when it becomes the default
// (re-defaulting must not re-provision on the next run).
func TestWorkspaceSetAgentKeepsPriorStamps(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	env := &Env{StateRoot: root}
	seedAgentDir(t, root, "codex")
	st := &state.State{
		SchemaVersion: state.SchemaVersion,
		ID:            "sbx",
		Status:        state.StatusReady,
		Workspaces: []state.Workspace{
			{Name: "default", Agent: "claude", Agents: map[string]state.AgentStamp{
				"claude": {ConfigHash: "h1"},
				"codex":  {ConfigHash: "h2", InstalledVM: "vm-1"},
			}},
		},
	}
	if err := state.NewStore(env.SandboxDir("sbx")).Save(st); err != nil {
		t.Fatal(err)
	}
	if err := WorkspaceSetAgent(ctx, env, "sbx", "default", "codex"); err != nil {
		t.Fatal(err)
	}
	loaded, err := state.NewStore(env.SandboxDir("sbx")).Load()
	if err != nil {
		t.Fatal(err)
	}
	got := loaded.WorkspaceByName("default").Stamp("codex")
	if got != (state.AgentStamp{ConfigHash: "h2", InstalledVM: "vm-1"}) {
		t.Errorf("codex stamps not preserved: %+v", got)
	}
}

// Unknown workspaces and unknown agents are errors: the workspace error
// lists the existing names, the agent error lists the available agents,
// and a missing sandbox state fails loudly.
func TestWorkspaceSetAgentErrors(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	env := &Env{StateRoot: root}
	seedAgentDir(t, root, "claude")
	seedWorkspaceState(t, root)

	err := WorkspaceSetAgent(ctx, env, "sbx", "nope", "claude")
	if err == nil {
		t.Fatal("unknown workspace: want an error")
	}
	if !strings.Contains(err.Error(), "nope") || !strings.Contains(err.Error(), "default") {
		t.Errorf("unknown-workspace error should name the workspace + the existing ones: %v", err)
	}

	err = WorkspaceSetAgent(ctx, env, "sbx", "default", "codex")
	if err == nil {
		t.Fatal("unknown agent: want an error")
	}
	if !strings.Contains(err.Error(), "available") {
		t.Errorf("unknown-agent error should list the available agents: %v", err)
	}

	if err := WorkspaceSetAgent(ctx, env, "ghost", "default", "claude"); err == nil {
		t.Error("missing sandbox state: want an error")
	}
}
