package create

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"asb/internal/network"
)

// Fake deps recording calls (order + content assertions, tier 1).
type fakeDeps struct {
	calls        []string
	fail         map[string]error // step id → error injected at the dep layer
	gwScriptExit int              // exit code returned by GatewayPushScript
	wsGrantCount int              // grants handed to RenderAllowlistWithWebSocket
}

func (f *fakeDeps) log(s string) { f.calls = append(f.calls, s) }

type fakeHyperv struct{ f *fakeDeps }

func (h *fakeHyperv) EnsureNetwork(ctx context.Context, a, b, c, d string) error {
	h.f.log("ensure-network:" + d) // $4 EgressCidr (must be 192.168.64.0/24)
	return nil
}
func (h *fakeHyperv) ReconcileHostNAT(ctx context.Context, a, b, c string) error {
	h.f.log("reconcile-nat:" + c)
	return nil
}
func (h *fakeHyperv) CloneSandbox(ctx context.Context) error { h.f.log("clone-sbx"); return nil }
func (h *fakeHyperv) CloneGateway(ctx context.Context) error { h.f.log("clone-gw"); return nil }
func (h *fakeHyperv) ApplyFirewall(ctx context.Context, ports []int, direct []DirectRuleRef) error {
	for _, d := range direct {
		h.f.log("firewall-direct:" + d.IP + ":" + strconv.Itoa(d.Port))
	}
	h.f.log("firewall")
	return nil
}
func (h *fakeHyperv) WaitVMRunning(ctx context.Context, vm string) error { return nil }
func (h *fakeHyperv) GetNicMac(ctx context.Context, vm, sw string) (string, error) {
	return "00155D012345", nil
}
func (h *fakeHyperv) GetVMIP(ctx context.Context, vm string) (string, error) {
	return "10.42.5.10", nil
}
func (h *fakeHyperv) StopVM(ctx context.Context, vm string) error { return nil }
func (h *fakeHyperv) Teardown(ctx context.Context) error          { return nil }

type fakeGuest struct{ f *fakeDeps }

func (g *fakeGuest) GatewayExec(ctx context.Context, argv []string, t time.Duration) (ExecResult, error) {
	g.f.log("gw-exec")
	return ExecResult{ExitCode: 0, Stdout: "status: disabled"}, nil
}
func (g *fakeGuest) SandboxExec(ctx context.Context, argv []string, t time.Duration) (ExecResult, error) {
	g.f.log("sbx-exec")
	return ExecResult{ExitCode: 0}, nil
}
func (g *fakeGuest) GatewayPushText(ctx context.Context, c []byte, p, m, o string) error {
	g.f.log("gw-push:" + p)
	return nil
}
func (g *fakeGuest) SandboxPushText(ctx context.Context, c []byte, p, m, o string) error {
	g.f.log("sbx-push:" + p)
	return nil
}
func (g *fakeGuest) GatewayPushScript(ctx context.Context, n string, a ...string) (ExecResult, error) {
	g.f.log("gw-script:" + n + " " + strings.Join(a, "|"))
	return ExecResult{ExitCode: g.f.gwScriptExit}, nil
}
func (g *fakeGuest) SandboxPushScript(ctx context.Context, n string, a ...string) (ExecResult, error) {
	g.f.log("sbx-script:" + n)
	return ExecResult{ExitCode: 0}, nil
}
func (g *fakeGuest) InstallAuthorizedKeys(ctx context.Context, vm string) error {
	g.f.log("auth-keys")
	return nil
}
func (g *fakeGuest) EnsureSSHConfigBlock() error                                   { g.f.log("ssh-config"); return nil }
func (g *fakeGuest) WaitSSH(ctx context.Context, vm string, t time.Duration) error { return nil }
func (g *fakeGuest) WaitCloudInit(ctx context.Context, vm string, t time.Duration) (bool, bool, string, error) {
	return true, false, "", nil
}
func (g *fakeGuest) FinalizeTemplate(ctx context.Context, vm string) error { return nil }

type fakeGateway struct{ f *fakeDeps }

