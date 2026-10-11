// Workspace provision/delete (§12) + the agent config seed (§13): the
// per-workspace state family. Split from verbs.go (was a 10-concern god file).
package app

import (
	"asb/internal/agents"
	"asb/internal/guest"
	"asb/internal/state"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ---- workspace new / delete (§12 provision procedure) ----

// WorkspaceNew provisions a workspace (mkdir + agent-home + implicit repo +
// config seed; install+health deferred to the first vm run) and records it.
func WorkspaceNew(ctx context.Context, env *Env, id, name, agent string, hostPath *string) error {
	store := state.NewStore(env.SandboxDir(id))
	st, err := store.Load()
	if err != nil {
		return err
	}
	if st.WorkspaceByName(name) != nil {
		return fmt.Errorf("workspace '%s' already exists", name)
	}
	if _, _, err := agents.Load(env.StateRoot, agent); err != nil {
		return err
	}
	if st.Status != state.StatusReady {
		return fmt.Errorf("sandbox '%s' is %s — workspace provisioning needs a Ready sandbox", id, st.Status)
	}
	inVmPath := "/data/workspace/" + name
	sb := &GuestAdapter{VMName: st.VMS.Sandbox.Name, Key: loadGuestKey(env), ResolveIP: env.ResolveVMIP()}
	// mkdir workspace + agent-home (agent-home lives OUTSIDE the repo tree
	// now: /data/.config/workspace/<name>/agent-home, §01/§13)
	agentHome := state.AgentHomeForWorkspacePath(inVmPath)
	if _, _, _, err := sb.execRoot(ctx, guest.RootBashScriptInvocation("ws-mkdir",
		fmt.Sprintf("sudo mkdir -p %s %s && sudo chown -R agent:agent %s %s",
			guest.POSIXSingleQuote(inVmPath), guest.POSIXSingleQuote(agentHome),
			guest.POSIXSingleQuote(inVmPath), guest.POSIXSingleQuote(agentHome))), 120*time.Second); err != nil {
		return fmt.Errorf("workspace mkdir: %w", err)
	}
	// implicit repo source: cwd git repo → bundle-push into inVmPath (§12)
	if syncDeps := NewSyncDeps(env, st); syncDeps != nil {
		if err := syncDeps.ProvisionWorkspaceRepo(ctx, inVmPath, hostPath); err != nil {
			return err
		}
	}
	// agent config seed into agent-home/
	if err := appSeedAgentConfig(env, agent, agentHome, sb); err != nil {
		return err
	}
	// stamp the seed hash (warm-run re-push gate, §11)
	_, cfgHash, err := agentConfigFiles(env, agent)
	if err != nil {
		return err
	}
	// record (§12 tuple; agentConfigHash gates the warm re-push)
	now := time.Now().UTC().Truncate(time.Second)
	st.Workspaces = append(st.Workspaces, state.Workspace{
		Name: name, InVmPath: inVmPath, HostPath: hostPath, Agent: agent,
		CreatedAt: now, AgentConfigHash: cfgHash,
	})
	return store.Save(st)
}

// WorkspaceDelete removes <inVmPath> incl. agent-home + the state record
// (workspace VHDX untouched; §15).
func WorkspaceDelete(ctx context.Context, env *Env, id, name string) error {
	store := state.NewStore(env.SandboxDir(id))
	st, err := store.Load()
	if err != nil {
		return err
	}
	ws := st.WorkspaceByName(name)
	if ws == nil {
		return fmt.Errorf("workspace '%s' does not exist", name)
	}
	if name == "default" {
		return fmt.Errorf("workspace 'default' cannot be deleted (the sandbox's anchor)")
	}
	sb := &GuestAdapter{VMName: st.VMS.Sandbox.Name, Key: loadGuestKey(env), ResolveIP: env.ResolveVMIP()}
	// agent-home lives OUTSIDE the repo tree (§01): remove BOTH the repo
	// dir and the agent-home config dir (a plain rm of InVmPath no longer
	// covers the config side).
	agentHome := ws.AgentHomePath()
	if _, _, _, err := sb.execRoot(ctx, guest.RootBashScriptInvocation("ws-rm",
		fmt.Sprintf("sudo rm -rf %s %s",
			guest.POSIXSingleQuote(ws.InVmPath), guest.POSIXSingleQuote(agentHome))), 60*time.Second); err != nil {
		return fmt.Errorf("workspace removal: %w", err)
	}
	// drop the record
	var kept []state.Workspace
	for _, w := range st.Workspaces {
		if w.Name != name {
			kept = append(kept, w)
		}
	}
	st.Workspaces = kept
	return store.Save(st)
}

// appSeedAgentConfig seeds the agent config/ into the workspace agent home.
func appSeedAgentConfig(env *Env, agent, agentHome string, sb *GuestAdapter) error {
	files, _, err := agentConfigFiles(env, agent)
	if err != nil {
		return err
	}
	for name, raw := range files {
		if err := sb.pushText(context.Background(), raw, agentHome+"/"+name, "0644", "agent:agent"); err != nil {
			return err
		}
	}
	// ensure the agent-home dir exists even with an empty config; when the
	// agent's run shape references {agentHome}/settings.json (the seeded claude
	// manifest), materialize a minimal settings.json so the launch works.
	if _, _, _, err := sb.execRoot(context.Background(), guest.RootBashScriptInvocation("agent-home",
		fmt.Sprintf("sudo mkdir -p %s && sudo chown agent:agent %s",
			guest.POSIXSingleQuote(agentHome), guest.POSIXSingleQuote(agentHome))), 120*time.Second); err != nil {
		return err
	}
	if _, ok := files["settings.json"]; !ok {
		m := manifestRunShapeRefersSettings(agent)
		if strings.Contains(m, "settings.json") {
			minimal := "{\n  \"includeCoAuthoredBy\": false\n}\n"
			if err := sb.pushText(context.Background(), []byte(minimal), agentHome+"/settings.json", "0644", "agent:agent"); err != nil {
				return err
			}
		}
	}
	return nil
}

// agentConfigFiles collects the host-side agent config seed (§13):
// <stateRoot>/agents/<agent>/config/* (top-level files only). The second
// return is the canonical hash (state.AgentConfigHash; "" = empty seed).
func agentConfigFiles(env *Env, agent string) (map[string][]byte, string, error) {
	_, dir, err := agents.Load(env.StateRoot, agent)
	if err != nil {
		return nil, "", err
	}
	files := map[string][]byte{}
	if err := collectConfigFiles(filepath.Join(dir, "config"), "", files); err != nil {
		return nil, "", err
	}
	return files, state.AgentConfigHash(files), nil
}

// collectConfigFiles walks a seed sub-tree into files (relative "/"-paths as
// keys; nested dirs preserved). The one-level walk keeps a flat layout the
// launch shapes already target (agent-home/<name>); deeper nesting rides for
// plugin trees (e.g. opencode plugins/<name>.tsx).
func collectConfigFiles(root, prefix string, files map[string][]byte) error {
	entries, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) && prefix == "" {
			return nil // empty config/ is legal (§23)
		}
		return err
	}
	for _, e := range entries {
		rel := e.Name()
		if prefix != "" {
			rel = prefix + "/" + e.Name()
		}
		if e.IsDir() {
			if err := collectConfigFiles(filepath.Join(root, e.Name()), rel, files); err != nil {
				return err
			}
			continue
		}
		raw, err := os.ReadFile(filepath.Join(root, e.Name()))
		if err != nil {
			return err
		}
		files[rel] = raw
	}
	return nil
}
