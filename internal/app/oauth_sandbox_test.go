package app

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"asb/internal/oauth"
	"asb/internal/state"
)

func TestSandboxOAuthPlanIsStableAcrossTokenRotation(t *testing.T) {
	root := t.TempDir()
	writeAgentDef(t, root, "octopus", "claude", nil)
	st := &state.State{Workspaces: []state.Workspace{{Name: "default", Agents: map[string]state.AgentStamp{"octopus": {}}}}}
	token := oauth.Token{AccessToken: "real-access", RefreshToken: "real-refresh", ExpiresAt: time.Now().UnixMilli(), Scopes: oauth.Claude().Scopes, AccountUUID: "account", OrganizationUUID: "org"}
	plan, err := planSandboxOAuth(root, st, &token, nil)
	if err != nil {
		t.Fatal(err)
	}
	before, _ := json.Marshal(plan)
	if strings.Contains(string(before), "real-access") || strings.Contains(string(before), "real-refresh") || !plan.Enabled || len(plan.Homes) != 2 {
		t.Fatal("sandbox plan leaks credentials or omits a Claude alias")
	}
	token.AccessToken, token.RefreshToken = "rotated-access", "rotated-refresh"
	token.ExpiresAt += 3600000
	token.RefreshTokenExpiresAt += 3600000
	rotated, err := planSandboxOAuth(root, st, &token, nil)
	if err != nil {
		t.Fatal(err)
	}
	after, _ := json.Marshal(rotated)
	if string(after) != string(before) {
		t.Fatal("rotating real tokens changes the static sandbox placeholders")
	}
	token.AccountUUID = "different-account"
	changed, _ := planSandboxOAuth(root, st, &token, nil)
	after, _ = json.Marshal(changed)
	if string(after) == string(before) {
		t.Fatal("account changes do not update the sandbox login")
	}
}

func runSandboxOAuthScript(t *testing.T, plan sandboxOAuthPlan) (bool, int, error) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("OAuth setup runs in Linux guests")
	}
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("guest script checks require python3")
	}
	payload, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	runner := `import json,os,sys
scope={"__name__":"asb_oauth_test"}
exec(compile(sys.stdin.read(),"oauth_sandbox.py","exec"),scope)
print(json.dumps(scope["apply"](json.loads(sys.argv[1]),os.getuid(),os.getgid(),os.getuid(),os.getgid())))`
	cmd := exec.Command(python, "-c", runner, string(payload))
	cmd.Stdin = strings.NewReader(sandboxOAuthScript)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return false, 0, err
	}
	var result struct {
		Changed bool `json:"changed"`
		Writes  int  `json:"writes"`
	}
	if err := json.Unmarshal(output, &result); err != nil {
		t.Fatalf("script result: %v: %s", err, output)
	}
	return result.Changed, result.Writes, nil
}

func sandboxOAuthFixture(t *testing.T) sandboxOAuthPlan {
	t.Helper()
	root := t.TempDir()
	return sandboxOAuthPlan{Enabled: true, ProfilePath: filepath.Join(root, "profile.sh"), Profile: "unset ANTHROPIC_API_KEY\n",
		GlobalConfigPath: filepath.Join(root, ".claude.json"), Homes: []string{filepath.Join(root, "global"), filepath.Join(root, "workspace 'home", "octopus")},
		Credentials: `{"claudeAiOauth":{"accessToken":"asb-claude-oauth-access-placeholder"}}`, Account: map[string]string{"accountUuid": "account", "organizationUuid": "org"}}
}

