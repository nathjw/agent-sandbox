package app

import (
	"context"
	"fmt"
	"time"

	"asb/internal/cli"
	"asb/internal/config"
	"asb/internal/create"
	"asb/internal/gateway"
	"asb/internal/guest"
	"asb/internal/state"
	"asb/internal/virt"
	"asb/internal/vmfactory"
)

// NewCreateOrchestrator wires all concrete deps for one vm new run.
func NewCreateOrchestrator(
	env *Env,
	svc virt.Provider,
	factory *vmfactory.Builder,
	key []byte,
	pubkey string,
	console ConsoleI,
	syncDeps create.SyncDeps,
	agentDeps create.AgentDeps,
) *CreateOrchestrator {
	keyCopy := append([]byte(nil), key...)
	// placeholder adapters; names+resolvers are stamped in Run
	sbx := &GuestAdapter{Key: keyCopy, Warnf: func(string, ...any) {}}
	gw := &GuestAdapter{Key: keyCopy, Warnf: func(string, ...any) {}}
	o := &CreateOrchestrator{
		Env: env, Hyperv: svc, Factory: factory,
		GuestKey: key, Pubkey: pubkey,
		hyperv:        svc,
		factory:       factory,
		adoptingOctet: -1,
		// agentPackage flows to the finalize assertion if the pipeline ever
		// finalizes a template (provider-specific package, "" = skip).
		multi: &multiGuest{sbx: sbx, gw: gw, pubkey: pubkey, agentPackage: guestAgentPackage(svc)},
	}
	if console != nil {
		o.Console = &consoleAdapter{c: console}
	}
	o.guestDepsVal = o.multi
	// gateway + sandbox deps bind their VM names at SetVMNames time (the
	// adapters share the multiGuest's key copies; GatewayIP/SandboxIP are
	// stamped by Run via SetAddresses).
	o.gatewayDepsVal = &createGatewayDeps{o: o}
	o.sandboxDepsVal = &createSandboxDeps{o: o}
	o.syncDepsVal = syncDeps
	if agentDeps == nil {
		o.agentDepsVal = &agentDepsImpl{o: o}
	} else {
		o.agentDepsVal = agentDeps
	}
	return o
}

// guestAgentPackage nil-safely resolves the provider's finalize-assertion
// package: "" when no provider is wired — the assertion is skipped,
// never run against a package the guest cannot have.
func guestAgentPackage(p virt.Provider) string {
	if p == nil {
		return ""
	}
	return p.GuestAgentPackage()
}

// ConsoleI is the console surface the orchestrator reports through.
type ConsoleI interface {
	Step(id, desc string)
	Info(format string, args ...any)
	Warn(format string, args ...any)
	Success(format string, args ...any)
}

// TaskConsole adapts a cli task handle into a ConsoleI: phase lines ride the
// spinner TUI (`asb new`'s UX) instead of bare prints; --debug and non-TTY
// callers fall back to plain lines automatically (Task's own modes).
func TaskConsole(t *cli.TaskHandle) ConsoleI {
	return taskConsole{t: t}
}

type taskConsole struct{ t *cli.TaskHandle }

func (c taskConsole) Step(id, desc string) { c.t.Line("[%s] %s", id, desc) }
func (c taskConsole) Info(format string, args ...any) {
	c.t.Line(format, args...)
}
func (c taskConsole) Warn(format string, args ...any) {
	c.t.Line("warning: "+format, args...)
}
func (c taskConsole) Success(format string, args ...any) {
	c.t.Line(format, args...)
}

// multiGuest routes create.GuestDeps calls to the right VM adapter.
type multiGuest struct {
	sbx    *GuestAdapter
	gw     *GuestAdapter
	pubkey string
	// agentPackage is the provider's guest-agent package: forwarded to
	// the finalizer's assertion. create.GuestDeps never finalizes today, but
	// the delegation must stay truthful; "" = skip the assertion.
	agentPackage string
}

