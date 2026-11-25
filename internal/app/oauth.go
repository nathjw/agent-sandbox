package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"asb/internal/agents"
	"asb/internal/config"
	"asb/internal/gateway"
	"asb/internal/guest"
	"asb/internal/oauth"
	"asb/internal/secrets"
	"asb/internal/state"
)

func oauthManager(env *Env) oauth.Manager {
	return oauth.Manager{Root: env.StateRoot, Provider: oauth.Claude()}
}

// EnsureOAuthLogin renews an enabled session before a VM operation. Revoked
// refresh tokens bring the browser flow back to the host invocation.
func EnsureOAuthLogin(ctx context.Context, env *Env) error {
	m := oauthManager(env)
	t, err := m.Load()
	if err != nil && !errors.Is(err, oauth.ErrReauthRequired) || err == nil && t == nil {
		return err
	}
	_, err = m.Check(ctx)
	if errors.Is(err, oauth.ErrReauthRequired) {
		env.Console.WriteLine("Claude OAuth login requires authorization. Opening the browser.")
		return m.Login(ctx, func(u string) { env.Console.WriteLine("Authorize Claude for asb: %s", u) }, nil)
	}
	return err
}

func resolveGatewaySecrets(root, id string, injectGit bool) ([]secrets.ResolvedBinding, []string, string, error) {
	resolved, warnings, hash, err := secrets.ResolveEffective(secrets.NewStore(root), id, injectGit)
	if err != nil {
		return nil, warnings, "", err
	}
	p := oauth.Claude()
	t, err := (oauth.Manager{Root: root, Provider: p}).Load()
	if err != nil {
		return nil, warnings, "", err
	}
	if t == nil {
		return resolved, warnings, hash, nil
	}
	filtered := resolved[:0]
	for _, r := range resolved {
		reserved := false
		for _, host := range p.Hosts {
			if strings.EqualFold(r.Binding.TargetHostPattern, host) && (strings.EqualFold(r.Binding.HeaderName, "Authorization") || strings.EqualFold(r.Binding.HeaderName, "x-api-key")) {
				reserved = true
			}
		}
		if !reserved {
			filtered = append(filtered, r)
		}
	}
	resolved = filtered
	// Emptying a failed/expired credential strips the client placeholder
	// without injecting an expired token. The next host invocation reauthenticates.
	access := ""
	if t.ValidFor(0) {
		access = t.AccessToken
	}
	for _, host := range p.Hosts {
		resolved = append(resolved, secrets.ResolvedBinding{Binding: state.BindingRecord{LogicalName: "oauth-" + p.Name, HeaderName: "Authorization", TargetHostPattern: host, TargetPort: 443, Scheme: "bearer"}, Value: access})
	}
	bindings := make([]state.BindingRecord, 0, len(resolved))
	values := map[string]string{}
	for _, r := range resolved {
		bindings = append(bindings, r.Binding)
		if r.Value != "" {
			values[r.Binding.LogicalName] = r.Value
		}
	}
	return resolved, warnings, state.SecretCanonicalHash(bindings, values), nil
}

// OAuthPolicy blocks native token exchanges inside an OAuth-enabled sandbox.
// Authorization codes and token responses travel only through the host login.
func oauthPolicy(body, ip string) string {
	return fmt.Sprintf(`acl asb_oauth_src src %s
acl asb_oauth_platform dstdomain platform.claude.com
acl asb_oauth_api dstdomain api.anthropic.com
acl asb_oauth_secret_path urlpath_regex -i ^/v1/oauth/token([/?]|$) ^/api/oauth/claude_cli/create_api_key([/?]|$)
http_access deny asb_oauth_src asb_oauth_platform
http_access deny asb_oauth_src asb_oauth_api asb_oauth_secret_path
`, ip) + body
}

func decorateOAuthPolicy(root, ip, body string) (string, error) {
	t, err := (oauth.Manager{Root: root, Provider: oauth.Claude()}).Load()
	if err != nil {
		return "", err
	}
	if t == nil {
		return body, nil
	}
	return oauthPolicy(body, ip), nil
}

