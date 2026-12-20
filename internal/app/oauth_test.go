package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"asb/internal/cli"
	"asb/internal/config"
	"asb/internal/gateway"
	"asb/internal/oauth"
	"asb/internal/secrets"
	"asb/internal/state"
	"asb/internal/virt"
)

func TestClaudeOAuthHomesIncludeAliasesAcrossWorkspaces(t *testing.T) {
	root := t.TempDir()
	writeAgentDef(t, root, "claude", "claude", nil)
	writeAgentDef(t, root, "octopus", "claude", nil)
	writeAgentDef(t, root, "opencode", "opencode", nil)
	st := &state.State{Workspaces: []state.Workspace{
		{Name: "default", Agents: map[string]state.AgentStamp{"claude": {}, "octopus": {}, "opencode": {}}},
		{Name: "second", Agents: map[string]state.AgentStamp{"octopus": {}}},
	}}
	dirs, err := oauthHomes(root, st, "claude")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"/data/.config/workspace/default/agent-home/claude",
		"/data/.config/workspace/default/agent-home/octopus",
		"/data/.config/workspace/second/agent-home/octopus",
		"/home/agent/.claude",
	}
	if !reflect.DeepEqual(dirs, want) {
		t.Fatalf("OAuth homes=%v, want %v", dirs, want)
	}
	delete(st.Workspaces[0].Agents, "claude")
	delete(st.Workspaces[0].Agents, "octopus")
	delete(st.Workspaces[1].Agents, "octopus")
	dirs, err = oauthHomes(root, st, "claude")
	if err != nil || !reflect.DeepEqual(dirs, []string{"/home/agent/.claude"}) {
		t.Fatalf("OAuth homes without Claude workspace agents=%v, err=%v", dirs, err)
	}
}

func TestOAuthSecretsAgreeAcrossCreateAndWarm(t *testing.T) {
	root := t.TempDir()
	if _, err := secrets.EnsureAgeKey(root); err != nil {
		t.Fatal(err)
	}
	store := secrets.NewStore(root)
	logical, bindings := secrets.PresetClaude()
	if err := store.Set(secrets.GlobalScope, logical, secrets.NewSecret("static-api-token"), bindings); err != nil {
		t.Fatal(err)
	}
	logical, bindings = secrets.PresetGitHubOwner("nathjw")
	if err := store.Set(secrets.GlobalScope, logical, secrets.NewSecret("github-owner-token"), bindings); err != nil {
		t.Fatal(err)
	}
	m := oauth.Manager{Root: root, Provider: oauth.Claude()}
	token := oauth.Token{AccessToken: "oauth-access-secret", RefreshToken: "oauth-refresh-secret", Scopes: oauth.Claude().Scopes, ExpiresAt: time.Now().Add(time.Hour).UnixMilli()}
	if err := m.Save(token); err != nil {
		t.Fatal(err)
	}
	profile := &config.Profile{InjectGitCredentials: true}
	env := &Env{StateRoot: root}
	o := &CreateOrchestrator{Env: env, Console: &consoleAdapter{c: &fakeConsoleI{}}}
	created, createHash, err := o.mergedSecrets(&CreateInput{ID: "sbx", Profile: profile}, &state.State{ID: "sbx"}, "10.42.5.10")
	if err != nil {
		t.Fatal(err)
	}
	r := &RunFlow{Env: env, Console: &fakeConsoleI{}}
	warm, warmHash, err := r.mergedSecrets(&state.State{ID: "sbx"}, profile)
	if err != nil {
		t.Fatal(err)
	}
	if createHash != warmHash {
		t.Fatal("OAuth create/warm hash mismatch")
	}
	for _, b := range created {
		if strings.Contains(b.LogicalName, "github-token-") && b.GitHubOwner != "nathjw" {
			t.Fatal("create loses GitHub owner selection")
		}
	}
	body, _, err := gateway.RenderSecretInclude(warm, "10.42.5.10")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(body, "static-api-token") || strings.Contains(body, "oauth-refresh-secret") {
		t.Fatal("static or refresh token reaches gateway include")
	}
	if strings.Count(body, "Bearer oauth-access-secret") != 2 || !strings.Contains(body, "mcp-proxy.anthropic.com") {
		t.Fatal("inference and connectors do not both receive OAuth authentication")
	}
	if !strings.Contains(body, "port 443") {
		t.Fatal("OAuth injection permits cleartext HTTP")
	}
	token.AccessToken = "rotated-access"
	if err := m.Save(token); err != nil {
		t.Fatal(err)
	}
	_, newHash, err := r.mergedSecrets(&state.State{ID: "sbx"}, profile)
	if err != nil {
		t.Fatal(err)
	}
	if newHash == warmHash {
		t.Fatal("token rotation does not invalidate deployment hash")
	}
}

func TestOAuthPolicyPrecedesAllowRules(t *testing.T) {
	body := oauthPolicy("http_access allow all\n", "10.42.5.10")
	if strings.Index(body, "http_access deny") > strings.Index(body, "http_access allow") {
		t.Fatal("OAuth token exchange can bypass deny rules")
	}
	if !strings.Contains(body, "asb_oauth_src src 10.42.5.10") || !strings.Contains(body, "create_api_key") {
		t.Fatal("native credential exchanges are not source scoped and blocked")
	}
}

