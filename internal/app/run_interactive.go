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
func (r *RunFlow) RunInteractive(ctx context.Context, opts RunOptions) (*state.State, error) {
	st, err := r.loadState(opts.ID)
	if err != nil {
		return nil, err
	}
	if st.VMS == nil {
		return nil, fmt.Errorf("sandbox '%s' has no VM record — recreate with 'asb vm new %s'", opts.ID, opts.ID)
	}
	profile, err := config.Load(r.Env.StateRoot, st.Config.ProfileName)
	if err != nil {
		return nil, err
	}
	// step 2.5: hostServices pre-check BEFORE any VM starts (§21 C7)
	if err := r.hostServicesPreCheck(ctx, st, profile); err != nil {
		return nil, err
	}
	// steps 2-7: start sequence (gateway first + warnings + clock + drift)
	if _, err := r.Start(ctx, opts.ID); err != nil {
		return nil, err
	}
	// step 3: warm refresh (hash-gated)
	if err := r.WarmRefresh(ctx, st, profile); err != nil {
		return nil, err
	}
	// step 4: gateway-readiness probe (blocking)
	ga := &GatewayAdapter{Guest: &GuestAdapter{VMName: st.VMS.Gateway.Name, Key: r.guestKey(), ResolveIP: r.resolveVMIP}, GatewayIP: st.VMS.Gateway.IP}
	if err := ga.ReadinessProbe(ctx); err != nil {
		return nil, fmt.Errorf("gateway readiness: %w", err)
	}
	// step 5: active workspace resolution (existing only; adopt never mutates)
	ws := st.WorkspaceByName(opts.Workspace)
	if ws == nil {
		return nil, fmt.Errorf("workspace '%s' does not exist; run 'asb vm workspace new %s -w %s --agent <agent>' first",
			opts.Workspace, st.ID, opts.Workspace)
	}
	_ = ws
	// step 6 (launch) is the verb's TTY hand-off
	return st, nil
}
