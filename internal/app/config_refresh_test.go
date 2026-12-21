package app

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"asb/internal/cli"
	"asb/internal/gateway"
	"asb/internal/oauth"
	"asb/internal/secrets"
	"asb/internal/state"
	"asb/internal/virt"
)

type refreshProvider struct{ virt.Provider }

func (refreshProvider) SnapshotVMs(_ context.Context, names []string) (map[string]virt.VMInfo, error) {
	out := map[string]virt.VMInfo{}
	for _, name := range names {
		power := virt.StateRunning
		if name == "stopped" || name == "partial-gateway" {
			power = virt.StateStopped
		}
		out[name] = virt.VMInfo{Found: true, State: power}
	}
	return out, nil
}

func TestRefreshRunningSkipsStoppedAndContinuesAfterFailure(t *testing.T) {
	env := &Env{StateRoot: t.TempDir(), testProvider: refreshProvider{}}
	for _, id := range []string{"partial", "running", "stopped"} {
		st := &state.State{ID: id, SchemaVersion: state.SchemaVersion, VMS: &state.VMS{Sandbox: state.VMRef{Name: id}, Gateway: state.VMRef{Name: id + "-gateway"}}, Config: state.Config{ProfileName: "missing"}}
		if err := state.NewStore(env.SandboxDir(id)).Save(st); err != nil {
			t.Fatal(err)
		}
	}
	got, err := RefreshRunning(t.Context(), env)
	if err != nil || len(got) != 3 || got[0].Error != "gateway is Stopped" || got[1].Status != "Failed" || got[1].Error == "" || got[2].Status != "Skipped" {
		t.Fatalf("%+v %v", got, err)
	}
}

func refreshFixture(t *testing.T) *Env {
	t.Helper()
	env := &Env{StateRoot: t.TempDir(), testProvider: refreshProvider{}}
	dir := filepath.Join(env.StateRoot, "profiles", "demo")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for file, text := range map[string]string{"ports.json": "{}", "profile.json": `{"distro":"ubuntu"}`} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return env
}

func TestManualPushRefreshesEvenAnUnchangedEmptySecretSet(t *testing.T) {
	env := refreshFixture(t)
	// A missing sandbox IP makes the secret renderer fail before any SSH.
	// A routine refresh skips that renderer when the hashes already match.
	st := &state.State{
		ID: "running", SchemaVersion: state.SchemaVersion,
		Config: state.Config{ProfileName: "demo"},
		VMS:    &state.VMS{Sandbox: state.VMRef{Name: "running"}, Gateway: state.VMRef{Name: "gateway"}},
	}
	st.Security.SecretsHash = secrets.ResolvedHash(nil)
	http, err := gateway.RenderAllowlist(nil)
	if err != nil {
		t.Fatal(err)
	}
	dns, err := gateway.RenderDNSAllowlist(nil)
	if err != nil {
		t.Fatal(err)
	}
	st.Refresh.AllowlistHash = state.AllowlistHash(http, dns)
	store := state.NewStore(env.SandboxDir(st.ID))
	if err := store.Save(st); err != nil {
		t.Fatal(err)
	}
	if ok, err := RefreshRunningSandbox(t.Context(), env, st.ID, false); err != nil || !ok {
		t.Fatalf("routine refresh: %v, %v", ok, err)
	}
	if ok, err := RefreshRunningSandbox(t.Context(), env, st.ID, true); ok || err == nil || !strings.Contains(err.Error(), "sandbox IP required") {
		t.Fatalf("manual push: %v, %v", ok, err)
	}
	if saved, err := store.Load(); err != nil || saved.Security.SecretsHash != st.Security.SecretsHash {
		t.Fatalf("failed push changed the stored hash: %v", err)
	}
}

