package app

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sort"
	"time"

	"asb/internal/agents"
	"asb/internal/config"
	"asb/internal/gateway"
	"asb/internal/guest"
	"asb/internal/network"
	"asb/internal/state"
	"asb/internal/virt"
)

// RunFlow implements the warm-run sequence: preflight →
// hostServices pre-check → start VMs (gateway first) → clock → drift
// advisories → hash-gated refresh → readiness → agent launch.
type RunFlow struct {
	Env     *Env
	Hyperv  virt.Provider
	Console ConsoleI

	// Snap is the invocation-scoped VM facts cache (state + mgmt IP from ONE
	// pwsh spawn; hot path). Nil until RunInteractive entry (standalone
	// start/stop keep the per-call resolver).
	Snap *VMSnapshot

	// ForceAgentInstall (--force-agent-install): re-run agent install+health
	// even when the workspace's stamp matches the live sandbox VM.
	ForceAgentInstall bool

	// CheckBaseUpdate enables the once-a-day upstream base-image probe on the
	// run path (`asb run`). start/stop leave it off: they warn from the cached
	// observation and never touch the network.
	CheckBaseUpdate bool

	// step timing (--debug): each completed step logs "timing step=<id>
	// took=<d>" to the file log ALWAYS, and prints "[<id>] done in <d>" to the
	// console when --debug is on.
	lastStepID string
	lastStepAt time.Time
}

// RunOptions carries the resolved invocation.
type RunOptions struct {
	ID        string
	Workspace string // -w; default "default"
	// Agent is the per-run agent override: "" launches the workspace's
	// default agent (ws.Agent).
	Agent     string
	AgentArgs []string
	Launch    bool // launch the agent (vs refresh-only internal use)
	// ForceAgentInstall re-runs install+health even when the workspace's
	// agent stamp matches the live sandbox VM (--force-agent-install).
	ForceAgentInstall bool
}

// RefreshHashes is the hash-gate delta returned by WarmRefresh.
type RefreshHashes struct {
	CAGate        bool // re-pushed CA
	GitGate       bool
	SecretsGate   bool
	AllowlistPush bool // always pushed (no gate)
}

// ConsoleI is the console surface; nil-safe accessors below guard a nil
// Console (internal callers may construct RunFlow bare).
type runConsole struct{ c ConsoleI }

func (r *RunFlow) cons() runConsole { return runConsole{c: r.Console} }

func (rc runConsole) step(id, desc string) {
	Logf("step=%s desc=%q", id, desc)
	if rc.c != nil {
		rc.c.Step(id, desc)
	}
}
func (rc runConsole) info(f string, a ...any) {
	if rc.c != nil {
		rc.c.Info(f, a...)
	}
}
func (rc runConsole) warn(f string, a ...any) {
	Logf("warn "+f, a...)
	if rc.c != nil {
		rc.c.Warn(f, a...)
	}
}

// stepTimed opens a timing window for one step. The elapsed time is logged
// to the file log when the window closes (next step/endStep), and printed to
// the console under --debug.
func (r *RunFlow) stepTimed(id, desc string) {
	r.endStep()
	Logf("step=%s desc=%q", id, desc)
	if r.Console != nil {
		r.Console.Step(id, desc)
	}
	r.lastStepID = id
	r.lastStepAt = time.Now()
}

// endStep stamps the open step's duration (no-op when none is open).
func (r *RunFlow) endStep() {
	if r.lastStepID == "" {
		return
	}
	d := time.Since(r.lastStepAt).Round(time.Millisecond)
	Logf("timing step=%s took=%s", r.lastStepID, d)
	if r.Env != nil && r.Env.Debug && r.Console != nil {
		r.Console.Info("[%s] done in %s", r.lastStepID, d)
	}
	r.lastStepID = ""
}

// SubStep times ONE closure inside a step (--debug timing surface):
// always logged to the invocation file log ("timing sub=<id> took=…"), and
// printed to the console under --debug as "[<parent>.<id>] done in <d>".
// Lets --debug answer "what inside the step took so long" without changing
// any behavior — nil Console or !Debug still logs the file line (the file
// log is the primary diagnostic surface).
func (r *RunFlow) SubStep(parent, id, desc string, fn func() error) error {
	start := time.Now()
	err := fn()
	d := time.Since(start).Round(time.Millisecond)
	if err != nil {
		Logf("timing sub=%s parent=%s took=%s err=%v", id, parent, d, err)
	} else {
		Logf("timing sub=%s parent=%s took=%s", id, parent, d)
	}
	if r.Env != nil && r.Env.Debug && r.Console != nil {
		label := parent + "." + id
		if err != nil {
			r.Console.Info("[%s] FAILED in %s: %v", label, d, err)
		} else if desc != "" {
			r.Console.Info("[%s] %s — done in %s", label, desc, d)
		} else {
			r.Console.Info("[%s] done in %s", label, d)
		}
	}
	return err
}

// Start checks existing firewall grants before a standalone VM start.
func (r *RunFlow) Start(ctx context.Context, id string) (*state.State, error) {
	r.stepTimed("preflight", "Loading sandbox state")
	defer r.endStep()
	st, err := r.loadState(id)
	if err != nil {
		return nil, err
	}
	if st.VMS == nil {
		return nil, fmt.Errorf("sandbox '%s' has no VM record — recreate with 'asb new %s'", id, id)
	}
	if err := r.checkStartPolicy(ctx, st, nil); err != nil {
		return st, err
	}
	return r.startVMs(ctx, st)
}