func (g *fakeGateway) RenderAllowlist(entries []string) (string, error) {
	g.f.log("render-allowlist")
	return "allowlist-body", nil
}
func (g *fakeGateway) RenderHTTPPolicy(entries []string, grants []WebSocketGrantRef, relays []string) (string, error) {
	g.f.wsGrantCount = len(grants)
	g.f.log("render-allowlist")
	return "allowlist-body", nil
}
func (g *fakeGateway) RenderDNSAllowlist(entries []string) (string, error) {
	g.f.log("render-dns-allowlist")
	return "dns-allowlist-body", nil
}
func (g *fakeGateway) RenderDNSAllowlistWithUpstreams(entries []string, upstreams []string) (string, error) {
	g.f.log("render-dns-allowlist-upstreams")
	return "dns-allowlist-body", nil
}
func (g *fakeGateway) RenderParentInclude(host string, port int) string {
	g.f.log("render-parent")
	return "parent-body"
}
func (g *fakeGateway) PushParentInclude(ctx context.Context, body string) error {
	g.f.log("push-parent")
	return nil
}
func (g *fakeGateway) TrustUpstreamCA(ctx context.Context, pem []byte) error {
	g.f.log("trust-upstream-ca")
	return nil
}
func (g *fakeGateway) RenderSecretInclude(b []SecretBindingSource, ip string) (string, []string, error) {
	g.f.log("render-secrets")
	return "secret-body", nil, nil
}
func (g *fakeGateway) PushAllowlistInclude(ctx context.Context, body string) error {
	g.f.log("push-allowlist")
	return nil
}
func (g *fakeGateway) PushDNSAllowlist(ctx context.Context, body string) error {
	g.f.log("push-dns-allowlist")
	return nil
}
func (g *fakeGateway) PushSecretInclude(ctx context.Context, body string) error {
	g.f.log("push-secrets")
	return nil
}
func (g *fakeGateway) ReadinessProbe(ctx context.Context) error { g.f.log("readiness"); return nil }
func (g *fakeGateway) InstallCA(ctx context.Context) error      { g.f.log("gw-ca"); return nil }
func (g *fakeGateway) InstallSandboxCA(ctx context.Context) error {
	g.f.log("sbx-ca")
	return nil
}

type fakeSandbox struct{ f *fakeDeps }

func (s *fakeSandbox) PushProxyEnvFiles(ctx context.Context) error { s.f.log("proxy-env"); return nil }
func (s *fakeSandbox) PushGitHubHelper(ctx context.Context) error {
	s.f.log("github-helper")
	return nil
}
func (s *fakeSandbox) PushCAAndTrust(ctx context.Context) error { s.f.log("ca-trust"); return nil }
func (s *fakeSandbox) ConfigureDiagCapture(ctx context.Context, enabled bool) error {
	s.f.log("diag-capture")
	return nil
}
func (s *fakeSandbox) PrepDisks(ctx context.Context) error { s.f.log("disk-prep"); return nil }
func (s *fakeSandbox) EnsureWorkspaceDir(ctx context.Context, p string) error {
	s.f.log("workspace-dir")
	return nil
}
func (s *fakeSandbox) ApplyGitIdentity(ctx context.Context, n, e string) error {
	s.f.log("git-identity")
	return nil
}
func (s *fakeSandbox) PushGlobalAgents(ctx context.Context, mapping map[string]string) (string, error) {
	s.f.log("global-agents")
	if len(mapping) > 0 {
		return "ghash", nil
	}
	return "", nil
}

type fakeSync struct{ f *fakeDeps }

func (s *fakeSync) ProvisionWorkspaceRepo(ctx context.Context, p string, h *string) error {
	s.f.log("repo")
	return nil
}

type fakeAgents struct{ f *fakeDeps }

func (a *fakeAgents) SeedConfig(ctx context.Context, agent, home string) error {
	a.f.log("agent-seed")
	return nil
}

type fakeConsole struct{ steps []string }

func (c *fakeConsole) Step(id, d string)       { c.steps = append(c.steps, id) }
func (c *fakeConsole) Info(f string, a ...any) {}
func (c *fakeConsole) Warn(f string, a ...any) {}

type fakeStore struct {
	saves int
	last  *StateRecord
}

func (s *fakeStore) Load() (*StateRecord, error) { return s.last, nil }
func (s *fakeStore) Save(r *StateRecord) error   { s.saves++; s.last = r; return nil }
func (s *fakeStore) Exists() bool                { return s.last != nil }

