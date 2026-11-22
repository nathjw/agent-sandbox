// Package create: the `vm new` pipeline —
// stable step IDs, idempotent-by-rerun steps, per-step state checkpoints.
package create

import (
	"context"
	"fmt"
	"time"
)

// Step IDs are NEVER renumbered — logs, state, and callers reference them.
const (
	StepTemplates      = "templates"
	StepNetwork        = "network"
	StepCA             = "ca"
	StepClone          = "clone"
	StepGatewayNetwork = "gateway-network"
	StepGatewayProxy   = "gateway-proxy"
	StepGatewayHealth  = "gateway-health"
	StepSandboxConfig  = "sandbox-config"
	StepBootstrap      = "bootstrap"
	StepFirewall       = "firewall"
	StepWorkspace      = "workspace"
	StepReady          = "ready"
)

// StepOrder is the defined run order.
var StepOrder = []string{
	StepTemplates, StepNetwork, StepCA, StepClone,
	StepGatewayNetwork, StepGatewayProxy, StepGatewayHealth,
	StepSandboxConfig, StepBootstrap, StepFirewall, StepWorkspace, StepReady,
}

// Input is the resolved CLI input (immutable).
type Input struct {
	ID                string
	Profile           *ProfileManifest
	Agent             string
	CPUsFlag          int64
	MemoryFlag        string
	DiskFlag          string
	WorkspaceDiskFlag string
	ConsolePassword   string  // reused on adopt; generated when empty
	HostPath          *string // cwd repo dir when invoked from one
	// DiagCapture is the per-sandbox diagnostic-collector switch
	// (--diag-capture; default true is resolved by the CLI flag default).
	DiagCapture bool
}

// ProfileManifest carries the loaded profile (kept as an interface to avoid
// import coupling; the CLI passes *config.Profile converted).
type ProfileManifest struct {
	Name                 string
	InjectGitCredentials bool
	HostServices         []HostServiceRef
	NetworkAllow         map[string][]string
	// DirectAllow is the profile's non-HTTP egress surface (ip + TCP ports),
	// already validated and normalised by the config loader.
	DirectAllow []DirectTargetRef
	// WebSocketAllow is the profile's opt-in wss grant set: exact
	// host/port/path endpoints, already validated against NetworkAllow by the
	// config loader. Empty = no WebSocket upgrades (the default).
	WebSocketAllow []WebSocketGrantRef
	// Distro is the sandbox guest distribution (profile.json). Required — the
	// profile loader rejects a profile that does not name one.
	Distro DistroRef
	// GlobalAgents is the profile's CLI→agent global-config mapping. The
	// workspace step seeds each referenced agent's config into the CLI's
	// default global location, so any process launching the CLI sees it.
	GlobalAgents map[string]string
}

// DistroRef mirrors distro.Distro (id + label) so this package stays free of
// the registry's imports; the CLI passes the resolved values.
type DistroRef struct {
	ID   string
	Name string
}

// HostServiceRef mirrors config.HostService (name+port).
type HostServiceRef struct {
	Name string
	Port int
}

// DirectTargetRef mirrors config.DirectTarget (ip + ports).
type DirectTargetRef struct {
	IP    string
	Ports []int
}

// WebSocketGrantRef mirrors config.WebSocketGrant (exact host/port/path +
// optional subprotocols). The pipeline stays free of the config import; the
// CLI passes the already-validated grant set.
type WebSocketGrantRef struct {
	Host         string
	Port         int
	PathPrefix   string
	Subprotocols []string
}

// GitIdentity: host git config → persisted → interactive.
type GitIdentity struct {
	Name  string
	Email string
}

