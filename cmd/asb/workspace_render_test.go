// Workspace rendering pins: the agent-set cell in `workspace list` and the
// `asb list --json` workspaces shape (default agent + the full sorted set).
package main

import (
	"encoding/json"
	"testing"

	"asb/internal/state"
)

// agentSetCell: the bare default when the workspace has one agent; the
// default plus a sorted "(also: …)" tail when it has more.
func TestAgentSetCell(t *testing.T) {
	solo := &state.Workspace{Name: "default", Agent: "claude",
		Agents: map[string]state.AgentStamp{"claude": {}}}
	if got := agentSetCell(solo); got != "claude" {
		t.Errorf("agentSetCell(solo) = %q, want claude", got)
	}
	multi := &state.Workspace{Name: "default", Agent: "claude", Agents: map[string]state.AgentStamp{
		"opencode": {}, "claude": {}, "codex": {},
	}}
	if got := agentSetCell(multi); got != "claude (also: codex, opencode)" {
		t.Errorf("agentSetCell(multi) = %q, want %q", got, "claude (also: codex, opencode)")
	}
	// a nil map (never provisioned) renders the bare default
	nilMap := &state.Workspace{Name: "w2", Agent: "codex"}
	if got := agentSetCell(nilMap); got != "codex" {
		t.Errorf("agentSetCell(nil map) = %q, want codex", got)
	}
}

// listWorkspace keeps the `agent` default AND carries the full sorted
// `agents` set (the e2e harness reads state.json directly; this JSON shape
// is additive for `asb list --json` consumers).
func TestListWorkspaceJSONAgentsSorted(t *testing.T) {
	w := state.Workspace{Name: "default", Agent: "claude", Agents: map[string]state.AgentStamp{
		"opencode": {}, "claude": {}, "codex": {},
	}}
	e := listWorkspace{Name: w.Name, HostPath: w.HostPath, Agent: w.Agent, Agents: sortedAgentSet(&w)}
	raw, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"name":"default","hostPath":null,"agent":"claude","agents":["claude","codex","opencode"]}`
	if string(raw) != want {
		t.Errorf("listWorkspace JSON = %s, want %s", raw, want)
	}
}