type growFailureProvider struct {
	failingProvider
	starts, stops []string
	networks      int
}

func (p *growFailureProvider) GetVMState(context.Context, string) (virt.VMState, error) {
	return virt.StateStopped, nil
}
func (p *growFailureProvider) ApplySizing(context.Context, string, int64, int64, string, int64) error {
	return nil
}
func (p *growFailureProvider) EnsureNetworksActive(context.Context, virt.NetworkPlan) error {
	p.networks++
	return nil
}
func (p *growFailureProvider) StartVM(_ context.Context, name string) error {
	p.starts = append(p.starts, name)
	if name == "sbx" {
		return errors.New("start fails")
	}
	return nil
}
func (p *growFailureProvider) StopVM(ctx context.Context, name string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	p.stops = append(p.stops, name)
	return nil
}

func TestResizeRetriesUnchangedRequestedDiskAndCleansUp(t *testing.T) {
	root, diskRoot := t.TempDir(), t.TempDir()
	vms := &state.VMS{Sandbox: state.VMRef{Name: "sbx"}, Gateway: state.VMRef{Name: "gw"}}
	seedDeleteFixture(t, root, diskRoot, "test", vms, filepath.Join(diskRoot, "workspaces", "test.vhdx"))
	provider := &growFailureProvider{}
	env := &Env{StateRoot: root, DiskRoot: diskRoot, Console: cli.NewConsole(), testProvider: provider}
	err := ResizeSandbox(context.Background(), env, "test", 0, "", "50G", "")
	if err == nil || !strings.Contains(err.Error(), "guest filesystem growth failed") {
		t.Fatalf("resize error=%v", err)
	}
	if provider.networks != 1 {
		t.Fatal("retry skips guest growth when persisted disk size already matches")
	}
	if strings.Join(provider.stops, ",") != "sbx,gw" {
		t.Fatalf("failed growth leaves VMs running: stopped=%v", provider.stops)
	}
}

func TestOAuthWorkerCancellationRemovesHeartbeat(t *testing.T) {
	root := t.TempDir()
	if _, err := secrets.EnsureAgeKey(root); err != nil {
		t.Fatal(err)
	}
	m := oauth.Manager{Root: root, Provider: oauth.Claude()}
	if err := m.Save(oauth.Token{AccessToken: "worker-access", RefreshToken: "worker-refresh", ExpiresAt: time.Now().Add(time.Hour).UnixMilli(), Scopes: oauth.Claude().Scopes}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- RunOAuthWorker(ctx, &Env{StateRoot: root}) }()
	deadline := time.After(5 * time.Second)
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for ReadOAuthWorkerStatus(root).PID == 0 {
		select {
		case <-deadline:
			t.Fatal("worker does not report ready")
		case <-tick.C:
		}
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("worker exit=%v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("worker ignores cancellation")
	}
	if _, err := os.Stat(filepath.Join(root, "oauth", "worker.json")); !os.IsNotExist(err) {
		t.Fatal("worker leaves a live heartbeat after exit")
	}
}

func TestCodexAndClaudeGatewayIsolation(t *testing.T) {
	root := t.TempDir()
	if _, err := secrets.EnsureAgeKey(root); err != nil {
		t.Fatal(err)
	}
	env := &Env{StateRoot: root}
	st := &state.State{ID: "box", VMS: &state.VMS{Sandbox: state.VMRef{IP: "10.42.5.10"}}}
	claude := oauth.Manager{Root: root, Provider: oauth.Claude()}
	codex := oauth.Manager{Root: root, Provider: oauth.Codex()}
	for _, m := range []oauth.Manager{claude, codex} {
		if err := m.Save(oauth.Token{AccessToken: m.Provider.Name + "-access", RefreshToken: "private-refresh", ExpiresAt: time.Now().Add(time.Hour).UnixMilli(), Scopes: m.Provider.Scopes}); err != nil {
			t.Fatal(err)
		}
	}
	check := func(claudeOn, codexOn bool) {
		t.Helper()
		body, err := renderOAuthGatewaySecrets(env, st, false)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(body, "private-refresh") || strings.Contains(body, "Bearer claude-access") != claudeOn || strings.Contains(body, "Bearer codex-access") != codexOn {
			t.Fatal("gateway has incorrect credentials")
		}
		if codexOn {
			for _, part := range []string{"dstdomain chatgpt.com", "port 443", "urlpath_regex ^/backend-api/codex/", "accounts/check", "_path asb_src"} {
				if !strings.Contains(body, part) {
					t.Errorf("Codex injection lacks %s", part)
				}
			}
		}
		policy, err := decorateOAuthPolicy(root, st.VMS.Sandbox.IP, "http_access allow all")
		if err != nil || strings.Contains(policy, "platform.claude.com") != claudeOn || strings.Contains(policy, "auth.openai.com") != codexOn || !strings.HasSuffix(policy, "http_access allow all") {
			t.Fatal("incorrect token exchange policy")
		}
		active, err := oauthConfigured(root)
		if err != nil || active != (claudeOn || codexOn) {
			t.Fatal("incorrect worker lifetime")
		}
	}
	check(true, true)
	if err := claude.Remove(); err != nil {
		t.Fatal(err)
	}
	check(false, true)
	if err := codex.Remove(); err != nil {
		t.Fatal(err)
	}
	check(false, false)
}
