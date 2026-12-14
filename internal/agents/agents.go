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

// ---- first-install seeds (content-addressed-if-absent, never overwrite) ----

// SeededManifest is the EXACT claude agent.json content.
const SeededManifest = `{
  "name": "claude",
  "software": {"executable": "claude", "package": "@anthropic-ai/claude-code", "desired": "latest", "probe": "--version", "update": "npm-stage", "health": "--help"},
  "install": "claude --version >/dev/null 2>&1 || curl -fsSL https://claude.ai/install.sh | bash",
  "run": "claude --settings {agentHome}/settings.json {args}",
  "health": "claude --version"
}
`

// opencodeXDGHelper scopes opencode's four XDG bases to ONE command. opencode
// resolves <base>/opencode for each, so config, data (the session DB), state
// (the background-service record) and cache all live under this workspace's
// agent home on /data. The assignment is a command prefix — never exported
// into the agent's shell — so tooling the agent runs keeps its own dirs.
const opencodeXDGHelper = `ocxdg() { XDG_CONFIG_HOME="$ocst/config" XDG_DATA_HOME="$ocst/data" XDG_STATE_HOME="$ocst/state" XDG_CACHE_HOME="$ocst/cache" "$@"; }`

// opencodeMigrateHelper moves a pre-XDG layout (files directly under
// <kind>/) into <kind>/opencode/. Idempotent: the opencode/ subdir itself is
// skipped, and a name already present in the new location is left alone (an
// interrupted migration never loses the copy that landed).
const opencodeMigrateHelper = `ocmig() { d="$ocst/$1"; t="$d/opencode"; for f in "$d"/*; do [ -e "$f" ] || continue; [ "$f" = "$t" ] && continue; [ -e "$t/$(basename "$f")" ] && continue; mv -f "$f" "$t/" 2>/dev/null; done; }`

// opencodePortHelper picks this workspace's managed-service port. opencode v2
// hardcodes ONE background-service port (49374) for the whole user, so two
// workspaces' services cannot both bind it: the loser dies with "Managed
// service port ... already in use" and the surviving TUI is left pointing at a
// dead server. A per-workspace port removes the collision. A live service
// recorded for THIS workspace keeps its port (never move a running server);
// otherwise the first free port at or above the derived base wins (bounded
// scan, so a foreign listener shifts us instead of failing the launch).
const opencodePortHelper = `ocport() { p="$1"; if [ -f "$ocst/state/opencode/service.json" ]; then pid=$(grep -o '"pid"[[:space:]]*:[[:space:]]*[0-9]*' "$ocst/state/opencode/service.json" | grep -o '[0-9]*$' | head -1); if [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null; then printf '%s\n' "$p"; return; fi; fi; i=0; while [ "$i" -lt 100 ]; do q=$((p + i)); if ! ss -ltnH "sport = :$q" 2>/dev/null | grep -q .; then printf '%s\n' "$q"; return; fi; i=$((i + 1)); done; printf '%s\n' "$p"; }`

// opencodeRunShape is the opencode run line, composed from consts so each
// helper stays testable on its own. Per-workspace isolation comes from the
// XDG bases (no ~/.config/opencode symlink anywhere: a shared $HOME path was
// the concurrency bug — whichever workspace launched last re-pointed the link
// out from under every running session), the migration of the pre-XDG layout,
// the seed copies into the XDG config dir, the per-workspace service port, and
// a graceful service stop on exit (a SIGKILL leaves the SQLite WAL
// un-checkpointed, and a hard VM teardown would then lose the session).
// Single-line, like the other seeded run shapes.
const opencodeRunShape = `ocst="{agentHome}/opencode-state"; ` + opencodeXDGHelper +
	`; mkdir -p "$ocst/config/opencode" "$ocst/data/opencode" "$ocst/state/opencode" "$ocst/cache/opencode"; ` +
	opencodeMigrateHelper + `; ocmig config; ocmig data; ocmig state; ocmig cache; ` +
	`cp -f {agentHome}/opencode.json {agentHome}/cli.json {agentHome}/AGENTS.md "$ocst/config/opencode/" 2>/dev/null; ` +
	`mkdir -p "$ocst/config/opencode/plugins"; cp -rf {agentHome}/plugins/. "$ocst/config/opencode/plugins/" 2>/dev/null; ` +
	opencodePortHelper + `; ` +
	`h=$(printf '%s' "$ocst" | cksum 2>/dev/null | cut -d' ' -f1); case "$h" in ''|*[!0-9]*) h=0;; esac; ` +
	`want=$(ocport $((20000 + h % 10000))); ` +
	`cur=$(grep -o '"port"[[:space:]]*:[[:space:]]*[0-9]*' "$ocst/config/opencode/service.json" 2>/dev/null | grep -o '[0-9]*$' | head -1); ` +
	`[ "$cur" = "$want" ] || ocxdg opencode service set port "$want" >/dev/null 2>&1; ` +
	`ocxdg opencode {args}; rc=$?; ` +
	`ocxdg opencode service stop >/dev/null 2>&1; exit $rc`

// opencodeManifest is the EXACT opencode agent.json content: the run shape
// is composed from consts and quoted here — it carries shell double quotes
// the raw JSON string must escape. The script is printable ASCII, so Go
// quoting and JSON string quoting coincide.
var opencodeManifest = `{
  "name": "opencode",
  "software": {"executable": "opencode", "package": "@opencode/cli", "desired": "latest", "probe": "--version", "update": "npm-stage", "health": "--help"},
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
// workspace disk: the run shape points opencode's four XDG bases at
// <state>/config, <state>/data, <state>/state, and <state>/cache (opencode
// appends /opencode to each), so config, the session DB, the background
// service record, and caches survive sandbox recreation (opencode-state/ lives
// under the per-agent home on the workspace disk, which the delete→new
// recreate keeps). Nothing is linked through $HOME: every workspace's session
// is fully independent, which is what lets several workspaces run opencode at
// once (opencode's single fixed background-service port is also moved
// per-workspace — see opencodePortHelper). A pre-XDG layout is migrated in
// place on first launch (opencodeMigrateHelper).
var SeededManifests = map[string]string{
	"claude": SeededManifest,
	"codex": `{
  "name": "codex",
  "software": {"executable": "codex", "package": "@openai/codex", "desired": "latest", "probe": "--version", "update": "npm-stage", "health": "--help"},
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
