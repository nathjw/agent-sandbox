package app

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"asb/internal/oauth"
	"asb/internal/secrets"
	"asb/internal/state"
)

func oauthTargetFixture(t *testing.T) (*Env, *state.State) {
	t.Helper()
	root := t.TempDir()
	if _, err := secrets.EnsureAgeKey(root); err != nil {
		t.Fatal(err)
	}
	return &Env{StateRoot: root}, &state.State{ID: "test", SchemaVersion: state.SchemaVersion, VMS: &state.VMS{Gateway: state.VMRef{Name: "gateway"}, Sandbox: state.VMRef{IP: "10.42.5.10"}}}
}

func TestOAuthTargetRenewalRequiresActivation(t *testing.T) {
	env, st := oauthTargetFixture(t)
	save := func(p oauth.Provider, value string) {
		t.Helper()
		m := oauth.Manager{Root: env.StateRoot, Provider: p}
		if err := m.Save(oauth.Token{AccessToken: value, RefreshToken: "private", Scopes: p.Scopes, ExpiresAt: time.Now().Add(time.Hour).UnixMilli()}); err != nil {
			t.Fatal(err)
		}
	}
	activate := func() {
		t.Helper()
		if err := registerOAuthSandbox(env, st, configuredOAuthProviders(env.StateRoot)); err != nil {
			t.Fatal(err)
		}
	}
	check := func(claude string, codex bool) {
		t.Helper()
		registered, err := readOAuthTarget(env, st)
		if err != nil {
			t.Fatal(err)
		}
		remaining := registered.configured(env.StateRoot)
		body, err := remaining.renderSecrets(env, st, false)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(body, "Bearer "+claude) || strings.Contains(body, "Bearer codex-token") != codex || strings.Contains(remaining.decorate(st.VMS.Sandbox.IP, ""), "auth.openai.com") != codex {
			t.Fatal("renewal uses a stale token or an unactivated provider")
		}
	}
	save(oauth.Claude(), "first")
	activate()
	check("first", false)
	save(oauth.Codex(), "codex-token")
	save(oauth.Claude(), "rotated")
	check("rotated", false)
	activate()
	check("rotated", true)
	if err := os.WriteFile(oauthTargetPath(env, st), []byte(st.VMS.Gateway.Name), 0600); err != nil {
		t.Fatal(err)
	}
	check("rotated", false)
	st.VMS.Gateway.Name = "replacement"
	if oauthSandboxRegistered(env, st) {
		t.Fatal("legacy registration follows a replacement gateway")
	}
}

func TestOAuthLogoutWithMissingLinkedClaude(t *testing.T) {
	env, st := oauthTargetFixture(t)
	dir := t.TempDir()
	path := filepath.Join(dir, ".credentials.json")
	claude := oauth.Token{AccessToken: "access", RefreshToken: "refresh", Scopes: oauth.Claude().Scopes, ExpiresAt: time.Now().Add(time.Hour).UnixMilli()}
	data, _ := json.Marshal(map[string]oauth.Token{"claudeAiOauth": claude})
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := (oauth.Manager{Root: env.StateRoot, Provider: oauth.Claude()}).LinkNative(dir); err != nil {
		t.Fatal(err)
	}
	codex := oauth.Manager{Root: env.StateRoot, Provider: oauth.Codex()}
	if err := codex.Save(oauth.Token{AccessToken: "codex", RefreshToken: "refresh"}); err != nil {
		t.Fatal(err)
	}
	registered := configuredOAuthProviders(env.StateRoot)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := codex.Remove(); err != nil {
		t.Fatal(err)
	}
	remaining := registered.configured(env.StateRoot)
	if !maps.Equal(remaining, oauthProviders{"claude": true}) {
		t.Fatal("unavailable Claude login treated as logged out")
	}
	plan := logoutSandboxPlan(st, remaining)
	fixture := sandboxOAuthFixture(t)
	home := t.TempDir()
	auth := filepath.Join(home, "auth.json")
	if err := os.WriteFile(auth, []byte("local"), 0600); err != nil {
		t.Fatal(err)
	}
	fixture.CodexHomes = []string{home}
	creds, _ := oauth.CodexSandboxCredentials(oauth.Token{AccountUUID: "account"})
	fixture.CodexCredentials = string(creds)
	fixture.Profile = codexProfile + claudeProfile
	if _, _, err := runSandboxOAuthScript(t, fixture); err != nil {
		t.Fatal(err)
	}
	plan.ProfilePath = fixture.ProfilePath
	plan.CodexHomes = fixture.CodexHomes
	if _, _, err := runSandboxOAuthScript(t, plan); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{auth: "local", plan.ProfilePath: claudeProfile, filepath.Join(fixture.Homes[0], ".credentials.json"): fixture.Credentials} {
		if data, err := os.ReadFile(path); err != nil || string(data) != want {
			t.Fatalf("incorrect guest file after partial logout: %s", path)
		}
	}
}