func tracksPublisherPolicy(st *state.State) bool {
	return st.Config.Tailnet != nil || len(st.TailscaleRelays) != 0 || st.Refresh.PublisherPolicyPending
}

// Standalone start and recovery can operate without a profile only if
// there are no saved grants to revoke. An enabled service may run as
// soon as the guest boots, before any guest-side refresh.
func (r *RunFlow) checkStartPolicy(ctx context.Context, st *state.State, profile *config.Profile) error {
	if profile == nil {
		if !tracksPublisherPolicy(st) && len(st.DirectRules) == 0 && len(st.HostServices) == 0 {
			return nil
		}
		var err error
		profile, err = config.Load(r.Env.StateRoot, st.Config.ProfileName)
		if err != nil {
			return err
		}
	}
	if err := checkPublisherPolicy(st, profile); err != nil {
		return err
	}
	return r.hostServicesPreCheck(ctx, st, profile)
}

// A publisher unit can start before the first gateway refresh. Only a
// running pair can take a changed policy via explicit config refresh.
func checkPublisherPolicy(st *state.State, p *config.Profile) error {
	if st.Refresh.PublisherPolicyPending {
		return fmt.Errorf("publisher policy refresh incomplete for %s — run asb config refresh %s on the running pair or recreate it", st.ID, st.ID)
	}
	if !tracksPublisherPolicy(st) && len(p.TailscaleRelays) == 0 {
		return nil
	}
	entries, err := config.EffectiveAllowlist(p, gateway.HostServicesHostname)
	if err != nil {
		return err
	}
	if !slices.Equal(st.TailscaleRelays, p.TailscaleRelays) || !slices.Equal(st.Refresh.AllowedHosts, entries) {
		return fmt.Errorf("publisher policy differs from the applied gateway policy for %s — refresh a running pair with the bridge stopped or recreate the pair", st.ID)
	}
	return nil
}

// startVMs starts the pair using the state that passes the firewall check.
func (r *RunFlow) startVMs(ctx context.Context, st *state.State) (*state.State, error) {
	// Networks BEFORE any VM start: the per-sandbox private network is
	// deliberately not autostarted, so a host reboot leaves it inactive
	// while its definition survives — attaching a VM to it would fail the
	// launch. Create activates the stack once; every later start
	// reactivates it (idempotent, a no-op on a live stack).
	r.stepTimed("network", "Activating networks ("+st.VMS.VSwitch+")")
	if err := r.SubStep("start", "network", "networks active (management, egress, private)", func() error {
		return r.Hyperv.EnsureNetworksActive(ctx, networkPlanForState(st))
	}); err != nil {
		r.endStep()
		return st, err
	}
	// (Host NAT reconcile lives in the explicit `asb host natfix` verb: the
	// reconcile is a host-churn repair, not a per-run step — it would spawn
	// pwsh on every `vm run`/warm start for work a healthy stack doesn't
	// need. Create still reconciles at its network step; a cold start
	// after host churn is repaired by the explicit verb.)
	// Each start step measures its OWN span (one stepTimed window per VM,
	// closed right after that VM's start) so timings attribute to the
	// correct step.
	r.stepTimed("gateway", "Starting gateway VM ("+st.VMS.Gateway.Name+")")
	var states map[string]bool
	err := r.SubStep("start", "vm-query", "querying VM states (pwsh)", func() error {
		if r.Snap != nil {
			// snapshot-backed: the invocation already holds both VMs' facts
			// (zero spawns). Not-found semantics preserved: a VM the snapshot
			// definitively reports absent is omitted from the map (the caller
			// treats absence as not-found).
			//
			// not-found vs query-failure: Running() errors on a
			// DEFINITIVE Get-VM NotFound and on a transient pwsh/transport
			// failure alike; treating both as not-found told the operator to
			// recreate a healthy sandbox. Exists() CAN distinguish — a
			// definitive absence is (false, nil) (the batch snapshot entry or
			// VMExists' explicit 'no'), a query failure is (false, err) — and
			// it is consulted FIRST, so a transient failure is not
			// negative-cached as absence. (A typed not-found in the backend
			// would be cleaner.)
			states = map[string]bool{}
			for _, name := range []string{st.VMS.Gateway.Name, st.VMS.Sandbox.Name} {
				found, ferr := r.Snap.Exists(ctx, name)
				if ferr != nil {
					return fmt.Errorf("VM '%s' state query failed: %w", name, ferr)
				}
				if !found {
					Logf("vm-query %s: not found (definitive)", name)
					continue
				}
				running, err := r.Snap.Running(ctx, name)
				if err != nil {
					return fmt.Errorf("VM '%s' state query failed: %w", name, err)
				}
				states[name] = running
			}
			return nil
		}
		var e error
		states, e = vmRunningStates(ctx, r.Hyperv, []string{st.VMS.Gateway.Name, st.VMS.Sandbox.Name})
		return e
	})
	if err != nil {
		r.endStep()
		return st, err
	}
	gwRunning, gwFound := states[st.VMS.Gateway.Name]
	sbRunning, sbFound := states[st.VMS.Sandbox.Name]
	if !gwFound {
		r.endStep()
		return st, fmt.Errorf("VM '%s' not found — recreate the sandbox with 'asb new'", st.VMS.Gateway.Name)
	}
	if !sbFound {
		r.endStep()
		return st, fmt.Errorf("VM '%s' not found — recreate the sandbox with 'asb new'", st.VMS.Sandbox.Name)
	}
	warm := gwRunning && sbRunning
	if !gwRunning {
		Logf("start gateway=%s (cold)", st.VMS.Gateway.Name)
		if err := r.SubStep("start", "start-gateway", "cold start (Start-VM + Running wait)", func() error {
			err := r.Hyperv.StartVM(ctx, st.VMS.Gateway.Name)
			if err == nil && r.Snap != nil {
				r.Snap.Invalidate(st.VMS.Gateway.Name) // cached no-IP verdict is stale post-start
			}
			return err
		}); err != nil {
			r.endStep()
			return st, err
		}
	}
	r.endStep() // the gateway window closes after ITS span
	r.stepTimed("sandbox", "Starting sandbox VM ("+st.VMS.Sandbox.Name+")")
	if !sbRunning {
		Logf("start sandbox=%s (cold)", st.VMS.Sandbox.Name)
		if err := r.SubStep("start", "start-sandbox", "cold start (Start-VM + Running wait)", func() error {
			err := r.Hyperv.StartVM(ctx, st.VMS.Sandbox.Name)
			if err == nil && r.Snap != nil {
				r.Snap.Invalidate(st.VMS.Sandbox.Name) // cached no-IP verdict is stale post-start
			}
			return err
		}); err != nil {
			r.endStep()
			return st, err
		}
	}
	r.endStep() // the sandbox window closes after ITS span
	// Gateway warnings + readiness + disk grow are NOT vm-run steps:
	// gateway readiness + disk health belong to the create pipeline
	// (gateway-proxy probes readiness blocking; disk health warns there —
	// failures fail/warn at create, not per-run), and the guest disk grow
	// runs at create (prepare-disks.sh) + at `asb resize` (the verb
	// stops→resizes→starts→grows in-guest). Nothing runs here on the hot
	// path except the clock push (cold-only; Hyper-V time-sync keeps
	// running guests on time).
	// clock push both guests (best-effort) — only needed after a
	// cold start (two SSH dials ≈ 2s on every warm run bought nothing)
	if !warm {
		r.stepTimed("clock", "Syncing guest clocks")
		_ = r.SubStep("start", "clock", "clock push both guests (2 SSH dials)", func() error {
			r.pushClock(ctx, st)
			return nil
		})
	}

	r.endStep() // closes the clock window on a cold start; no-op when warm
	// drift advisories (never fatal)
	_ = r.SubStep("start", "drift", "drift advisories (template hash + CA expiry)", func() error {
		r.driftAdvisories(ctx, st)
		return nil
	})
	return st, nil
}

