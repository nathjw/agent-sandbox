package app

import (
	"context"
	"fmt"

	"asb/internal/config"
	"asb/internal/state"
)

// RunInteractive runs the §11 vm run sequence in the PINNED order:
// hostServices pre-check (2.5) BEFORE any VM start (§21 C7), then start
// (gateway first), warm refresh, readiness, workspace resolution.
// Every step rides the timed windows (§23 --debug: "[<id>] done in <d>" on
// the console; the file log records timings regardless).
func (r *RunFlow) RunInteractive(ctx context.Context, opts RunOptions) (*state.State, error) {
	r.stepTimed("preflight", "Loading sandbox state")
	st, err := r.loadState(opts.ID)
	if err != nil {
		r.endStep()
		return nil, err
	}
	if st.VMS == nil {
		r.endStep()
		return nil, fmt.Errorf("sandbox '%s' has no VM record — recreate with 'asb new %s'", opts.ID, opts.ID)
	}
	profile, err := config.Load(r.Env.StateRoot, st.Config.ProfileName)
	if err != nil {
		r.endStep()
		return nil, err
	}
	// ONE Hyper-V snapshot for the whole invocation (§15 hot path, 2026-10-09):
	// state + mgmt IP for BOTH VMs in a single pwsh spawn. Every dialer
	// (readiness, warm refresh, agent install, launch) resolves its IP from
	// this cache — the per-dial Get-VMNetworkAdapter spawn (≈3 s each) is
	// gone. VMs started later re-resolve lazily (the snapshot's miss path
	// does one live query and caches it).
	r.Snap = snapshotFor(ctx, r.Env, st)
	// step 2.5: hostServices pre-check BEFORE any VM starts (§21 C7)
	if err := r.SubStep("run", "hostservices", "hostServices pre-check (profile vs state; firewall re-apply on delta)", func() error {
		return r.hostServicesPreCheck(ctx, st, profile)
	}); err != nil {
		r.endStep()
		return nil, err
	}
	// steps 2-7: start sequence (gateway first + warnings + clock + drift)
	// — Start owns the nat/gateway/sandbox/clock timing windows internally.
	// Post-start IPs are re-resolved lazily through the snapshot (a stopped
	// VM reports no adapter IP; the miss path refreshes the cache once).
	if _, err := r.Start(ctx, opts.ID); err != nil {
		r.endStep()
		return nil, err
	}
	// step 3: warm refresh (hash-gated)
	r.stepTimed("refresh", "Refreshing gateway policy (CA, secrets, allowlist, agent config)")
	if err := r.WarmRefresh(ctx, st, profile); err != nil {
		r.endStep()
		return nil, err
	}
	// step 4: gateway-readiness probe (blocking)
	r.stepTimed("readiness", "Probing gateway readiness")
	ga := &GatewayAdapter{Guest: &GuestAdapter{VMName: st.VMS.Gateway.Name, Key: r.guestKey(), ResolveIP: r.resolveVMIP}, GatewayIP: st.VMS.Gateway.IP}
	if err := r.SubStep("readiness", "probe", "readiness checks exec (all checks in ONE guest exec; retry-poll ≤60s)", func() error {
		return ga.ReadinessProbe(ctx)
	}); err != nil {
		Logf("readiness FAILED: %v", err)
		r.endStep()
		return nil, fmt.Errorf("gateway readiness: %w", err)
	}
	Logf("readiness passed")
	// step 5: active workspace resolution (existing only; adopt never mutates)
	ws := st.WorkspaceByName(opts.Workspace)
	if ws == nil {
		r.endStep()
		return nil, fmt.Errorf("workspace '%s' does not exist; run 'asb workspace new %s -w %s --agent <agent>' first",
			opts.Workspace, st.ID, opts.Workspace)
	}
	// step 6: agent install (idempotent) + health check BEFORE the TTY
	// hand-off (§11 step 6) — Launch=true means the verb will launch the
	// agent immediately after this returns; a missing binary would die in
	// ssh with "command not found" (codex/opencode installs ride here).
	if opts.Launch {
		r.stepTimed("agent", "Verifying agent install ("+ws.Agent+")")
		Logf("launch agent=%s workspace=%s args=%d", ws.Agent, ws.Name, len(opts.AgentArgs))
		if err := r.SubStep("agent", "install-health", "agent install + health (ONE 10-min-budget exec)", func() error {
			return r.launchAgent(ctx, st, ws, opts.AgentArgs)
		}); err != nil {
			r.endStep()
			return nil, err
		}
		// persist the agent stamp (set inside launchAgent AFTER WarmRefresh's
		// save; a skipped pass leaves the workspace untouched — the save is
		// cheap and idempotent, and a failed launch must not lose the stamp)
		if err := state.NewStore(r.Env.SandboxDir(st.ID)).Save(st); err != nil {
			r.endStep()
			return nil, err
		}
	}
	r.endStep()
	// step 6 (launch) is the verb's TTY hand-off
	return st, nil
}