func TestOAuthActivationInvalidatesPersistedWarmGates(t *testing.T) {
	env, st := oauthTargetFixture(t)
	store := state.NewStore(env.SandboxDir(st.ID))
	st.Security.SecretsHash = "before-login"
	st.Refresh.AllowlistHash = "before-login"
	st.Refresh.GitIdentityHash = "unchanged"
	if err := store.Save(st); err != nil {
		t.Fatal(err)
	}
	if err := store.InvalidateGatewayHashes(st.VMS.Gateway.Name); err != nil {
		t.Fatal(err)
	}
	next, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if next.Security.SecretsHash != "" || next.Refresh.AllowlistHash != "" || next.Refresh.GitIdentityHash != "unchanged" {
		t.Fatal("incorrect warm refresh gates after standalone activation")
	}
}

func TestPendingOAuthActivationAllowsCleanupOnly(t *testing.T) {
	env, st := oauthTargetFixture(t)
	claude := oauth.Manager{Root: env.StateRoot, Provider: oauth.Claude()}
	codex := oauth.Manager{Root: env.StateRoot, Provider: oauth.Codex()}
	for _, m := range []oauth.Manager{claude, codex} {
		if err := m.Save(oauth.Token{AccessToken: m.Provider.Name + "-access", RefreshToken: "private", Scopes: m.Provider.Scopes, ExpiresAt: time.Now().Add(time.Hour).UnixMilli()}); err != nil {
			t.Fatal(err)
		}
	}
	if err := registerOAuthSandbox(env, st, oauthProviders{"claude": true}); err != nil {
		t.Fatal(err)
	}
	enabled := configuredOAuthProviders(env.StateRoot)
	body, err := enabled.activationInclude(env, st, false)()
	if err != nil || !strings.Contains(body, "Bearer codex-access") {
		t.Fatal("activation did not render Codex")
	}
	// The gateway receives the include, but guest setup fails before promotion.
	target, err := readOAuthTarget(env, st)
	if err != nil || !maps.Equal(target, oauthProviders{"claude": true, "codex": false}) {
		t.Fatal("pending deployment is not durably tracked")
	}
	renewable := target.configured(env.StateRoot)
	body, err = renewable.renderSecrets(env, st, false)
	if err != nil || strings.Contains(body, "codex-access") || !strings.Contains(body, "Bearer claude-access") {
		t.Fatal("renewal includes pending Codex or drops active Claude")
	}
	if err := codex.Remove(); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(target.configured(env.StateRoot), oauthProviders{"claude": true}) {
		t.Fatal("logout cannot identify pending Codex for cleanup")
	}
}

