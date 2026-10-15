// Per-agent provisioning + launch decision pins: the pure seams of the
// provision path (effective-agent resolution, stamp-gated seed/install
// decisions, sorted refresh order, the launch inner-string shape).
package app

import (
	"context"
	"slices"
	"strings"
	"testing"

	"asb/internal/agents"
	"asb/internal/guest"
	"asb/internal/state"
)

func TestEffectiveAgent(t *testing.T) {
	ws := &state.Workspace{Name: "default", Agent: "claude"}
	if got := EffectiveAgent(ws, ""); got != "claude" {
		t.Errorf("EffectiveAgent(\"\") = %q, want the workspace default claude", got)
	}
	if got := EffectiveAgent(ws, "codex"); got != "codex" {
		t.Errorf("EffectiveAgent(codex) = %q, want the override codex", got)
	}
}

func TestProvisionStampDecisions(t *testing.T) {
	ws := &state.Workspace{Name: "default", Agent: "claude"}
	// never provisioned: seed + install both needed
	if !needsSeed(ws, "claude", "hash1") {
		t.Error("needsSeed = false for a never-stamped agent, want true")
	}
	if !needsInstall(ws, "claude", "vm-1", false) {
		t.Error("needsInstall = false for a never-stamped agent, want true")
	}
	// record the seed hash, then the install stamp: the sibling field must
	// survive each write (Workspace.SetStamp integration — the stamp map is
	// shared state between the seed and install gates)
	ws.SetStamp("claude", state.AgentStamp{ConfigHash: "hash1"})
	ws.SetStamp("claude", state.AgentStamp{ConfigHash: "hash1", InstalledVM: "vm-1"})
	if needsSeed(ws, "claude", "hash1") {
		t.Error("needsSeed = true with the matching hash stamped, want false")
	}
	if needsInstall(ws, "claude", "vm-1", false) {
		t.Error("needsInstall = true with the stamped VM matching, want false")
	}
	if got := ws.Stamp("claude").ConfigHash; got != "hash1" {
		t.Errorf("ConfigHash = %q after the install stamp, want hash1 (sibling field clobbered)", got)
	}
	// --force-agent-install overrides a matching stamp
	if !needsInstall(ws, "claude", "vm-1", true) {
		t.Error("needsInstall = false under force, want true")
	}
	// a recreate mints a new VM suffix → the stamp never matches
	if !needsInstall(ws, "claude", "vm-2", false) {
		t.Error("needsInstall = false for a new sandbox VM, want true")
	}
	// host-side seed edit → hash drift re-pushes
	if !needsSeed(ws, "claude", "hash2") {
		t.Error("needsSeed = false for a changed hash, want true")
	}
}

// The set-agent → next-run convergence for a CONFIG-LESS agent: an
// ensured-empty stamp (WorkspaceSetAgent) must still seed — the empty seed's
// hash is a real hash, so the zero stamp differs from it and the push (which
// mkdirs the per-agent home and materializes the manifest-required
// settings.json) fires instead of being gated away.
func TestNeedsSeedEnsuredEmptyStampEmptySeed(t *testing.T) {
	ws := &state.Workspace{Name: "default", Agent: "codex"}
	ws.SetStamp("claude", state.AgentStamp{}) // ensured-empty (set-agent)
	if needsSeed(ws, "claude", "") {
		t.Error("needsSeed = true for an empty-seed hash of its own, want false")
	}
	if !needsSeed(ws, "claude", state.AgentConfigHash(nil)) {
		t.Error("needsSeed = false for an ensured-empty stamp + the empty-seed hash, want true (the agent home must still be created)")
	}
}

func TestSortedAgentNames(t *testing.T) {
	ws := &state.Workspace{Name: "default", Agent: "claude", Agents: map[string]state.AgentStamp{
		"opencode": {}, "claude": {}, "codex": {},
	}}
	got := sortedAgentNames(ws.Agents)
	if want := []string{"claude", "codex", "opencode"}; !slices.Equal(got, want) {
		t.Errorf("sortedAgentNames = %v, want %v", got, want)
	}
	if got := sortedAgentNames(nil); len(got) != 0 {
		t.Errorf("sortedAgentNames(nil) = %v, want empty (a nil Agents map iterates nothing)", got)
	}
}