func newTestContext(f *fakeDeps) (*Context, *fakeStore) {
	host := "C:\\repos\\x"
	return &Context{
		Store:            &fakeStore{},
		Hyperv:           &fakeHyperv{f},
		Guest:            &fakeGuest{f},
		Gateway:          &fakeGateway{f},
		Sandbox:          &fakeSandbox{f},
		Sync:             &fakeSync{f},
		Agents:           &fakeAgents{f},
		Console:          &fakeConsole{},
		Input:            Input{ID: "x", Profile: &ProfileManifest{Name: "default", InjectGitCredentials: true, HostServices: []HostServiceRef{{Name: "litellm", Port: 4000}}}, Agent: "claude", HostPath: &host},
		VMNames:          VMNames{SandboxVM: "asb-sbx-x-abc123", GatewayVM: "asb-gw-x-abc123", PrivateSw: "asb-net-x", EgressSw: "asb-egress"},
		Octet:            5,
		GatewayIP:        "10.42.5.2",
		SandboxIP:        "10.42.5.10",
		HostIP:           "192.168.64.1",
		CAMaterial:       CaMaterial{CertPEM: "CERT", KeyPEM: "KEY", Fingerprint: "fp", MaterialHash: "mh"},
		TemplateHashes:   map[string]string{"sandbox": "h1", "gateway": "h2"},
		TemplateVhdxSbx:  "sbx.vhdx",
		TemplateVhdxGw:   "gw.vhdx",
		GitIdentity:      GitIdentity{Name: "N", Email: "E"},
		State:            &StateRecord{ID: "x", Status: "Provisioning"},
		allowlistEntries: []string{"api.anthropic.com"},
		secretSources:    []SecretBindingSource{{LogicalName: "l", HeaderName: "H", TargetHostPattern: "t", Scheme: "raw", Value: "v"}},
	}, nil
}

