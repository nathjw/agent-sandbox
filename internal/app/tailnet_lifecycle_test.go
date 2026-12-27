package app

import (
	"context"
	"crypto/ed25519"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"asb/internal/cli"
	"asb/internal/config"
	"asb/internal/harnesses"
	"asb/internal/state"
	"asb/internal/vmfactory"

	"golang.org/x/crypto/ssh"
)

type publisherPairProvider struct {
	templateUpdateProvider
	existsErr error
}

func (p *publisherPairProvider) VMExists(_ context.Context, name string) (bool, error) {
	gateway := name == "gateway" || strings.HasPrefix(name, "asb-gw-")
	if gateway && p.existsErr != nil {
		return false, p.existsErr
	}
	return len(p.removed) == 0 || len(p.removed) == 1 && gateway, nil
}

func publisherInputs(t *testing.T) (*RunFlow, *harnesses.Manifest, *CreateInput, *publisherPairProvider) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	provider := &publisherPairProvider{}
	env := &Env{StateRoot: t.TempDir(), DiskRoot: t.TempDir(), testProvider: provider, Console: cli.NewConsole()}
	m, _, err := harnesses.Load(filepath.Join("..", "..", "examples", "tailnet"), "tailnet")
	if err != nil {
		t.Fatal(err)
	}
	profile, err := config.Load(filepath.Join("..", "..", "examples", "tailnet"), "tailnet")
	if err != nil {
		t.Fatal(err)
	}
	binding := &state.TailnetBinding{Harness: m.Name, Hostname: m.Tailnet.Hostname, HostID: "original"}
	in := &CreateInput{ID: m.Tailnet.SandboxID(), Profile: profile, Agent: "tailnet", Tailnet: binding}
	return startFlow(env, provider), m, in, provider
}

func publisherPair(t *testing.T) (*RunFlow, *harnesses.Manifest, *state.State, *CreateInput, *publisherPairProvider) {
	t.Helper()
	flow, m, in, provider := publisherInputs(t)
	env, id := flow.Env, in.ID
	pub, _, _ := ed25519.GenerateKey(nil)
	key, _ := ssh.NewPublicKey(pub)
	seedDeleteFixture(t, env.StateRoot, env.DiskRoot, id, &state.VMS{
		Sandbox: state.VMRef{Name: "sandbox"}, Gateway: state.VMRef{Name: "gateway"}, VSwitch: "private", CIDROctet: 7,
		PublisherHostKey: string(ssh.MarshalAuthorizedKey(key)),
	}, env.WorkspaceVHDX(id))
	store := state.NewStore(env.SandboxDir(id))
	st, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	st.Config.ProfileName = m.Tailnet.Profile
	st.Config.Tailnet = in.Tailnet
	st.Workspaces = []state.Workspace{{Name: "default", Agent: "tailnet"}}
	st.TailscaleRelays = in.Profile.TailscaleRelays
	if err := store.Save(st); err != nil {
		t.Fatal(err)
	}
	return flow, m, st, in, provider
}

func TestPublisherDiskBinding(t *testing.T) {
	for _, scenario := range []string{"bound", "forgotten", "different root", "missing record"} {
		t.Run(scenario, func(t *testing.T) {
			flow, m, st, in, provider := publisherPair(t)
			env := flow.Env
			disk := env.WorkspaceVHDX(st.ID)
			if err := DeleteSandbox(t.Context(), env, st.ID, DeleteOptions{Forget: scenario == "forgotten"}); err != nil {
				t.Fatal(err)
			}
			switch scenario {
			case "forgotten":
				in.Tailnet.HostID = "different"
			case "different root":
				env.DiskRoot = t.TempDir()
			case "missing record":
				st.WorkspaceDisk = nil
				if err := state.NewStore(env.SandboxDir(st.ID)).Save(st); err != nil {
					t.Fatal(err)
				}
			}
			auth := filepath.Join(t.TempDir(), "fresh.auth")
			if err := os.WriteFile(auth, []byte("tskey-auth-synthetic"), 0600); err != nil {
				t.Fatal(err)
			}
			plan, err := flow.PlanTailnet(t.Context(), m, auth)
			want := scenario == "bound"
			if (err == nil) != want || plan.Create != want {
				t.Errorf("launcher create=%v err=%v", plan.Create, err)
			}
			orch := &CreateOrchestrator{Env: env, Hyperv: provider}
			_, _, _, err = orch.PreFlight(t.Context(), in)
			if (err == nil) != want {
				t.Errorf("preflight err=%v", err)
			}
			if scenario == "forgotten" {
				ordinary := &CreateInput{ID: st.ID, Profile: &config.Profile{Name: "ordinary"}, Agent: "other"}
				if _, _, _, err := orch.PreFlight(t.Context(), ordinary); err == nil {
					t.Error("ordinary sandbox can adopt a forgotten publisher disk")
				}
			}
			if b, err := os.ReadFile(disk); err != nil || string(b) != "x" {
				t.Fatal("modified retained disk")
			}
		})
	}
}