// SetVMNames binds the adapters to their VM names (post-preflight).
func (m *multiGuest) SetVMNames(sandboxVM, gatewayVM string) {
	m.sbx.VMName = sandboxVM
	m.gw.VMName = gatewayVM
}

func (m *multiGuest) GatewayExec(ctx context.Context, argv []string, t time.Duration) (create.ExecResult, error) {
	return toExec(m.gw.execRoot(ctx, argv, t))
}
func (m *multiGuest) GatewayPushText(ctx context.Context, c []byte, p, mo, o string) error {
	return m.gw.pushText(ctx, c, p, mo, o)
}
func (m *multiGuest) SandboxExec(ctx context.Context, argv []string, t time.Duration) (create.ExecResult, error) {
	return toExec(m.sbx.execRoot(ctx, argv, t))
}
func (m *multiGuest) SandboxPushText(ctx context.Context, c []byte, p, mo, o string) error {
	return m.sbx.pushText(ctx, c, p, mo, o)
}
func (m *multiGuest) GatewayPushScript(ctx context.Context, n string, a ...string) (create.ExecResult, error) {
	return toExec(m.gw.pushScript(ctx, n, a...))
}
func (m *multiGuest) SandboxPushScript(ctx context.Context, n string, a ...string) (create.ExecResult, error) {
	return toExec(m.sbx.pushScript(ctx, n, a...))
}
func (m *multiGuest) InstallAuthorizedKeys(ctx context.Context, _ string) error {
	c, err := m.sbx.connect(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	return installAuthorizedKeysOn(c, m.pubkey)
}
func (m *multiGuest) EnsureSSHConfigBlock() error { return nil } // host-side; written by the CLI verb
func (m *multiGuest) WaitSSH(ctx context.Context, vmName string, t time.Duration) error {
	return m.forVM(vmName).WaitSSH(ctx, vmName, t)
}
func (m *multiGuest) WaitCloudInit(ctx context.Context, vmName string, t time.Duration) (bool, bool, string, error) {
	return m.forVM(vmName).WaitCloudInit(ctx, vmName, t)
}
func (m *multiGuest) FinalizeTemplate(ctx context.Context, vmName string) error {
	return m.forVM(vmName).FinalizeTemplate(ctx, vmName, m.agentPackage)
}

func (m *multiGuest) forVM(vm string) *GuestAdapter {
	if vm == m.gw.VMName && m.gw.VMName != "" {
		return m.gw
	}
	return m.sbx
}

// installAuthorizedKeysOn is the idempotent authorized_keys install
// (0700 dir, 0600 file, grep-before-append).
func installAuthorizedKeysOn(c *guest.Client, pubkey string) error {
	inner := "mkdir -p ~/.ssh && chmod 0700 ~/.ssh && touch ~/.ssh/authorized_keys && chmod 0600 ~/.ssh/authorized_keys && (grep -qF " +
		guest.POSIXSingleQuote(pubkey) + " ~/.ssh/authorized_keys || echo " + guest.POSIXSingleQuote(pubkey) + " >> ~/.ssh/authorized_keys)"
	res, err := c.RunCaptured(context.Background(), guest.DirectAgentArgs(inner), 30*time.Second)
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("authorized_keys install exit %d: %s", res.ExitCode, res.Stderr)
	}
	return nil
}

// toExec converts the guest result to the create.ExecResult.
func toExec(exit int, stdout, stderr string, err error) (create.ExecResult, error) {
	if err != nil {
		return create.ExecResult{}, err
	}
	return create.ExecResult{ExitCode: exit, Stdout: stdout, Stderr: stderr}, nil
}

// createGatewayDeps adapts the gateway VM config to create.GatewayDeps
// (resolved lazily so the VM names/IPs/CA land after preflight).
type createGatewayDeps struct{ o *CreateOrchestrator }

