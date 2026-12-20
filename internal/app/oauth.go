package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"asb/internal/config"
	"asb/internal/gateway"
	"asb/internal/oauth"
	"asb/internal/secrets"
	"asb/internal/state"
)

func oauthConfigured(root string) (bool, error) {
	for _, p := range oauth.Providers() {
		t, err := (oauth.Manager{Root: root, Provider: p}).Load()
		if errors.Is(err, oauth.ErrReauthRequired) {
			return true, nil
		}
		if err != nil || t != nil {
			return t != nil, err
		}
	}
	return false, nil
}

// EnsureOAuthLogin renews an enabled session before a VM operation. Revoked
// refresh tokens bring the browser flow back to the host invocation.
func EnsureOAuthLogin(ctx context.Context, env *Env) error {
	for _, p := range oauth.Providers() {
		m := oauth.Manager{Root: env.StateRoot, Provider: p}
		t, err := m.Load()
		if err == nil && t == nil {
			continue
		}
		if err != nil && !errors.Is(err, oauth.ErrReauthRequired) {
			return err
		}
		_, err = m.Check(ctx)
		if errors.Is(err, oauth.ErrReauthRequired) {
			env.Console.WriteLine("%s OAuth login requires authorization. Opening the browser.", p.DisplayName)
			err = m.Login(ctx, func(u string) { env.Console.WriteLine("Authorize %s for asb: %s", p.DisplayName, u) }, nil)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func resolveGatewaySecrets(root, id string, injectGit bool) ([]secrets.ResolvedBinding, []string, string, error) {
	resolved, warnings, _, err := secrets.ResolveEffective(secrets.NewStore(root), id, injectGit)
	if err != nil {
		return nil, warnings, "", err
	}
	for _, p := range oauth.Providers() {
		t, err := (oauth.Manager{Root: root, Provider: p}).Load()
		if err != nil {
			// A broken login must not pin stale tokens or block deployment
			// of the other provider's rotation or logout.
			warnings = append(warnings, fmt.Sprintf("%s OAuth unavailable: %v", p.DisplayName, err))
			t = &oauth.Token{}
		}
		if t == nil {
			continue
		}
		filtered := resolved[:0]
		for _, r := range resolved {
			reserved := false
			for _, host := range p.Hosts {
				if !strings.EqualFold(r.Binding.TargetHostPattern, host) {
					continue
				}
				reserved = strings.EqualFold(r.Binding.HeaderName, "Authorization") ||
					(p.Name == "claude" && strings.EqualFold(r.Binding.HeaderName, "x-api-key"))
				break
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
			resolved = append(resolved, secrets.ResolvedBinding{Binding: state.BindingRecord{LogicalName: "oauth:" + p.Name, HeaderName: "Authorization", TargetHostPattern: host, TargetPort: 443, Scheme: "bearer"}, Value: access})
		}
	}
	return resolved, warnings, secrets.ResolvedHash(resolved), nil
}

// oauthPolicy blocks native token exchanges inside an OAuth-enabled sandbox.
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
	for _, p := range oauth.Providers() {
		t, err := (oauth.Manager{Root: root, Provider: p}).Load()
		if err == nil && t == nil {
			continue
		}
		switch p.Name {
		case "claude":
			body = oauthPolicy(body, ip)
		case "codex":
			body = fmt.Sprintf(`acl asb_codex_src src %s
acl asb_codex_auth dstdomain auth.openai.com auth0.openai.com
http_access deny asb_codex_src asb_codex_auth
`, ip) + body
		}
	}
	return body, nil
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
	if err := EnsureOAuthLogin(ctx, env); err != nil {
		return err
	}
	active, err := oauthConfigured(env.StateRoot)
	if err != nil {
		return err
	}
	if !active && !oauthSandboxRegistered(env, st) {
		return nil
	}
	if err := activateOAuthSandbox(ctx, env, st, snapshotFor(ctx, env, st)); err != nil {
		return err
	}
	if active {
		return EnsureOAuthWorker(ctx, env)
	}
	return nil
}

func activateOAuthSandbox(ctx context.Context, env *Env, st *state.State, snap *VMSnapshot) error {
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
	key := loadGuestKey(env)
	g := &GatewayAdapter{HostStateRoot: env.StateRoot, Guest: &GuestAdapter{VMName: st.VMS.Gateway.Name, Key: key, ResolveIP: snap.ResolveIP()}}
	g.CurrentSecretInclude = func() (string, error) { return renderOAuthGatewaySecrets(env, st, profile.InjectGitCredentials) }
	body, err = decorateOAuthPolicy(env.StateRoot, st.VMS.Sandbox.IP, body)
	if err != nil {
		return err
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
	sb := &GuestAdapter{VMName: st.VMS.Sandbox.Name, Key: key, ResolveIP: snap.ResolveIP()}
	if err := configureSandboxOAuth(ctx, env, st, sb); err != nil {
		return err
	}
	active, err := oauthConfigured(env.StateRoot)
	if err != nil {
		return err
	}
	if !active {
		if err := os.Remove(filepath.Join(env.StateRoot, "oauth", "targets", st.ID)); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	return registerOAuthSandbox(env, st)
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
