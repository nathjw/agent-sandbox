// Package harnesses: global service-harness definitions — manifest
// parse/validation, {port} token substitution, systemd unit rendering,
// config/ seed paths, first-install seeds. A harness is a sandbox-global
// service (a web-app agent): no TTY to hand off, no single workspace, a
// long-lived service lifecycle instead of a per-run launch — bound to the
// guest loopback and reached through an SSH tunnel.
package harnesses

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"asb/internal/cli"
	"asb/internal/guest"
)

// Manifest is harness.json: idempotent install, the long-lived serve
// command and its health check (both may carry {port}), the guest loopback
// port the service listens on, plus optional extra env and working
// directory rendered into the service unit.
type Manifest struct {
	Name    string            `json:"name"`
	Install string            `json:"install"`
	Serve   string            `json:"serve"`
	Health  string            `json:"health"`
	Port    int               `json:"port"`
	Env     map[string]string `json:"env,omitempty"`
	Workdir string            `json:"workdir,omitempty"`
}

// Load reads + validates a harness definition from
// <stateRoot>/harnesses/<name>/ (harness.json + optional config/). The
// returned dir is the harness directory, so callers can reach the sibling
// config/ seed tree.
func Load(stateRoot, name string) (*Manifest, string, error) {
	if err := cli.ValidateConfigName("harness", name); err != nil {
		return nil, "", err
	}
	dir := filepath.Join(stateRoot, "harnesses", name)
	raw, err := os.ReadFile(filepath.Join(dir, "harness.json"))
	if err != nil {
		if os.IsNotExist(err) {
			avail, _ := List(stateRoot)
			return nil, "", fmt.Errorf("harness %q not found in %s (available: %s)",
				name, filepath.Join(stateRoot, "harnesses"), strings.Join(avail, ", "))
		}
		return nil, "", err
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, "", fmt.Errorf("parse %s/harness.json: %w", dir, err)
	}
	m.Name = name // directory name is authoritative
	if err := m.Validate(); err != nil {
		return nil, "", fmt.Errorf("harness %q: %w", name, err)
	}
	return &m, dir, nil
}

// Validate enforces the harness.json contract: required serve/health and a
// guest loopback port in 1..65535. Install is not enforced — a harness may
// be pre-baked in the image.
func (m *Manifest) Validate() error {
	if m.Serve == "" {
		return fmt.Errorf("harness.json: serve is required")
	}
	if m.Health == "" {
		return fmt.Errorf("harness.json: health is required")
	}
	if m.Port < 1 || m.Port > 65535 {
		return fmt.Errorf("harness.json: port must be in 1..65535")
	}
	return nil
}

// RenderServe substitutes {port} in the serve command. {port} is the only
// token the vocabulary carries — a global harness has no per-workspace
// inputs (no {agentHome}/{workspace}/{args}: the user picks workspaces
// inside the service UI).
func (m *Manifest) RenderServe(port int) string {
	return strings.ReplaceAll(m.Serve, "{port}", strconv.Itoa(port))
}

// RenderHealth substitutes {port} in the health check.
func (m *Manifest) RenderHealth(port int) string {
	return strings.ReplaceAll(m.Health, "{port}", strconv.Itoa(port))
}

// RenderUnit renders the systemd system unit for the harness. unitName
// names the pushed unit file (asb-harness-<name>.service, caller-supplied);
// the unit text
// itself never references its own name — the filename carries it — so the
// parameter exists to keep the caller's target explicit. The service runs
// as the agent user under a login bash so user-added ~/.profile env still
// applies; env entries render sorted by key so the output is byte-stable.
// When the env carries a DSH_HOME value, stdout and stderr append to
// <DSH_HOME>/web.log — the process log the caller greps for the `dsh web:`
// URL line — otherwise the unit logs to journald. The serve command rides
// POSIX-single-quoted inside bash -lc (guest.POSIXSingleQuote; guest
// imports nothing internal, so the direct reference forms no cycle).
func (m *Manifest) RenderUnit(unitName string) string {
	var b strings.Builder
	b.WriteString("[Unit]\n")
	fmt.Fprintf(&b, "Description=asb harness: %s web\n", m.Name)
	b.WriteString("After=network.target\n")
	b.WriteString("\n[Service]\n")
	b.WriteString("User=agent\n")
	keys := make([]string, 0, len(m.Env))
	for k := range m.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(&b, "Environment=%s=%s\n", k, m.Env[k])
	}
	if m.Workdir != "" {
		fmt.Fprintf(&b, "WorkingDirectory=%s\n", m.Workdir)
	}
	fmt.Fprintf(&b, "ExecStart=/bin/bash -lc %s\n", guest.POSIXSingleQuote(m.RenderServe(m.Port)))
	b.WriteString("Restart=on-failure\n")
	if dshHome := m.Env["DSH_HOME"]; dshHome != "" {
		fmt.Fprintf(&b, "StandardOutput=append:%s/web.log\n", dshHome)
		fmt.Fprintf(&b, "StandardError=append:%s/web.log\n", dshHome)
	}
	b.WriteString("\n[Install]\n")
	b.WriteString("WantedBy=multi-user.target\n")
	return b.String()
}

// List returns available harness names.
func List(stateRoot string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(stateRoot, "harnesses"))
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

// ConfigDir is the OPTIONAL portable config seed dir next to the manifest:
// <stateRoot>/harnesses/<name>/config — an arbitrary tree the caller
// pushes into the guest's persistent harness home. It may legitimately not
// exist (the dsh seed is manifest-only); HasConfig reports presence.
func ConfigDir(stateRoot, name string) string {
	return filepath.Join(stateRoot, "harnesses", name, "config")
}

// HasConfig reports whether the harness's config seed dir exists.
func HasConfig(stateRoot, name string) bool {
	st, err := os.Stat(ConfigDir(stateRoot, name))
	return err == nil && st.IsDir()
}

// ---- first-install seeds (content-addressed-if-absent, never overwrite) ----

// SeededHarness is the EXACT dsh harness.json content. Seed ONLY the
// manifest: no default config/ tree ships with asb — dsh's own profile
// defaults are fine out of the box, and a shipped config would run a
// first-boot dance for a config the user didn't choose. The user's
// portable seed (models, providers, presets, credentials) rides the asb
// config git repo (harnesses/dsh/config/) or a manual edit in the state
// root. The npm --prefix install lands in ~/.local/bin: the agent user
// must not need sudo to install its harness.
const SeededHarness = `{
  "name": "dsh",
  "install": "dsh --version >/dev/null 2>&1 || npm install -g --prefix ~/.local @deepseek-ai/dsh",
  "serve": "dsh --profile web --no-open --port {port}",
  "health": "curl -so /dev/null -w '%{http_code}' http://127.0.0.1:{port}/ | grep -qE '200|401|302'",
  "port": 3080,
  "env": {
    "DSH_HOME": "/data/.config/harness/dsh",
    "DSH_TELEMETRY_DISABLED": "1"
  },
  "workdir": "/data/workspace"
}
`

// SeededHarnesses is the full first-install harness seed set: the keys
// name the harness dir, the values the EXACT harness.json content.
var SeededHarnesses = map[string]string{
	"dsh": SeededHarness,
}

// SeedHarness wires one seeded harness by name from the seed set.
func SeedHarness(name string) (manifest string, ok bool) {
	m, ok := SeededHarnesses[name]
	return m, ok
}

// SeedHarnessNames returns the seeded harness names (sorted; the seed
// loop order).
func SeedHarnessNames() []string {
	out := make([]string, 0, len(SeededHarnesses))
	for n := range SeededHarnesses {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}
