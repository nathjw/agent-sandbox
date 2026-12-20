package app

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	asb "asb"
	"asb/internal/agents"
	"asb/internal/cli"
	"asb/internal/config"
	"asb/internal/create"
	"asb/internal/firstrun"
	"asb/internal/guest"
	"asb/internal/oauth"
	"asb/internal/state"
	"asb/internal/testconfig"
	"asb/internal/vmfactory"
)

// TestOAuthLive exercises a disposable pair using cached templates and a local
// Claude login. It does not rebuild or sweep shared template resources.
func TestOAuthLive(t *testing.T) {
	if os.Getenv("ASB_OAUTH_LIVE_TEST") != "1" {
		t.Skip("set ASB_OAUTH_LIVE_TEST=1 for live gateway, connector, and resize checks")
	}
	testOAuthLive(t, oauth.Claude(), false)
}

func TestCodexOAuthLive(t *testing.T) {
	if os.Getenv("ASB_CODEX_OAUTH_LIVE_TEST") != "1" {
		t.Skip("set ASB_CODEX_OAUTH_LIVE_TEST=1 to use the host ChatGPT login")
	}
	testOAuthLive(t, oauth.Codex(), false)
}

func TestCodexOAuthRecoveryLive(t *testing.T) {
	if os.Getenv("ASB_CODEX_OAUTH_LIVE_TEST") != "1" {
		t.Skip("set ASB_CODEX_OAUTH_LIVE_TEST=1 to test guest failure and workspace adoption")
	}
	testOAuthLive(t, oauth.Codex(), true)
}

