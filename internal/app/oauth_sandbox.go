package app

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"asb/internal/agents"
	"asb/internal/guest"
	"asb/internal/oauth"
	"asb/internal/state"
)

//go:embed oauth_sandbox.py
var sandboxOAuthScript string

type sandboxOAuthPlan struct {
	CodexHomes       []string          `json:"codexHomes"`
	CodexCredentials string            `json:"codexCredentials"`
	Enabled          bool              `json:"enabled"`
	ProfilePath      string            `json:"profilePath"`
	Profile          string            `json:"profile"`
	GlobalConfigPath string            `json:"globalConfigPath"`
	Homes            []string          `json:"homes"`
	Credentials      string            `json:"credentials"`
	Account          map[string]string `json:"account"`
}

func planSandboxOAuth(root string, st *state.State, token, codex *oauth.Token) (sandboxOAuthPlan, error) {
	p := sandboxOAuthPlan{
		ProfilePath: "/etc/profile.d/zz-asb-oauth.sh", GlobalConfigPath: "/home/agent/.claude.json",
	}
	var err error
	p.CodexHomes, err = oauthHomes(root, st, "codex")
	if err != nil {
		return p, err
	}
	if codex != nil {
		creds, err := oauth.CodexSandboxCredentials(*codex)
		if err != nil {
			return p, err
		}
		p.CodexCredentials = string(creds)
		p.Profile += "unset OPENAI_API_KEY CODEX_API_KEY CODEX_ACCESS_TOKEN\n"
	}
	if token == nil {
		return p, nil
	}
	credentials, err := oauth.SandboxCredentials(*token)
	if err != nil {
		return p, err
	}
	p.Homes, err = oauthHomes(root, st, "claude")
	if err != nil {
		return p, err
	}
	p.Enabled = true
	p.Profile += "unset CLAUDE_CODE_OAUTH_TOKEN CLAUDE_CODE_OAUTH_REFRESH_TOKEN ANTHROPIC_AUTH_TOKEN ANTHROPIC_API_KEY\n"
	p.Credentials = string(credentials)
	p.Account = map[string]string{"accountUuid": token.AccountUUID, "organizationUuid": token.OrganizationUUID}
	return p, nil
}

// configureSandboxOAuth checks every managed home in one non-login exec.
// Matching files stay untouched; missing or changed credentials are repaired.
func configureSandboxOAuth(ctx context.Context, env *Env, st *state.State, sb *GuestAdapter) error {
	token, err := (oauth.Manager{Root: env.StateRoot, Provider: oauth.Claude()}).Load()
	if err != nil {
		return err
	}
	codex, err := (oauth.Manager{Root: env.StateRoot, Provider: oauth.Codex()}).Load()
	if err != nil {
		return err
	}
	plan, err := planSandboxOAuth(env.StateRoot, st, token, codex)
	if err != nil {
		return err
	}
	body, err := json.Marshal(plan)
	if err != nil {
		return err
	}
	hash := fmt.Sprintf("%x", sha256.Sum256(append([]byte(st.VMS.Sandbox.Name+"\x00"+sandboxOAuthScript+"\x00"), body...)))
	// The host hash tracks changes to account, scopes, homes, and VM identity.
	// One guest check also repairs local drift without rewriting matching files.
	code, stdout, _, err := sb.execRoot(ctx, guest.RootBashScriptInvocation("sandbox-oauth", guest.PythonStdin(sandboxOAuthScript, string(body))), 30*time.Second)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("OAuth onboarding setup failed")
	}
	var result struct {
		Changed bool `json:"changed"`
		Writes  int  `json:"writes"`
	}
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		return fmt.Errorf("OAuth setup result: %w", err)
	}
	Logf("gate=oauth config-changed=%t guest-changed=%t writes=%d hash=%s", st.Refresh.OAuthConfigHash != hash, result.Changed, result.Writes, state.Fingerprint8(hash))
	st.Refresh.OAuthConfigHash = hash
	return nil
}

func oauthHomes(root string, st *state.State, cli string) ([]string, error) {
	dirSet := map[string]bool{globalAgentDestinations[cli]: true}
	for _, ws := range st.Workspaces {
		for name := range ws.Agents {
			manifest, _, err := agents.Load(root, name)
			if err != nil {
				return nil, err
			}
			if manifest.UsesCLI(cli) {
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