func (r *RunFlow) pushClock(ctx context.Context, st *state.State) {
	epoch := time.Now().Unix()
	for _, ref := range []state.VMRef{st.VMS.Sandbox, st.VMS.Gateway} {
		g := &GuestAdapter{VMName: ref.Name, Key: r.guestKey(), ResolveIP: r.resolveVMIP}
		_, _, _, err := g.execRoot(ctx, guest.RootBashScriptInvocation("clock",
			fmt.Sprintf("sudo date -u -s @%d", epoch)), 30*time.Second)
		if err != nil {
			r.cons().warn("clock push to %s failed (continuing): %v", ref.Name, err)
		}
	}
}

func (r *RunFlow) driftAdvisories(ctx context.Context, st *state.State) {
	builds, _ := state.NewBuildInfoStore(r.Env.StateRoot).Load()
	if TemplatesChanged(st, builds) {
		r.cons().warn("template images have changed since this sandbox was created; run 'asb update-template %s' to recreate it with the current images", st.ID)
	}
	// base image behind upstream: the templates were built from a base the
	// image server has since superseded (cached observation; no network here)
	if msg := BaseImageAdvisory(r.Env, st.ID, sandboxDistroID(st)); msg != "" {
		r.cons().warn("%s", msg)
	}
	// CA expired/expiring (30-day window)
	if ca, err := loadCAFromDisk(r.Env.CADir(st.ID)); err == nil && ca != nil {
		if ca.ExpiresSoon(30 * 24 * time.Hour) {
			r.cons().warn("the sandbox CA is expired or expiring soon — every TLS connection through the gateway fails; recreate the sandbox")
		}
	}
}

func (r *RunFlow) loadState(id string) (*state.State, error) {
	store := state.NewStore(r.Env.SandboxDir(id))
	if !store.Exists() {
		return nil, fmt.Errorf("no state for sandbox '%s'", id)
	}
	return store.Load()
}

func (r *RunFlow) guestKey() []byte { return loadGuestKey(r.Env) }

