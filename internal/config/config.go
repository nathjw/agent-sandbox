// Package config: profile loading (single profile, NO merge — §13) and the
// baked default egress allowlist (§13 effective-egress list).
package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Profile is one user-owned profile (ports.json + profile.json), used as-is.
type Profile struct {
	Name         string
	HostServices []HostService
	NetworkAllow map[string][]string
	// InjectGitCredentials (profile.json manifest).
	InjectGitCredentials bool
}

// HostService is a gateway-path service (via Squid ONLY — no tcp/udp, §13).
type HostService struct {
	Name string `json:"name"`
	Port int    `json:"port"`
}

// Load reads a single profile from <stateRoot>/profiles/<name>/ (no merge,
// no defaults layer). Missing → error listing available profiles (§23).
func Load(stateRoot, name string) (*Profile, error) {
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
		HostServices []HostService       `json:"hostServices"`
		NetworkAllow map[string][]string `json:"networkAllow"`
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

	// profile.json manifest (injectGitCredentials; absent file = false)
	mRaw, err := os.ReadFile(filepath.Join(dir, "profile.json"))
	if err == nil {
		var manifest struct {
			InjectGitCredentials bool `json:"injectGitCredentials"`
		}
		if err := json.Unmarshal(mRaw, &manifest); err != nil {
			return nil, fmt.Errorf("parse %s/profile.json: %w", dir, err)
		}
		p.InjectGitCredentials = manifest.InjectGitCredentials
	} else if !os.IsNotExist(err) {
		return nil, err
	}

	if err := p.Validate(); err != nil {
		return nil, fmt.Errorf("profile %q: %w", name, err)
	}
	sortServices(p.HostServices)
	return p, nil
}

// Validate enforces §13 hostServices semantics: unique names, unique ports;
// networkAllow labels arbitrary.
func (p *Profile) Validate() error {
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
	return nil
}

// sortServices orders host services by port (§22: ordering by port).
func sortServices(s []HostService) {
	sort.Slice(s, func(i, j int) bool { return s[i].Port < s[j].Port })
}

// List returns available profile names (directory listing, §23).
func List(stateRoot string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(stateRoot, "profiles"))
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
	sort.Strings(out)
	return out, nil
}

// ListAgents returns available agent names (§10 preflight 4).
func ListAgents(stateRoot string) ([]string, error) {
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
	sort.Strings(out)
	return out, nil
}

// DefaultAllowlist is the BAKED default egress list (§13; keep exact list in
// one table in the code).
var DefaultAllowlist = []string{
	"api.anthropic.com",
	"api.github.com",
	"github.com",
	"codeload.github.com",
	"raw.githubusercontent.com",
	"objects.githubusercontent.com",
	"release-assets.githubusercontent.com",
	"claude.ai",
	"downloads.claude.ai",
	"platform.claude.com",
	"registry.npmjs.org",
	"pypi.org",
	"files.pythonhosted.org",
	"archive.ubuntu.com",
	"security.ubuntu.com",
	"deb.nodesource.com",
	"dot.net",
	"aka.ms",
	"builds.dotnet.microsoft.com",
	"apt.releases.hashicorp.com",
	"cli.github.com",
	"download.docker.com",
	"auth.docker.io",
	"registry-1.docker.io",
	"production.cloudflare.docker.com",
	"ghcr.io",
	"mcr.microsoft.com",
	"*.data.mcr.microsoft.com",
	"update.code.visualstudio.com",
	"vscode.download.prss.microsoft.com",
	"marketplace.visualstudio.com",
	"*.gallerycdn.vsassets.io",
	"*.vscode-cdn.net",
	"*.vscode-unpkg.net",
	"www.microsoft.com",
	"api.snapcraft.io",
	"dashboard.snapcraft.io",
	"*.snapcraftcontent.com",
	"login.ubuntu.com",
}

// EffectiveAllowlist computes the union (§13 union order): defaults ∪ profile
// networkAllow (pooled across label keys) ∪ gateway-path host-service entries
// (`host.agent-sbx.internal:<port>`) → trim/distinct/sort (render input).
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
	for _, d := range DefaultAllowlist {
		if err := add(d); err != nil {
			return nil, err
		}
	}
	// networkAllow: entries from ALL keys pooled (labels never matched, §13)
	for _, entries := range p.NetworkAllow {
		for _, e := range entries {
			if err := add(e); err != nil {
				return nil, err
			}
		}
	}
	for _, s := range p.HostServices {
		if err := add(hostHostname + ":" + itoa(s.Port)); err != nil {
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

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}