// Context is the mutable struct threaded through steps.
type Context struct {
	Store           StateStore
	Hyperv          HypervDeps
	Guest           GuestDeps
	Gateway         GatewayDeps
	Sandbox         SandboxDeps
	Sync            SyncDeps
	Agents          AgentDeps
	State           *StateRecord
	Input           Input
	VMNames         VMNames
	Octet           int
	GatewayIP       string
	SandboxIP       string
	EgressIP        string
	HostIP          string
	CAMaterial      CaMaterial
	HostServices    []HostServiceRef
	TemplateHashes  map[string]string
	TemplateVhdxSbx string
	TemplateVhdxGw  string
	GitIdentity     GitIdentity
	Console         ConsoleDeps

	// stamped by the wiring for the step implementations:
	SandboxTemplateHash string // refresh.templateImageHash source
	allowlistEntries    []string
	webSocketGrants     []WebSocketGrantRef
	directRules         []DirectRuleRef
	secretSources       []SecretBindingSource
	gatewayMAC          string
	// parentProxy is the upstream proxy this sandbox's gateway chains to
	// (nested sandboxes only; "" = direct). A sandbox running INSIDE another
	// sandbox has no direct egress, so its gateway must chain outward.
	parentProxyHost string
	parentProxyPort int
	// upstreamCA is the outer gateway's CA PEM (nested only): the inner
	// gateway acts as a TLS client to the outer proxy, which mints certs from
	// that CA, so the inner gateway must trust it.
	upstreamCA []byte
	// dnsUpstreams overrides the gateway dnsmasq's forwarders (nested only —
	// the public resolvers are unreachable from inside a sandbox).
	dnsUpstreams []string
}

// VMNames seeds state.vms.
type VMNames struct {
	SandboxVM string
	GatewayVM string
	PrivateSw string
	EgressSw  string
}

// CaMaterial is the generated per-sandbox CA.
type CaMaterial struct {
	CertPEM      string
	KeyPEM       string
	Fingerprint  string
	MaterialHash string
}

// StateRecord is the state.json shape the pipeline mutates (converted to the
// real state.State by the CLI wiring; interface avoids an import cycle).
type StateRecord struct {
	ID                  string
	Status              string
	SandboxTemplateHash string // clone stamp (refresh.templateImageHash)
	// GlobalAgentsHash is the profile global-agent seed gate stamped after
	// the workspace step's push (refresh.globalAgentsHash).
	GlobalAgentsHash string
	Raw              []byte // opaque serialized form owned by the state store
}

// ---- dependency interfaces (wired by cmd/ with concrete packages) ----

// StateStore persists the state record after each step (checkpoint).
type StateStore interface {
	Load() (*StateRecord, error)
	Save(*StateRecord) error
	Exists() bool
}

// HypervDeps is the Hyper-V surface the pipeline drives.
type HypervDeps interface {
	EnsureNetwork(ctx context.Context, privateSw, egressSw, hostIP, cidr string) error
	// ReconcileHostNAT repairs the shared host egress stack (static vNIC IP
	// re-assert after host churn, colliding NetNat removal, NAT prefix
	// re-bind). Runs at create (the network step) in addition to vm start.
	ReconcileHostNAT(ctx context.Context, egressSwitch, hostIP, cidr string) error
	CloneSandbox(ctx context.Context) error
	CloneGateway(ctx context.Context) error
	ApplyFirewall(ctx context.Context, ports []int, direct []DirectRuleRef) error
	WaitVMRunning(ctx context.Context, vm string) error
	GetNicMac(ctx context.Context, vm, sw string) (string, error)
	GetVMIP(ctx context.Context, vm string) (string, error)
	StopVM(ctx context.Context, vm string) error
	Teardown(ctx context.Context) error
}

// GuestDeps is the SSH/SFTP surface.
type GuestDeps interface {
	// Gateway SSH
	GatewayExec(ctx context.Context, argv []string, timeout time.Duration) (ExecResult, error)
	GatewayPushText(ctx context.Context, content []byte, finalPath, mode, owner string) error
	SandboxExec(ctx context.Context, argv []string, timeout time.Duration) (ExecResult, error)
	SandboxPushText(ctx context.Context, content []byte, finalPath, mode, owner string) error
	SandboxPushScript(ctx context.Context, scriptName string, args ...string) (ExecResult, error)
	GatewayPushScript(ctx context.Context, scriptName string, args ...string) (ExecResult, error)
	InstallAuthorizedKeys(ctx context.Context, vm string) error
	EnsureSSHConfigBlock() error
	WaitSSH(ctx context.Context, vmName string, timeout time.Duration) error
	WaitCloudInit(ctx context.Context, vmName string, timeout time.Duration) (bool, bool, string, error)
	FinalizeTemplate(ctx context.Context, vmName string) error
}

