package app

import (
	"context"
	"fmt"

	"asb/internal/config"
	"asb/internal/virt"
)

type ConfigRefresh struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
}

// RefreshRunning reuses the run gates without starting VMs or launching
// agents. A failure on one host must not suppress the other results.
func RefreshRunning(ctx context.Context, env *Env) ([]ConfigRefresh, error) {
	ids, err := env.ListSandboxIDs()
	if err != nil {
		return nil, err
	}
	results := make([]ConfigRefresh, 0, len(ids))
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		applied, err := RefreshRunningSandbox(ctx, env, id, false)
		result := ConfigRefresh{ID: id, Status: "Skipped"}
		if err != nil {
			result.Status = "Failed"
			result.Error = err.Error()
		} else if applied {
			result.Status = "Applied"
		}
		results = append(results, result)
	}
	return results, nil
}

// RefreshRunningSandbox applies local configuration only if the sandbox is
// running. An explicit secret push also repairs a stale gateway when the
// saved hash still matches the host store.
func RefreshRunningSandbox(ctx context.Context, env *Env, id string, forceSecrets bool) (bool, error) {
	r := &RunFlow{Env: env, Hyperv: env.VMRuntime()}
	st, err := r.loadState(id)
	if err != nil {
		return false, err
	}
	if st.VMS == nil {
		return false, nil
	}
	if st.ID != id {
		return false, fmt.Errorf("sandbox record does not match %s", id)
	}
	r.Snap = snapshotFor(ctx, r.Env, st)
	sb, err := r.Snap.State(ctx, st.VMS.Sandbox.Name)
	if err != nil {
		return false, err
	}
	if sb == virt.StateUnknown {
		return false, fmt.Errorf("cannot determine sandbox power state")
	}
	if sb != virt.StateRunning {
		return false, nil
	}
	gateway, err := r.Snap.State(ctx, st.VMS.Gateway.Name)
	if err != nil {
		return false, err
	}
	if gateway != virt.StateRunning {
		return false, fmt.Errorf("gateway is %s", gateway)
	}
	p, err := config.Load(r.Env.StateRoot, st.Config.ProfileName)
	if err != nil {
		return false, err
	}
	if err := r.Env.EnsureHostKeyWired(); err != nil {
		return false, err
	}
	if err := r.hostServicesPreCheck(ctx, st, p); err != nil {
		return false, err
	}
	if forceSecrets {
		// The manual command streams warnings. Keep config apply's JSON clean.
		if env.Console != nil {
			r.Console = env.Console
		}
		st.Security.SecretsHash = ""
	}
	if err := r.WarmRefresh(ctx, st, p); err != nil {
		return false, err
	}
	return true, nil
}