func TestOAuthActivationFailsClosedOnRegistrationError(t *testing.T) {
	env, st := oauthTargetFixture(t)
	m := oauth.Manager{Root: env.StateRoot, Provider: oauth.Codex()}
	if err := m.Save(oauth.Token{AccessToken: "codex-access", RefreshToken: "private", ExpiresAt: time.Now().Add(time.Hour).UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Dir(oauthTargetPath(env, st)), []byte("blocked"), 0600); err != nil {
		t.Fatal(err)
	}
	body, err := configuredOAuthProviders(env.StateRoot).activationInclude(env, st, false)()
	if err == nil || body != "" {
		t.Fatal("untracked gateway receives an include")
	}
}

// The snapshot reports a running gateway without a cached IP. Any attempt
// to change its live policy requires a lookup before the first SSH write.
type logoutProvider struct {
	refreshProvider
	t *testing.T
}

func (p logoutProvider) GetVMIP(context.Context, string) (string, error) {
	p.t.Fatal("logout tries to change the gateway before the secret render succeeds")
	return "", nil
}

func TestFailedLogoutRenderKeepsGatewayRestrictions(t *testing.T) {
	env := refreshFixture(t)
	env.testProvider = logoutProvider{t: t}
	st := &state.State{
		ID: "demo", SchemaVersion: state.SchemaVersion,
		Config: state.Config{ProfileName: "demo"},
		VMS:    &state.VMS{Sandbox: state.VMRef{Name: "demo", IP: "10.42.5.10"}, Gateway: state.VMRef{Name: "gateway"}},
	}
	if err := state.NewStore(env.SandboxDir(st.ID)).Save(st); err != nil {
		t.Fatal(err)
	}
	// The host login has been removed, but Claude is still live on the gateway.
	active := oauthProviders{"claude": true}
	if err := registerOAuthSandbox(env, st, active); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(env.StateRoot, "secrets", st.ID)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "unrelated.json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := ClearOAuthGateways(t.Context(), env); err == nil || !strings.Contains(err.Error(), "invalid binding metadata") {
			t.Fatalf("logout render error = %v", err)
		}
		if got, err := readOAuthTarget(env, st); err != nil || !maps.Equal(got, active) {
			t.Fatalf("lost cleanup registration: %v, %v", got, err)
		}
	}
}

func TestOAuthProviderSwitchRetainsRestrictionsThroughSwap(t *testing.T) {
	const ip, allow = "10.42.5.10", "http_access allow all\n"
	// A failed activation can leave a bearer live before it is renewable.
	registered := oauthProviders{"claude": false}
	old := oauthProviders{"claude": true}.decorate(ip, allow)
	both := oauthProviders{"claude": true, "codex": true}.decorate(ip, allow)
	for _, next := range []oauthProviders{{}, {"codex": true}} {
		wantDuringSwap := old
		if next.hasActive() {
			wantDuringSwap = both
		}
		policy := old
		push := func(body string) error {
			policy = body
			return nil
		}
		swapFailed := errors.New("swap failed")
		swap := func() error {
			if policy != wantDuringSwap {
				t.Fatal("gateway lacks the required restrictions during the swap")
			}
			return swapFailed
		}
		if err := next.deployIncludes(registered, ip, allow, push, swap); !errors.Is(err, swapFailed) || policy != wantDuringSwap {
			t.Fatal("failed secret swap relaxed the policy")
		}
		swapFailed = nil
		if err := next.deployIncludes(registered, ip, allow, push, swap); err != nil || policy != next.decorate(ip, allow) {
			t.Fatal("successful retry did not apply the new policy")
		}
	}
}

func TestOAuthPolicyFailureBlocksBearerSwap(t *testing.T) {
	enabled := oauthProviders{"claude": true}
	const allow = "http_access allow all\n"
	const ip = "10.42.5.10"
	failed := errors.New("policy installation failed")
	pushPolicy := func(body string) error {
		if body != oauthPolicy(allow, ip) {
			t.Fatal("missing Claude restrictions before activation")
		}
		return failed
	}
	swap := func() error {
		t.Fatal("attempted bearer swap after policy installation failed")
		return nil
	}
	if err := enabled.deployIncludes(nil, ip, allow, pushPolicy, swap); !errors.Is(err, failed) {
		t.Fatalf("policy failure not reported: %v", err)
	}
}