// hostServicesPreCheck: resolved set ≠ persisted → unelevated
// hard-stop (exit 5 at CLI) / elevated apply + continue. The direct-egress
// set is part of the SAME firewall composition (the sandbox private NIC), so
// both deltas ride one re-apply: a changed `directAllow` must not wait for a
// recreate, and a hostServices-only re-apply must not silently drop the
// direct rules.
func (r *RunFlow) hostServicesPreCheck(ctx context.Context, st *state.State, profile *config.Profile) error {
	if st.Config.Tailnet != nil {
		if err := profile.ValidatePublisher(st.Refresh.AllowedHosts); err != nil {
			return err
		}
	}
	resolved := resolveHostServices(profile)
	resolvedDirect := directRulesSnapshot(profile.DirectAllow)
	servicesSame := sameServices(resolved, st.HostServices)
	directSame := sameDirectRules(resolvedDirect, st.DirectRules)
	if servicesSame && directSame {
		return nil
	}
	if !Elevated() {
		// exported type: the CLI layer type-asserts *ElevationRequired for
		// the pinned exit 5 — an unexported type would make the assert
		// always-false and the path dead
		return &ElevationRequired{Remediation: fmt.Sprintf("hostServices or directAllow changed — re-run elevated: asb run %s", st.ID)}
	}
	ports := make([]int, 0, len(resolved))
	for _, s := range resolved {
		ports = append(ports, s.Port)
	}
	if err := r.Hyperv.ApplyEgressPolicy(ctx, egressSpecForReapply(st, ports, resolvedDirect)); err != nil {
		return err
	}
	st.HostServices = resolved
	st.DirectRules = resolvedDirect
	return state.NewStore(r.Env.SandboxDir(st.ID)).Save(st)
}

// egressSpecForReapply builds the egress contract input from the persisted
// state (the same fields the create pipeline's ApplyFirewall passes - the
// re-apply must not drift from create-time policy). The gateway's EGRESS IP
// is sourced from the state record's CIDROctet via network.EgressIP (the
// same constant the netplan push rendered at create time): libvirt pins
// clean-traffic to it; Hyper-V ignores the field.
func egressSpecForReapply(st *state.State, ports []int, direct []state.DirectRule) virt.EgressSpec {
	rules := make([]virt.DirectRule, 0, len(direct))
	for _, d := range direct {
		rules = append(rules, virt.DirectRule{IP: d.IP, Port: d.Port})
	}
	return virt.EgressSpec{
		SandboxVM:        st.VMS.Sandbox.Name,
		GatewayVM:        st.VMS.Gateway.Name,
		PrivateNetwork:   st.VMS.VSwitch,
		GatewayPrivIP:    st.VMS.Gateway.IP,
		EgressNetwork:    "asb-egress",
		EgressCIDR:       "192.168.64.0/24",
		HostIP:           "192.168.64.1",
		HostServicePorts: ports,
		DirectRules:      rules,
		GatewayEgressIP:  network.EgressIP(st.VMS.CIDROctet),
	}
}

// networkPlanForState rebuilds the provider-neutral network plan from the
// persisted state — the same names/IPs the create pipeline ensured. The
// private plane is the state record's VSwitch (the backend's own naming was
// rendered into it at create time).
func networkPlanForState(st *state.State) virt.NetworkPlan {
	return virt.NetworkPlan{
		PrivateNetwork: st.VMS.VSwitch,
		EgressNetwork:  "asb-egress",
		EgressCIDR:     "192.168.64.0/24",
		HostIP:         "192.168.64.1",
	}
}

// WarmRefresh applies changed host configuration and records the new hashes
// only after all guest updates succeed.
func (r *RunFlow) WarmRefresh(ctx context.Context, st *state.State, profile *config.Profile) error {
	if st.Config.Tailnet == nil {
		if err := EnsureOAuthLogin(ctx, r.Env); err != nil {
			return err
		}
	}
	enabled := sandboxOAuthProviders(r.Env.StateRoot, st)
	gw := &GuestAdapter{VMName: st.VMS.Gateway.Name, Key: r.guestKey(), ResolveIP: r.resolveVMIP}
	ga := &GatewayAdapter{HostStateRoot: r.Env.StateRoot, Guest: gw, GatewayIP: st.VMS.Gateway.IP, ParentProxyHost: detectNestedEgress().ParentHost}
	ga.CurrentSecretInclude = enabled.activationInclude(r.Env, st, profile.InjectGitCredentials)
	return r.warmRefresh(ctx, st, profile, enabled, ga)
}

type refreshGateway interface {
	InstallCAWith(context.Context, string) error
	PushAllowlistInclude(context.Context, string) error
	PushDNSAllowlist(context.Context, string) error
	PushSecretInclude(context.Context, string) error
	withCurrentSecretInclude(string, func(string) error) error
	swapSecretInclude(context.Context, string) error
}

