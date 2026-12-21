package app

import (
	"context"
	"testing"

	"asb/internal/state"
	"asb/internal/virt"
)

type refreshProvider struct{ virt.Provider }

func (refreshProvider) SnapshotVMs(_ context.Context, names []string) (map[string]virt.VMInfo, error) {
	out := map[string]virt.VMInfo{}
	for _, name := range names {
		power := virt.StateRunning
		if name == "stopped" || name == "partial-gateway" {
			power = virt.StateStopped
		}
		out[name] = virt.VMInfo{Found: true, State: power}
	}
	return out, nil
}

func TestRefreshRunningSkipsStoppedAndContinuesAfterFailure(t *testing.T) {
	env := &Env{StateRoot: t.TempDir(), testProvider: refreshProvider{}}
	for _, id := range []string{"partial", "running", "stopped"} {
		st := &state.State{ID: id, SchemaVersion: state.SchemaVersion, VMS: &state.VMS{Sandbox: state.VMRef{Name: id}, Gateway: state.VMRef{Name: id + "-gateway"}}, Config: state.Config{ProfileName: "missing"}}
		if err := state.NewStore(env.SandboxDir(id)).Save(st); err != nil {
			t.Fatal(err)
		}
	}
	got, err := RefreshRunning(t.Context(), env)
	if err != nil || len(got) != 3 || got[0].Error != "gateway is Stopped" || got[1].Status != "Failed" || got[1].Error == "" || got[2].Status != "Skipped" {
		t.Fatalf("%+v %v", got, err)
	}
}