func TestSandboxOAuthLeavesMatchingFilesAndProjectPreferencesUntouched(t *testing.T) {
	plan := sandboxOAuthFixture(t)
	if err := os.WriteFile(plan.GlobalConfigPath, []byte(`{"theme":"dark","projects":{"/repo":{"disabledMcpServers":["claude.ai Gmail"]}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if changed, writes, err := runSandboxOAuthScript(t, plan); err != nil || !changed || writes != 6 {
		t.Fatalf("initial setup: changed=%v writes=%d err=%v", changed, writes, err)
	}
	paths := []string{plan.ProfilePath, plan.GlobalConfigPath}
	for _, home := range plan.Homes {
		paths = append(paths, filepath.Join(home, ".credentials.json"), filepath.Join(home, ".claude.json"))
	}
	before := map[string]os.FileInfo{}
	for _, path := range paths {
		before[path], _ = os.Stat(path)
	}
	if changed, writes, err := runSandboxOAuthScript(t, plan); err != nil || changed || writes != 0 {
		t.Fatalf("unchanged setup: changed=%v writes=%d err=%v", changed, writes, err)
	}
	for _, path := range paths {
		after, err := os.Stat(path)
		if err != nil || !os.SameFile(before[path], after) || !before[path].ModTime().Equal(after.ModTime()) {
			t.Fatalf("unchanged file rewritten: %s (%v)", path, err)
		}
	}
	body, _ := os.ReadFile(plan.GlobalConfigPath)
	if !strings.Contains(string(body), `"theme": "dark"`) || !strings.Contains(string(body), "claude.ai Gmail") {
		t.Fatal("setup loses local preferences")
	}
}

func TestSandboxOAuthRepairsMissingCorruptAndInsecureFiles(t *testing.T) {
	plan := sandboxOAuthFixture(t)
	if _, _, err := runSandboxOAuthScript(t, plan); err != nil {
		t.Fatal(err)
	}
	credential := filepath.Join(plan.Homes[0], ".credentials.json")
	for _, damage := range []string{"missing", "corrupt", "permissions"} {
		t.Run(damage, func(t *testing.T) {
			var err error
			switch damage {
			case "missing":
				err = os.Remove(credential)
			case "corrupt":
				err = os.WriteFile(credential, []byte("corrupt"), 0600)
			case "permissions":
				err = os.Chmod(credential, 0644)
			}
			if err != nil {
				t.Fatal(err)
			}
			if changed, writes, err := runSandboxOAuthScript(t, plan); err != nil || !changed || writes != 1 {
				t.Fatalf("repair: changed=%v writes=%d err=%v", changed, writes, err)
			}
			info, err := os.Stat(credential)
			body, _ := os.ReadFile(credential)
			if err != nil || info.Mode().Perm() != 0600 || string(body) != plan.Credentials {
				t.Fatal("credential is not repaired with restricted permissions")
			}
		})
	}
	plan.Account["accountUuid"] = "new-account"
	if changed, writes, err := runSandboxOAuthScript(t, plan); err != nil || !changed || writes != 3 {
		t.Fatalf("account switch: changed=%v writes=%d err=%v", changed, writes, err)
	}
	plan.Enabled = false
	plan.Profile = ""
	if changed, _, err := runSandboxOAuthScript(t, plan); err != nil || !changed {
		t.Fatalf("logout: changed=%v err=%v", changed, err)
	}
	if _, err := os.Stat(plan.ProfilePath); !os.IsNotExist(err) {
		t.Fatal("logout leaves the OAuth environment override")
	}
	if _, err := os.Stat(credential); err != nil {
		t.Fatal("logout removes local Claude state")
	}
}

func TestSandboxOAuthPreservesMalformedConfig(t *testing.T) {
	plan := sandboxOAuthFixture(t)
	if err := os.WriteFile(plan.GlobalConfigPath, []byte("invalid json"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runSandboxOAuthScript(t, plan); err == nil {
		t.Fatal("malformed config is overwritten")
	}
	body, _ := os.ReadFile(plan.GlobalConfigPath)
	if string(body) != "invalid json" {
		t.Fatal("malformed local config is lost")
	}
	if _, err := os.Stat(plan.ProfilePath); !os.IsNotExist(err) {
		t.Fatal("failed planning partially applies the login")
	}
}

func TestSandboxOAuthPreservesPersistentConfigLinks(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("persistent config links use Linux guest paths")
	}
	plan := sandboxOAuthFixture(t)
	persistent := filepath.Join(filepath.Dir(plan.GlobalConfigPath), "persistent")
	if err := os.Mkdir(persistent, 0700); err != nil {
		t.Fatal(err)
	}
	metadata := filepath.Join(persistent, "account.json")
	if err := os.WriteFile(metadata, []byte(`{"theme":"keep"}`), 0600); err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{plan.Homes[0]: persistent, plan.GlobalConfigPath: metadata} {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := runSandboxOAuthScript(t, plan); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{plan.GlobalConfigPath, plan.Homes[0]} {
		info, err := os.Lstat(path)
		if err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("persistent link replaced: %s (%v)", path, err)
		}
	}
	if data, _ := os.ReadFile(metadata); !strings.Contains(string(data), `"theme": "keep"`) || !strings.Contains(string(data), "accountUuid") {
		t.Fatal("linked metadata loses preferences or managed account fields")
	}
}

func TestCodexSandboxHomesAndLogout(t *testing.T) {
	root := t.TempDir()
	writeAgentDef(t, root, "custom", "codex", nil)
	writeAgentDef(t, root, "claude", "claude", nil)
	st := &state.State{Workspaces: []state.Workspace{{Name: "default", Agents: map[string]state.AgentStamp{"custom": {}, "claude": {}}}}}
	dirs, err := oauthHomes(root, st, "codex")
	if err != nil || strings.Join(dirs, ",") != "/data/.config/workspace/default/agent-home/custom,/home/agent/.codex" {
		t.Fatalf("Codex homes=%v err=%v", dirs, err)
	}
	plan := sandboxOAuthFixture(t)
	plan.CodexHomes = []string{filepath.Join(root, "custom"), filepath.Join(root, ".codex")}
	credentials, err := oauth.CodexSandboxCredentials(oauth.Token{AccountUUID: "account"})
	if err != nil {
		t.Fatal(err)
	}
	plan.CodexCredentials = string(credentials)
	if err := os.Mkdir(plan.CodexHomes[0], 0700); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(plan.CodexHomes[0], "auth.json")
	if err := os.WriteFile(old, []byte("local"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runSandboxOAuthScript(t, plan); err != nil {
		t.Fatal(err)
	}
	for _, home := range plan.CodexHomes {
		file := filepath.Join(home, "auth.json")
		data, err := os.ReadFile(file)
		if err != nil || string(data) != string(credentials) {
			t.Fatal("missing Codex placeholder")
		}
		if st, err := os.Stat(file); err != nil || st.Mode().Perm() != 0600 {
			t.Fatal("bad auth.json mode")
		}
	}
	if changed, _, err := runSandboxOAuthScript(t, plan); err != nil || changed {
		t.Fatal("unchanged credentials rewritten")
	}
	plan.CodexCredentials = ""
	if _, _, err := runSandboxOAuthScript(t, plan); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(old); err != nil || string(data) != "local" {
		t.Fatal("logout loses original login")
	}
	if _, err := os.Stat(filepath.Join(plan.CodexHomes[1], "auth.json")); !os.IsNotExist(err) {
		t.Fatal("logout leaves Codex placeholder")
	}
	if _, err := os.Stat(plan.ProfilePath); err != nil {
		t.Fatal("Codex logout removes Claude profile")
	}
}

func TestCodexLogoutAfterAliasChange(t *testing.T) {
	for _, action := range []string{"reassigned", "removed"} {
		t.Run(action, func(t *testing.T) {
			root := t.TempDir()
			writeAgentDef(t, root, "alias", "codex", nil)
			st := &state.State{Workspaces: []state.Workspace{{Name: "default", Agents: map[string]state.AgentStamp{"alias": {}}}}}
			plan, err := planSandboxOAuth(root, st, nil, &oauth.Token{AccountUUID: "account"})
			if err != nil {
				t.Fatal(err)
			}
			localize := func(p *sandboxOAuthPlan) {
				p.ProfilePath = filepath.Join(root, "profile")
				for i, name := range p.CodexHomes {
					p.CodexHomes[i] = filepath.Join(root, name)
				}
			}
			localize(&plan)
			if len(plan.CodexHomes) != 2 {
				t.Fatal("expected global and alias Codex homes")
			}
			for _, home := range plan.CodexHomes {
				if err := os.MkdirAll(home, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(home, "auth.json"), []byte("old-login"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if _, _, err := runSandboxOAuthScript(t, plan); err != nil {
				t.Fatal(err)
			}
			if action == "removed" {
				if err := os.Remove(filepath.Join(root, "agents", "alias", "agent.json")); err != nil {
					t.Fatal(err)
				}
			} else {
				writeAgentDef(t, root, "alias", "opencode", nil)
			}
			logout := logoutSandboxPlan(st, oauthProviders{})
			localize(&logout)
			if _, _, err := runSandboxOAuthScript(t, logout); err != nil {
				t.Fatal(err)
			}
			for _, home := range plan.CodexHomes {
				if data, err := os.ReadFile(filepath.Join(home, "auth.json")); err != nil || string(data) != "old-login" {
					t.Errorf("original login missing in %s", home)
				}
			}
		})
	}
}