func (r *RunFlow) warmRefresh(ctx context.Context, st *state.State, profile *config.Profile, enabled oauthProviders, ga refreshGateway) error {
	if st.Config.Tailnet != nil {
		if err := profile.ValidatePublisher(st.Refresh.AllowedHosts); err != nil {
			return err
		}
	}
	registered, err := readOAuthTarget(r.Env, st)
	if err != nil {
		return err
	}
	// Reconcile legacy registrations and stopped logouts even if the
	// persisted hashes predate the last standalone activation.
	if !maps.Equal(enabled, registered) {
		if err := invalidateOAuthGatewayHashes(r.Env, st); err != nil {
			return err
		}
	}
	sb := &GuestAdapter{VMName: st.VMS.Sandbox.Name, Key: r.guestKey(), ResolveIP: r.resolveVMIP, PublisherHostKey: st.VMS.PublisherHostKey}
	refreshed := false

	// CA material gate: sha256(certPem+"\n"+keyPem) vs security.caMaterialHash
	certPEM, keyPEM, err := readCAMaterial(r.Env.CADir(st.ID))
	if err == nil && certPEM != "" {
		hash := state.CAMaterialHash(certPEM, keyPEM)
		if st.Security.CAMaterialHash == "" || st.Security.CAMaterialHash != hash {
			Logf("gate=ca changed stamped=%s now=%s", state.Fingerprint8(st.Security.CAMaterialHash), state.Fingerprint8(hash))
			err := r.SubStep("refresh", "ca", "CA re-install (gateway cert+key + sandbox cert + update-ca-certificates)", func() error {
				if err := ga.InstallCAWith(ctx, certPEM+"\n"+keyPEM); err != nil {
					return fmt.Errorf("gateway CA refresh: %w", err)
				}
				if err := sb.pushText(ctx, []byte(certPEM), "/usr/local/share/ca-certificates/asb-ca.crt", "0444", "root:root"); err != nil {
					return fmt.Errorf("sandbox CA refresh: %w", err)
				}
				if _, _, _, err := sb.execRoot(ctx, guest.RootBashScriptInvocation("ca", "sudo update-ca-certificates"), 60*time.Second); err != nil {
					return err
				}
				return nil
			})
			if err != nil {
				return err
			}
			st.Security.CAMaterialHash = hash
			refreshed = true
		} else {
			Logf("gate=ca unchanged (skipped)")
		}
	}
	// git identity gate: sha256(name+"\n"+email)
	ident, err := loadGitIdentity(r.Env.StateRoot)
	if err == nil && ident != nil && profile.InjectGitCredentials {
		hash := state.GitIdentityHash(ident.Name, ident.Email)
		if st.Refresh.GitIdentityHash == "" || st.Refresh.GitIdentityHash != hash {
			sa := &SandboxAdapter{Guest: sb, GatewayIP: st.VMS.Gateway.IP, CertPEM: certPEM, StateRoot: r.Env.StateRoot}
			if err := r.SubStep("refresh", "git-identity", "git identity re-apply (in-guest git config)", func() error {
				return sa.ApplyGitIdentity(ctx, ident.Name, ident.Email)
			}); err != nil {
				return fmt.Errorf("git identity refresh: %w", err)
			}
			st.Refresh.GitIdentityHash = hash
			refreshed = true
		} else {
			Logf("gate=git-identity unchanged (skipped)")
		}
	}
	// Render the HTTP and DNS policy before any bearer can go live. A
	// provider change invalidates both gates and uses the guarded swap.
	entries, err := config.EffectiveAllowlist(profile, gateway.HostServicesHostname)
	if err != nil {
		return err
	}
	policy, err := gateway.RenderHTTPPolicy(entries, profile.WebSocketAllow, profile.TailscaleRelays)
	if err != nil {
		return err
	}
	httpPolicy := enabled.decorate(st.VMS.Sandbox.IP, policy)
	dnsBody, err := gateway.RenderDNSAllowlist(entries)
	if err != nil {
		return fmt.Errorf("dns allowlist render: %w", err)
	}
	allowHash := state.AllowlistHash(httpPolicy, dnsBody)
	pushPolicy := st.Refresh.PublisherPolicyPending || st.Refresh.AllowlistHash == "" || st.Refresh.AllowlistHash != allowHash
	// secrets gate: canonical hash vs security.secretsHash → re-push merged include
	src, hash, err := r.mergedSecrets(st, profile)
	if err != nil {
		return err
	}
	pushSecrets := st.Security.SecretsHash == "" || st.Security.SecretsHash != hash
	store := state.NewStore(r.Env.SandboxDir(st.ID))
	// A joint secret deployment can swap HTTP before the DNS step.
	// Include transitions into and out of the dedicated publisher profile.
	if pushPolicy && (tracksPublisherPolicy(st) || len(profile.TailscaleRelays) > 0) {
		release, err := store.BeginPublisherRefresh(ctx, st)
		if err != nil {
			return err
		}
		defer release()
	}
	if pushSecrets {
		Logf("gate=secrets changed stamped=%s now=%s", state.Fingerprint8(st.Security.SecretsHash), state.Fingerprint8(hash))
		if err := r.SubStep("refresh", "secrets", "secret include re-render + push (staged swap)", func() error {
			body, warnings, err := gateway.RenderSecretInclude(src, st.VMS.Sandbox.IP)
			if err != nil {
				return err
			}
			for _, w := range warnings {
				r.cons().warn("%s", w)
			}
			if pushPolicy {
				return enabled.deployGatewayIncludes(ctx, r.Env, st, ga, policy)
			}
			return ga.PushSecretInclude(ctx, body)
		}); err != nil {
			return fmt.Errorf("secret include refresh: %w", err)
		}
		st.Security.SecretsHash = hash
		refreshed = true
	} else {
		Logf("gate=secrets unchanged (skipped)")
	}
	if pushPolicy {
		Logf("gate=allowlist changed stamped=%s now=%s (%d entries)",
			state.Fingerprint8(st.Refresh.AllowlistHash), state.Fingerprint8(allowHash), len(entries))
		if err := r.SubStep("refresh", "allowlist", "allowlist push (HTTP + DNS includes, staged swaps)", func() error {
			// A joint deployment already installed the HTTP policy.
			if !pushSecrets {
				if err := ga.PushAllowlistInclude(ctx, httpPolicy); err != nil {
					return fmt.Errorf("allowlist push: %w", err)
				}
			}
			if err := ga.PushDNSAllowlist(ctx, dnsBody); err != nil {
				Logf("dns allowlist push FAILED: %v", err)
				return fmt.Errorf("dns allowlist push: %w", err)
			}
			return nil
		}); err != nil {
			return err
		}
		st.Refresh.AllowlistHash = allowHash
		// The audit view follows the successfully pushed policy, not the
		// profile on disk: a failed push returns above and leaves the old
		// snapshot in place.
		st.WebSocketGrants = webSocketGrantsSnapshot(profile.WebSocketAllow)
		st.TailscaleRelays = append([]string(nil), profile.TailscaleRelays...)
		refreshed = true
		Logf("allowlist pushed (%d entries)", len(entries))
	} else {
		Logf("gate=allowlist unchanged (skipped)")
	}
	// A hash match also lets older records acquire the applied host list
	// without a redundant gateway push.
	st.Refresh.AllowedHosts = entries
	// Owner-scoped GitHub tokens need the sandbox-side gh shim: it emits the
	// public owner placeholder that selects the token for GraphQL calls.
	// Pushed on every run that has owner tokens (the shim is small, carries no
	// secrets, and re-pushing converges sandboxes created before the feature).
	if hasOwnerGitHubSecrets(src) {
		sa := &SandboxAdapter{Guest: sb, GatewayIP: st.VMS.Gateway.IP, StateRoot: r.Env.StateRoot}
		if err := r.SubStep("refresh", "github-helper", "GitHub owner helper install (gh shim)", func() error {
			return sa.PushGitHubHelper(ctx)
		}); err != nil {
			return fmt.Errorf("github helper refresh: %w", err)
		}
	}
	// Restore removed logins before a changed or missing agent definition
	// can interrupt config refresh. Never mark a new provider active here.
	if _, tracked := registered["codex"]; tracked && !enabled["codex"] || len(registered) > 0 && len(enabled) == 0 {
		if err := applySandboxOAuth(ctx, st, sb, logoutSandboxPlan(st, registered.configured(r.Env.StateRoot))); err != nil {
			return err
		}
		if len(enabled) == 0 {
			if err := registerOAuthSandbox(r.Env, st, enabled); err != nil {
				return err
			}
		}
	}
	// agent config re-push (per-workspace gate): the host-side
	// agents/<agent>/config/* is the source of truth — a changed (or
	// never-stamped) hash re-pushes the seed into every workspace's
	// agent-home, converging VMs provisioned before the config existed.
	if err := r.refreshAgentConfigs(ctx, st); err != nil {
		return err
	}
	// global CLI configs: profile-level, harness-independent. Re-seeds the
	// CLI default locations when the mapping or a referenced agent config
	// changed, so whichever process launches the CLI sees the same config.
	if err := r.refreshGlobalAgents(ctx, st, profile); err != nil {
		return err
	}
	if len(enabled) > 0 {
		if err := r.SubStep("refresh", "oauth", "OAuth placeholder check and repair (one guest exec)", func() error {
			return configureSandboxOAuth(ctx, r.Env, st, sb)
		}); err != nil {
			return err
		}
		if err := registerOAuthSandbox(r.Env, st, enabled); err != nil {
			return err
		}
		if err := EnsureOAuthWorker(ctx, r.Env); err != nil {
			return err
		}
	}
	Logf("warm-refresh complete")
	// persist gate hashes ONLY after successful pushes (invariant:
	// the save is unconditional — the gates are skip-no-ops when unchanged)
	_ = refreshed
	if st.Refresh.PublisherPolicyPending {
		return store.FinishPublisherRefresh(st)
	}
	return store.Save(st)
}