func TestPublisherFailedCreateDeleteRetry(t *testing.T) {
	for _, status := range []string{state.StatusProvisioningFailed, state.StatusProvisioning} {
		t.Run(status, func(t *testing.T) {
			flow, m, in, p := publisherInputs(t)
			env := flow.Env
			store := state.NewStore(env.SandboxDir(in.ID))
			builds := &state.BuildInfo{}
			builds.Set(state.ImageKeySandbox, &state.TemplateBuildInfo{TemplateVmName: "sbx", ContentHash: "sbx"})
			builds.Set(state.ImageKeyGateway, &state.TemplateBuildInfo{TemplateVmName: "gw", ContentHash: "gw"})
			if err := state.NewBuildInfoStore(env.StateRoot).Save(builds); err != nil {
				t.Fatal(err)
			}
			factory := &vmfactory.Builder{StateRoot: env.StateRoot, DiskRoot: env.DiskRoot, Hyperv: p}
			orch := NewCreateOrchestrator(env, p, factory, nil, "", nopConsole(), nil, nil)
			failCreate := func() *state.State {
				t.Helper()
				if _, err := orch.Run(t.Context(), in); err == nil || !strings.Contains(err.Error(), "network unavailable") {
					t.Fatalf("want network failure, got %v", err)
				}
				st, err := store.Load()
				if err != nil || st.Status != state.StatusProvisioningFailed || st.VMS.PublisherHostKey != "" {
					t.Fatalf("want failed create before pin: %v", err)
				}
				return st
			}
			st := failCreate()
			if status == state.StatusProvisioning {
				st.Status = status
				if err := store.Save(st); err != nil {
					t.Fatal(err)
				}
			}
			retry := func() (TailnetPlan, error) { return flow.PlanTailnet(t.Context(), m, "") }
			if _, err := retry(); err == nil {
				t.Fatal("accepted live incomplete pair")
			}
			p.teardownErr = errors.New("incomplete teardown")
			if err := DeleteSandbox(t.Context(), flow.Env, st.ID, DeleteOptions{}); err == nil {
				t.Fatal("expected partial delete")
			}
			if _, err := retry(); err == nil {
				t.Fatal("accepted a surviving gateway")
			}
			p.teardownErr = nil
			if err := DeleteSandbox(t.Context(), flow.Env, st.ID, DeleteOptions{}); err != nil {
				t.Fatal(err)
			}
			p.existsErr = errors.New("cannot determine gateway status")
			if _, err := retry(); err == nil {
				t.Fatal("assumed a missing gateway")
			}
			p.existsErr = nil
			m.Tailnet.HostID = "different"
			if _, err := retry(); err == nil {
				t.Fatal("accepted retargeted retry")
			}
			m.Tailnet.HostID = ""
			plan, err := retry()
			if err != nil || !plan.Create || plan.Target.HostID != "original" {
				t.Fatalf("failed provisioning cannot retry safely: plan=%+v err=%v", plan, err)
			}
			adopted := failCreate()
			if adopted.VMS.Sandbox.Name == st.VMS.Sandbox.Name || *adopted.Config.Tailnet != *st.Config.Tailnet {
				t.Fatal("retry must preserve the binding and replace the VMs")
			}
			adopted.Status = state.StatusReady
			if CheckTailnetBinding(adopted, m, "original") == nil {
				t.Fatal("missing new pin accepted for staging")
			}
		})
	}
}

func TestWorkspaceDiskReservation(t *testing.T) {
	for _, scenario := range []string{"publisher", "ordinary", "unmarked", "corrupt"} {
		t.Run(scenario, func(t *testing.T) {
			flow, _, st, _, provider := publisherPair(t)
			env := flow.Env
			path := env.WorkspaceVHDX(st.ID)
			orch := &CreateOrchestrator{Env: env, Hyperv: provider}
			ordinary := &CreateInput{ID: st.ID, Profile: &config.Profile{Name: "ordinary"}, Agent: "other"}
			switch scenario {
			case "publisher":
				if err := reserveDiskRole(path, true); err != nil {
					t.Fatal(err)
				}
				if err := reserveDiskRole(path, false); err == nil {
					t.Fatal("ordinary clone replaced publisher reservation")
				}
			case "ordinary":
				st.Config.Tailnet = nil
				if err := state.NewStore(env.SandboxDir(st.ID)).Save(st); err != nil {
					t.Fatal(err)
				}
				if err := DeleteSandbox(t.Context(), env, st.ID, DeleteOptions{Forget: true}); err != nil {
					t.Fatal(err)
				}
			case "corrupt":
				if err := os.WriteFile(path+".asb-role", []byte("unknown"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := DeleteSandbox(t.Context(), env, st.ID, DeleteOptions{Forget: true}); err == nil {
					t.Fatal("lost binding after reservation failure")
				}
				if !state.NewStore(env.SandboxDir(st.ID)).Exists() {
					t.Fatal("lost original state")
				}
			}
			env.StateRoot = t.TempDir()
			if _, _, _, err := orch.PreFlight(t.Context(), ordinary); (err == nil) != (scenario == "ordinary") {
				t.Fatalf("ordinary adoption: %v", err)
			}
			if b, err := os.ReadFile(path); err != nil || string(b) != "x" {
				t.Fatal("modified workspace disk")
			}
			if err := DeleteSandbox(t.Context(), env, st.ID, DeleteOptions{Forget: true, DeleteDisk: true}); err != nil {
				t.Fatal(err)
			}
			if _, _, _, err := orch.PreFlight(t.Context(), ordinary); err != nil {
				t.Fatalf("reservation outlived deleted disk: %v", err)
			}
		})
	}
}