func (g *createGatewayDeps) adapter(ctx *create.Context) *GatewayAdapter {
	return &GatewayAdapter{
		Guest:     &GuestAdapter{VMName: ctx.VMNames.GatewayVM, Key: g.o.GuestKey, Warnf: g.warn(), ResolveIP: g.o.resolveVMIP},
		GatewayIP: ctx.GatewayIP,
		SandboxIP: ctx.SandboxIP,
	}
}

func (g *createGatewayDeps) warn() func(string, ...any) {
	if g.o.Console == nil {
		return func(string, ...any) {}
	}
	return g.o.Console.Warn
}

// DiskHealth reports gateway rootfs health for the create pipeline
// (gateway step; not a vm-run step).
func (g *createGatewayDeps) DiskHealth(ctx context.Context) (bool, string) {
	gw, ok := g.o.guestDepsVal.(*multiGuest)
	if !ok {
		return true, ""
	}
	ga := &GatewayAdapter{Guest: gw.gw, GatewayIP: ""}
	return ga.DiskHealth(ctx)
}

func (g *createGatewayDeps) RenderAllowlist(entries []string) (string, error) {
	return gateway.RenderAllowlist(entries)
}

// RenderAllowlistWithWebSocket renders the allowlist plus the profile's
// opt-in wss grants (already validated against networkAllow by the loader).
func (g *createGatewayDeps) RenderAllowlistWithWebSocket(entries []string, grants []create.WebSocketGrantRef) (string, error) {
	gs := make([]config.WebSocketGrant, 0, len(grants))
	for _, r := range grants {
		gs = append(gs, config.WebSocketGrant{
			Host:         r.Host,
			Port:         r.Port,
			PathPrefix:   r.PathPrefix,
			Subprotocols: append([]string(nil), r.Subprotocols...),
		})
	}
	body, err := gateway.RenderAllowlistWithWebSocket(entries, gs)
	if err != nil {
		return "", err
	}
	return decorateOAuthPolicy(g.o.Env.StateRoot, g.o.gwAdapter.SandboxIP, body)
}

// RenderDNSAllowlist renders the dnsmasq include from the SAME merged set
// (the DNS gate).
func (g *createGatewayDeps) RenderDNSAllowlist(entries []string) (string, error) {
	return gateway.RenderDNSAllowlist(entries)
}

// RenderDNSAllowlistWithUpstreams renders the DNS gate against explicit
// forwarders (nested sandboxes: the public resolvers are unreachable).
func (g *createGatewayDeps) RenderDNSAllowlistWithUpstreams(entries []string, upstreams []string) (string, error) {
	return gateway.RenderDNSAllowlistWithUpstreams(entries, upstreams)
}

// RenderParentInclude renders the squid parent-proxy include.
func (g *createGatewayDeps) RenderParentInclude(host string, port int) string {
	return gateway.RenderParentInclude(gateway.ParentProxy{Host: host, Port: port})
}

func (g *createGatewayDeps) RenderSecretInclude(bindings []create.SecretBindingSource, sandboxIP string) (string, []string, error) {
	src := make([]gateway.SecretSource, 0, len(bindings))
	for _, b := range bindings {
		src = append(src, gateway.SecretSource{
			Binding: state.BindingRecord{
				LogicalName: b.LogicalName, HeaderName: b.HeaderName,
				TargetHostPattern: b.TargetHostPattern, TargetPort: b.TargetPort,
				Scheme: b.Scheme, BasicUsername: b.BasicUsername,
				GitHubOwner: b.GitHubOwner,
			},
			Value: b.Value, Missing: b.Missing,
		})
	}
	return gateway.RenderSecretInclude(src, sandboxIP)
}

func (g *createGatewayDeps) PushAllowlistInclude(ctx context.Context, body string) error {
	return g.o.gwAdapter.PushAllowlistInclude(ctx, body)
}