// refreshAgentConfigs re-pushes the agent config seed into every provisioned
// agent's per-agent home when the host-side seed hash differs from the
// stamped one (edit ~/.asb/agents/<agent>/config → next vm run converges).
// EVERY agent in each workspace's Agents map converges — not just the
// default — so config edits reach any agent the workspace has provisioned;
// agents sort within each workspace so the push order and log lines are
// deterministic. The first-use seed for a brand-new agent does NOT ride
// here (the agent is not in the map yet) — it happens in
// provisionAgentForRun. A failed push leaves the stamp untouched; the
// caller (WarmRefresh) saves st after the gates complete.
func (r *RunFlow) refreshAgentConfigs(ctx context.Context, st *state.State) error {
	if st.Config.Tailnet != nil {
		return nil
	}
	sb := &GuestAdapter{VMName: st.VMS.Sandbox.Name, Key: r.guestKey(), ResolveIP: r.resolveVMIP}
	filesByAgent := map[string]map[string][]byte{}
	hashByAgent := map[string]string{}
	for i := range st.Workspaces {
		ws := &st.Workspaces[i]
		for _, agent := range sortedAgentNames(ws.Agents) {
			files, ok := filesByAgent[agent]
			if !ok {
				var err error
				files, hashByAgent[agent], err = agentConfigFiles(r.Env, agent)
				if err != nil {
					// unknown agent on a stale record (config dir
					// deleted): skip that agent only
					r.cons().warn("agent config for workspace '%s' agent '%s': %v (skipping re-push)", ws.Name, agent, err)
					filesByAgent[agent] = nil
					continue
				}
				filesByAgent[agent] = files
			}
			if files == nil {
				continue
			}
			if ws.Stamp(agent).ConfigHash == hashByAgent[agent] {
				continue // unchanged
			}
			if err := r.SubStep("refresh", "agent-config", "agent config re-push (workspace '"+ws.Name+"', agent '"+agent+"')", func() error {
				return appSeedAgentConfig(r.Env, agent, ws.AgentHomePath(agent), sb)
			}); err != nil {
				return fmt.Errorf("agent config re-push (workspace '%s', agent '%s'): %w", ws.Name, agent, err)
			}
			stamp := ws.Stamp(agent)
			stamp.ConfigHash = hashByAgent[agent]
			ws.SetStamp(agent, stamp)
		}
	}
	return nil
}

