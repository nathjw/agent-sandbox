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
	"net"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"asb/internal/cli"
	"asb/internal/guest"
)

// Manifest is harness.json: idempotent install, the long-lived serve
// command and its health check (both may carry {port}), the guest loopback
// port, the persistent home, the launch URL or capture pattern, and optional
// service settings.
type Manifest struct {
	Bundle                *BundleSpec `json:"bundle,omitempty"`
	Name                  string      `json:"name"`
	Install               string      `json:"install"`
	Serve                 string      `json:"serve"`
	Health                string      `json:"health"`
	Port                  int         `json:"port"`
	Home                  string      `json:"home"`
	HomeEnv               string      `json:"homeEnv,omitempty"`
	LogFile               string      `json:"logFile,omitempty"`
	URLPattern            string      `json:"urlPattern"`
	// URL supplies a fixed loopback browser address when startup logs do not print one.
	URL                   string      `json:"url,omitempty"`
	// A oneshot service may leave containers running after its start command exits.
	ServiceType           string      `json:"serviceType,omitempty"`
	// SkipFirstBoot keeps seeded config in place without a preliminary service restart.
	SkipFirstBoot         bool        `json:"skipFirstBoot,omitempty"`
	SeedBeforeInstall     bool        `json:"seedBeforeInstall,omitempty"`
	InstallTimeoutSeconds int         `json:"installTimeoutSeconds,omitempty"`
	StartupTimeoutSeconds int         `json:"startupTimeoutSeconds,omitempty"`
	// CredentialPattern captures a connection credential (pairing code,
	// password) from the same startup log the URLPattern reads. The LAST
	// match wins, like the URL; the value is stdout-only (never logged).
	CredentialPattern string `json:"credentialPattern,omitempty"`
	// PostStart runs after ExecStart on every service start/restart. It is
	// rendered as ExecStartPost, so its stdout/stderr follow the unit's
	// StandardOutput/StandardError (the harness log file when LogFile is
	// set). Use it for commands that must run once the service is up, such
	// as enabling a listener or minting a fresh connection credential.
	PostStart string `json:"postStart,omitempty"`
	// KillMode renders systemd's KillMode=. "process" keeps child sessions
	// alive across a restart for services that adopt them on start; empty
	// leaves systemd's default (control-group).
	KillMode string            `json:"killMode,omitempty"`
	Env      map[string]string `json:"env,omitempty"`
	Workdir  string            `json:"workdir,omitempty"`
}

// BundleSpec enables host-supplied, versioned service resources without giving
// the guest repository credentials or delegating service ownership to an installer.
type BundleSpec struct {
	Root                 string `json:"root"`
	Executable           string `json:"executable"`
	Verify               string `json:"verify"`
	VerifyTimeoutSeconds int    `json:"verifyTimeoutSeconds,omitempty"`
}