// configureSandboxOAuth installs a full-login credential shape with public
// placeholders. It overrides the template's inference-only environment token.
func configureSandboxOAuth(ctx context.Context, env *Env, st *state.State) error {
	t, err := oauthManager(env).Load()
	if err != nil {
		return err
	}
	sb := &GuestAdapter{VMName: st.VMS.Sandbox.Name, Key: loadGuestKey(env), ResolveIP: env.ResolveVMIP()}
	if t == nil {
		// The file is owned by asb; an absent file is already the disabled state.
		_, _, _, err := sb.execRoot(ctx, guest.RootBashScriptInvocation("disable-oauth", `if test -f /etc/profile.d/zz-asb-oauth.sh; then rm -f /etc/profile.d/zz-asb-oauth.sh; fi`), 30*time.Second)
		return err
	}
	credentials, err := oauth.SandboxCredentials(*t)
	if err != nil {
		return err
	}
	dirs, err := claudeOAuthHomes(env.StateRoot, st)
	if err != nil {
		return err
	}
	const profile = `unset CLAUDE_CODE_OAUTH_TOKEN CLAUDE_CODE_OAUTH_REFRESH_TOKEN ANTHROPIC_AUTH_TOKEN ANTHROPIC_API_KEY
`
	if err := sb.pushText(ctx, []byte(profile), "/etc/profile.d/zz-asb-oauth.sh", "0644", "root:root"); err != nil {
		return err
	}
	for _, dir := range dirs {
		// Claude may use its default config directory or an agent's configured
		// home. Both receive the same non-secret login representation.
		exit, _, _, err := sb.execAgent(ctx, "mkdir -p "+guest.POSIXSingleQuote(dir), 30*time.Second)
		if err != nil {
			return err
		}
		if exit != 0 {
			return fmt.Errorf("create Claude OAuth config directory")
		}
		if err := sb.pushText(ctx, credentials, dir+"/.credentials.json", "0600", "agent:agent"); err != nil {
			return err
		}
	}
	// Onboarding metadata accompanies the public credential. Existing user
	// preferences survive; only account and first-launch fields are managed.
	metadata, _ := json.Marshal(map[string]any{"accountUuid": t.AccountUUID, "organizationUuid": t.OrganizationUUID})
	paths := []string{"/home/agent/.claude.json"}
	for _, dir := range dirs {
		paths = append(paths, dir+"/.claude.json")
	}
	pathJSON, _ := json.Marshal(paths)
	script := `import json,pathlib,sys
for path in json.loads(sys.argv[1]):
 p=pathlib.Path(path)
 try: d=json.loads(p.read_text())
 except FileNotFoundError: d={}
 d["hasCompletedOnboarding"]=True
 d["oauthAccount"]=json.loads(sys.argv[2])
 p.write_text(json.dumps(d))
 p.chmod(0o600)
`
	exit, _, _, err := sb.execAgent(ctx, guest.PythonStdin(script, string(pathJSON), string(metadata)), 30*time.Second)
	if err != nil {
		return err
	}
	if exit != 0 {
		return fmt.Errorf("Claude OAuth onboarding setup failed")
	}
	return nil
}

func claudeOAuthHomes(root string, st *state.State) ([]string, error) {
	dirSet := map[string]bool{"/home/agent/.claude": true}
	for _, ws := range st.Workspaces {
		for name := range ws.Agents {
			manifest, _, err := agents.Load(root, name)
			if err != nil {
				return nil, err
			}
			if manifest.UsesCLI("claude") {
				dirSet[ws.AgentHomePath(name)] = true
			}
		}
	}
	dirs := make([]string, 0, len(dirSet))
	for dir := range dirSet {
		dirs = append(dirs, dir)
	}
	sort.Strings(dirs)
	return dirs, nil
}

func registerOAuthSandbox(env *Env, st *state.State) error {
	if st.VMS == nil {
		return nil
	}
	dir := filepath.Join(env.StateRoot, "oauth", "targets")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, st.ID), []byte(st.VMS.Gateway.Name), 0o600)
}

func oauthSandboxRegistered(env *Env, st *state.State) bool {
	if st.VMS == nil {
		return false
	}
	b, err := os.ReadFile(filepath.Join(env.StateRoot, "oauth", "targets", st.ID))
	return err == nil && string(b) == st.VMS.Gateway.Name
}

// ActivateOAuthSandbox applies an enabled login to a started VM pair.
func ActivateOAuthSandbox(ctx context.Context, env *Env, st *state.State) error {
	t, err := oauthManager(env).Load()
	if err != nil && !errors.Is(err, oauth.ErrReauthRequired) {
		return err
	}
	active := t != nil || errors.Is(err, oauth.ErrReauthRequired)
	if !active && !oauthSandboxRegistered(env, st) {
		return nil
	}
	if active {
		if err := EnsureOAuthLogin(ctx, env); err != nil {
			return err
		}
	}
	profile, err := config.Load(env.StateRoot, st.Config.ProfileName)
	if err != nil {
		return err
	}
	entries, err := config.EffectiveAllowlist(profile, gateway.HostServicesHostname)
	if err != nil {
		return err
	}
	body, err := gateway.RenderAllowlistWithWebSocket(entries, profile.WebSocketAllow)
	if err != nil {
		return err
	}
	g := &GatewayAdapter{HostStateRoot: env.StateRoot, Guest: &GuestAdapter{VMName: st.VMS.Gateway.Name, Key: loadGuestKey(env), ResolveIP: env.ResolveVMIP()}}
	g.CurrentSecretInclude = func() (string, error) { return renderOAuthGatewaySecrets(env, st, profile.InjectGitCredentials) }
	if active {
		body = oauthPolicy(body, st.VMS.Sandbox.IP)
	}
	if err := g.PushAllowlistInclude(ctx, body); err != nil {
		return err
	}
	secretBody, err := renderOAuthGatewaySecrets(env, st, profile.InjectGitCredentials)
	if err != nil {
		return err
	}
	if err := g.PushSecretInclude(ctx, secretBody); err != nil {
		return err
	}
	if err := configureSandboxOAuth(ctx, env, st); err != nil {
		return err
	}
	if !active {
		if err := os.Remove(filepath.Join(env.StateRoot, "oauth", "targets", st.ID)); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	if err := registerOAuthSandbox(env, st); err != nil {
		return err
	}
	return EnsureOAuthWorker(ctx, env)
}

func renderOAuthGatewaySecrets(env *Env, st *state.State, injectGit bool) (string, error) {
	resolved, _, _, err := resolveGatewaySecrets(env.StateRoot, st.ID, injectGit)
	if err != nil {
		return "", err
	}
	src := make([]gateway.SecretSource, 0, len(resolved))
	for _, r := range resolved {
		src = append(src, gateway.SecretSource{Binding: r.Binding, Value: r.Value, Missing: r.Missing})
	}
	body, _, err := gateway.RenderSecretInclude(src, st.VMS.Sandbox.IP)
	return body, err
}