// refreshGlobalAgents re-seeds the profile's global CLI configs when the
// CLI→agent mapping or any referenced agent config changed. The targets are
// the CLI default locations, independent of which harness/process launches
// the CLI; per-workspace agent homes are untouched. A stale mapping (agent
// removed from the config repo) warns and leaves the last seed in place
// rather than breaking the run.
func (r *RunFlow) refreshGlobalAgents(ctx context.Context, st *state.State, profile *config.Profile) error {
	if len(profile.GlobalAgents) == 0 {
		return nil
	}
	targets, hash, err := globalAgentPlan(r.Env.StateRoot, profile.GlobalAgents)
	if err != nil {
		r.cons().warn("global agent config: %v (skipping re-push)", err)
		return nil
	}
	sb := &GuestAdapter{VMName: st.VMS.Sandbox.Name, Key: r.guestKey(), ResolveIP: r.resolveVMIP}
	if st.Refresh.GlobalAgentsHash == hash {
		Logf("gate=global-agents unchanged (seed skipped; checking global homes)")
		return refreshGlobalAgentHomes(ctx, sb, targets)
	}
	if err := r.SubStep("refresh", "global-agents", "global agent config re-push (profile '"+profile.Name+"')", func() error {
		return pushGlobalAgentTargets(ctx, sb, targets)
	}); err != nil {
		return fmt.Errorf("global agent config re-push: %w", err)
	}
	st.Refresh.GlobalAgentsHash = hash
	return nil
}

// sortedAgentNames returns the workspace's provisioned agent names sorted
// (deterministic refresh order and log lines); a nil or empty map iterates
// nothing.
func sortedAgentNames(m map[string]state.AgentStamp) []string {
	names := make([]string, 0, len(m))
	for name := range m {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// hasOwnerGitHubSecrets reports whether any effective binding is
// owner-scoped. Owner tokens need the sandbox-side gh shim (GraphQL has no
// owner in the URL); plain github-token does not.
func hasOwnerGitHubSecrets(src []gateway.SecretSource) bool {
	for _, s := range src {
		if s.Binding.GitHubOwner != "" && !s.Missing && s.Value != "" {
			return true
		}
	}
	return false
}

// mergedSecrets for the warm path (same merge as create).
func (r *RunFlow) mergedSecrets(st *state.State, profile *config.Profile) ([]gateway.SecretSource, string, error) {
	resolved, warns, hash, err := resolveGatewaySecrets(r.Env.StateRoot, st, profile.InjectGitCredentials, nil)
	for _, w := range warns {
		r.cons().warn("%s", w)
	}
	if err != nil {
		return nil, "", err
	}
	var src []gateway.SecretSource
	for _, rb := range resolved {
		src = append(src, gateway.SecretSource{Binding: rb.Binding, Value: rb.Value, Missing: rb.Missing})
	}
	return src, hash, nil
}

// provisionAgentForRun prepares ONE agent for launch on this run: manifest
// load, hash-gated config seed into the per-agent home, then install+health.
//
// Config seed: the host-side agents/<agent>/config/* is the source of truth —
// a changed (or never-stamped) hash pushes the seed into the agent's
// per-agent home and stamps ConfigHash on push success, independent of
// install (a failed install must not re-push next time, and a failed push
// must not stamp).
//
// Stamp gate (install+health): a 5s+ SSH round-trip with a 3s KVP IP probe
// in front — on a warm run of a healthy sandbox it re-proves what the last
// run already proved. The workspace stamps the agent's InstalledVM = sandbox
// VM NAME after a successful pass; while it matches the live VM the whole
// step is SKIPPED (one Logf line, no SSH dial). Invalidation is natural:
// delete→new recreate keeps the state record but mints a NEW VM suffix →
// stamp mismatch → the fresh clone gets its install; `asb run
// --force-agent-install` forces the pass regardless (suspected-broken
// install); a failed pass never stamps (next run retries).
func (r *RunFlow) provisionAgentForRun(ctx context.Context, st *state.State, ws *state.Workspace, agent string) error {
	manifest, _, err := agents.Load(r.Env.StateRoot, agent)
	if err != nil {
		return err
	}
	sb := &GuestAdapter{VMName: st.VMS.Sandbox.Name, Key: r.guestKey(), ResolveIP: r.resolveVMIP}
	// config seed (hash-gated, independent of install). agentConfigFiles
	// re-validates the manifest name, but the load above already did — a
	// failure here is a read error on the seed tree, so fatal. The files
	// themselves ride the push inside appSeedAgentConfig; only the hash
	// gates here.
	_, cfgHash, err := agentConfigFiles(r.Env, agent)
	if err != nil {
		return err
	}
	if needsSeed(ws, agent, cfgHash) {
		if err := r.SubStep("agent", "seed", "agent config seed (per-agent home push, hash-gated)", func() error {
			return appSeedAgentConfig(r.Env, agent, ws.AgentHomePath(agent), sb)
		}); err != nil {
			return fmt.Errorf("agent '%s' config seed: %w", agent, err)
		}
		stamp := ws.Stamp(agent)
		stamp.ConfigHash = cfgHash
		ws.SetStamp(agent, stamp)
	}
	if !needsInstall(ws, agent, st.VMS.Sandbox.Name, r.ForceAgentInstall) {
		Logf("agent=%s install+health SKIPPED (stamped vm=%s matches; --force-agent-install re-verifies)", agent, ws.Stamp(agent).InstalledVM)
		return nil
	}
	if r.ForceAgentInstall {
		Logf("agent=%s install+health FORCED (--force-agent-install)", agent)
	}
	// install + health in ONE exec (warm-run performance: one SSH round-trip;
	// the manifest's install is idempotent + self-gating via its own `||`).
	//
	// ONE bounded retry on an INSTALL failure (exit 41): the agent installers
	// fetch large binaries through the gateway proxy, and a truncated fetch is
	// transient. opencode's postinstall downloads a platform binary via
	// `npm install --ignore-scripts` into a temp prefix and copies it into
	// place — a cut mid-download fails the whole install, and the identical
	// run then succeeds (observed live: first `asb run` failed, the second
	// passed untouched). The install step is idempotent, so retrying is safe.
	// A HEALTH failure (42) is NOT retried: that is a real, deterministic
	// problem (binary missing/unusable), and retrying only hides it.
	inner := agentInstallHealthScript(guest.ProxyAwarePrefix(st.VMS.Gateway.IP), manifest.Install, manifest.Health)
	inner = recordFreshInstall(inner, manifest.Software)
	var res int
	var hErrOut string
	const installAttempts = 2
	for attempt := 1; attempt <= installAttempts; attempt++ {
		var execErr error
		res, _, hErrOut, execErr = sb.execRoot(ctx, guest.DirectAgentArgs(inner), 10*time.Minute)
		if execErr != nil {
			return fmt.Errorf("agent install/health: %w", execErr)
		}
		if res != 41 || attempt == installAttempts {
			break
		}
		Logf("agent=%s install failed (transient download?), retrying %d/%d: %s", agent, attempt+1, installAttempts, firstLine(hErrOut))
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(attempt) * 3 * time.Second):
		}
	}
	if res == 41 {
		return fmt.Errorf("agent '%s' install failed (exit 41 after %d attempts): %s. If it was installed from a download host, that host may not be in the profile's networkAllow.",
			agent, installAttempts, hErrOut)
	}
	if res != 0 {
		return fmt.Errorf("agent '%s' failed its health check: %s. If it was installed from a download host, that host may not be in the profile's networkAllow.",
			agent, hErrOut)
	}
	// stamp ONLY after a successful pass (a failed health check must not
	// silence the next run's re-verification)
	stamp := ws.Stamp(agent)
	stamp.InstalledVM = st.VMS.Sandbox.Name
	ws.SetStamp(agent, stamp)
	// interactive launch rides ssh.exe; the CLI verb layer re-renders the
	// same shape (LaunchAgentTTY) — nothing to surface here
	return nil
}

