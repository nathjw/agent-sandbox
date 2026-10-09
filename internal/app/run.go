package app

import (
	"context"
	"fmt"
	"strings"
	"time"

	"asb/internal/agents"
	"asb/internal/config"
	"asb/internal/gateway"
	"asb/internal/guest"
	"asb/internal/hyperv"
	"asb/internal/secrets"
	"asb/internal/state"
)

// RunFlow implements the warm-run sequence (§11 vm run): preflight →
// hostServices pre-check → start VMs (gateway first) → clock → drift
// advisories → hash-gated refresh → readiness → agent launch.
type RunFlow struct {
	Env     *Env
	Hyperv  *hyperv.Service
	Console ConsoleI

	// step timing (§23 --debug): each completed step logs "timing step=<id>
	// took=<d>" to the file log ALWAYS, and prints "[<id>] done in <d>" to the
	// console when --debug is on.
	lastStepID string
	lastStepAt time.Time
}

// RunOptions carries the resolved invocation.
type RunOptions struct {
	ID        string
	Workspace string // -w; default "default"
	AgentArgs []string
	Launch    bool // launch the agent (vs refresh-only internal use)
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
// the console under --debug (§23).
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

// Start implements §11 vm start (unelevated): gateway first, clock push,
// warnings, drift advisories.
func (r *RunFlow) Start(ctx context.Context, id string) (*state.State, error) {
	// preflight already opened by the caller (RunInteractive/vmrun) when it
	// loaded state; Start only re-opens when invoked standalone (vm start).
	if r.lastStepID != "preflight" {
		r.stepTimed("preflight", "Loading sandbox state")
	}
	st, err := r.loadState(id)
	if err != nil {
		return nil, err
	}
	if st.VMS == nil {
		return nil, fmt.Errorf("sandbox '%s' has no VM record — recreate with 'asb new %s'", id, id)
	}
	// VM state in ONE pwsh spawn (warm-run performance): both VMs batched
	// (VMsRunning) instead of 2×(VMExists+GetVMState) = 4 spawns.
	r.stepTimed("nat", "Reconciling host NAT (egress uplink)")
	if err := r.Hyperv.ReconcileHostNAT(ctx, "asb-egress", "192.168.64.1", "192.168.64.0/24", "asb-egress-nat"); err != nil {
		r.cons().warn("host NAT reconcile failed (continuing): %v", err)
	}
	r.stepTimed("gateway", "Starting gateway VM ("+st.VMS.Gateway.Name+")")
	r.stepTimed("sandbox", "Starting sandbox VM ("+st.VMS.Sandbox.Name+")")
	states, err := r.Hyperv.VMsRunning(ctx, []string{st.VMS.Gateway.Name, st.VMS.Sandbox.Name})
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
		if err := r.Hyperv.StartVM(ctx, st.VMS.Gateway.Name); err != nil {
			r.endStep()
			return st, err
		}
	}
	if !sbRunning {
		Logf("start sandbox=%s (cold)", st.VMS.Sandbox.Name)
		if err := r.Hyperv.StartVM(ctx, st.VMS.Sandbox.Name); err != nil {
			r.endStep()
			return st, err
		}
	}
	// gateway warnings (never fatal, §11 step 4) — only meaningful on a cold
	// start (a warm gateway just passed readiness on the previous run)
	if !gwRunning {
		r.gatewayWarnings(ctx, st)
	}
	// clock push both guests (best-effort, §11 step 6) — only needed after a
	// cold start (Hyper-V time-sync keeps running guests on time; two SSH
	// dials ≈ 2s on every warm run bought nothing)
	if !warm {
		r.stepTimed("clock", "Syncing guest clocks")
		r.pushClock(ctx, st)
	} else {
		Logf("clock skipped (warm start; Hyper-V time-sync active)")
	}
	// disk grow (§15 resize contract, cold start only): `asb resize
	// --disk/--workspace-disk` must run STOPPED and only re-maxes the VHDX
	// host-side — the guest partition+filesystems grow on the NEXT START by
	// re-running the idempotent prepare-disks.sh pass (same one as create:
	// growpart+resize2fs are no-ops when already full-size). §15 says "the
	// guest filesystem expands on next start" — nothing actually did this
	// before (prep was create-pipeline-only), so a resized disk stayed
	// guest-small until the sandbox was recreated. Best-effort + warning on
	// failure: a grow miss degrades to the pre-resize size, it must not fail
	// the start; the next start retries.
	if !warm {
		r.stepTimed("disk-grow", "Growing guest disks (root + workspace)")
		if err := r.growDisks(ctx, st); err != nil {
			r.cons().warn("guest disk grow failed (continuing; retries next start): %v", err)
		}
	}
	r.endStep()
	r.endStep()
	// drift advisories (never fatal, §11 step 7)
	r.driftAdvisories(ctx, st)
	return st, nil
}