// PushParentInclude deploys /etc/squid/parent.conf (nested egress chaining).
func (g *createGatewayDeps) PushParentInclude(ctx context.Context, body string) error {
	return g.o.gwAdapter.PushParentInclude(ctx, body)
}

// TrustUpstreamCA installs the outer gateway's CA (nested only).
func (g *createGatewayDeps) TrustUpstreamCA(ctx context.Context, pem []byte) error {
	return g.o.gwAdapter.TrustUpstreamCA(ctx, pem)
}

// PushDNSAllowlist pushes the dnsmasq include (the DNS gate).
func (g *createGatewayDeps) PushDNSAllowlist(ctx context.Context, body string) error {
	return g.o.gwAdapter.PushDNSAllowlist(ctx, body)
}

func (g *createGatewayDeps) PushSecretInclude(ctx context.Context, body string) error {
	return g.o.gwAdapter.PushSecretInclude(ctx, body)
}

func (g *createGatewayDeps) InstallCA(ctx context.Context) error {
	return g.o.gwAdapter.InstallCAWith(ctx, g.o.caPEM)
}

func (g *createGatewayDeps) InstallSandboxCA(ctx context.Context) error {
	return g.o.sbAdapter.PushCAAndTrust(ctx)
}

// createSandboxDeps adapts the sandbox VM config to create.SandboxDeps.
type createSandboxDeps struct{ o *CreateOrchestrator }

func (s *createSandboxDeps) PushProxyEnvFiles(ctx context.Context) error {
	return s.o.sbAdapter.PushProxyEnvFiles(ctx)
}
func (s *createSandboxDeps) PushGitHubHelper(ctx context.Context) error {
	return s.o.sbAdapter.PushGitHubHelper(ctx)
}
func (s *createSandboxDeps) PushCAAndTrust(ctx context.Context) error {
	return s.o.sbAdapter.PushCAAndTrust(ctx)
}
func (s *createSandboxDeps) PrepDisks(ctx context.Context) error {
	return s.o.sbAdapter.PrepDisks(ctx)
}
func (s *createSandboxDeps) EnsureWorkspaceDir(ctx context.Context, inVmPath string) error {
	return s.o.sbAdapter.EnsureWorkspaceDir(ctx, inVmPath)
}
func (s *createSandboxDeps) ApplyGitIdentity(ctx context.Context, name, email string) error {
	return s.o.sbAdapter.ApplyGitIdentity(ctx, name, email)
}
func (s *createSandboxDeps) ConfigureDiagCapture(ctx context.Context, enabled bool) error {
	return s.o.sbAdapter.ConfigureDiagCapture(ctx, enabled)
}
func (s *createSandboxDeps) PushGlobalAgents(ctx context.Context, mapping map[string]string) (string, error) {
	return s.o.sbAdapter.PushGlobalAgents(ctx, mapping)
}

// agentDepsImpl seeds the agent config into the workspace agent home
// (create.AgentDeps; install+health deferred to the first vm run).
type agentDepsImpl struct{ o *CreateOrchestrator }

func (a *agentDepsImpl) SeedConfig(ctx context.Context, agent, agentHome string) error {
	if a.o.sbAdapter == nil {
		return fmt.Errorf("agent seed: sandbox adapter not stamped")
	}
	return appSeedAgentConfig(a.o.Env, agent, agentHome, a.o.sbAdapter.Guest)
}

// ReadinessProbe (blocking; gateway-proxy step).
func (g *createGatewayDeps) ReadinessProbe(ctx context.Context) error {
	return g.o.gwAdapter.ReadinessProbe(ctx)
}

// consoleDeps exposes the console to the pipeline context (nil-safe).
func (o *CreateOrchestrator) consoleDeps() create.ConsoleDeps {
	if o.Console == nil {
		return nilConsole{}
	}
	return o.Console
}

type nilConsole struct{}

func (nilConsole) Step(string, string) {}
func (nilConsole) Info(string, ...any) {}
func (nilConsole) Warn(string, ...any) {}