// needsSeed reports whether the agent's config seed must push: the stamped
// ConfigHash differs from the live host-side seed hash ("" = the agent was
// never provisioned).
func needsSeed(ws *state.Workspace, agent, cfgHash string) bool {
	return ws.Stamp(agent).ConfigHash != cfgHash
}

// needsInstall reports whether install+health must run: the force flag
// overrides the stamp, and a stamp naming a different sandbox VM (a recreate
// mints a new VM suffix) means the install has not proven itself on THIS VM.
func needsInstall(ws *state.Workspace, agent, vmName string, force bool) bool {
	if force {
		return true
	}
	return ws.Stamp(agent).InstalledVM != vmName
}

// EffectiveAgent resolves the run's agent: the per-run override wins; ""
// falls back to the workspace's default agent. Shared by the run flow
// (RunInteractive) and the CLI verb, so the launch the verb renders always
// matches the agent the flow provisioned.
func EffectiveAgent(ws *state.Workspace, override string) string {
	if override != "" {
		return override
	}
	return ws.Agent
}

// ElevationRequired (declared in verbs.go) maps to exit 5.

// HostPathForWorkspace returns the host dir for sync (null → refuse).
func HostPathForWorkspace(ws *state.Workspace) (string, error) {
	if ws.HostPath == nil || *ws.HostPath == "" {
		return "", fmt.Errorf("workspace '%s' has no host dir bound (created without one)", ws.Name)
	}
	return *ws.HostPath, nil
}

// resolveVMIP resolves the management IPv4: through the invocation
// snapshot when one is wired (cache hit = zero spawns; miss = one live query
// that refreshes the cache), else the per-call provider query (standalone
// verbs).
func (r *RunFlow) resolveVMIP(vm string) (string, error) {
	if r.Snap != nil {
		return r.Snap.IP(context.Background(), vm)
	}
	if r.Hyperv == nil {
		r.Hyperv = r.Env.VMRuntime()
	}
	return virt.ResolveSSH(context.Background(), r.Hyperv, vm)
}

// vmRunningStates maps the provider's ONE batch snapshot onto the
// name→running shape the start flow consumes.
// Every name the backend reports maps to State==Running — a MISSING VM
// arrives as a NotFound line with no state and maps to false, so the flow
// proceeds to a cold start whose Start-VM then fails natively.
func vmRunningStates(ctx context.Context, p virt.Provider, names []string) (map[string]bool, error) {
	snap, err := p.SnapshotVMs(ctx, names)
	if err != nil {
		return nil, err
	}
	res := make(map[string]bool, len(snap))
	for name, info := range snap {
		res[name] = info.State == virt.StateRunning
	}
	return res, nil
}
