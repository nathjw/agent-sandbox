package app

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"

	"asb/internal/config"
	"asb/internal/gateway"
	"asb/internal/oauth"
	"asb/internal/secrets"
	"asb/internal/state"
)

func oauthConfigured(root string) (bool, error) {
	var loadErr error
	for _, p := range oauth.Providers() {
		t, err := (oauth.Manager{Root: root, Provider: p}).Load()
		if t != nil || errors.Is(err, oauth.ErrReauthRequired) {
			return true, nil
		}
		// An unreadable login must not prevent renewal for another provider.
		loadErr = errors.Join(loadErr, err)
	}
	return false, loadErr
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

// The managed publisher has no agent workload. Keep host credentials
// out of its gateway, including the final re-read under the deployment lock.
func resolveGatewaySecrets(root string, st *state.State, injectGit bool, allowed oauthProviders) ([]secrets.ResolvedBinding, []string, string, error) {
	if st.Config.Tailnet != nil {
		return nil, nil, secrets.ResolvedHash(nil), nil
	}
	id := st.ID
	resolved, warnings, _, err := secrets.ResolveEffective(secrets.NewStore(root), id, injectGit)
	if err != nil {
		return nil, warnings, "", err
	}
	for _, p := range oauth.Providers() {
		if allowed != nil && !allowed[p.Name] {
			continue
		}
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
	return configuredOAuthProviders(root).decorate(ip, body), nil
}

func (enabled oauthProviders) decorate(ip, body string) string {
	for _, p := range oauth.Providers() {
		if !enabled[p.Name] {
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
	return body
}

// ActivateOAuthSandbox applies an enabled login to a started VM pair.
func ActivateOAuthSandbox(ctx context.Context, env *Env, st *state.State) error {
	if st.Config.Tailnet != nil {
		return nil
	}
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
	return syncOAuthSandbox(ctx, env, st, snap, configuredOAuthProviders(env.StateRoot), false)
}

func syncOAuthSandbox(ctx context.Context, env *Env, st *state.State, snap *VMSnapshot, enabled oauthProviders, cleanup bool) error {
	if st.Config.Tailnet != nil {
		return nil
	}
	profile, err := config.Load(env.StateRoot, st.Config.ProfileName)
	if err != nil {
		return err
	}
	if err := checkPublisherPolicy(st, profile); err != nil {
		return err
	}
	entries, err := config.EffectiveAllowlist(profile, gateway.HostServicesHostname)
	if err != nil {
		return err
	}
	body, err := gateway.RenderHTTPPolicy(entries, profile.WebSocketAllow, profile.TailscaleRelays)
	if err != nil {
		return err
	}
	key := loadGuestKey(env)
	g := &GatewayAdapter{HostStateRoot: env.StateRoot, Guest: &GuestAdapter{VMName: st.VMS.Gateway.Name, Key: key, ResolveIP: snap.ResolveIP()}}
	if cleanup {
		g.CurrentSecretInclude = func() (string, error) { return enabled.renderSecrets(env, st, profile.InjectGitCredentials) }
	} else {
		g.CurrentSecretInclude = enabled.activationInclude(env, st, profile.InjectGitCredentials)
	}
	if err := invalidateOAuthGatewayHashes(env, st); err != nil {
		return err
	}
	if err := enabled.deployGatewayIncludes(ctx, env, st, g, body); err != nil {
		return err
	}
	sb := &GuestAdapter{VMName: st.VMS.Sandbox.Name, Key: key, ResolveIP: snap.ResolveIP()}
	if cleanup {
		plan := logoutSandboxPlan(st, enabled)
		if err := applySandboxOAuth(ctx, st, sb, plan); err != nil {
			return err
		}
	} else if err := configureSandboxOAuth(ctx, env, st, sb); err != nil {
		return err
	}
	return registerOAuthSandbox(env, st, enabled)
}

// A later guest step can fail after the live policy has changed. A retry
// must recheck both includes even if the host login changes back.
func invalidateOAuthGatewayHashes(env *Env, st *state.State) error {
	if err := state.NewStore(env.SandboxDir(st.ID)).InvalidateGatewayHashes(st.VMS.Gateway.Name); err != nil {
		return err
	}
	st.Security.SecretsHash = ""
	st.Refresh.AllowlistHash = ""
	return nil
}

// Both standalone activation and warm refresh must use the registration
// and secret values read under the gateway deployment lock.
func (enabled oauthProviders) deployGatewayIncludes(ctx context.Context, env *Env, st *state.State, g refreshGateway, body string) error {
	return g.withCurrentSecretInclude("", func(secrets string) error {
		registered, err := readOAuthTarget(env, st)
		if err != nil {
			return err
		}
		return enabled.deployIncludes(registered, st.VMS.Sandbox.IP, body,
			func(policy string) error { return g.PushAllowlistInclude(ctx, policy) },
			func() error { return g.swapSecretInclude(ctx, secrets) })
	})
}

// Install restrictions for new providers before exposing their bearers.
// A pending registration can already have a live bearer, so retain its
// restrictions too until the replacement secret include is installed.
func (enabled oauthProviders) deployIncludes(registered oauthProviders, ip, body string, pushPolicy func(string) error, swapSecrets func() error) error {
	final := enabled.decorate(ip, body)
	needsFinal := true
	if enabled.hasActive() {
		guard := maps.Clone(enabled)
		for name := range registered {
			guard[name] = true
		}
		staged := guard.decorate(ip, body)
		needsFinal = staged != final
		if err := pushPolicy(staged); err != nil {
			return err
		}
	}
	if err := swapSecrets(); err != nil {
		return err
	}
	if needsFinal {
		return pushPolicy(final)
	}
	return nil
}

func renderOAuthGatewaySecrets(env *Env, st *state.State, injectGit bool) (string, error) {
	return oauthProviders(nil).renderSecrets(env, st, injectGit)
}

func (allowed oauthProviders) renderSecrets(env *Env, st *state.State, injectGit bool) (string, error) {
	resolved, _, _, err := resolveGatewaySecrets(env.StateRoot, st, injectGit, allowed)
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
