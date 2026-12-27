// Workspace provision/delete + the agent config seed: the
// per-workspace state family.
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

// LockWorkspaceChanges keeps workspace edits and template replacement
// mutually exclusive from the initial state read through the last save.
func LockWorkspaceChanges(env *Env, id string) (func(), error) {
	unlock, err := state.TryAcquireFileLock(filepath.Join(env.SandboxDir(id), ".template-update.lock"))
	if err != nil {
		return nil, fmt.Errorf("lock sandbox %q for workspace changes: %w", id, err)
	}
	if unlock == nil {
		return nil, fmt.Errorf("a workspace change or template update is in progress for %q", id)
	}
	return unlock, nil
}

// The publisher owns the agent account, including its private node state
// and loopback forward. This reservation survives policy and VM changes.
func checkAgentWorkspace(st *state.State) error {
	if binding := st.Config.Tailnet; binding != nil {
		return fmt.Errorf("sandbox %q is a dedicated publisher, use asb harness %s", st.ID, binding.Harness)
	}
	return nil
}

func loadMutableWorkspace(store *state.Store) (*state.State, error) {
	st, err := store.Load()
	if err != nil {
		return nil, err
	}
	if err := checkAgentWorkspace(st); err != nil {
		return nil, err
	}
	return st, nil
}

// WorkspaceNew provisions a workspace (mkdir + agent-home + implicit repo +
// config seed; install+health deferred to the first vm run) and records it.
func WorkspaceNew(ctx context.Context, env *Env, id, name, agent string, hostPath *string) error {
	unlock, err := LockWorkspaceChanges(env, id)
	if err != nil {
		return err
	}
	defer unlock()
	store := state.NewStore(env.SandboxDir(id))
	st, err := loadMutableWorkspace(store)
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
	// mkdir workspace + per-agent home (the agent home lives OUTSIDE the
	// repo tree: /data/.config/workspace/<name>/agent-home/<agent>)
	agentHome := state.AgentHomeForWorkspacePath(inVmPath, agent)
	if _, _, _, err := sb.execRoot(ctx, guest.RootBashScriptInvocation("ws-mkdir",
		fmt.Sprintf("sudo mkdir -p %s %s && sudo chown -R agent:agent %s %s",
			guest.POSIXSingleQuote(inVmPath), guest.POSIXSingleQuote(agentHome),
			guest.POSIXSingleQuote(inVmPath), guest.POSIXSingleQuote(agentHome))), 120*time.Second); err != nil {
		return fmt.Errorf("workspace mkdir: %w", err)
	}
	// implicit repo source: cwd git repo → bundle-push into inVmPath
	if syncDeps := NewSyncDeps(env, st); syncDeps != nil {
		if err := syncDeps.ProvisionWorkspaceRepo(ctx, inVmPath, hostPath); err != nil {
			return err
		}
	}
	// agent config seed into agent-home/
	if err := appSeedAgentConfig(env, agent, agentHome, sb); err != nil {
		return err
	}
	// stamp the seed hash (warm-run re-push gate)
	_, cfgHash, err := agentConfigFiles(env, agent)
	if err != nil {
		return err
	}
	// record (the config hash gates the warm re-push)
	now := time.Now().UTC().Truncate(time.Second)
	st.Workspaces = append(st.Workspaces, state.Workspace{
		Name: name, InVmPath: inVmPath, HostPath: hostPath, Agent: agent,
		CreatedAt: now,
		Agents:    map[string]state.AgentStamp{agent: {ConfigHash: cfgHash}},
	})
	return store.Save(st)
}

// WorkspaceSetAgent makes agent the workspace's default. A PURE STATE OP,
// deliberately DIAL-FREE: the agent's config seed and install ride the
// normal warm path (refreshAgentConfigs / provisionAgentForRun converge on
// the next run — the agent's stamps stay empty until then), so a STOPPED
// sandbox is fine and no guest dial can fail between the load and the save.
// (Seeding eagerly when the sandbox happens to be Ready was considered and
// rejected: it needs a GuestAdapter dial whose failure would have to either
// block the state change or save state after a failed push — the warm path
// produces the identical end state on the next run, so the eager dial buys
// nothing.) The Agents map entry is ensured only when MISSING: an
// already-provisioned agent keeps its stamps, so re-defaulting it does not
// re-provision. Unknown agents and unknown workspaces are errors.
func WorkspaceSetAgent(ctx context.Context, env *Env, id, name, agent string) error {
	unlock, err := LockWorkspaceChanges(env, id)
	if err != nil {
		return err
	}
	defer unlock()
	store := state.NewStore(env.SandboxDir(id))
	st, err := loadMutableWorkspace(store)
	if err != nil {
		return err
	}
	ws := st.WorkspaceByName(name)
	if ws == nil {
		names := make([]string, 0, len(st.Workspaces))
		for _, w := range st.Workspaces {
			names = append(names, w.Name)
		}
		return fmt.Errorf("workspace '%s' does not exist (existing: %s)", name, strings.Join(names, ", "))
	}
	if _, _, err := agents.Load(env.StateRoot, agent); err != nil {
		return err
	}
	if _, ok := ws.Agents[agent]; !ok {
		ws.SetStamp(agent, state.AgentStamp{})
	}
	ws.Agent = agent
	return store.Save(st)
}

// WorkspaceDelete removes <inVmPath> incl. agent-home + the state record
// (workspace VHDX untouched).
func WorkspaceDelete(ctx context.Context, env *Env, id, name string) error {
	unlock, err := LockWorkspaceChanges(env, id)
	if err != nil {
		return err
	}
	defer unlock()
	store := state.NewStore(env.SandboxDir(id))
	st, err := loadMutableWorkspace(store)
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
	releaseMounts, mountErr := detachWorkspaceMounts(ctx, env, id, name)
	if mountErr != nil {
		return mountErr
	}
	defer releaseMounts()
	sb := &GuestAdapter{VMName: st.VMS.Sandbox.Name, Key: loadGuestKey(env), ResolveIP: env.ResolveVMIP()}
	// the agent-home root lives OUTSIDE the repo tree: remove BOTH the
	// repo dir and the config dir — the root covers every agent's home
	// (a plain rm of InVmPath does not cover the config side).
	agentHome := ws.AgentHomeRoot()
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
	// agent's run shape references {agentHome}/settings.json (a typical Claude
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

// agentConfigFiles collects the host-side agent config seed:
// <stateRoot>/agents/<agent>/config/*. The second return is the canonical
// hash (state.AgentConfigHash — the empty seed hashes the empty canonical
// form, never "").
func agentConfigFiles(env *Env, agent string) (map[string][]byte, string, error) {
	return agentConfigFilesAt(env.StateRoot, agent)
}

// agentConfigFilesAt is agentConfigFiles for callers that carry only the
// state root (the global-agent push path).
func agentConfigFilesAt(stateRoot, agent string) (map[string][]byte, string, error) {
	_, dir, err := agents.Load(stateRoot, agent)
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
			return nil // empty config/ is legal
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
