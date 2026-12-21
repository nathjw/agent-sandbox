package app

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"asb/internal/state"
	"asb/internal/testconfig"
)

func TestSoftwareSelection(t *testing.T) {
	root := t.TempDir()
	write := func(path, body string) {
		t.Helper()
		path = filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, a := range []string{"claude", "octopus", "claudelocal"} {
		write("agents/"+a+"/agent.json", testconfig.Claude)
	}
	write("agents/codex/agent.json", testconfig.Codex)
	write("agents/dsh/agent.json", strings.Replace(testconfig.DSH, `"serve":`, `"globalConfigHarness":"dsh","run":`, 1))
	write("harnesses/dsh/harness.json", testconfig.DSH)
	for _, a := range []string{"octopus", "claudelocal"} {
		write("profiles/"+a+"/profile.json", fmt.Sprintf(`{"distro":"ubuntu","globalAgents":{"claude":"%s","dsh":"dsh"}}`, a))
		write("profiles/"+a+"/ports.json", "{}")
	}
	st := &state.State{Workspaces: []state.Workspace{{Agent: "claude", Agents: map[string]state.AgentStamp{"dsh": {InstalledVM: "old"}}}}}
	targets := func(sel SoftwareSelection) []softwareTarget {
		t.Helper()
		got, err := softwareTargets(root, st, sel)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	for _, a := range []string{"octopus", "claudelocal"} {
		st.Config.ProfileName = a
		list := targets(SoftwareSelection{})
		if len(list) != 2 || list[0].Err != nil || list[1].Err != nil || !reflect.DeepEqual(list[0].Names, []string{"agent claude", "agent " + a}) || !reflect.DeepEqual(list[1].Names, []string{"agent dsh", "harness dsh"}) {
			t.Fatalf("%s: %+v", a, list)
		}
		write("agents/"+a+"/config/settings.json", `{"model":"different"}`)
		if !reflect.DeepEqual(list, targets(SoftwareSelection{})) {
			t.Fatal("config-only change affected software")
		}
		for _, sel := range []SoftwareSelection{{Agent: "claude"}, {Agent: a}, {Harness: "dsh"}, {Agent: "dsh"}} {
			if got := targets(sel); len(got) != 1 || len(got[0].Names) != 2 {
				t.Fatalf("%+v: %+v", sel, got)
			}
		}
	}
	write("agents/claude/agent.json", strings.Replace(testconfig.Claude, `"desired": "latest"`, `"desired": "latest", "pinned": true`, 1))
	if got := targets(SoftwareSelection{Agent: "claudelocal"})[0]; got.Err != nil || !got.Spec.Pinned {
		t.Fatalf("alias hold lost: %+v", got)
	}
	write("harnesses/custom/harness.json", `{"serve":"custom start"}`)
	if got := targets(SoftwareSelection{Harness: "custom"})[0]; got.Err != nil || got.Spec != nil {
		t.Fatalf("custom harness is unsupported: %+v", got)
	}
	write("agents/claude/agent.json", strings.Replace(testconfig.Claude, `"desired": "latest"`, `"desired": "1.2.3"`, 1))
	if targets(SoftwareSelection{Agent: "claude"})[0].Err == nil {
		t.Fatal("ignored conflicting alias policy")
	}
	if got := targets(SoftwareSelection{Agent: "codex"}); len(got) != 1 || got[0].Spec.Executable != "codex" {
		t.Fatal(got)
	}
}

func TestExplicitToolCheckPreservesRegistryError(t *testing.T) {
	for _, sel := range []SoftwareSelection{{Agent: "codex"}, {Harness: "dsh"}} {
		p := SoftwarePlan{selection: sel}
		unavailable := fmt.Errorf("version unavailable (check npm package and gateway policy)")
		p.planTool(toolStatus{Installed: "1.0.0", Action: "unmanaged executable or PATH override", Error: unavailable.Error()}, unavailable)
		if p.Err != unavailable || p.Ready() {
			t.Errorf("%+v: %v", sel, p.Err)
		}
	}
}

func TestNativeClaudePlan(t *testing.T) {
	p := SoftwarePlan{selection: SoftwareSelection{Agent: "claude"}, Source: "npm:@anthropic-ai/claude-code@latest"}
	status := toolStatus{Installed: "2.1.332", Available: "2.1.353", Native: true, Checksum: strings.Repeat("a", 64), Action: "update"}
	p.planTool(status, nil)
	if !p.Ready() || p.Source != "Claude native installer" || p.Restart != "next launch" {
		t.Fatalf("native update unavailable: %+v", p)
	}
	approval := SoftwarePlanID("test", []SoftwarePlan{p})
	status.Checksum = strings.Repeat("b", 64)
	p.planTool(status, nil)
	if approval == SoftwarePlanID("test", []SoftwarePlan{p}) {
		t.Fatal("approval survives a changed native release checksum")
	}
	status.Available = "2.1.330"
	p.planTool(status, nil)
	if p.Ready() || p.Err == nil || !strings.Contains(p.Err.Error(), "downgrade") {
		t.Fatalf("native downgrade allowed: %+v", p)
	}
}
