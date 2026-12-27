package app

import (
	"crypto/ed25519"
	"path/filepath"
	"testing"
	"time"

	"asb/internal/gateway"
	"asb/internal/harnesses"
	"asb/internal/oauth"
	"asb/internal/secrets"
	"asb/internal/state"

	"golang.org/x/crypto/ssh"
)

func TestTailnetExampleAndDedicatedBinding(t *testing.T) {
	root := filepath.Join("..", "..", "examples", "tailnet")
	m, _, err := harnesses.Load(root, "tailnet")
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateTailnet(root, m); err != nil {
		t.Fatal(err)
	}
	pub, _, _ := ed25519.GenerateKey(nil)
	key, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	pin := string(ssh.MarshalAuthorizedKey(key))
	fixture := func() *state.State {
		return &state.State{
			ID: m.Tailnet.SandboxID(), Status: state.StatusReady,
			Config: state.Config{ProfileName: "tailnet", Tailnet: &state.TailnetBinding{Harness: "tailnet", Hostname: m.Tailnet.Hostname, HostID: "first"}},
			VMS:    &state.VMS{PublisherHostKey: pin}, Workspaces: []state.Workspace{{Name: "default", Agent: "tailnet"}},
		}
	}
	if err := CheckTailnetBinding(fixture(), m, "first"); err != nil {
		t.Fatal(err)
	}
	for name, alter := range map[string]func(*state.State){
		"changed AO identity": func(s *state.State) { s.Config.Tailnet.HostID = "replacement" },
		"unrelated pair":      func(s *state.State) { s.Config.Tailnet = nil },
		"workspace":           func(s *state.State) { s.Workspaces[0].HostPath = new("repo") },
		"another harness":     func(s *state.State) { s.Harnesses = map[string]string{"other": "vm"} },
		"missing pin":         func(s *state.State) { s.VMS.PublisherHostKey = "" },
		"ambiguous pin":       func(s *state.State) { s.VMS.PublisherHostKey = pin + pin },
		"hostname change":     func(s *state.State) { s.Config.Tailnet.Hostname = "other" },
		"profile change":      func(s *state.State) { s.Config.ProfileName = "other" },
	} {
		st := fixture()
		alter(st)
		if err := CheckTailnetBinding(st, m, "first"); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
}

func TestTailnetExcludesHostSecrets(t *testing.T) {
	root := t.TempDir()
	if _, err := secrets.EnsureAgeKey(root); err != nil {
		t.Fatal(err)
	}
	logical, bindings := secrets.PresetClaude()
	if err := secrets.NewStore(root).Set(secrets.GlobalScope, logical, secrets.NewSecret("host-secret"), bindings); err != nil {
		t.Fatal(err)
	}
	manager := oauth.Manager{Root: root, Provider: oauth.Claude()}
	if err := manager.Save(oauth.Token{AccessToken: "fixture", RefreshToken: "private", ExpiresAt: time.Now().Add(time.Hour).UnixMilli(), Scopes: manager.Provider.Scopes}); err != nil {
		t.Fatal(err)
	}
	st := &state.State{ID: "test", VMS: &state.VMS{Sandbox: state.VMRef{IP: "10.42.5.10"}}}
	if len(sandboxOAuthProviders(root, st)) == 0 {
		t.Fatal("missing host login fixture")
	}
	st.Config.Tailnet = &state.TailnetBinding{HostID: "node"}
	if len(sandboxOAuthProviders(root, st)) != 0 {
		t.Fatal("publisher selects a host login")
	}
	src, _, hash, err := resolveGatewaySecrets(root, st, true, nil)
	if err != nil || len(src) != 0 || hash != secrets.ResolvedHash(nil) {
		t.Fatal("host credentials selected for publisher")
	}
	body, err := renderOAuthGatewaySecrets(&Env{StateRoot: root}, st, true)
	empty, _, _ := gateway.RenderSecretInclude(nil, st.VMS.Sandbox.IP)
	if err != nil || body != empty {
		t.Fatal("publisher deployment includes a host secret")
	}
}
