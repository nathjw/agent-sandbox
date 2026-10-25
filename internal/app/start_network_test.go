// The start path's NETWORK GATE: RunFlow.Start activates the sandbox's
// networks BEFORE it starts either VM, and a network failure aborts the
// start without touching the VMs. The per-sandbox private network is
// deliberately not autostarted (EnsureNetwork's policy), so a host reboot
// leaves it inactive while its definition survives — starting the pair
// first would fail the launch on a dead bridge.

package app

import (
	"context"
	"errors"
	"strings"
	"testing"

	"asb/internal/state"
	"asb/internal/virt"
)

// startOrderProvider records the provider calls Start makes, in order, and
// serves canned VM states. Unexercised methods come from the embedded nil
// interface — a call the flow should not make panics instead of passing.
type startOrderProvider struct {
	virt.Provider

	calls    []string
	plans    []virt.NetworkPlan
	running  map[string]bool
	netErr   error
	startErr error
}

func (p *startOrderProvider) EnsureNetworksActive(_ context.Context, plan virt.NetworkPlan) error {
	p.calls = append(p.calls, "network")
	p.plans = append(p.plans, plan)
	return p.netErr
}

func (p *startOrderProvider) SnapshotVMs(_ context.Context, names []string) (map[string]virt.VMInfo, error) {
	p.calls = append(p.calls, "snapshot")
	res := make(map[string]virt.VMInfo, len(names))
	for _, n := range names {
		st := virt.StateStopped
		if p.running[n] {
			st = virt.StateRunning
		}
		res[n] = virt.VMInfo{Name: n, Found: true, State: st}
	}
	return res, nil
}

func (p *startOrderProvider) StartVM(_ context.Context, name string) error {
	p.calls = append(p.calls, "start:"+name)
	return p.startErr
}

// startFixture persists a minimal sandbox state record under a temp root.
func startFixture(t *testing.T, id string) *Env {
	t.Helper()
	root := t.TempDir()
	st := &state.State{
		SchemaVersion: state.SchemaVersion,
		ID:            id,
		Status:        state.StatusReady,
		VMS: &state.VMS{
			Sandbox:   state.VMRef{Name: "asb-sbx-" + id + "-abc123", IP: "10.42.5.10"},
			Gateway:   state.VMRef{Name: "asb-gw-" + id + "-abc123", IP: "10.42.5.2"},
			VSwitch:   "asb-priv-" + id,
			CIDROctet: 5,
		},
	}
	if err := state.NewStore((&Env{StateRoot: root}).SandboxDir(id)).Save(st); err != nil {
		t.Fatalf("save state fixture: %v", err)
	}
	return &Env{StateRoot: root}
}

func startFlow(env *Env, p virt.Provider) *RunFlow {
	return &RunFlow{Env: env, Hyperv: p, Console: nopConsole()}
}

// The plan handed to the provider comes from the persisted state — the
// private plane is the record's VSwitch, never a re-derived name.
func TestStartNetworkPlanFromState(t *testing.T) {
	env := startFixture(t, "sbx")
	p := &startOrderProvider{running: map[string]bool{
		"asb-sbx-sbx-abc123": true, "asb-gw-sbx-abc123": true,
	}}
	if _, err := startFlow(env, p).Start(context.Background(), "sbx"); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if len(p.plans) != 1 {
		t.Fatalf("EnsureNetworksActive calls = %d, want 1", len(p.plans))
	}
	got := p.plans[0]
	want := virt.NetworkPlan{
		PrivateNetwork: "asb-priv-sbx",
		EgressNetwork:  "asb-egress",
		EgressCIDR:     "192.168.64.0/24",
		HostIP:         "192.168.64.1",
	}
	if got != want {
		t.Errorf("network plan = %+v, want %+v", got, want)
	}
}

// Networks come FIRST: a network failure aborts the start with no VM state
// query and no VM start at all.
func TestStartNetworkFailureAbortsBeforeVMStart(t *testing.T) {
	env := startFixture(t, "sbx")
	netErr := errors.New("net-start asb-priv-sbx (private network): error: failed to get network 'asb-priv-sbx'")
	p := &startOrderProvider{netErr: netErr}
	_, err := startFlow(env, p).Start(context.Background(), "sbx")
	if err == nil || !strings.Contains(err.Error(), "net-start asb-priv-sbx") {
		t.Fatalf("the network error must surface, got %v", err)
	}
	if len(p.calls) != 1 || p.calls[0] != "network" {
		t.Errorf("calls = %v, want the network gate alone (no VM touched)", p.calls)
	}
}

// A cold start activates the network BEFORE the first VM start.
func TestStartNetworkBeforeColdStart(t *testing.T) {
	env := startFixture(t, "sbx")
	startErr := errors.New("start asb-sbx-sbx-abc123: error: Failed to start domain")
	p := &startOrderProvider{
		running:  map[string]bool{"asb-gw-sbx-abc123": true},
		startErr: startErr,
	}
	_, err := startFlow(env, p).Start(context.Background(), "sbx")
	if err == nil || !strings.Contains(err.Error(), "Failed to start domain") {
		t.Fatalf("the launch error must surface, got %v", err)
	}
	want := []string{"network", "snapshot", "start:asb-sbx-sbx-abc123"}
	if len(p.calls) != len(want) {
		t.Fatalf("calls = %v, want %v", p.calls, want)
	}
	for i := range want {
		if p.calls[i] != want[i] {
			t.Fatalf("calls = %v, want %v", p.calls, want)
		}
	}
}

// A warm pair still runs the gate (an idempotent no-op on a live stack) and
// starts nothing.
func TestStartWarmStillActivatesNetworks(t *testing.T) {
	env := startFixture(t, "sbx")
	p := &startOrderProvider{running: map[string]bool{
		"asb-sbx-sbx-abc123": true, "asb-gw-sbx-abc123": true,
	}}
	if _, err := startFlow(env, p).Start(context.Background(), "sbx"); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if len(p.calls) != 2 || p.calls[0] != "network" || p.calls[1] != "snapshot" {
		t.Errorf("calls = %v, want network then snapshot and no start", p.calls)
	}
}