// VerificationTimeout bounds a bundle's prerequisite and executable checks.
func (b BundleSpec) VerificationTimeout() time.Duration {
	if b.VerifyTimeoutSeconds == 0 {
		return time.Minute
	}
	return time.Duration(b.VerifyTimeoutSeconds) * time.Second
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

// Validate enforces the harness.json contract: required serve/health, a
// guest loopback port in 1..65535, and one launch URL source.
// Install is not enforced — a harness may be pre-baked in the image. The
// home knobs are cross-checked: logFile and homeEnv each require home.
func (m *Manifest) Validate() error {
	if m.Bundle != nil {
		if (!strings.HasPrefix(m.Bundle.Root, "/home/agent/") && !strings.HasPrefix(m.Bundle.Root, "/data/.config/harness/")) || strings.Contains(m.Bundle.Root, "..") || strings.ContainsAny(m.Bundle.Root, "\n\r") {
			return fmt.Errorf("harness.json: bundle root must be under the agent home or persistent harness config")
		}
		if m.Bundle.Executable == "" || strings.HasPrefix(m.Bundle.Executable, "/") || strings.Contains(m.Bundle.Executable, "..") || strings.ContainsAny(m.Bundle.Executable, "\n\r") {
			return fmt.Errorf("harness.json: bundle executable must be a relative path inside the release")
		}
		if m.Bundle.Verify == "" {
			return fmt.Errorf("harness.json: bundle verify is required")
		}
		if m.Bundle.VerifyTimeoutSeconds < 0 || m.Bundle.VerifyTimeoutSeconds > 600 {
			return fmt.Errorf("harness.json: bundle verifyTimeoutSeconds must be between 0 and 600")
		}
	}
	if m.Serve == "" {
		return fmt.Errorf("harness.json: serve is required")
	}
	if m.Health == "" {
		return fmt.Errorf("harness.json: health is required")
	}
	if m.Port < 1 || m.Port > 65535 {
		return fmt.Errorf("harness.json: port must be in 1..65535")
	}
	if m.URLPattern == "" && m.URL == "" {
		return fmt.Errorf("harness.json: urlPattern or url is required")
	}
	if m.URLPattern != "" && m.URL != "" {
		return fmt.Errorf("harness.json: set either urlPattern or url")
	}
	if m.URL != "" {
		u, err := url.Parse(m.URL)
		if err != nil || u.Scheme != "http" || u.Host != net.JoinHostPort("127.0.0.1", strconv.Itoa(m.Port)) || u.User != nil {
			return fmt.Errorf("harness.json: url must use http://127.0.0.1:<port>")
		}
	}
	if m.ServiceType != "" && m.ServiceType != "oneshot" {
		return fmt.Errorf("harness.json: serviceType must be oneshot or empty")
	}
	if m.InstallTimeoutSeconds < 0 || m.InstallTimeoutSeconds > 3600 {
		return fmt.Errorf("harness.json: installTimeoutSeconds must be between 0 and 3600")
	}
	if m.StartupTimeoutSeconds < 0 || m.StartupTimeoutSeconds > 1800 {
		return fmt.Errorf("harness.json: startupTimeoutSeconds must be between 0 and 1800")
	}
	if m.LogFile != "" && m.Home == "" {
		return fmt.Errorf("harness.json: logFile requires home")
	}
	if m.HomeEnv != "" && m.Home == "" {
		return fmt.Errorf("harness.json: homeEnv requires home")
	}
	switch m.KillMode {
	case "", "process", "control-group", "mixed":
	default:
		return fmt.Errorf("harness.json: killMode must be process, control-group, mixed, or empty")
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

func (m *Manifest) InstallTimeout() time.Duration {
	if m.InstallTimeoutSeconds == 0 {
		return 10 * time.Minute
	}
	return time.Duration(m.InstallTimeoutSeconds) * time.Second
}

func (m *Manifest) StartupTimeout() time.Duration {
	if m.StartupTimeoutSeconds == 0 {
		return time.Minute
	}
	return time.Duration(m.StartupTimeoutSeconds) * time.Second
}

// LogPath is the startup-log path in the guest: Home joined with LogFile
// when both are set, "" otherwise (the unit then logs to journald only).
func (m *Manifest) LogPath() string {
	if m.Home == "" || m.LogFile == "" {
		return ""
	}
	return m.Home + "/" + m.LogFile
}

// RenderUnit renders the systemd system unit for the harness. unitName
// names the pushed unit file (asb-harness-<name>.service, caller-supplied);
// the unit text itself never references its own name — the filename
// carries it — so the parameter exists to keep the caller's target
// explicit. The service runs
// as the agent user under a login bash so user-added ~/.profile env still
// applies; env entries render sorted by key so the output is byte-stable
// (the HomeEnv→Home pair merges into that map). When the manifest declares
// a log file under its home, stdout and stderr append to it — the process
// log the caller scans for the launch-URL line — otherwise the unit logs
// to journald. The serve command rides
// POSIX-single-quoted inside bash -lc (guest.POSIXSingleQuote; guest
// imports nothing internal, so the direct reference forms no cycle).
func (m *Manifest) RenderUnit(unitName string) string {
	var b strings.Builder
	b.WriteString("[Unit]\n")
	fmt.Fprintf(&b, "Description=asb harness: %s web\n", m.Name)
	b.WriteString("After=network.target\n")
	b.WriteString("\n[Service]\n")
	b.WriteString("User=agent\n")
	if m.ServiceType == "oneshot" {
		b.WriteString("Type=oneshot\nRemainAfterExit=yes\n")
	}
	if m.StartupTimeoutSeconds > 0 {
		fmt.Fprintf(&b, "TimeoutStartSec=%d\n", m.StartupTimeoutSeconds)
	}
	env := make(map[string]string, len(m.Env)+1)
	for k, v := range m.Env {
		env[k] = v
	}
	if m.HomeEnv != "" {
		env[m.HomeEnv] = m.Home
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(&b, "Environment=%s=%s\n", k, env[k])
	}
	if m.Workdir != "" {
		fmt.Fprintf(&b, "WorkingDirectory=%s\n", m.Workdir)
	}
	fmt.Fprintf(&b, "ExecStart=/bin/bash -lc %s\n", guest.POSIXSingleQuote(m.RenderServe(m.Port)))
	if m.PostStart != "" {
		fmt.Fprintf(&b, "ExecStartPost=/bin/bash -lc %s\n", guest.POSIXSingleQuote(m.PostStart))
	}
	b.WriteString("Restart=on-failure\n")
	if m.KillMode != "" {
		fmt.Fprintf(&b, "KillMode=%s\n", m.KillMode)
	}
	if lp := m.LogPath(); lp != "" {
		fmt.Fprintf(&b, "StandardOutput=append:%s\n", lp)
		fmt.Fprintf(&b, "StandardError=append:%s\n", lp)
	}
	b.WriteString("\n[Install]\n")
	b.WriteString("WantedBy=multi-user.target\n")
	return b.String()
}

// List returns available harness names.
func List(stateRoot string) ([]string, error) {
	return cli.ListSubdirs(stateRoot, "harnesses")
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
  "home": "/data/.config/harness/dsh",
  "homeEnv": "DSH_HOME",
  "logFile": "web.log",
  "urlPattern": "dsh web:\\s*(\\S+)",
  "env": {
    "DSH_PERMISSION_MODE": "danger-full-access",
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
