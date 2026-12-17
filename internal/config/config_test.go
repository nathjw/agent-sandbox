package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"asb/internal/firstrun"
)

func writeProfile(t *testing.T, root, name, portsJSON, manifestJSON string) {
	t.Helper()
	dir := filepath.Join(root, "profiles", name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if portsJSON != "" {
		if err := os.WriteFile(filepath.Join(dir, "ports.json"), []byte(portsJSON), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// A profile must name its distro; tests that are not about the distro rule
	// get the seeded default injected, and the tests that ARE about it write
	// the manifest themselves.
	if manifestJSON == "" {
		manifestJSON = `{"distro":"ubuntu"}`
	}
	if !strings.Contains(manifestJSON, `"distro"`) {
		manifestJSON = strings.Replace(manifestJSON, "{", `{"distro":"ubuntu",`, 1)
	}
	if err := os.WriteFile(filepath.Join(dir, "profile.json"), []byte(manifestJSON), 0o600); err != nil {
		t.Fatal(err)
	}
}

// Single-profile loading, no merge: parse + validation + missing listing.
func TestLoadProfile(t *testing.T) {
	root := t.TempDir()
	writeProfile(t, root, "default", `{"hostServices":[{"name":"litellm","port":4000}],"networkAllow":{"team":["api.example.com","api.example.com:8443"]}}`, `{"injectGitCredentials":true}`)
	p, err := Load(root, "default")
	if err != nil {
		t.Fatal(err)
	}
	if p.Name != "default" || !p.InjectGitCredentials {
		t.Errorf("manifest fields: %+v", p)
	}
	if len(p.HostServices) != 1 || p.HostServices[0].Port != 4000 {
		t.Errorf("hostServices: %+v", p.HostServices)
	}
	if len(p.NetworkAllow["team"]) != 2 {
		t.Errorf("networkAllow: %+v", p.NetworkAllow)
	}
}

// globalAgents is a profile-level CLI→agent map; absent means empty (no
// global seeding), present entries ride through unmerged.
func TestLoadProfileGlobalAgents(t *testing.T) {
	root := t.TempDir()
	writeProfile(t, root, "with", `{}`, `{"injectGitCredentials":true,"globalAgents":{"claude":"octopus","opencode":"opencode"}}`)
	p, err := Load(root, "with")
	if err != nil {
		t.Fatal(err)
	}
	if len(p.GlobalAgents) != 2 || p.GlobalAgents["claude"] != "octopus" || p.GlobalAgents["opencode"] != "opencode" {
		t.Errorf("globalAgents = %v", p.GlobalAgents)
	}
	writeProfile(t, root, "without", `{}`, `{"distro":"ubuntu"}`)
	p2, err := Load(root, "without")
	if err != nil {
		t.Fatal(err)
	}
	if p2.GlobalAgents == nil || len(p2.GlobalAgents) != 0 {
		t.Errorf("absent globalAgents = %v, want an empty map", p2.GlobalAgents)
	}
}

func TestProfileGlobalAgentsValidation(t *testing.T) {
	root := t.TempDir()
	cases := []struct{ name, manifest, want string }{
		{"empty-cli", `{"globalAgents":{"":"claude"}}`, "empty CLI name"},
		{"empty-agent", `{"globalAgents":{"claude":""}}`, "empty agent name"},
		{"bad-agent", `{"globalAgents":{"claude":".."}}`, "globalAgents"},
	}
	for _, tc := range cases {
		writeProfile(t, root, tc.name, `{}`, tc.manifest)
		if _, err := Load(root, tc.name); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want error containing %q", tc.name, err, tc.want)
		}
	}
}

// TestConfigRepoGlobalAgents pins the sibling config-repo checkout: every
// profile loads (so its globalAgents mapping is valid) and every referenced
// agent exists with a matching CLI name. Skipped when the checkout is absent
// (the pin lives in both repos).
func TestConfigRepoGlobalAgents(t *testing.T) {
	root := filepath.Join("..", "..", "..", "agent-sandbox-config")
	if _, err := os.Stat(filepath.Join(root, "profiles")); os.IsNotExist(err) {
		t.Skipf("config repo checkout not found at %s", root)
	}
	names, err := List(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		p, err := Load(root, name)
		if err != nil {
			t.Errorf("profile %q: %v", name, err)
			continue
		}
		for cliName, agent := range p.GlobalAgents {
			raw, err := os.ReadFile(filepath.Join(root, "agents", agent, "agent.json"))
			if err != nil {
				t.Errorf("profile %q globalAgents[%q]: agent %q: %v", name, cliName, agent, err)
				continue
			}
			var manifest struct {
				Name string `json:"name"`
			}
			if err := json.Unmarshal(raw, &manifest); err != nil {
				t.Errorf("profile %q globalAgents[%q]: parse agent %q: %v", name, cliName, agent, err)
				continue
			}
			if manifest.Name != cliName {
				t.Errorf("profile %q globalAgents[%q] references agent %q whose agent.json name is %q", name, cliName, agent, manifest.Name)
			}
		}
	}
}

func TestLoadProfileMissingListsAvailable(t *testing.T) {
	root := t.TempDir()
	writeProfile(t, root, "default", `{}`, "")
	_, err := Load(root, "nope")
	if err == nil || !strings.Contains(err.Error(), "available: default") {
		t.Errorf("missing profile error must list available: %v", err)
	}
}

func TestProfileValidation(t *testing.T) {
	root := t.TempDir()
	writeProfile(t, root, "bad", `{"hostServices":[{"name":"a","port":1},{"name":"a","port":2}]}`, "")
	if _, err := Load(root, "bad"); err == nil || !strings.Contains(err.Error(), "duplicate hostService name") {
		t.Errorf("dup name: %v", err)
	}
	writeProfile(t, root, "bad2", `{"hostServices":[{"name":"a","port":1},{"name":"b","port":1}]}`, "")
	if _, err := Load(root, "bad2"); err == nil || !strings.Contains(err.Error(), "duplicate hostService port") {
		t.Errorf("dup port: %v", err)
	}
	writeProfile(t, root, "bad3", `{"hostServices":[{"name":"a","port":70000}]}`, "")
	if _, err := Load(root, "bad3"); err == nil {
		t.Error("out-of-range port must fail")
	}
}

// A profile MUST name its distro: no implicit fallback. The error names the
// supported set, and an unknown id is rejected with the same list.
func TestProfileRequiresDistro(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "profiles", "nodistro")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ports.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "profile.json"), []byte(`{"injectGitCredentials":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Load(root, "nodistro")
	if err == nil || !strings.Contains(err.Error(), `must set "distro"`) {
		t.Fatalf("missing distro must fail loudly: %v", err)
	}
	for _, id := range []string{"ubuntu", "kali"} {
		if !strings.Contains(err.Error(), id) {
			t.Errorf("error does not list %q: %v", id, err)
		}
	}

	// no profile.json at all is the same failure
	dir2 := filepath.Join(root, "profiles", "nofile")
	if err := os.MkdirAll(dir2, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir2, "ports.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(root, "nofile"); err == nil || !strings.Contains(err.Error(), "profile.json") {
		t.Errorf("missing profile.json must fail loudly: %v", err)
	}

	// unknown id
	writeProfile(t, root, "bogus", `{}`, `{"distro":"arch"}`)
	if _, err := Load(root, "bogus"); err == nil || !strings.Contains(err.Error(), "unknown distro") {
		t.Errorf("unknown distro must fail loudly: %v", err)
	}
}

// The distro resolves through the registry; kali and ubuntu are distinct.
func TestProfileDistroResolves(t *testing.T) {
	root := t.TempDir()
	writeProfile(t, root, "u", `{}`, `{"distro":"ubuntu"}`)
	writeProfile(t, root, "k", `{}`, `{"distro":"kali"}`)
	u, err := Load(root, "u")
	if err != nil {
		t.Fatal(err)
	}
	if u.Distro.ID != "ubuntu" || u.Distro.Name == "" {
		t.Errorf("ubuntu profile distro = %+v", u.Distro)
	}
	k, err := Load(root, "k")
	if err != nil {
		t.Fatal(err)
	}
	if k.Distro.ID != "kali" {
		t.Errorf("kali profile distro = %+v", k.Distro)
	}
}

func TestServicesSortedByPort(t *testing.T) {
	root := t.TempDir()
	writeProfile(t, root, "s", `{"hostServices":[{"name":"z","port":9000},{"name":"a","port":80}]}`, "")
	p, err := Load(root, "s")
	if err != nil {
		t.Fatal(err)
	}
	if p.HostServices[0].Port != 80 {
		t.Errorf("not sorted by port: %+v", p.HostServices)
	}
}

// injectGitCredentials=false drops github-token (the filter itself lives in
// internal/secrets; here assert the flag load).
func TestInjectGitCredentialsFilter(t *testing.T) {
	root := t.TempDir()
	writeProfile(t, root, "nogit", `{}`, `{"injectGitCredentials":false}`)
	p, err := Load(root, "nogit")
	if err != nil {
		t.Fatal(err)
	}
	if p.InjectGitCredentials {
		t.Fatal("expected false")
	}
	// the filter itself lives in internal/secrets; here assert the flag load
}

func TestDefaultAllowlistExact(t *testing.T) {
	// The default allowlist is the seeded profile's — assert via a seeded
	// profile end-to-end (EffectiveAllowlist has no baked union).
	must := []string{"api.anthropic.com", "github.com", "codeload.github.com", "uploads.github.com",
		"registry.npmjs.org", "mcr.microsoft.com", "*.data.mcr.microsoft.com", "login.ubuntu.com"}
	dir := filepath.Join(t.TempDir(), "profiles", "default")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ports.json"), []byte(firstrun.SeededPortsJSON()), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "profile.json"), []byte(`{"distro":"ubuntu"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := Load(filepath.Dir(filepath.Dir(dir)), "default")
	if err != nil {
		t.Fatalf("seeded profile does not load: %v", err)
	}
	eff, err := EffectiveAllowlist(p, "host.agent-sbx.internal")
	if err != nil {
		t.Fatalf("seeded entries fail grammar: %v", err)
	}
	set := map[string]bool{}
	for _, e := range eff {
		set[e] = true
	}
	for _, m := range must {
		if !set[m] {
			t.Errorf("seeded allowlist missing %q", m)
		}
	}
}

func TestEffectiveAllowlistUnion(t *testing.T) {
	root := t.TempDir()
	writeProfile(t, root, "u", `{"hostServices":[{"name":"litellm","port":4000}],"networkAllow":{"a":["api.example.com"],"b":["api.example.com:8443"]}}`, "")
	p, err := Load(root, "u")
	if err != nil {
		t.Fatal(err)
	}
	eff, err := EffectiveAllowlist(p, "host.agent-sbx.internal")
	if err != nil {
		t.Fatal(err)
	}
	// pooled across label keys, host-service entry present, sorted
	// (profile-only union — nothing is baked)
	joined := strings.Join(eff, "\n")
	for _, want := range []string{"api.example.com", "api.example.com:8443", "host.agent-sbx.internal:4000"} {
		if !strings.Contains(joined, want+"\n") && !strings.HasSuffix(joined, want) {
			t.Errorf("effective allowlist missing %q", want)
		}
	}
	// sorted
	for i := 1; i < len(eff); i++ {
		if eff[i-1] > eff[i] {
			t.Fatalf("not sorted at %d: %q > %q", i, eff[i-1], eff[i])
		}
	}
}

// Allowlist entry parse — every rejection case with exact-ish errors.
func TestParseAllowEntryRejections(t *testing.T) {
	cases := []struct{ in, wantSub string }{
		{"https://x.com", "URL-shaped"},
		{"x.com/path", "path/fragment"},
		{"*", "bare '*'"},
		{"a*c.com", "mid-pattern"},
		{"a b.com", "whitespace"},
		{"a:b:c", "more than one colon"},
		{"x.com:0", "out of range"},
		{"x.com:65536", "out of range"},
		{"x.com:abc", "not a number"},
		{"", "empty"},
	}
	for _, c := range cases {
		_, err := ParseAllowEntry(c.in)
		if err == nil || !strings.Contains(err.Error(), c.wantSub) {
			t.Errorf("ParseAllowEntry(%q) error = %v, want substring %q", c.in, err, c.wantSub)
		}
	}
}

func TestParseAllowEntryValid(t *testing.T) {
	cases := []struct {
		in   string
		host string
		wild bool
		port int
	}{
		{"api.example.com", "api.example.com", false, 0},
		{"*.example.com", "example.com", true, 0},
		{"api.example.com:8443", "api.example.com", false, 8443},
		{"*.example.com:443", "example.com", true, 443},
	}
	for _, c := range cases {
		got, err := ParseAllowEntry(c.in)
		if err != nil {
			t.Fatalf("%q: %v", c.in, err)
		}
		if got.Host != c.host || got.Wild != c.wild || got.Port != c.port {
			t.Errorf("%q → %+v, want host=%s wild=%v port=%d", c.in, got, c.host, c.wild, c.port)
		}
	}
}

func TestValidHostname(t *testing.T) {
	for _, ok := range []string{"x.com", "host.agent-sbx.internal", "a", "a-b.c.d"} {
		if !ValidHostname(ok) {
			t.Errorf("ValidHostname(%q) = false, want true", ok)
		}
	}
	for _, bad := range []string{"", "x y", "x\ny", `x"y`, "*.x.com", "x:8080", "x_y"} {
		if ValidHostname(bad) {
			t.Errorf("ValidHostname(%q) = true, want false", bad)
		}
	}
}