// ExecResult is the captured exec contract.
type ExecResult struct {
	ExitCode int
	Stdout   string
	Stderr   string
}

// DirectRuleRef is one flattened (ip, port) direct-egress pair.
type DirectRuleRef struct {
	IP   string
	Port int
}

// GatewayDeps configures the gateway VM. PushDNSAllowlist is the
// default-deny DNS gate: the dnsmasq include rendered
// from the SAME merged entry set as the HTTP allowlist.
type GatewayDeps interface {
	RenderAllowlist(entries []string) (string, error)
	// RenderAllowlistWithWebSocket renders the same allowlist plus the opt-in
	// wss grant section (empty grants = byte-identical to RenderAllowlist).
	RenderAllowlistWithWebSocket(entries []string, grants []WebSocketGrantRef) (string, error)
	RenderDNSAllowlist(entries []string) (string, error)
	// RenderDNSAllowlistWithUpstreams renders the DNS gate against explicit
	// forwarders (nested sandboxes cannot reach the public resolvers).
	RenderDNSAllowlistWithUpstreams(entries []string, upstreams []string) (string, error)
	RenderSecretInclude(bindings []SecretBindingSource, sandboxIP string) (string, []string, error)
	// RenderParentInclude renders the squid parent-proxy include ("" host =
	// comments-only body that dials origins directly).
	RenderParentInclude(host string, port int) string
	PushAllowlistInclude(ctx context.Context, body string) error
	PushDNSAllowlist(ctx context.Context, body string) error
	PushSecretInclude(ctx context.Context, body string) error
	// PushParentInclude deploys /etc/squid/parent.conf (validate-swap-
	// reconfigure, same discipline as the other includes).
	PushParentInclude(ctx context.Context, body string) error
	// TrustUpstreamCA installs the outer gateway's CA in the gateway VM's
	// trust store (nested only: the inner squid is a TLS client of the outer
	// proxy, which mints certs from that CA).
	TrustUpstreamCA(ctx context.Context, pem []byte) error
	ReadinessProbe(ctx context.Context) error
	InstallCA(ctx context.Context) error
	InstallSandboxCA(ctx context.Context) error
}

// SecretBindingSource mirrors gateway.SecretSource.
type SecretBindingSource struct {
	LogicalName       string
	HeaderName        string
	TargetHostPattern string
	TargetPort        int
	Scheme            string
	BasicUsername     string
	Value             string
	Missing           bool
}

// SandboxDeps configures the sandbox VM.
type SandboxDeps interface {
	PushProxyEnvFiles(ctx context.Context) error
	PushCAAndTrust(ctx context.Context) error
	// PushGitHubHelper installs the owner-aware gh shim at /usr/local/bin/gh
	// (public placeholders only; the gateway holds the real tokens).
	PushGitHubHelper(ctx context.Context) error
	PrepDisks(ctx context.Context) error
	// EnsureWorkspaceDir mkdir -p's an empty workspace dir in-guest (the
	// default workspace is usable with NO host repo — the repo path
	// creates the dir via the bundle clone, the empty path has no creator).
	EnsureWorkspaceDir(ctx context.Context, inVmPath string) error
	ApplyGitIdentity(ctx context.Context, name, email string) error
	// ConfigureDiagCapture applies the per-sandbox diagnostic switch:
	// enabled pushes ENABLED=1 + arms the timer; disabled writes ENABLED=0
	// (the timer keeps ticking; the script exits immediately at no cost).
	ConfigureDiagCapture(ctx context.Context, enabled bool) error
	// PushGlobalAgents seeds the profile's CLI→agent global configs into the
	// CLI default locations and returns the gate hash ("" for an empty
	// mapping). Harness-independent: any process launching the CLI reads them.
	PushGlobalAgents(ctx context.Context, mapping map[string]string) (string, error)
}

