package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"asb/internal/gateway"
	"asb/internal/secrets"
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

func TestManualPushRefreshesEvenAnUnchangedEmptySecretSet(t *testing.T) {
	env := &Env{StateRoot: t.TempDir(), testProvider: refreshProvider{}}
	dir := filepath.Join(env.StateRoot, "profiles", "demo")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for file, text := range map[string]string{"ports.json": "{}", "profile.json": `{"distro":"ubuntu"}`} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	// A missing sandbox IP makes the secret renderer fail before any SSH.
	// A routine refresh skips that renderer when the hashes already match.
	st := &state.State{
		ID: "running", SchemaVersion: state.SchemaVersion,
		Config: state.Config{ProfileName: "demo"},
		VMS:    &state.VMS{Sandbox: state.VMRef{Name: "running"}, Gateway: state.VMRef{Name: "gateway"}},
	}
	st.Security.SecretsHash = secrets.ResolvedHash(nil)
	http, err := gateway.RenderAllowlist(nil)
	if err != nil {
		t.Fatal(err)
	}
	dns, err := gateway.RenderDNSAllowlist(nil)
	if err != nil {
		t.Fatal(err)
	}
	st.Refresh.AllowlistHash = state.AllowlistHash(http, dns)
	store := state.NewStore(env.SandboxDir(st.ID))
	if err := store.Save(st); err != nil {
		t.Fatal(err)
	}
	if ok, err := RefreshRunningSandbox(t.Context(), env, st.ID, false); err != nil || !ok {
		t.Fatalf("routine refresh: %v, %v", ok, err)
	}
	if ok, err := RefreshRunningSandbox(t.Context(), env, st.ID, true); ok || err == nil || !strings.Contains(err.Error(), "sandbox IP required") {
		t.Fatalf("manual push: %v, %v", ok, err)
	}
	if saved, err := store.Load(); err != nil || saved.Security.SecretsHash != st.Security.SecretsHash {
		t.Fatalf("failed push changed the stored hash: %v", err)
	}
}