func testOAuthLive(t *testing.T, login oauth.Provider, recovery bool) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	cache := filepath.Join(home, ".asb")
	root := t.TempDir()
	copyFile := func(from, to string) {
		t.Helper()
		b, err := os.ReadFile(from)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(to, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{".build-info.json", "ssh/id_ed25519", "ssh/id_ed25519.pub"} {
		copyFile(filepath.Join(cache, filepath.FromSlash(name)), filepath.Join(root, filepath.FromSlash(name)))
	}
	// Existing state records reserve their network octets; only this test's
	// explicitly named VM pair is created, modified, or removed.
	_ = filepath.WalkDir(filepath.Join(cache, "sandboxes"), func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.Name() == "state.json" {
			rel, _ := filepath.Rel(cache, path)
			copyFile(path, filepath.Join(root, rel))
		}
		return nil
	})
	if err := firstrun.Ensure(root); err != nil {
		t.Fatal(err)
	}
	if err := testconfig.Write(root); err != nil {
		t.Fatal(err)
	}
	env := &Env{StateRoot: root, DiskRoot: ResolveDiskRootFor("linux", root, os.Getenv("ASB_DISK_ROOT")), Console: cli.NewConsole(), testOAuthWorker: func(context.Context) error { return nil }}
	if err := env.EnsureHostKeyWired(); err != nil {
		t.Fatal(err)
	}
	provider := env.VMRuntime()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	if err := provider.Probe(ctx); err != nil {
		t.Fatal(err)
	}
	key, err := os.ReadFile(filepath.Join(root, "ssh", "id_ed25519"))
	if err != nil {
		t.Fatal(err)
	}
	pub, err := os.ReadFile(filepath.Join(root, "ssh", "id_ed25519.pub"))
	if err != nil {
		t.Fatal(err)
	}
	factory := &vmfactory.Builder{Hyperv: provider, StateRoot: root, DiskRoot: env.DiskRoot, ArtifactsFS: asb.ArtifactFS(), HostPubkey: strings.TrimSpace(string(pub))}
	if login.Name == "codex" {
		var ports map[string]any
		if err := json.Unmarshal([]byte(testconfig.Ports), &ports); err != nil {
			t.Fatal(err)
		}
		ports["networkAllow"].(map[string]any)["codex"] = []string{"chatgpt.com"}
		ports["webSocketAllow"] = []config.WebSocketGrant{{Host: "chatgpt.com", Port: 443, PathPrefix: "/backend-api/codex/"}}
		body, _ := json.Marshal(ports)
		if err := os.WriteFile(filepath.Join(root, "profiles", "default", "ports.json"), body, 0600); err != nil {
			t.Fatal(err)
		}
	}
	profile, err := config.Load(root, "default")
	if err != nil {
		t.Fatal(err)
	}
	id := "oauth-live-" + strconv.FormatInt(time.Now().Unix(), 36)
	// Use the VM and clone teardown from default delete, without sweeping
	// shared templates or changing the host SSH config.
	deletePair := func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		st, err := state.NewStore(env.SandboxDir(id)).Load()
		if err != nil || st.VMS == nil {
			return
		}
		if err := provider.TeardownSandbox(cleanupCtx, st.VMS.Sandbox.Name, st.VMS.Gateway.Name, provider.PrivateNetworkName(id), 10); err != nil {
			t.Errorf("cleanup VMs: %v", err)
		}
		for _, path := range []string{filepath.Join(env.SandboxDiskDir(id), "sandbox.vhdx"), filepath.Join(env.SandboxDiskDir(id), "gateway.vhdx")} {
			if err := provider.DeleteCloneDisk(cleanupCtx, path, vmfactory.TemplateDir(env.DiskRoot)); err != nil {
				t.Errorf("cleanup disk: %v", err)
			}
		}
		_ = os.Remove(env.SandboxDiskDir(id))
	}
	t.Cleanup(func() {
		deletePair()
		if err := os.Remove(env.WorkspaceVHDX(id)); err != nil && !os.IsNotExist(err) {
			t.Errorf("cleanup workspace: %v", err)
		}
	})
	m := oauth.Manager{Root: root, Provider: login}
	dir := os.Getenv("CLAUDE_CONFIG_DIR")
	if login.Name == "codex" {
		dir = os.Getenv("CODEX_HOME")
	}
	if dir == "" {
		dir = filepath.Join(home, "."+login.Name)
	}
	if login.Name != "codex" {
		if err := m.LinkNative(dir); err != nil {
			t.Fatal(err)
		}
	}
	createPair := func() *state.State {
		orch := NewCreateOrchestrator(env, provider, factory, key, string(pub), env.Console, nil, nil)
		st, err := orch.Run(ctx, &CreateInput{ID: id, Profile: profile, Agent: login.Name, MemoryFlag: "2G", DiskFlag: "20G", WorkspaceDiskFlag: "20G", GitIdentity: create.GitIdentity{Name: "asb live test", Email: "asb-test@localhost"}})
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	st := createPair()
	if recovery {
		testCodexRecovery(t, ctx, env, st, m, dir, deletePair, createPair)
		return
	}
	sb := &GuestAdapter{VMName: st.VMS.Sandbox.Name, Key: key, ResolveIP: env.ResolveVMIP()}
	if login.Name == "codex" {
		flow := &RunFlow{Env: env, Hyperv: provider, Console: env.Console}
		if _, err := flow.RunInteractive(ctx, RunOptions{ID: id, Workspace: "default", Agent: "codex", Launch: true}); err != nil {
			t.Fatal(err)
		}
		// Establish no-OAuth gate hashes, then activate only via standalone start.
		stop := func() {
			t.Helper()
			for _, name := range []string{st.VMS.Sandbox.Name, st.VMS.Gateway.Name} {
				if err := provider.StopVM(ctx, name); err != nil {
					t.Fatal(err)
				}
			}
		}
		stop()
		if err := m.LinkNative(dir); err != nil {
			t.Fatal(err)
		}
		flow = &RunFlow{Env: env, Hyperv: provider, Console: env.Console}
		st, err = flow.Start(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if err := ActivateOAuthSandbox(ctx, env, st); err != nil {
			t.Fatal(err)
		}
		workspace := st.WorkspaceByName("default").AgentHomePath("codex")
		probe := func() {
			t.Helper()
			exit, _, _, err := sb.execAgent(ctx, "codex login status && CODEX_HOME="+guest.POSIXSingleQuote(workspace)+" codex login status", 30*time.Second)
			if err != nil || exit != 0 {
				t.Fatalf("Codex login status: exit=%d err=%v", exit, err)
			}
			exit, out, _, err := sb.execAgent(ctx, "curl -sS -o /dev/null -w '%{http_code}' -H 'Authorization: Bearer placeholder' https://chatgpt.com/backend-api/wham/accounts/check", 30*time.Second)
			if err != nil || exit != 0 || strings.TrimSpace(out) != "200" {
				t.Fatalf("workspace discovery status=%s exit=%d err=%v", out, exit, err)
			}
		}
		probe()
		if err := refreshOAuthGateways(ctx, env, map[string][32]byte{}); err != nil {
			t.Fatal(err)
		}
		probe()
		exit, out, _, err := sb.execAgent(ctx, `codex exec --skip-git-repo-check --ephemeral --sandbox read-only 'Respond with exactly ASB_OK. Do not use tools.'`, 120*time.Second)
		if err != nil || exit != 0 || !strings.Contains(out, "ASB_OK") {
			t.Fatalf("Codex exec fails to return expected response: exit=%d err=%v", exit, err)
		}
		t.Log("Codex recognizes the placeholder and completes a model request through the gateway")
		stop()
		if err := m.Remove(); err != nil {
			t.Fatal(err)
		}
		if err := ClearOAuthGateways(ctx, env); err != nil {
			t.Fatal(err)
		}
		flow = &RunFlow{Env: env, Hyperv: provider, Console: env.Console}
		st, err = flow.RunInteractive(ctx, RunOptions{ID: id, Workspace: "default", Agent: "codex", Launch: true})
		if err != nil {
			t.Fatal(err)
		}
		gw := &GuestAdapter{VMName: st.VMS.Gateway.Name, Key: key, ResolveIP: env.ResolveVMIP()}
		checkNoCodex := func() {
			t.Helper()
			exit, _, _, err := gw.execRoot(ctx, guest.RootBashScriptInvocation("check-logout", `grep -q 'chatgpt[.]com' /etc/squid/secret.conf; test "$?" = 1 || exit 1
grep -q asb_codex_auth /etc/squid/allowlist.conf; test "$?" = 1`), 30*time.Second)
			if err != nil || exit != 0 {
				t.Errorf("gateway retains Codex injection or auth policy: exit=%d err=%v", exit, err)
			}
		}
		checkNoCodex()
		exit, _, _, err = sb.execAgent(ctx, "test ! -e ~/.codex/auth.json && test ! -e "+guest.POSIXSingleQuote(workspace+"/auth.json"), 30*time.Second)
		if err != nil || exit != 0 || oauthSandboxRegistered(env, st) {
			t.Fatal("logout leaves Codex placeholders or registration")
		}
		if _, err := oauth.ReadCodexCredentials(dir); err != nil {
			t.Fatal("logout alters host login")
		}
		// Simulate an already verified Claude login without using another real account.
		claudeDir := t.TempDir()
		claude := oauth.Manager{Root: root, Provider: oauth.Claude()}
		path := filepath.Join(claudeDir, ".credentials.json")
		body, _ := json.Marshal(map[string]oauth.Token{"claudeAiOauth": {AccessToken: "test-access", RefreshToken: "test-refresh", Scopes: claude.Provider.Scopes, ExpiresAt: time.Now().Add(time.Hour).UnixMilli()}})
		if err := os.WriteFile(path, body, 0600); err != nil {
			t.Fatal(err)
		}
		if err := claude.LinkNative(claudeDir); err != nil {
			t.Fatal(err)
		}
		activate := func() {
			t.Helper()
			if err := activateOAuthSandbox(ctx, env, st, snapshotFor(ctx, env, st)); err != nil {
				t.Fatal(err)
			}
		}
		activate()
		applied := map[string][32]byte{}
		if err := refreshOAuthGateways(ctx, env, applied); err != nil {
			t.Fatal(err)
		}
		if err := m.LinkNative(dir); err != nil {
			t.Fatal(err)
		}
		if err := refreshOAuthGateways(ctx, env, applied); err != nil {
			t.Fatal(err)
		}
		checkNoCodex()
		exit, _, _, err = sb.execAgent(ctx, "echo local > ~/.codex/auth.json", 30*time.Second)
		if err != nil || exit != 0 {
			t.Fatal("cannot seed guest login")
		}
		activate()
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := m.Remove(); err != nil {
			t.Fatal(err)
		}
		if err := ClearOAuthGateways(ctx, env); err != nil {
			t.Error(err)
		}
		checkNoCodex()
		exit, _, _, err = sb.execAgent(ctx, `grep -qx local ~/.codex/auth.json && grep -q CLAUDE_CODE /etc/profile.d/zz-asb-oauth.sh && ! grep -q CODEX /etc/profile.d/zz-asb-oauth.sh`, 30*time.Second)
		if err != nil || exit != 0 {
			t.Error("partial logout did not restore guest login and preserve Claude settings")
		}
		return
	}
	t.Run("ClaudeAlias", func(t *testing.T) {
		aliasDir := filepath.Join(root, "agents", "octopus")
		if err := os.MkdirAll(aliasDir, 0o700); err != nil {
			t.Fatal(err)
		}
		manifest := `{"name":"claude","install":"true","run":"CLAUDE_CONFIG_DIR={agentHome} claude {args}","health":"claude --version"}`
		if err := os.WriteFile(filepath.Join(aliasDir, "agent.json"), []byte(manifest), 0o600); err != nil {
			t.Fatal(err)
		}
		definition, _, err := agents.Load(root, "octopus")
		if err != nil {
			t.Fatal(err)
		}
		flow := &RunFlow{Env: env, Hyperv: provider, Console: env.Console}
		for _, phase := range []string{"first launch", "warm refresh"} {
			updated, err := flow.RunInteractive(ctx, RunOptions{ID: id, Workspace: "default", Agent: "octopus", Launch: true})
			if err != nil {
				t.Fatal(err)
			}
			ws := updated.WorkspaceByName("default")
			run := definition.RenderRun(ws.AgentHomePath("octopus"), ws.InVmPath, []string{"auth", "status", "--json"}, guest.POSIXSingleQuote)
			exit, out, _, err := sb.execAgent(ctx, run, 30*time.Second)
			var status struct {
				LoggedIn bool   `json:"loggedIn"`
				Method   string `json:"authMethod"`
			}
			if err != nil || exit != 0 || json.Unmarshal([]byte(out), &status) != nil || !status.LoggedIn || status.Method != "claude.ai" {
				t.Fatalf("Claude alias %s is not authenticated: exit=%d err=%v", phase, exit, err)
			}
			t.Logf("Claude alias is authenticated on %s", phase)
			if phase == "first launch" {
				// A subsequent warm run repairs a missing public credential.
				exit, _, _, err = sb.execAgent(ctx, "rm -- "+guest.POSIXSingleQuote(ws.AgentHomePath("octopus")+"/.credentials.json"), 30*time.Second)
				if err != nil || exit != 0 {
					t.Fatal("cannot remove the test alias credential")
				}
			}
		}
	})
	exit, out, stderr, err := sb.execAgent(ctx, "claude auth status --json", 30*time.Second)
	if err != nil || exit != 0 {
		t.Fatalf("Claude auth status: exit=%d err=%v stderr=%s", exit, err, stderr)
	}
	var status struct {
		LoggedIn bool   `json:"loggedIn"`
		Method   string `json:"authMethod"`
	}
	if json.Unmarshal([]byte(out), &status) != nil || !status.LoggedIn || status.Method != "claude.ai" {
		t.Fatalf("placeholder login is not recognized as claude.ai: %s", out)
	}
	t.Log("Claude recognizes the public placeholder as a full login")
	exit, out, _, err = sb.execAgent(ctx, "claude mcp list", 90*time.Second)
	if err != nil || exit != 0 {
		t.Fatalf("Claude connector listing: exit=%d err=%v", exit, err)
	}
	connected := strings.Count(out, "Connected")
	if connected == 0 {
		t.Fatalf("no connectors connect (output contains authentication error: %t)", strings.Contains(strings.ToLower(out), "auth"))
	}
	t.Logf("Claude connector listing connects %d servers through the gateway", connected)
	// The worker distributes a new access token independently of CLI sessions.
	if err := refreshOAuthGateways(ctx, env, map[string][32]byte{}); err != nil {
		t.Fatal(err)
	}
	sizes := func() []int64 {
		t.Helper()
		exit, out, _, err := sb.execAgent(ctx, "df -B1 --output=size / /data | tail -n +2", 30*time.Second)
		if err != nil || exit != 0 {
			t.Fatal("filesystem size probe fails")
		}
		fields := strings.Fields(out)
		if len(fields) != 2 {
			t.Fatalf("filesystem sizes=%q", out)
		}
		v := make([]int64, 2)
		for i, f := range fields {
			v[i], err = strconv.ParseInt(f, 10, 64)
			if err != nil {
				t.Fatal(err)
			}
		}
		return v
	}
	before := sizes()
	for _, vm := range []string{st.VMS.Sandbox.Name, st.VMS.Gateway.Name} {
		if err := provider.StopVM(ctx, vm); err != nil {
			t.Fatal(err)
		}
	}
	if err := ResizeSandbox(ctx, env, id, 0, "", "24G", "54G"); err != nil {
		t.Fatal(err)
	}
	for _, vm := range []string{st.VMS.Sandbox.Name, st.VMS.Gateway.Name} {
		power, err := provider.GetVMState(ctx, vm)
		if err != nil || power != "Stopped" {
			t.Fatal("resize does not leave VM stopped")
		}
	}
	flow := &RunFlow{Env: env, Hyperv: provider, Console: env.Console}
	if _, err := flow.Start(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := sb.WaitSSH(ctx, st.VMS.Sandbox.Name, time.Minute); err != nil {
		t.Fatal(err)
	}
	after := sizes()
	for i := range before {
		if after[i]-before[i] < 3<<30 {
			t.Fatalf("filesystem %d fails to grow: before=%d after=%d", i, before[i], after[i])
		}
	}
	t.Logf("root and workspace filesystems grow: %v -> %v", before, after)
	if err := m.Remove(); err != nil {
		t.Fatal(err)
	}
	if err := ClearOAuthGateways(ctx, env); err != nil {
		t.Fatal(err)
	}
	exit, out, _, err = sb.execAgent(ctx, "test ! -e /etc/profile.d/zz-asb-oauth.sh && echo cleared", 30*time.Second)
	if err != nil || exit != 0 || strings.TrimSpace(out) != "cleared" {
		t.Fatal("logout does not clear the sandbox OAuth override")
	}
	if oauthSandboxRegistered(env, st) {
		t.Fatal("logout leaves a running gateway registered")
	}
	if _, err := oauth.ReadClaudeCredentials(dir); err != nil {
		t.Fatal("asb logout alters the native host login")
	}
	t.Log("logout clears gateway deployment and keeps the native host login")
}

func testCodexRecovery(t *testing.T, ctx context.Context, env *Env, st *state.State, m oauth.Manager, dir string, deletePair func(), createPair func() *state.State) {
	run := func(script string) {
		t.Helper()
		sb := &GuestAdapter{VMName: st.VMS.Sandbox.Name, Key: loadGuestKey(env), ResolveIP: env.ResolveVMIP()}
		exit, _, _, err := sb.execAgent(ctx, script, 30*time.Second)
		if err != nil || exit != 0 {
			t.Fatalf("guest credential check failed: exit=%d err=%v", exit, err)
		}
	}
	logout := func() {
		t.Helper()
		if err := m.Remove(); err != nil {
			t.Fatal(err)
		}
		if err := ClearOAuthGateways(ctx, env); err != nil {
			t.Fatal(err)
		}
	}
	gw := &GuestAdapter{VMName: st.VMS.Gateway.Name, Key: loadGuestKey(env), ResolveIP: env.ResolveVMIP()}
	checkBearer := func(want bool) {
		t.Helper()
		exit, _, _, err := gw.execRoot(ctx, guest.RootBashScriptInvocation("check-bearer", `grep -q 'chatgpt[.]com' /etc/squid/secret.conf`), 30*time.Second)
		if err != nil || exit > 1 || (exit == 0) != want {
			t.Errorf("gateway Codex rule: want=%t exit=%d err=%v", want, exit, err)
		}
	}
	// A guest backup conflict fails setup after the gateway swap.
	run("mkdir -p ~/.codex && touch ~/.codex/auth.json ~/.codex/.asb-pre-oauth-auth.json")
	if err := m.LinkNative(dir); err != nil {
		t.Fatal(err)
	}
	if err := ActivateOAuthSandbox(ctx, env, st); err == nil || !strings.Contains(err.Error(), "onboarding setup failed") {
		t.Fatalf("expected guest setup failure, got %v", err)
	}
	checkBearer(true)
	pending, err := readOAuthTarget(env, st)
	if err != nil || len(pending) != 1 || pending.hasActive() {
		t.Fatal("failed activation is not tracked as pending")
	}
	logout()
	checkBearer(false)
	if oauthSandboxRegistered(env, st) {
		t.Fatal("logout leaves the failed activation registered")
	}
	// Exercise the same failure through the warm-run path.
	flow := &RunFlow{Env: env, Hyperv: env.VMRuntime(), Console: env.Console}
	if err := m.LinkNative(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := flow.RunInteractive(ctx, RunOptions{ID: st.ID, Workspace: "default"}); err == nil || !strings.Contains(err.Error(), "onboarding setup failed") {
		t.Fatalf("expected warm guest setup failure, got %v", err)
	}
	checkBearer(true)
	logout()
	checkBearer(false)
	run("rm ~/.codex/auth.json ~/.codex/.asb-pre-oauth-auth.json")
	ws := guest.POSIXSingleQuote(st.WorkspaceByName("default").AgentHomePath("codex"))
	run("mkdir -p " + ws + " && echo local > " + ws + "/auth.json")
	if err := m.LinkNative(dir); err != nil {
		t.Fatal(err)
	}
	if err := ActivateOAuthSandbox(ctx, env, st); err != nil {
		t.Fatal(err)
	}
	run("grep -qx local " + ws + "/.asb-pre-oauth-auth.json && grep -q asb-codex-oauth-refresh-placeholder " + ws + "/auth.json")
	deletePair()
	logout()
	st = createPair()
	run("grep -qx local " + ws + "/auth.json && test ! -e " + ws + "/.asb-pre-oauth-auth.json")
}
