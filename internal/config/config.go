// Package config: profile loading (single profile, NO merge) and the
// baked default egress allowlist (the effective-egress list).
package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"asb/internal/cli"
	"asb/internal/distro"
)

// Profile is one user-owned profile (ports.json + profile.json), used as-is.
type Profile struct {
	Name         string
	HostServices []HostService
	NetworkAllow map[string][]string
	// DirectAllow is the non-HTTP egress surface: (ip, ports) pairs the
	// sandbox reaches WITHOUT the proxy, enforced by the hypervisor ACL on
	// its private NIC. Empty = no direct egress (the proxy is the only way
	// out), which is the default posture.
	DirectAllow []DirectTarget
	// WebSocketAllow is the opt-in wss grant list: exact host/port/path
	// endpoints the sandbox may Upgrade to WebSocket. Every grant must be
	// covered by NetworkAllow (a grant never widens HTTP/DNS policy). Empty =
	// no WebSocket upgrades, which is the default posture.
	WebSocketAllow []WebSocketGrant
	// TailscaleRelays enables the two inspected upgrades for a dedicated
	// publisher. Empty profiles retain the ordinary proxy policy.
	TailscaleRelays []string
	// InjectGitCredentials (profile.json manifest).
	InjectGitCredentials bool
	// GlobalAgents maps a CLI harness name ("claude", "opencode", "codex", "dsh")
	// to the agent definition whose config is seeded into that CLI's default
	// global location inside every sandbox of this profile. The mapping is
	// harness-independent: whichever process launches the CLI (Orchestrator,
	// a shell, an IDE) reads the same config. Empty = no global seeding.
	GlobalAgents map[string]string
	// Distro is the sandbox guest distribution (profile.json manifest).
	// REQUIRED: there is no implicit default, so a profile always states what
	// its sandboxes run. The gateway VM is not selectable (always Ubuntu).
	Distro distro.Distro
}

// HostService is a gateway-path service (via Squid ONLY — no tcp/udp).
type HostService struct {
	Name string `json:"name"`
	Port int    `json:"port"`
}

// Load reads a single profile from <stateRoot>/profiles/<name>/ (no merge,
// no defaults layer). Missing → error listing available profiles.
func Load(stateRoot, name string) (*Profile, error) {
	if err := cli.ValidateConfigName("profile", name); err != nil {
		return nil, err
	}
	dir := filepath.Join(stateRoot, "profiles", name)
	portsRaw, err := os.ReadFile(filepath.Join(dir, "ports.json"))
	if err != nil {
		if os.IsNotExist(err) {
			avail, _ := List(stateRoot)
			return nil, fmt.Errorf("profile %q not found in %s (available: %s)",
				name, filepath.Join(stateRoot, "profiles"), strings.Join(avail, ", "))
		}
		return nil, err
	}
	var doc struct {
		HostServices    []HostService       `json:"hostServices"`
		NetworkAllow    map[string][]string `json:"networkAllow"`
		DirectAllow     []DirectTarget      `json:"directAllow"`
		WebSocketAllow  []WebSocketGrant    `json:"webSocketAllow"`
		TailscaleRelays []string            `json:"tailscaleRelays"`
	}
	if err := json.Unmarshal(portsRaw, &doc); err != nil {
		return nil, fmt.Errorf("parse %s/ports.json: %w", dir, err)
	}
	p := &Profile{
		Name:         name,
		NetworkAllow: doc.NetworkAllow,
	}
	if p.NetworkAllow == nil {
		p.NetworkAllow = map[string][]string{}
	}
	if doc.HostServices != nil {
		p.HostServices = doc.HostServices
	} else {
		p.HostServices = []HostService{}
	}
	direct, err := ValidateDirectAllow(doc.DirectAllow)
	if err != nil {
		return nil, fmt.Errorf("parse %s/ports.json: %w", dir, err)
	}
	p.DirectAllow = direct
	// wss grants are validated against networkAllow here, not later: a grant
	// that is not covered by the HTTP allowlist would be a silent no-op (or,
	// worse, invite an operator to widen the allowlist to "fix" it).
	wsGrants, err := ValidateWebSocketGrants(doc.WebSocketAllow, p.NetworkAllow)
	if err != nil {
		return nil, fmt.Errorf("parse %s/ports.json: %w", dir, err)
	}
	p.WebSocketAllow = wsGrants
	p.TailscaleRelays = doc.TailscaleRelays
	sort.Strings(p.TailscaleRelays)

	// profile.json manifest (injectGitCredentials + distro). The file is
	// REQUIRED: it carries the distro, and there is no implicit default — a
	// profile that does not name its guest fails here with the supported set.
	mRaw, err := os.ReadFile(filepath.Join(dir, "profile.json"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("profile %q has no profile.json in %s — it must name its sandbox distro (\"distro\": one of %s)",
				name, dir, strings.Join(distro.IDs(), ", "))
		}
		return nil, err
	}
	var manifest struct {
		InjectGitCredentials bool              `json:"injectGitCredentials"`
		Distro               string            `json:"distro"`
		GlobalAgents         map[string]string `json:"globalAgents"`
	}
	if err := json.Unmarshal(mRaw, &manifest); err != nil {
		return nil, fmt.Errorf("parse %s/profile.json: %w", dir, err)
	}
	if manifest.Distro == "" {
		return nil, fmt.Errorf("profile %q: profile.json must set \"distro\" (supported: %s)", name, distro.Names())
	}
	d, err := distro.Get(manifest.Distro)
	if err != nil {
		return nil, fmt.Errorf("profile %q: %w", name, err)
	}
	p.InjectGitCredentials = manifest.InjectGitCredentials
	p.GlobalAgents = manifest.GlobalAgents
	if p.GlobalAgents == nil {
		p.GlobalAgents = map[string]string{}
	}
	p.Distro = d

	if err := p.Validate(); err != nil {
		return nil, fmt.Errorf("profile %q: %w", name, err)
	}
	sortServices(p.HostServices)
	return p, nil
}

