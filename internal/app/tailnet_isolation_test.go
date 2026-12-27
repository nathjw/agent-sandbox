package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"asb/internal/config"
	"asb/internal/secrets"
	"asb/internal/state"
)

type publisherIsolationProvider struct {
	policyStartProvider
	t *testing.T
}

func (p *publisherIsolationProvider) GetVMIP(context.Context, string) (string, error) {
	p.t.Fatal("attempted to connect to a publisher guest")
	return "", errors.New("unexpected guest access")
}

func runningPublisher(t *testing.T) (*RunFlow, *state.Store, *state.State, *publisherIsolationProvider) {
	t.Helper()
	flow, _, st, in, _ := publisherPair(t)
	p := &publisherIsolationProvider{t: t}
	p.running = map[string]bool{st.VMS.Sandbox.Name: true, st.VMS.Gateway.Name: true}
	p.netErr, p.fail = errors.New("unexpected start"), errors.New("unexpected firewall change")
	flow.Hyperv, flow.Env.testProvider = p, p
	profiles := filepath.Join("profiles", st.Config.ProfileName)
	if err := os.MkdirAll(filepath.Join(flow.Env.StateRoot, profiles), 0700); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"profile.json", "ports.json"} {
		b, err := os.ReadFile(filepath.Join("..", "..", "examples", "tailnet", profiles, file))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(flow.Env.StateRoot, profiles, file), b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	st.Workspaces[0].Agents = map[string]state.AgentStamp{"tailnet": {}}
	st.Security.SecretsHash = secrets.ResolvedHash(nil)
	var err error
	st.Refresh.AllowedHosts, err = config.EffectiveAllowlist(in.Profile, "")
	if err != nil {
		t.Fatal(err)
	}
	store := state.NewStore(flow.Env.SandboxDir(st.ID))
	if err := store.Save(st); err != nil {
		t.Fatal(err)
	}
	st, err = store.Load()
	if err != nil {
		t.Fatal(err)
	}
	return flow, store, st, p
}

func TestBoundPublisherRejectsMixedRefresh(t *testing.T) {
	for name, tc := range map[string]struct{ ports, manifest string }{
		"direct":       {`{"directAllow":[{"ip":"192.168.1.50","ports":[22]}]}`, ""},
		"host":         {`{"hostServices":[{"name":"extra","port":8080}]}`, ""},
		"network":      {`{"networkAllow":{"extra":["unrelated.example:443"]}}`, ""},
		"websocket":    {`{"networkAllow":{"control":["controlplane.tailscale.com:443"]},"webSocketAllow":[{"host":"controlplane.tailscale.com","pathPrefix":"/"}]}`, ""},
		"credentials":  {"{}", `{"distro":"ubuntu","injectGitCredentials":true}`},
		"global agent": {"{}", `{"distro":"ubuntu","globalAgents":{"codex":"other"}}`},
	} {
		t.Run(name, func(t *testing.T) {
			flow, store, st, p := runningPublisher(t)
			dir := filepath.Join(flow.Env.StateRoot, "profiles", st.Config.ProfileName)
			if tc.manifest != "" {
				if err := os.WriteFile(filepath.Join(dir, "profile.json"), []byte(tc.manifest), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(dir, "ports.json"), []byte(tc.ports), 0600); err != nil {
				t.Fatal(err)
			}
			replacement, err := config.Load(flow.Env.StateRoot, st.Config.ProfileName)
			if err != nil {
				t.Fatal(err)
			}
			results, err := RefreshRunning(t.Context(), flow.Env)
			if err != nil || len(results) != 1 || results[0].Status != "Failed" || !strings.Contains(results[0].Error, "publisher") {
				t.Errorf("unexpected refresh result: %+v err=%v", results, err)
			}
			if !slices.Equal(p.calls, []string{"snapshot"}) || len(p.specs) != 0 {
				t.Errorf("unexpected provider calls: %v", p.calls)
			}
			gw := &publisherGateway{t: t, store: store}
			if err := flow.warmRefresh(t.Context(), st, replacement, oauthProviders{}, gw); err == nil || len(gw.swaps) != 0 {
				t.Errorf("warm refresh err=%v, swaps=%v", err, gw.swaps)
			}
			if saved, err := store.Load(); err != nil || !reflect.DeepEqual(st, saved) || saved.Refresh.PublisherPolicyRevision != 0 {
				t.Errorf("unexpected publisher state change: %v", err)
			}
		})
	}
}

func TestBoundPublisherRevokesAllRelays(t *testing.T) {
	flow, store, st, p := runningPublisher(t)
	for _, hosts := range [][]string{st.Refresh.AllowedHosts, nil} {
		profile := &config.Profile{NetworkAllow: map[string][]string{"publisher": hosts}}
		gw := &publisherGateway{t: t, store: store}
		if err := flow.warmRefresh(t.Context(), st, profile, oauthProviders{}, gw); err != nil {
			t.Fatal(err)
		}
		saved, err := store.Load()
		if err != nil || !slices.Equal(gw.swaps, []string{"http", "dns"}) || len(saved.TailscaleRelays) != 0 || !slices.Equal(saved.Refresh.AllowedHosts, hosts) || saved.Refresh.PublisherPolicyPending {
			t.Fatalf("incomplete revocation: %v swaps=%v", err, gw.swaps)
		}
		if err := flow.checkStartPolicy(t.Context(), saved, profile); err != nil {
			t.Fatal(err)
		}
		st = saved
	}
	if len(p.calls) != 0 {
		t.Errorf("unexpected provider calls: %v", p.calls)
	}
}

func TestBoundPublisherRejectsAgentAndWorkspaceChanges(t *testing.T) {
	for _, name := range []string{"override", "new", "set-agent", "delete", "sync", "software", "agent seed"} {
		t.Run(name, func(t *testing.T) {
			flow, store, st, p := runningPublisher(t)
			env, id := flow.Env, st.ID
			agent := "other"
			if name == "agent seed" {
				agent = "tailnet"
			}
			dir := filepath.Join(env.StateRoot, "agents", agent)
			if err := os.MkdirAll(filepath.Join(dir, "config"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "agent.json"), []byte(`{"run":"/usr/bin/true","health":"/usr/bin/true"}`), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "config", "seed"), []byte("must stay on host"), 0600); err != nil {
				t.Fatal(err)
			}
			ctx := t.Context()
			var err error
			switch name {
			case "override":
				_, err = flow.RunInteractive(ctx, RunOptions{ID: id, Workspace: "default", Agent: agent, Launch: true})
			case "new":
				err = WorkspaceNew(ctx, env, id, "second", agent, nil)
			case "set-agent":
				err = WorkspaceSetAgent(ctx, env, id, "default", agent)
			case "delete":
				err = WorkspaceDelete(ctx, env, id, "default")
			case "sync":
				err = SyncRun(ctx, env, id, "default", "push", false, false, nopConsole())
			case "software":
				_, err = flow.PlanSoftware(ctx, id, SoftwareSelection{Agent: agent})
			case "agent seed":
				err = flow.refreshAgentConfigs(ctx, st)
			}
			if name == "agent seed" {
				if err != nil {
					t.Errorf("expected refresh to skip agent seeds: %v", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "publisher") {
				t.Errorf("expected publisher protection: %v", err)
			}
			if len(p.calls) != 0 {
				t.Errorf("unexpected provider calls: %v", p.calls)
			}
			saved, loadErr := store.Load()
			if loadErr != nil || !reflect.DeepEqual(saved, st) {
				t.Errorf("workspace changed: %v", loadErr)
			}
		})
	}
}
