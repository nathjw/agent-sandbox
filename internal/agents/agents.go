// Package agents: agent definitions — manifest parse/validation, token
// substitution for the run shape, config/ seed copying, first-install seeds.
package agents

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"asb/internal/cli"
)

// Manifest is agent.json: config seed + install + run + health.
type Manifest struct {
	Name    string `json:"name"`
	Install string `json:"install"`
	Run     string `json:"run"`
	Health  string `json:"health"`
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
	m.Name = name // directory name is authoritative
	if err := m.Validate(); err != nil {
		return nil, "", fmt.Errorf("agent %q: %w", name, err)
	}
	return &m, dir, nil
}

// Validate enforces the agent.json contract: required run/health; token
// coverage (none enforced — {agentHome} is optional: TUI-first agents
// without config seeds omit it).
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

// ---- first-install seeds (content-addressed-if-absent, never overwrite) ----

// SeededManifest is the EXACT claude agent.json content.
const SeededManifest = `{
  "name": "claude",
  "install": "claude --version >/dev/null 2>&1 || curl -fsSL https://claude.ai/install.sh | bash",
  "run": "claude --settings {agentHome}/settings.json {args}",
  "health": "claude --version"
}
`

// opencodeStateLink is the bash helper the opencode run shape defines
// before linking rootfs dirs into persistent agent-home state. For a
// (path, target) pair: a real directory at the path is copied into an
// empty target, or left on the persistent side alone when the target
// already has content (no merge — and no silent clobber either way); the
// original is then ALWAYS moved to a timestamped $ocst/rootfs-backup-*
// dir, never removed — the copy runs silent under 2>/dev/null, so a
// failed copy must leave the original recoverable, and ln cannot replace
// a real directory. A symlink or absent path passes through untouched to
// the trailing ln -sfnT (replace / create). $ocst must be set by the
// caller; the run shape sets it first. A const so tests can source it
// verbatim.
const opencodeStateLink = `oclink() { p="$1"; t="$2"; if [ -d "$p" ] && [ ! -L "$p" ]; then if [ -z "$(ls -A "$t" 2>/dev/null)" ]; then cp -a "$p/." "$t/" 2>/dev/null; fi; mv "$p" "$ocst/rootfs-backup-$(date +%s)-$(basename "$t")" 2>/dev/null; fi; ln -sfnT "$t" "$p"; }`

// opencodeRunShape is the opencode run line, composed from consts so the
// helper stays testable on its own: persistent state dirs under the
// workspace agent home, the oclink helper, the three links (config, data,
// state — ~/.cache/opencode is deliberately left on the rootfs: caches are
// regenerable and persisting them would bloat the workspace), then the
// seed copies - which write through the fresh links into persistent
// storage - and the exec. Single-line, like the other seeded run shapes.
const opencodeRunShape = "ocst=\"{agentHome}/opencode-state\"; mkdir -p \"$ocst/config\" \"$ocst/data\" \"$ocst/state\" \"$HOME/.config\" \"$HOME/.local/share\" \"$HOME/.local/state\"; " + opencodeStateLink + "; oclink \"$HOME/.config/opencode\" \"$ocst/config\"; oclink \"$HOME/.local/share/opencode\" \"$ocst/data\"; oclink \"$HOME/.local/state/opencode\" \"$ocst/state\"; cp -f {agentHome}/opencode.json ~/.config/opencode/opencode.json 2>/dev/null; cp -f {agentHome}/cli.json ~/.config/opencode/cli.json 2>/dev/null; mkdir -p ~/.config/opencode/plugins; cp -rf {agentHome}/plugins/. ~/.config/opencode/plugins/ 2>/dev/null; opencode {args}"

// opencodeManifest is the EXACT opencode agent.json content: the run shape
// is composed from consts and quoted here — it carries shell double quotes
// the raw JSON string must escape. The script is printable ASCII, so Go
// quoting and JSON string quoting coincide.
var opencodeManifest = `{
  "name": "opencode",
  "install": "opencode --version >/dev/null 2>&1 || npm install -g --prefix ~/.local @opencode/cli",
  "run": ` + strconv.Quote(opencodeRunShape) + `,
  "health": "opencode --version"
}
`

// SeededManifests is the full first-install agent seed set: the keys
// name the agent dir, the values the EXACT agent.json content. TUI-first
// agents ride the launch wrapper's cwd; their installs land in ~/.local/bin
// via npm --prefix (Ubuntu's system npm prefix /usr is root-owned — the
// sandbox agent user must not need sudo to install its agents).
//
// opencode persists its state into {agentHome}/opencode-state on the
// workspace disk: the run shape links ~/.config/opencode,
// ~/.local/share/opencode, and ~/.local/state/opencode into it, so config,
// data, and state survive sandbox recreation (opencode-state/ lives under
// the per-agent home on the workspace disk, which the delete→new recreate
// keeps). The seed-file copies run AFTER the links and so write into
// persistent storage. ~/.cache/opencode is deliberately not linked: caches are
// regenerable and persisting them would bloat the workspace. When a real
// rootfs directory stands where a link must go, its contents are copied
// into the persistent target and the original is moved to a timestamped
// rootfs-backup-* dir — never removed, because the copy is silent under
// 2>/dev/null and a failed copy must leave the original recoverable (see
// opencodeStateLink).
var SeededManifests = map[string]string{
	"claude": SeededManifest,
	"codex": `{
  "name": "codex",
  "install": "codex --version >/dev/null 2>&1 || npm install -g --prefix ~/.local @openai/codex",
  "run": "codex {args}",
  "health": "codex --version"
}
`,
	"opencode": opencodeManifest,
}

// SeedAgent wires one seeded agent by name from the seed set.
func SeedAgent(name string) (manifest string, ok bool) {
	m, ok := SeededManifests[name]
	return m, ok
}

// SeedAgentNames returns the seeded agent names (sorted; the seed loop order).
func SeedAgentNames() []string {
	out := make([]string, 0, len(SeededManifests))
	for n := range SeededManifests {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}