// Validate enforces hostServices semantics: unique names, unique ports;
// networkAllow labels arbitrary.
func (p *Profile) Validate() error {
	if len(p.TailscaleRelays) > 0 {
		if len(p.HostServices)+len(p.DirectAllow)+len(p.WebSocketAllow)+len(p.GlobalAgents) != 0 || p.InjectGitCredentials {
			return fmt.Errorf("tailscaleRelays requires a dedicated profile without host services, direct access, WebSockets, global agents or Git credentials")
		}
		entries, err := EffectiveAllowlist(p, "")
		if err != nil {
			return err
		}
		if err := ValidateTailscaleRelays(p.TailscaleRelays, entries); err != nil {
			return err
		}
	}
	seenName := map[string]bool{}
	seenPort := map[int]bool{}
	for _, s := range p.HostServices {
		if s.Name == "" {
			return fmt.Errorf("hostService with empty name")
		}
		if s.Port < 1 || s.Port > 65535 {
			return fmt.Errorf("hostService %q port %d out of range 1-65535", s.Name, s.Port)
		}
		if seenName[s.Name] {
			return fmt.Errorf("duplicate hostService name %q", s.Name)
		}
		if seenPort[s.Port] {
			return fmt.Errorf("duplicate hostService port %d (%q)", s.Port, s.Name)
		}
		seenName[s.Name] = true
		seenPort[s.Port] = true
	}
	for cliName, agent := range p.GlobalAgents {
		if strings.TrimSpace(cliName) == "" {
			return fmt.Errorf("globalAgents has an empty CLI name")
		}
		if err := cli.ValidateConfigName("harness", cliName); err != nil {
			return fmt.Errorf("globalAgents: %w", err)
		}
		if strings.TrimSpace(agent) == "" {
			return fmt.Errorf("globalAgents[%q] has an empty agent name", cliName)
		}
		if err := cli.ValidateConfigName("agent", agent); err != nil {
			return fmt.Errorf("globalAgents[%q]: %w", cliName, err)
		}
	}
	return nil
}

func sortServices(s []HostService) {
	sort.Slice(s, func(i, j int) bool { return s[i].Port < s[j].Port })
}

// List returns available profile names (directory listing).
func List(stateRoot string) ([]string, error) {
	return cli.ListSubdirs(stateRoot, "profiles")
}

// ListAgents returns available agent names.
func ListAgents(stateRoot string) ([]string, error) {
	return cli.ListSubdirs(stateRoot, "agents")
}

// EffectiveAllowlist computes the profile-resolved render input: the
// profile's networkAllow (pooled across label keys) ∪ gateway-path host-service
// entries (`host.agent-sbx.internal:<port>`) → trim/distinct/sort. Only entries from
// the selected profile contribute to the allowlist.
func EffectiveAllowlist(p *Profile, hostHostname string) ([]string, error) {
	pool := map[string]bool{}
	add := func(e string) error {
		e = strings.TrimSpace(e)
		if e == "" {
			return nil
		}
		if _, err := ParseAllowEntry(e); err != nil {
			return fmt.Errorf("allowlist entry %q: %w", e, err)
		}
		pool[e] = true
		return nil
	}
	// networkAllow: entries from ALL keys pooled (labels never matched)
	for _, entries := range p.NetworkAllow {
		for _, e := range entries {
			if err := add(e); err != nil {
				return nil, err
			}
		}
	}
	for _, s := range p.HostServices {
		if err := add(hostHostname + ":" + strconv.Itoa(s.Port)); err != nil {
			return nil, err
		}
	}
	out := make([]string, 0, len(pool))
	for e := range pool {
		out = append(out, e)
	}
	sort.Strings(out)
	return out, nil
}