// Step order + per-step checkpoints.
func TestPipelineOrder(t *testing.T) {
	f := &fakeDeps{}
	c, _ := newTestContext(f)
	p := NewPipeline()
	p.Console = c.Console.(*fakeConsole)
	if err := p.Run(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	// run order
	want := []string{
		"ensure-network:192.168.64.0/24", "reconcile-nat:192.168.64.0/24", "clone-gw", "clone-sbx",
		"gw-exec", "gw-push:/etc/netplan/01-private-nic.yaml", "gw-push:/etc/netplan/10-egress-nic.yaml",
		"gw-exec", // detached netplan apply
		"gw-exec", // route-settle poll
		"gw-script:scripts/guest/apply-egress-masquerade.sh 00:15:5d:01:23:45",
		"gw-ca", "render-allowlist", "push-allowlist", "render-dns-allowlist", "push-dns-allowlist",
		"render-secrets", "push-secrets", "readiness",
		"sbx-push:/etc/netplan/01-private-nic.yaml", "sbx-exec", "sbx-exec", // apply + settle poll
		"proxy-env", "github-helper", "ca-trust", "diag-capture",
		"git-identity", "firewall",
		"disk-prep", "auth-keys", "ssh-config", "workspace-dir", "repo", "agent-seed",
	}
	if len(f.calls) < len(want) {
		t.Fatalf("calls too short: %v", f.calls)
	}
	for i, w := range want {
		if f.calls[i] != w {
			t.Errorf("call[%d] = %q, want %q\nall: %v", i, f.calls[i], w, f.calls)
		}
	}
	// step header order matches StepOrder
	for i, id := range StepOrder {
		if p.Console.(*fakeConsole).steps[i] != id {
			t.Errorf("step header[%d] = %s, want %s", i, p.Console.(*fakeConsole).steps[i], id)
		}
	}
	// final state Ready
	if c.State.Status != "Ready" {
		t.Errorf("status = %s", c.State.Status)
	}
}

// The gateway-proxy step must hand the profile's opt-in wss grants to the
// renderer (empty grants = the plain allowlist body).
func TestPipelinePassesWebSocketGrants(t *testing.T) {
	f := &fakeDeps{}
	c, _ := newTestContext(f)
	c.SetWebSocketGrants([]WebSocketGrantRef{{
		Host: "ws.example.com", Port: 443, PathPrefix: "/v1/stream", Subprotocols: []string{"json"},
	}})
	p := NewPipeline()
	p.Console = c.Console.(*fakeConsole)
	if err := p.Run(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	if f.wsGrantCount != 1 {
		t.Errorf("RenderAllowlistWithWebSocket grants = %d, want 1", f.wsGrantCount)
	}
}

// The workspace step seeds the profile's global CLI configs and stamps the
// gate hash on the create state record.
func TestWorkspaceGlobalAgents(t *testing.T) {
	f := &fakeDeps{}
	c, _ := newTestContext(f)
	c.Input.Profile.GlobalAgents = map[string]string{"claude": "octopus"}
	p := NewPipeline()
	p.Console = c.Console.(*fakeConsole)
	if err := p.Run(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	if c.State.GlobalAgentsHash != "ghash" {
		t.Errorf("GlobalAgentsHash = %q, want ghash", c.State.GlobalAgentsHash)
	}
	found := false
	for _, call := range f.calls {
		if call == "global-agents" {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("global-agents push not called: %v", f.calls)
	}
}

// firewall comes AFTER bootstrap/workspace content (ordering note).
func TestFirewallAfterBootstrap(t *testing.T) {
	f := &fakeDeps{}
	c, _ := newTestContext(f)
	p := NewPipeline()
	p.Console = c.Console.(*fakeConsole)
	if err := p.Run(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	fi, gi := -1, -1
	for i, call := range f.calls {
		if call == "git-identity" && gi < 0 {
			gi = i
		}
		if call == "firewall" {
			fi = i
		}
	}
	if fi < 0 || gi < 0 || fi < gi {
		t.Errorf("firewall(%d) must come after git-identity(%d)", fi, gi)
	}
}

// Step failure is typed + carries the step ID.
func TestStepErrorTyped(t *testing.T) {
	c, _ := newTestContext(&fakeDeps{})
	// break the templates step (no hashes)
	c.TemplateHashes = nil
	p := NewPipeline()
	p.Console = c.Console.(*fakeConsole)
	err := p.Run(context.Background(), c)
	var se *StepError
	if !errors.As(err, &se) {
		t.Fatalf("typed StepError expected, got %T: %v", err, err)
	}
	if se.ID != StepTemplates {
		t.Errorf("step id = %s", se.ID)
	}
	if !strings.Contains(err.Error(), "templates") {
		t.Errorf("message: %v", err)
	}
}

// Checkpoints: a save happens after every step (11 steps with content + ready).
func TestCheckpoints(t *testing.T) {
	f := &fakeDeps{}
	c, _ := newTestContext(f)
	p := NewPipeline()
	if err := p.Run(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	if c.Store.(*fakeStore).saves != len(StepOrder) {
		t.Errorf("saves = %d, want %d (one checkpoint per step)", c.Store.(*fakeStore).saves, len(StepOrder))
	}
}

// Console password grammar: 12 chars, unambiguous letters + digits only.
func TestNewConsolePassword(t *testing.T) {
	pw, err := NewConsolePassword()
	if err != nil {
		t.Fatal(err)
	}
	if len(pw) != 12 {
		t.Fatalf("len = %d", len(pw))
	}
	for _, r := range pw {
		ok := strings.ContainsRune("abcdefghjkmnpqrstuvwxyzABCDEFGHJKMNPQRSTUVWXYZ23456789", r)
		if !ok {
			t.Fatalf("charset violation: %q", pw)
		}
	}
}

// Netplan bodies byte-exact through the pipeline helpers: the pipeline's
// netplan bodies are BYTE-IDENTICAL to internal/network's
// canonical renderers (the delegates must never drift).
func TestPipelineNetplanDelegatesByteExact(t *testing.T) {
	c, _ := newTestContext(&fakeDeps{})
	c.SetGatewayMAC("00155D012345")
	gw, _ := c.PrivnetNetplanGateway()
	want, _ := network.PrivnetNetplan("00155D012345", "10.42.5.2", "", false)
	if gw != want {
		t.Errorf("gateway privnet drifted: got %q want %q", gw, want)
	}
	sb, _ := c.PrivnetNetplanSandbox("00155D012345")
	wantSb, _ := network.PrivnetNetplan("00155D012345", "10.42.5.10", "10.42.5.2", true)
	if sb != wantSb {
		t.Errorf("sandbox privnet drifted: got %q want %q", sb, wantSb)
	}
	eg, _ := c.EgressNetplan("00155D012345")
	wantEg, _ := network.EgressNetplan("00155D012345", 5)
	if eg != wantEg {
		t.Errorf("egress drifted: got %q want %q", eg, wantEg)
	}
}

// The masquerade script must receive the colon-lowercase MAC (the
// script matches $1 against /sys/class/net/*/address; the raw Hyper-V
// 12-hex form never matched → the step silently no-opped) and a nonzero
// script exit must FAIL the create step (the exit code was discarded before).
func TestMasqueradeScriptArgsAndExit(t *testing.T) {
	f := &fakeDeps{}
	c, _ := newTestContext(f)
	if err := stepGatewayNetwork(context.Background(), c); err != nil {
		t.Fatalf("happy path: %v", err)
	}
	var found bool
	for _, call := range f.calls {
		if strings.HasPrefix(call, "gw-script:scripts/guest/apply-egress-masquerade.sh ") {
			arg := strings.TrimPrefix(call, "gw-script:scripts/guest/apply-egress-masquerade.sh ")
			if arg != "00:15:5d:01:23:45" {
				t.Errorf("masquerade MAC arg = %q, want colon-lowercase 00:15:5d:01:23:45", arg)
			}
			found = true
		}
	}
	if !found {
		t.Errorf("masquerade script not invoked with args; calls: %v", f.calls)
	}
	// nonzero script exit → step error
	f2 := &fakeDeps{gwScriptExit: 1}
	err := stepGatewayNetwork(context.Background(), c2WithDeps(f2, c))
	if err == nil || !strings.Contains(err.Error(), "masquerade exit 1") {
		t.Errorf("masquerade exit 1 not surfaced: %v", err)
	}
}

// c2WithDeps clones the happy context with a different fake deps (same values).
func c2WithDeps(f *fakeDeps, base *Context) *Context {
	c := *base
	c.Guest = &fakeGuest{f}
	return &c
}

func TestPipelineNetplanBodies(t *testing.T) {
	c, _ := newTestContext(&fakeDeps{})
	c.SetGatewayMAC("00155D012345")
	gw, err := c.PrivnetNetplanGateway()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(gw, "macaddress: 00:15:5d:01:23:45") || strings.Contains(gw, "routes:") {
		t.Errorf("gateway privnet shape: %s", gw)
	}
	sb, err := c.PrivnetNetplanSandbox("00155D012345")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"addresses: [10.42.5.10/24]", "via: 10.42.5.2", "addresses: [10.42.5.2]"} {
		if !strings.Contains(sb, want) {
			t.Errorf("sandbox privnet missing %q:\n%s", want, sb)
		}
	}
	eg, err := c.EgressNetplan("00155D012345")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"mtu: 1360", "addresses: [192.168.64.5/24]", "metric: 50", "addresses: [1.1.1.1, 8.8.8.8]"} {
		if !strings.Contains(eg, want) {
			t.Errorf("egress missing %q:\n%s", want, eg)
		}
	}
}

type fileSeed struct{ host, guest string }

func (s fileSeed) SeedConfig(context.Context, string, string) error {
	data, err := os.ReadFile(s.host)
	if err != nil {
		return err
	}
	return os.WriteFile(s.guest, data, 0600)
}

func TestTemplateReplacementKeepsWorkspaceAgentSettings(t *testing.T) {
	c, _ := newTestContext(&fakeDeps{})
	seed := fileSeed{filepath.Join(t.TempDir(), "settings.json"), filepath.Join(t.TempDir(), "settings.json")}
	if err := os.WriteFile(seed.host, []byte("host seed"), 0600); err != nil {
		t.Fatal(err)
	}
	c.Agents = seed
	if err := stepWorkspace(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(seed.guest); err != nil || string(data) != "host seed" {
		t.Fatal("fresh workspace missing initial seed")
	}
	if err := os.WriteFile(seed.guest, []byte("guest edit"), 0600); err != nil {
		t.Fatal(err)
	}
	c.Input.PreserveWorkspace = true
	c.Input.HostPath = nil
	if err := stepWorkspace(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(seed.guest); err != nil || string(data) != "guest edit" {
		t.Fatalf("unchanged seed overwrote settings: %q, %v", data, err)
	}
}