// SyncDeps provisions the workspace repo (implicit source).
type SyncDeps interface {
	ProvisionWorkspaceRepo(ctx context.Context, inVmPath string, hostPath *string) error
}

// AgentDeps seeds agent config (install+health deferred to first run).
type AgentDeps interface {
	SeedConfig(ctx context.Context, agent string, agentHome string) error
}

// ConsoleDeps is the step-reporting surface ([step-id] lines + spinner).
type ConsoleDeps interface {
	Step(id, description string)
	Info(format string, args ...any)
	Warn(format string, args ...any)
}

// StepFunc is one pipeline step's action.
type StepFunc func(ctx context.Context, c *Context) error

// Pipeline runs the ordered steps with per-step checkpoints.
type Pipeline struct {
	Steps   map[string]StepFunc
	Console ConsoleDeps
}

// Run executes the pipeline in StepOrder, checkpointing after each step.
func (p *Pipeline) Run(ctx context.Context, c *Context) error {
	for _, id := range StepOrder {
		fn, ok := p.Steps[id]
		if !ok {
			return fmt.Errorf("step %q has no action registered", id)
		}
		if p.Console != nil {
			p.Console.Step(id, stepDescriptions[id])
		}
		if err := fn(ctx, c); err != nil {
			return &StepError{ID: id, Err: err}
		}
		// checkpoint: persist the running state record after the step
		if c.State != nil {
			if c.SandboxTemplateHash != "" {
				// the clone stamp rides the record (the adapter writes
				// refresh.templateImageHash from it)
				c.State.SandboxTemplateHash = c.SandboxTemplateHash
			}
			if err := c.Store.Save(c.State); err != nil {
				return &StepError{ID: id, Err: fmt.Errorf("checkpoint: %w", err)}
			}
		}
	}
	return nil
}

// StepError is the typed step failure (error envelope).
type StepError struct {
	ID  string
	Err error
}

func (e *StepError) Error() string { return fmt.Sprintf("create step %q failed: %v", e.ID, e.Err) }
func (e *StepError) Unwrap() error { return e.Err }

// stepDescriptions are the console descriptions ([step-id] <description>).
var stepDescriptions = map[string]string{
	StepTemplates:      "Ensuring template images are fresh",
	StepNetwork:        "Setting up network",
	StepCA:             "Generating certificate authority",
	StepClone:          "Cloning the VM pair",
	StepGatewayNetwork: "Configuring the gateway network",
	StepGatewayProxy:   "Configuring the gateway",
	StepGatewayHealth:  "Checking gateway health",
	StepSandboxConfig:  "Configuring the sandbox",
	StepBootstrap:      "Applying bootstrap",
	StepFirewall:       "Applying firewall",
	StepWorkspace:      "Provisioning the default workspace",
	StepReady:          "Saving sandbox state",
}

// SetAllowlist stamps the merged allowlist entries (wiring).
func (c *Context) SetAllowlist(entries []string) { c.allowlistEntries = entries }

// SetWebSocketGrants stamps the profile's opt-in wss grants (wiring). The
// grants are already validated against networkAllow; the renderer re-checks
// their shape before emitting a Squid line.
func (c *Context) SetWebSocketGrants(grants []WebSocketGrantRef) { c.webSocketGrants = grants }

// SetNestedEgress stamps the nested-egress chain (wiring): the upstream proxy
// this gateway forwards to, the CA that proxy mints with, and the DNS
// resolvers reachable from this host. All three are empty/zero for a normal
// (host-level) sandbox, which dials origins directly.
func (c *Context) SetNestedEgress(proxyHost string, proxyPort int, upstreamCA []byte, dnsUpstreams []string) {
	c.parentProxyHost = proxyHost
	c.parentProxyPort = proxyPort
	c.upstreamCA = upstreamCA
	c.dnsUpstreams = dnsUpstreams
}

// SetSecrets stamps the merged secret sources (wiring).
func (c *Context) SetSecrets(src []SecretBindingSource) { c.secretSources = src }

// SetGatewayMAC stamps the gateway egress NIC MAC (wiring, post-clone).
func (c *Context) SetGatewayMAC(mac string) { c.gatewayMAC = mac }
