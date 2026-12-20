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
	"asb/internal/cli"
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

const (
	codexProfile     = "unset OPENAI_API_KEY CODEX_API_KEY CODEX_ACCESS_TOKEN\n"
	claudeProfile    = "unset CLAUDE_CODE_OAUTH_TOKEN CLAUDE_CODE_OAUTH_REFRESH_TOKEN ANTHROPIC_AUTH_TOKEN ANTHROPIC_API_KEY\n"
	oauthProfilePath = "/etc/profile.d/zz-asb-oauth.sh"
)

// Logout only changes the shared override and restores removed Codex
// homes. It never reads or rewrites the remaining provider's credentials.
func logoutSandboxPlan(st *state.State, remaining oauthProviders) sandboxOAuthPlan {
	p := sandboxOAuthPlan{ProfilePath: oauthProfilePath}
	if remaining["codex"] {
		p.Profile += codexProfile
	} else {
		p.CodexHomes = codexCleanupHomes(st)
	}
	if remaining["claude"] {
		p.Profile += claudeProfile
	}
	return p
}

// An alias may change CLI or disappear while its home survives on disk.
// Only the guest's ASB placeholder and backup identify a managed login.
func codexCleanupHomes(st *state.State) []string {
	homes := []string{globalAgentDestinations["codex"]}
	for _, ws := range st.Workspaces {
		if cli.ValidateWorkspaceName(ws.Name) != nil {
			continue
		}
		for name := range ws.Agents {
			if cli.ValidateConfigName("agent", name) == nil {
				homes = append(homes, ws.AgentHomePath(name))
			}
		}
	}
	sort.Strings(homes)
	return homes
}

func planSandboxOAuth(root string, st *state.State, token, codex *oauth.Token) (sandboxOAuthPlan, error) {
	p := sandboxOAuthPlan{
		ProfilePath: oauthProfilePath, GlobalConfigPath: "/home/agent/.claude.json",
	}
	var err error
	if codex == nil {
		p.CodexHomes = codexCleanupHomes(st)
	} else {
		p.CodexHomes, err = oauthHomes(root, st, "codex")
		if err != nil {
			return p, err
		}
		creds, err := oauth.CodexSandboxCredentials(*codex)
		if err != nil {
			return p, err
		}
		p.CodexCredentials = string(creds)
		p.Profile += codexProfile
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
	p.Profile += claudeProfile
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
	return applySandboxOAuth(ctx, st, sb, plan)
}

func applySandboxOAuth(ctx context.Context, st *state.State, sb *GuestAdapter, plan sandboxOAuthPlan) error {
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
