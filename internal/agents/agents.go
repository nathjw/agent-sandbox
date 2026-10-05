// Package agents: agent definitions (§13) — manifest parse/validation, token
// substitution for the run shape, config/ seed copying, first-install seeds.
package agents

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Manifest is agent.json (§13): config seed + install + run + health.
type Manifest struct {
	Name    string `json:"name"`
	Install string `json:"install"`
	Run     string `json:"run"`
	Health  string `json:"health"`
}

// Required tokens in the run shape. §22 names {agentHome}/{workspace}/{args},
// but §23's normative claude manifest carries NO {workspace}: the launch
// wrapper handles cwd (`cd '{workspace}' && <run shape>`, §11). {agentHome}
// is required ONLY when the agent's launch needs config files (claude's
// --settings); TUI-first agents (codex, opencode) need none and may omit it.
var runTokens = []string{}

// Load reads + validates an agent definition from
// <stateRoot>/agents/<name>/ (agent.json + optional config/).
func Load(stateRoot, name string) (*Manifest, string, error) {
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
	m.Name = name // directory name is authoritative
	if err := m.Validate(); err != nil {
		return nil, "", fmt.Errorf("agent %q: %w", name, err)
	}
	return &m, dir, nil
}

// Validate enforces §13: required run/health; token coverage (none enforced —
// {agentHome} is optional: TUI-first agents without config seeds omit it).
func (m *Manifest) Validate() error {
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

// RenderRun substitutes the run-shape tokens (§13): {agentHome} (workspace's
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
	entries, err := os.ReadDir(filepath.Join(stateRoot, "agents"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			out = append(out, e.Name())
		}
	}
	return out, nil
}

// ---- first-install seeds (§23; content-addressed-if-absent, never overwrite) ----

// SeededManifest is the EXACT claude agent.json content (§23).
const SeededManifest = `{
  "name": "claude",
  "install": "claude --version >/dev/null 2>&1 || curl -fsSL https://claude.ai/install.sh | bash",
  "run": "claude --settings {agentHome}/settings.json {args}",
  "health": "claude --version"
}
`

// SeedAgent wires the seeded claude agent (name + manifest + empty config/).
func SeedAgent() (name, manifest string) { return "claude", SeededManifest }

// CopyConfigDir copies the agent's config/ files into the workspace agent
// home (§12 workspace-new provision; an empty config seeds nothing — the CLI
// materializes the dir with an explicit mkdir).
func CopyConfigDir(agentDir, target string, embedded fs.FS) error {
	configFS, err := fs.Sub(embedded, "agents/"+agentNameOf(agentDir)+"/config")
	if err != nil {
		// no embedded config for this agent → materialize the empty dir
		return os.MkdirAll(target, 0o755)
	}
	if err := os.MkdirAll(target, 0o755); err != nil {
		return err
	}
	return fs.WalkDir(configFS, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		data, err := fs.ReadFile(configFS, path)
		if err != nil {
			return err
		}
		dst := filepath.Join(target, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		return os.WriteFile(dst, data, 0o644)
	})
}

func agentNameOf(agentDir string) string {
	return filepath.Base(agentDir)
}