func TestLaunchInnerCommand(t *testing.T) {
	home := "/data/.config/workspace/default/agent-home/codex"
	inner := launchInnerCommand("codex", home, "/data/repos/proj", "codex 'do a thing'")
	want := "export CLAUDE_USER_DIR='" + home + "' ASB_AGENT_HOME='" + home + "'" +
		" ASB_AGENT_NAME='codex' && cd '/data/repos/proj' && codex 'do a thing'"
	if inner != want {
		t.Errorf("launchInnerCommand:\n got %s\nwant %s", inner, want)
	}
}

// The launch shape for a non-default agent: the per-agent home renders in
// the run shape AND both home exports, and the override agent rides
// ASB_AGENT_NAME.
func TestLaunchShapeNonDefaultAgent(t *testing.T) {
	m := &agents.Manifest{Name: "codex", Run: "claude --settings {agentHome}/settings.json {args}", Health: "codex --version"}
	agentHome := "/data/.config/workspace/w2/agent-home/codex"
	runShape := m.RenderRun(agentHome, "/data/repos/w2", []string{"-p", "hi"}, guest.POSIXSingleQuote)
	inner := launchInnerCommand("codex", agentHome, "/data/repos/w2", runShape)
	for _, want := range []string{
		"CLAUDE_USER_DIR='" + agentHome + "'",
		"ASB_AGENT_HOME='" + agentHome + "'",
		"ASB_AGENT_NAME='codex'",
		"cd '/data/repos/w2' &&",
		"claude --settings " + agentHome + "/settings.json " +
			guest.POSIXSingleQuote("-p") + " " + guest.POSIXSingleQuote("hi"),
	} {
		if !strings.Contains(inner, want) {
			t.Errorf("launch inner missing %q:\n%s", want, inner)
		}
	}
}

// refreshAgentConfigs converges EVERY agent in EVERY workspace's map, and a
// nil error here proves no guest dial fired: every stamp matches the live
// hash (skip), and the stale-record agent (manifest deleted from the state
// root) is warned about and skipped, not fatal. A wrong gate or a map
// iteration that misses an agent would push → the GuestAdapter dials → the
// exec fails → the verb errors.
func TestRefreshAgentConfigsSkipsConvergedAndStale(t *testing.T) {
	root := t.TempDir()
	seedAgentDir(t, root, "claude") // manifest only; no config/ → the empty-seed hash
	emptySeed := state.AgentConfigHash(nil)
	flow := &RunFlow{Env: &Env{StateRoot: root}}
	st := &state.State{
		SchemaVersion: state.SchemaVersion,
		ID:            "sbx",
		VMS:           &state.VMS{Sandbox: state.VMRef{Name: "asb-sbx-sb-ab12cd"}},
		Workspaces: []state.Workspace{
			{Name: "default", Agent: "claude", Agents: map[string]state.AgentStamp{
				"claude": {ConfigHash: emptySeed}, // converged → skip
				"ghost":  {},                      // stale record (manifest gone) → warn + skip
			}},
			{Name: "w2", Agent: "claude", Agents: map[string]state.AgentStamp{
				// same agent in a SECOND workspace: the file cache must
				// serve it and the hash must still match → skip
				"claude": {ConfigHash: emptySeed},
			}},
		},
	}
	if err := flow.refreshAgentConfigs(context.Background(), st); err != nil {
		t.Fatalf("refreshAgentConfigs: %v (a converged set must not dial)", err)
	}
	// skips stamp nothing: the map entries are untouched
	if got := st.Workspaces[0].Stamp("claude"); got.ConfigHash != emptySeed {
		t.Errorf("claude stamp mutated by the skip path: %+v", got)
	}
	if got := st.Workspaces[0].Stamp("ghost"); got != (state.AgentStamp{}) {
		t.Errorf("ghost stamp written on the skip path: %+v", got)
	}
}