func TestRefreshFailsOnUnreadableOverrideAndContinues(t *testing.T) {
	env := refreshFixture(t)
	for _, id := range []string{"broken", "stopped"} {
		st := &state.State{
			ID: id, SchemaVersion: state.SchemaVersion,
			Config: state.Config{ProfileName: "demo"},
			VMS:    &state.VMS{Sandbox: state.VMRef{Name: id}, Gateway: state.VMRef{Name: id + "-gateway"}},
		}
		if err := state.NewStore(env.SandboxDir(id)).Save(st); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(env.StateRoot, "secrets"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(env.StateRoot, "secrets", "broken"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if ok, err := RefreshRunningSandbox(t.Context(), env, "broken", true); ok || err == nil || !strings.Contains(err.Error(), "broken") {
		t.Errorf("manual push: %v, %v", ok, err)
	}
	got, err := RefreshRunning(t.Context(), env)
	if err != nil || len(got) != 2 || got[0].Status != "Failed" || !strings.Contains(got[0].Error, "broken") || got[1].Status != "Skipped" {
		t.Fatalf("refresh all: %+v, %v", got, err)
	}
}

func TestActivationIncludeRejectsLostOverrideDirectory(t *testing.T) {
	env, st := oauthTargetFixture(t)
	store := secrets.NewStore(env.StateRoot)
	b := state.BindingRecord{LogicalName: "api", TargetHostPattern: "api.example.com", HeaderName: "Authorization", Scheme: "bearer"}
	for _, scope := range []string{secrets.GlobalScope, st.ID} {
		if err := store.Set(scope, b.LogicalName, secrets.NewSecret(scope+"-value"), []state.BindingRecord{b}); err != nil {
			t.Fatal(err)
		}
	}
	render := oauthProviders{}.activationInclude(env, st, true)
	if body, err := render(); err != nil || !strings.Contains(body, st.ID+"-value") {
		t.Fatalf("missing initial override: %v", err)
	}
	dir := filepath.Join(env.StateRoot, "secrets", st.ID)
	if err := os.Rename(dir, dir+".backup"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if body, err := render(); err == nil || body != "" {
		t.Fatal("deployment re-read returned an include despite unreadable sandbox bindings")
	}
}

func TestManualPushReportsProfileWarnings(t *testing.T) {
	env := refreshFixture(t)
	var warnings bytes.Buffer
	env.Console = &cli.Console{Out: &warnings, Err: &warnings, NoColor: true}
	st := &state.State{
		ID: "demo", SchemaVersion: state.SchemaVersion,
		Config: state.Config{ProfileName: "demo"},
		VMS:    &state.VMS{Sandbox: state.VMRef{Name: "demo"}, Gateway: state.VMRef{Name: "gateway"}},
	}
	if err := state.NewStore(env.SandboxDir(st.ID)).Save(st); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(env.StateRoot, "secrets", st.ID)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "github-token.json"), []byte(`[{"logicalName":"github-token"}]`), 0600); err != nil {
		t.Fatal(err)
	}
	// The profile filters this binding before the missing IP stops deployment.
	if _, err := RefreshRunningSandbox(t.Context(), env, st.ID, true); err == nil || !strings.Contains(warnings.String(), "injectGitCredentials=false") {
		t.Fatalf("missing profile warning: %q, %v", warnings.String(), err)
	}
}

// Verify the synthetic host login without contacting the provider.
type refreshProfileTransport struct{}

func (refreshProfileTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.String() != oauth.Claude().ProfileURL {
		return nil, errors.New("unexpected OAuth request")
	}
	return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
}

type offlineRefreshGateway struct {
	refreshProvider
	cancel context.CancelFunc
}

func (p offlineRefreshGateway) GetVMIP(context.Context, string) (string, error) {
	// Stop at the first attempted guest write, before SSH can dial.
	p.cancel()
	return "192.0.2.1", nil
}

func TestManualPushRequiresPolicyBeforeOAuthBearer(t *testing.T) {
	env := refreshFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	env.testProvider = offlineRefreshGateway{cancel: cancel}
	old := http.DefaultTransport
	http.DefaultTransport = refreshProfileTransport{}
	defer func() { http.DefaultTransport = old }()
	if _, err := secrets.EnsureAgeKey(env.StateRoot); err != nil {
		t.Fatal(err)
	}
	m := oauth.Manager{Root: env.StateRoot, Provider: oauth.Claude()}
	if err := m.Save(oauth.Token{AccessToken: "fixture", RefreshToken: "refresh", Scopes: m.Provider.Scopes, ExpiresAt: time.Now().Add(time.Hour).UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(env.StateRoot, "profiles", "demo")
	if err := os.WriteFile(filepath.Join(dir, "ports.json"), []byte(`{"networkAllow":{"api":["api.anthropic.com"]}}`), 0600); err != nil {
		t.Fatal(err)
	}
	st := &state.State{
		ID: "demo", SchemaVersion: state.SchemaVersion,
		Config: state.Config{ProfileName: "demo"},
		VMS:    &state.VMS{Sandbox: state.VMRef{Name: "demo", IP: "10.42.5.10"}, Gateway: state.VMRef{Name: "gateway"}},
	}
	st.Security.SecretsHash = "before-login"
	st.Refresh.AllowlistHash = "before-login"
	store := state.NewStore(env.SandboxDir(st.ID))
	if err := store.Save(st); err != nil {
		t.Fatal(err)
	}
	ok, err := RefreshRunningSandbox(ctx, env, st.ID, true)
	if ok || !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), squidAllowlistPath+".candidate") {
		t.Fatalf("first gateway write must install the OAuth restrictions: %v", err)
	}
	if saved, err := store.Load(); err != nil || saved.Security.SecretsHash != "" || saved.Refresh.AllowlistHash != "" {
		t.Fatalf("failed activation left stale hashes: %v", err)
	}
	if registered, err := readOAuthTarget(env, st); err != nil || registered.hasActive() {
		t.Fatalf("failed activation enabled renewal: %v, %v", registered, err)
	}
}
