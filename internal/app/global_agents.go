package app

// Global agent config: a profile maps each CLI harness name to one agent
// definition whose config seed is copied into that CLI's default global
// directory inside the sandbox. The mapping is harness-independent — any
// process that launches the CLI (Orchestrator, a shell, an IDE) reads the
// same files. Workspace-bound agent homes are untouched.

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"asb/internal/agents"
	"asb/internal/harnesses"
	"asb/internal/state"
)

// globalAgentDestinations maps the CLI name (the agent.json "name" field) to
// the CLI's default config directory inside the guest. The guest user is the
// template's `agent` user on every sandbox.
var globalAgentDestinations = map[string]string{
	"claude":   "/home/agent/.claude",
	"opencode": "/home/agent/.config/opencode",
	"codex":    "/home/agent/.codex",
	"dsh":      "/home/agent/.dsh",
}

// globalAgentTarget is one resolved CLI→agent→destination triple.
type globalAgentTarget struct {
	CLI            string
	Agent          string
	Dest           string
	Files          map[string][]byte
	PersistentHome string
}

// globalAgentPlan validates a profile's CLI→agent mapping and reads every
// referenced agent definition's config seed. The mapping key is the CLI name;
// the agent's raw agent.json "name" must match it, so `claude: octopus` is
// legal while `claude: opencode` is not. The returned hash gates the warm-run
// re-push (mapping or any referenced config changing).
func globalAgentPlan(stateRoot string, mapping map[string]string) ([]globalAgentTarget, string, error) {
	if len(mapping) == 0 {
		return nil, "", nil
	}
	clis := make([]string, 0, len(mapping))
	for cliName := range mapping {
		clis = append(clis, cliName)
	}
	sort.Strings(clis)
	targets := make([]globalAgentTarget, 0, len(clis))
	hashes := make(map[string]string, len(clis))
	for _, cliName := range clis {
		dest, ok := globalAgentDestinations[cliName]
		if !ok {
			return nil, "", fmt.Errorf("globalAgents[%q]: unsupported CLI harness (supported: claude, opencode, codex, dsh)", cliName)
		}
		agent := mapping[cliName]
		definition, dir, err := agents.Load(stateRoot, agent)
		if err != nil {
			return nil, "", fmt.Errorf("globalAgents[%q]: %w", cliName, err)
		}
		// agents.Load makes the directory name authoritative; the raw
		// agent.json name is the CLI identity the mapping keys on.
		raw, err := os.ReadFile(filepath.Join(dir, "agent.json"))
		if err != nil {
			return nil, "", fmt.Errorf("globalAgents[%q]: read %s/agent.json: %w", cliName, dir, err)
		}
		var manifest struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(raw, &manifest); err != nil {
			return nil, "", fmt.Errorf("globalAgents[%q]: parse %s/agent.json: %w", cliName, dir, err)
		}
		if manifest.Name != cliName {
			return nil, "", fmt.Errorf("globalAgents[%q] references agent %q, whose agent.json name is %q", cliName, agent, manifest.Name)
		}
		files, hash, err := agentConfigFilesAt(stateRoot, agent)
		if err != nil {
			return nil, "", fmt.Errorf("globalAgents[%q] agent %q config: %w", cliName, agent, err)
		}
		target := globalAgentTarget{CLI: cliName, Agent: agent, Dest: dest, Files: files}
		if source := definition.GlobalConfigHarness; source != "" {
			if len(files) != 0 {
				return nil, "", fmt.Errorf("globalAgents[%q]: config and globalConfigHarness are mutually exclusive", cliName)
			}
			harness, _, err := harnesses.Load(stateRoot, source)
			if err != nil {
				return nil, "", fmt.Errorf("globalAgents[%q]: %w", cliName, err)
			}
			home := harness.Home
			if !strings.HasPrefix(home, "/data/.config/harness/") || path.Clean(home) != home || strings.ContainsAny(home, "\x00\r\n") {
				return nil, "", fmt.Errorf("globalAgents[%q]: harness home must be a canonical directory under /data/.config/harness/", cliName)
			}
			if err := collectConfigFiles(harnesses.ConfigDir(stateRoot, source), "", files); err != nil {
				return nil, "", err
			}
			target.PersistentHome = home
			sum := sha256.Sum256([]byte(source + "\x00" + home + "\x00" + state.AgentConfigHash(files)))
			hash = fmt.Sprintf("%x", sum)
		}
		targets = append(targets, target)
		hashes[cliName] = hash
	}
	return targets, state.GlobalAgentsHash(mapping, hashes), nil
}

// pushGlobalAgentTargets writes each target's config files to its CLI default
// directory as agent:agent. `.env` rides 0600 (credentials), everything else
// 0644. The destination may hold CLI-owned auth/state; only the seed's files
// are overwritten, never deleted.
func pushGlobalAgentTargets(ctx context.Context, sb *GuestAdapter, targets []globalAgentTarget) error {
	for _, t := range targets {
		if _, err := bindGlobalAgentHome(ctx, sb, t); err != nil {
			return err
		}
		destination := t.Dest
		if t.PersistentHome != "" {
			destination = t.PersistentHome
		}
		names := make([]string, 0, len(t.Files))
		for rel := range t.Files {
			names = append(names, rel)
		}
		sort.Strings(names)
		for _, rel := range names {
			mode := "0644"
			if filepath.Base(rel) == ".env" {
				mode = "0600"
			}
			if err := sb.pushText(ctx, t.Files[rel], destination+"/"+rel, mode, "agent:agent"); err != nil {
				return fmt.Errorf("global agent %s (%s) push %s: %w", t.CLI, t.Agent, rel, err)
			}
		}
		Logf("global-agents cli=%s agent=%s files=%d dest=%s", t.CLI, t.Agent, len(names), t.Dest)
	}
	return nil
}

// pushGlobalAgents resolves the mapping, pushes every referenced agent's
// config seed, and returns the gate hash. An empty mapping is a no-op.
func pushGlobalAgents(ctx context.Context, sb *GuestAdapter, stateRoot string, mapping map[string]string) (string, error) {
	targets, hash, err := globalAgentPlan(stateRoot, mapping)
	if err != nil {
		return "", err
	}
	if len(targets) == 0 {
		return "", nil
	}
	if err := pushGlobalAgentTargets(ctx, sb, targets); err != nil {
		return "", err
	}
	return hash, nil
}