func (r *RunFlow) startVM(ctx context.Context, name string) error {
	ok, err := r.Hyperv.VMExists(ctx, name)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("VM '%s' not found — recreate the sandbox with 'asb new'", name)
	}
	state, err := r.Hyperv.GetVMState(ctx, name)
	if err == nil && state == hyperv.VMRunning {
		return nil
	}
	return r.Hyperv.StartVM(ctx, name)
}

func (r *RunFlow) gatewayWarnings(ctx context.Context, st *state.State) {
	ga := &GatewayAdapter{Guest: &GuestAdapter{VMName: st.VMS.Gateway.Name, Key: r.guestKey(), ResolveIP: r.resolveVMIP}, GatewayIP: st.VMS.Gateway.IP}
	if err := ga.ReadinessProbe(ctx); err != nil {
		r.cons().warn("gateway '%s' is not serving: %v. Egress will fail until it recovers — run 'asb status %s'", st.ID, err, st.ID)
	}
	if ok, warn := ga.DiskHealth(ctx); !ok {
		r.cons().warn("%s", warn)
	}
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

// growDisks re-runs the idempotent prepare-disks.sh pass on the sandbox after
// a cold start (§15: `asb resize` grows the VHDX host-side; the guest
// partition+filesystems grow here). growpart/resize2fs are no-ops when
// already full-size, so this is safe on every cold start; the 300 s
// push-script window bounds it. The gateway is skipped: its clone is created
// at exactly its template's max size (cloud-init already grew sda1 at
// template build), so its root fs is never smaller than its VHDX.
func (r *RunFlow) growDisks(ctx context.Context, st *state.State) error {
	sb := &SandboxAdapter{Guest: &GuestAdapter{VMName: st.VMS.Sandbox.Name, Key: r.guestKey(), ResolveIP: r.resolveVMIP}}
	return sb.PrepDisks(ctx)
}

func (r *RunFlow) driftAdvisories(ctx context.Context, st *state.State) {
	// template stale (§11 step 7): state.refresh.templateImageHash ≠ current
	factory := &vmfactoryAlias{env: r.Env}
	if current, err := factory.sandboxHash(); err == nil && current != "" &&
		st.Refresh.TemplateImageHash != "" && st.Refresh.TemplateImageHash != current {
		r.cons().warn("template images have changed since this sandbox was created; it lacks any fixes made since — recreate when convenient ('asb delete %s' + 'asb new %s')", st.ID, st.ID)
	}
	// CA expired/expiring (§constants: 30-day window)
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

// vmrun implements §11 vm run steps 2.5 + 3-6.
func (r *RunFlow) vmrun(ctx context.Context, opts RunOptions) (*state.State, error) {
	st, err := r.Start(ctx, opts.ID)
	if err != nil {
		return nil, err
	}
	profile, err := config.Load(r.Env.StateRoot, st.Config.ProfileName)
	if err != nil {
		return nil, err
	}
	// step 2.5: hostServices pre-check BEFORE any VM start would be ideal;
	// §21 C7 pins it BEFORE start. Reorder: the pre-check must run before
	// Start — see RunVerb for the pinned order.
	if err := r.hostServicesPreCheck(ctx, st, profile); err != nil {
		return st, err
	}
	// step 3: warm refresh (hash-gated)
	r.stepTimed("refresh", "Refreshing gateway policy (CA, secrets, allowlist, agent config)")
	if err := r.WarmRefresh(ctx, st, profile); err != nil {
		r.endStep()
		return st, err
	}
	// step 4: gateway-readiness probe (blocking)
	r.stepTimed("readiness", "Probing gateway readiness")
	ga := &GatewayAdapter{Guest: &GuestAdapter{VMName: st.VMS.Gateway.Name, Key: r.guestKey(), ResolveIP: r.resolveVMIP}, GatewayIP: st.VMS.Gateway.IP}
	if err := ga.ReadinessProbe(ctx); err != nil {
		Logf("readiness FAILED: %v", err)
		r.endStep()
		return st, fmt.Errorf("gateway readiness: %w", err)
	}
	Logf("readiness passed")
	// step 5: active workspace resolution (existing only)
	ws := st.WorkspaceByName(opts.Workspace)
	if ws == nil {
		r.endStep()
		return st, fmt.Errorf("workspace '%s' does not exist; run 'asb workspace new %s -w %s --agent <agent>' first",
			opts.Workspace, st.ID, opts.Workspace)
	}
	// step 6: launch the workspace's recorded agent
	if opts.Launch {
		r.stepTimed("agent", "Verifying agent install ("+ws.Agent+")")
		Logf("launch agent=%s workspace=%s args=%d", ws.Agent, ws.Name, len(opts.AgentArgs))
		if err := r.launchAgent(ctx, st, ws, opts.AgentArgs); err != nil {
			r.endStep()
			return st, err
		}
	}
	r.endStep()
	return st, nil
}

// hostServicesPreCheck (§11 step 2.5): resolved set ≠ persisted → unelevated
// hard-stop (exit 5 at CLI) / elevated apply + continue.
func (r *RunFlow) hostServicesPreCheck(ctx context.Context, st *state.State, profile *config.Profile) error {
	resolved := resolveHostServices(profile)
	if sameServices(resolved, st.HostServices) {
		return nil
	}
	if !Elevated() {
		// exported type: the CLI layer type-asserts *ElevationRequired for the
		// pinned exit 5 (§11 step 2.5) — the old unexported twin made the
		// assert always-false and the path dead (F-4)
		return &ElevationRequired{Remediation: fmt.Sprintf("hostServices changed — re-run elevated: asb run %s", st.ID)}
	}
	ports := make([]int, 0, len(resolved))
	for _, s := range resolved {
		ports = append(ports, s.Port)
	}
	if err := r.Hyperv.ApplyFirewall(ctx, st.VMS.Sandbox.Name, st.VMS.Gateway.Name,
		st.VMS.VSwitch, st.VMS.Gateway.IP, "asb-egress", "192.168.64.0/24", "192.168.64.1", ports); err != nil {
		return err
	}
	st.HostServices = resolved
	return state.NewStore(r.Env.SandboxDir(st.ID)).Save(st)
}

// WarmRefresh applies the hash-gated re-pushes (§11 step 3): CA material,
// git identity, secrets; allowlist re-rendered + pushed EVERY run; hash
// persisted ONLY after success.
func (r *RunFlow) WarmRefresh(ctx context.Context, st *state.State, profile *config.Profile) error {
	gw := &GuestAdapter{VMName: st.VMS.Gateway.Name, Key: r.guestKey(), ResolveIP: r.resolveVMIP}
	sb := &GuestAdapter{VMName: st.VMS.Sandbox.Name, Key: r.guestKey(), ResolveIP: r.resolveVMIP}
	ga := &GatewayAdapter{Guest: gw, GatewayIP: st.VMS.Gateway.IP}
	refreshed := false

	// CA material gate: sha256(certPem+"\n"+keyPem) vs security.caMaterialHash
	certPEM, keyPEM, err := readCAMaterial(r.Env.CADir(st.ID))
	if err == nil && certPEM != "" {
		hash := state.CAMaterialHash(certPEM, keyPEM)
		if st.Security.CAMaterialHash == "" || st.Security.CAMaterialHash != hash {
			Logf("gate=ca changed stamped=%s now=%s", state.Fingerprint8(st.Security.CAMaterialHash), state.Fingerprint8(hash))
			if err := ga.InstallCAWith(ctx, certPEM+"\n"+keyPEM); err != nil {
				return fmt.Errorf("gateway CA refresh: %w", err)
			}
			if err := sb.pushText(ctx, []byte(certPEM), "/usr/local/share/ca-certificates/asb-ca.crt", "0444", "root:root"); err != nil {
				return fmt.Errorf("sandbox CA refresh: %w", err)
			}
			if _, _, _, err := sb.execRoot(ctx, guest.RootBashScriptInvocation("ca", "sudo update-ca-certificates"), 60*time.Second); err != nil {
				return err
			}
			st.Security.CAMaterialHash = hash
			refreshed = true
		}
	}
	// git identity gate: sha256(name+"\n"+email)
	ident, err := loadGitIdentity(r.Env.StateRoot)
	if err == nil && ident != nil && profile.InjectGitCredentials {
		hash := state.GitIdentityHash(ident.Name, ident.Email)
		if st.Refresh.GitIdentityHash == "" || st.Refresh.GitIdentityHash != hash {
			sa := &SandboxAdapter{Guest: sb, GatewayIP: st.VMS.Gateway.IP, CertPEM: certPEM}
			if err := sa.ApplyGitIdentity(ctx, ident.Name, ident.Email); err != nil {
				return fmt.Errorf("git identity refresh: %w", err)
			}
			st.Refresh.GitIdentityHash = hash
			refreshed = true
		}
	}
	// secrets gate: canonical hash vs security.secretsHash → re-push merged include
	src, hash, err := r.mergedSecrets(st, profile)
	if err != nil {
		return err
	}
	if st.Security.SecretsHash == "" || st.Security.SecretsHash != hash {
		Logf("gate=secrets changed stamped=%s now=%s", state.Fingerprint8(st.Security.SecretsHash), state.Fingerprint8(hash))
		body, warnings, err := gateway.RenderSecretInclude(src, st.VMS.Sandbox.IP)
		if err != nil {
			return err
		}
		for _, w := range warnings {
			r.cons().warn("%s", w)
		}
		if err := ga.PushSecretInclude(ctx, body); err != nil {
			return fmt.Errorf("secret include refresh: %w", err)
		}
		st.Security.SecretsHash = hash
		refreshed = true
	}
	// allowlist: re-rendered + pushed on EVERY run (no gate, §11) — the
	// push is cheap (SFTP include swap, ~1s) and per-run convergence means
	// a profile edit always lands on the NEXT run without state stamps.
	entries, err := config.EffectiveAllowlist(profile, gateway.HostServicesHostname)
	if err != nil {
		return err
	}
	body, err := gateway.RenderAllowlist(entries)
	if err != nil {
		return err
	}
	if err := ga.PushAllowlistInclude(ctx, body); err != nil {
		Logf("allowlist push FAILED: %v", err)
		return fmt.Errorf("allowlist push: %w", err)
	}
	refreshed = true
	Logf("allowlist pushed (%d entries)", len(entries))
	// DNS gate include (§gateway 2026-10-07): re-rendered + pushed on EVERY
	// run alongside the HTTP allowlist — lockstep is the invariant (a policy
	// edit must never leave HTTP and DNS disagreeing), and the push is cheap
	// (staged swap + dnsmasq HUP, ~1s).
	dnsBody, err := gateway.RenderDNSAllowlist(entries)
	if err != nil {
		return fmt.Errorf("dns allowlist render: %w", err)
	}
	if err := ga.PushDNSAllowlist(ctx, dnsBody); err != nil {
		Logf("dns allowlist push FAILED: %v", err)
		return fmt.Errorf("dns allowlist push: %w", err)
	}
	Logf("dns allowlist pushed (%d entries)", len(entries))
	// agent config re-push (per-workspace gate; §11): the host-side
	// agents/<agent>/config/* is the source of truth — a changed (or
	// never-stamped) hash re-pushes the seed into every workspace's
	// agent-home, converging VMs provisioned before the config existed.
	if err := r.refreshAgentConfigs(ctx, st); err != nil {
		return err
	}
	Logf("warm-refresh complete")
	// persist gate hashes ONLY after successful pushes (§11 invariant 5;
	// the save is unconditional — the gates are skip-no-ops when unchanged)
	_ = refreshed
	if err := state.NewStore(r.Env.SandboxDir(st.ID)).Save(st); err != nil {
		return err
	}
	return nil
}

// refreshAgentConfigs re-pushes the agent config seed into every workspace's
// agent-home when the host-side seed hash differs from the stamped one
// (edit ~/.asb/agents/<agent>/config → next vm run converges; §11 step 3).
func (r *RunFlow) refreshAgentConfigs(ctx context.Context, st *state.State) error {
	sb := &GuestAdapter{VMName: st.VMS.Sandbox.Name, Key: r.guestKey(), ResolveIP: r.resolveVMIP}
	byAgent := map[string]map[string][]byte{}
	hashByAgent := map[string]string{}
	saved := false
	for i := range st.Workspaces {
		ws := &st.Workspaces[i]
		files, ok := byAgent[ws.Agent]
		if !ok {
			var err error
			files, hashByAgent[ws.Agent], err = agentConfigFiles(r.Env, ws.Agent)
			if err != nil {
				// unknown agent on a stale record: skip with a warning
				r.cons().warn("agent config for workspace '%s': %v (skipping re-push)", ws.Name, err)
				byAgent[ws.Agent] = nil
				continue
			}
			byAgent[ws.Agent] = files
		}
		if files == nil {
			continue
		}
		if ws.AgentConfigHash == hashByAgent[ws.Agent] {
			continue // unchanged
		}
		if err := appSeedAgentConfig(r.Env, ws.Agent, ws.InVmPath+"/agent-home", sb); err != nil {
			return fmt.Errorf("agent config re-push (workspace '%s'): %w", ws.Name, err)
		}
		ws.AgentConfigHash = hashByAgent[ws.Agent]
		saved = true
	}
	_ = saved // the caller saves st after WarmRefresh completes
	return nil
}

// mergedSecrets for the warm path (same merge as create).
func (r *RunFlow) mergedSecrets(st *state.State, profile *config.Profile) ([]gateway.SecretSource, string, error) {
	store := secrets.NewStore(r.Env.StateRoot)
	globalList, _ := store.List(secrets.GlobalScope)
	sandboxList, _ := store.List(st.ID)
	merged := secrets.MergeBindings(sandboxList, globalList)
	filtered, warns := secrets.FilterForProfile(merged, profile.InjectGitCredentials)
	for _, w := range warns {
		r.cons().warn("%s", w)
	}
	values := map[string]string{}
	var src []gateway.SecretSource
	for _, b := range filtered {
		// sandbox-scope value FIRST, global fallback (§14 override + F-7:
		// the global-first order rendered the GLOBAL value for a per-sandbox
		// override of a globally-known logical name)
		sec, err := store.Get(st.ID, b.LogicalName)
		if err != nil {
			return nil, "", err
		}
		if sec == nil {
			sec, err = store.Get(secrets.GlobalScope, b.LogicalName)
			if err != nil {
				return nil, "", err
			}
		}
		missing := sec == nil
		v := ""
		if !missing {
			v = sec.Reveal()
		}
		if v != "" {
			values[b.LogicalName] = v
		}
		src = append(src, gateway.SecretSource{Binding: b, Value: v, Missing: missing})
	}
	return src, state.SecretCanonicalHash(filtered, values), nil
}

// launchAgent runs install (idempotent, proxy-aware) → health → interactive
// launch via ssh.exe (§11 step 6; §13).
func (r *RunFlow) launchAgent(ctx context.Context, st *state.State, ws *state.Workspace, args []string) error {
	manifest, agentDir, err := agents.Load(r.Env.StateRoot, ws.Agent)
	if err != nil {
		return err
	}
	sb := &GuestAdapter{VMName: st.VMS.Sandbox.Name, Key: r.guestKey(), ResolveIP: r.resolveVMIP}
	// install + health in ONE exec (warm-run performance: one SSH round-trip;
	// the manifest's install is idempotent + self-gating via its own `||`).
	parts := make([]string, 0, 2)
	if manifest.Install != "" {
		parts = append(parts, "({ "+guest.ProxyAwarePrefix(st.VMS.Gateway.IP)+" "+manifest.Install+"; } || exit 41)")
	}
	parts = append(parts, "({ "+guest.ProxyAwarePrefix(st.VMS.Gateway.IP)+" "+manifest.Health+"; } || exit 42)")
	inner := strings.Join(parts, "\n")
	res, _, hErrOut, err := sb.execRoot(ctx, guest.DirectAgentArgs(inner), 10*time.Minute)
	if err != nil {
		return fmt.Errorf("agent install/health: %w", err)
	}
	if res == 41 {
		return fmt.Errorf("agent '%s' install failed (exit 41)", ws.Agent)
	}
	if res != 0 {
		return fmt.Errorf("agent '%s' failed its health check: %s. If it was installed from a download host, that host may not be in the profile's networkAllow.",
			ws.Agent, hErrOut)
	}
	// interactive launch rides ssh.exe; the CLI verb layer re-renders the
	// same shape (LaunchAgentTTY) — nothing to surface here (F-29: the old
	// comment claimed a discarded render was surfaced)
	_ = agentDir
	return nil
}

// ElevationRequired (declared in verbs.go) maps to exit 5 (§cli).

// HostPathForWorkspace returns the host dir for sync (null → refuse, §12).
func HostPathForWorkspace(ws *state.Workspace) (string, error) {
	if ws.HostPath == nil || *ws.HostPath == "" {
		return "", fmt.Errorf("workspace '%s' has no host dir bound (created without one)", ws.Name)
	}
	return *ws.HostPath, nil
}

// resolveVMIP resolves the management IPv4 via KVP (§04; RunFlow's service).
func (r *RunFlow) resolveVMIP(vm string) (string, error) {
	if r.Hyperv == nil {
		r.Hyperv = r.Env.NewHyperVService()
	}
	return r.Hyperv.GetVMIP(context.Background(), vm)
}
