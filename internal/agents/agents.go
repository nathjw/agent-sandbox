// Package agents: agent definitions — manifest parse/validation, token
// substitution for the run shape, config/ seed copying.
package agents

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"asb/internal/cli"
	"asb/internal/software"
)

// Manifest is agent.json: config seed + install + run + health.
type Manifest struct {
	Software *software.Spec `json:"software,omitempty"`
	Name     string         `json:"name"`
	// CLIName preserves the declared name while Name identifies the agent directory.
	CLIName string `json:"-"`
	Install string `json:"install"`
	Run     string `json:"run"`
	Health  string `json:"health"`
	// GlobalConfigHarness shares a service harness seed and persistent home.
	GlobalConfigHarness string `json:"globalConfigHarness,omitempty"`
}

// Tokens required in the run shape. The vocabulary is
// {agentHome}/{workspace}/{args}, but the normative claude manifest carries
// NO {workspace}: the launch wrapper handles cwd (`cd '{workspace}' && <run
// shape>`). {agentHome} is required ONLY when the agent's launch needs
// config files (claude's --settings); TUI-first agents (codex, opencode)
// need none and may omit it.
var runTokens = []string{}

// Load reads + validates an agent definition from
// <stateRoot>/agents/<name>/ (agent.json + optional config/).
func Load(stateRoot, name string) (*Manifest, string, error) {
	if err := cli.ValidateConfigName("agent", name); err != nil {
		return nil, "", err
	}
	dir := filepath.Join(stateRoot, "agents", name)
	raw, err := os.ReadFile(filepath.Join(dir, "agent.json"))
	if err != nil {
		if os.IsNotExist(err) {
			avail, _ := List(stateRoot)
			return nil, "", fmt.Errorf("agent %q not found in %s (available: %s)",
				name, filepath.Join(stateRoot, "agents"), strings.Join(avail, ", "))
		}
		return nil, "", err
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, "", fmt.Errorf("parse %s/agent.json: %w", dir, err)
	}
	m.CLIName = m.Name
	m.Name = name // directory name is authoritative
	if err := m.Validate(); err != nil {
		return nil, "", fmt.Errorf("agent %q: %w", name, err)
	}
	return &m, dir, nil
}

// UsesCLI identifies the underlying CLI, with the directory name as the
// fallback for definitions that omit the declared name.
func (m *Manifest) UsesCLI(name string) bool {
	cli := m.CLIName
	if cli == "" {
		cli = m.Name
	}
	return cli == name
}

// Validate enforces the agent.json contract: required run/health; token
// coverage (none enforced — {agentHome} is optional: TUI-first agents
// without config seeds omit it).
func (m *Manifest) Validate() error {
	binary := m.Name
	if m.CLIName != "" {
		binary = m.CLIName
	}
	if err := m.Software.Validate(binary); err != nil {
		return err
	}
	if m.GlobalConfigHarness != "" {
		if err := cli.ValidateConfigName("harness", m.GlobalConfigHarness); err != nil {
			return err
		}
	}
	if m.Run == "" {
		return fmt.Errorf("agent.json: run is required")
	}
	if m.Health == "" {
		return fmt.Errorf("agent.json: health is required")
	}
	for _, tok := range runTokens {
		if !strings.Contains(m.Run, tok) {
			return fmt.Errorf("agent.json: run shape missing %s token", tok)
		}
	}
	return nil
}

// RenderRun substitutes the run-shape tokens: {agentHome} (workspace's
// agent home), {workspace} (launch cwd), {args} (POSIX-quoted forwarded args;
// omitted when none). The quoting function is injected (internal/guest's
// POSIXSingleQuote — injected to avoid an import cycle).
func (m *Manifest) RenderRun(agentHome, workspace string, args []string, quote func(string) string) string {
	out := m.Run
	out = strings.ReplaceAll(out, "{agentHome}", agentHome)
	out = strings.ReplaceAll(out, "{workspace}", workspace)
	if len(args) == 0 {
		out = strings.ReplaceAll(out, " {args}", "")
		out = strings.ReplaceAll(out, "{args}", "")
	} else {
		quoted := make([]string, len(args))
		for i, a := range args {
			quoted[i] = quote(a)
		}
		out = strings.ReplaceAll(out, "{args}", strings.Join(quoted, " "))
	}
	return out
}

// List returns available agent names.
func List(stateRoot string) ([]string, error) {
	return cli.ListSubdirs(stateRoot, "agents")
}
