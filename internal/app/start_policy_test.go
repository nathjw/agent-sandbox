package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"asb/internal/config"
	"asb/internal/harnesses"
	"asb/internal/state"
	"asb/internal/virt"
)

type policyStartProvider struct {
	startOrderProvider
	specs []virt.EgressSpec
	fail  error
}

func (p *policyStartProvider) ApplyEgressPolicy(_ context.Context, spec virt.EgressSpec) error {
	p.calls = append(p.calls, "policy")
	p.specs = append(p.specs, spec)
	return p.fail
}

func TestReconcileBeforeStart(t *testing.T) {
	for _, entry := range []string{"harness", "resume", "start"} {
		for _, scenario := range []string{"remove", "apply failure", "missing profile"} {
			t.Run(entry+"/"+scenario, func(t *testing.T) {
				env := startFixture(t, "sbx")
				end := errors.New("stop before VM operations")
				p := &policyStartProvider{startOrderProvider: startOrderProvider{netErr: end}}
				env.testProvider = p
				flow := startFlow(env, p)
				st, err := flow.loadState("sbx")
				if err != nil {
					t.Fatal(err)
				}
				st.Config.ProfileName = "demo"
				st.DirectRules = []state.DirectRule{{IP: "192.0.2.10", Port: 18189}}
				if err := state.NewStore(env.SandboxDir(st.ID)).Save(st); err != nil {
					t.Fatal(err)
				}
				if scenario != "missing profile" {
					dir := filepath.Join(env.StateRoot, "profiles", "demo")
					if err := os.MkdirAll(dir, 0700); err != nil {
						t.Fatal(err)
					}
					for file, body := range map[string]string{"profile.json": `{"distro":"ubuntu"}`, "ports.json": `{"directAllow":[]}`} {
						if err := os.WriteFile(filepath.Join(dir, file), []byte(body), 0600); err != nil {
							t.Fatal(err)
						}
					}
				}
				if scenario == "apply failure" {
					p.fail = errors.New("filter update failed")
				}
				if entry == "start" {
					_, err = flow.Start(t.Context(), "sbx")
				} else {
					_, err = flow.loadHarnessLocked(t.Context(), "sbx", &harnesses.Manifest{Name: "demo"}, LoadOptions{resume: entry == "resume"})
				}
				updated, loadErr := flow.loadState("sbx")
				if loadErr != nil {
					t.Fatal(loadErr)
				}
				applied := false
				switch {
				case scenario == "missing profile":
					if err == nil || len(p.calls) != 0 {
						t.Fatalf("missing policy should block start, calls=%v err=%v", p.calls, err)
					}
				case !Elevated():
					var elev *ElevationRequired
					if !errors.As(err, &elev) || len(p.calls) != 0 {
						t.Fatalf("want elevation before start, calls=%v err=%v", p.calls, err)
					}
				case p.fail != nil:
					if !errors.Is(err, p.fail) || !slices.Equal(p.calls, []string{"policy"}) {
						t.Fatalf("failed update should block start, calls=%v err=%v", p.calls, err)
					}
				default:
					want := []string{"policy", "snapshot", "network"}
					if entry == "start" {
						want = []string{"policy", "network"}
					}
					if !errors.Is(err, end) || !slices.Equal(p.calls, want) {
						t.Fatalf("want policy before network, calls=%v err=%v", p.calls, err)
					}
					if len(p.specs) != 1 || len(p.specs[0].DirectRules) != 0 || p.specs[0].SandboxVM != st.VMS.Sandbox.Name {
						t.Fatalf("unexpected replacement policy %+v", p.specs)
					}
					applied = true
				}
				if (len(updated.DirectRules) == 0) != applied {
					t.Fatalf("saved rules %+v, applied=%v", updated.DirectRules, applied)
				}
			})
		}
	}
}

func TestPublisherPolicyBeforeBoot(t *testing.T) {
	env := startFixture(t, "sbx")
	p := &policyStartProvider{}
	flow := startFlow(env, p)
	st, err := flow.loadState("sbx")
	if err != nil {
		t.Fatal(err)
	}
	st.Config.ProfileName = "missing"
	st.TailscaleRelays = []string{"derp1a.tailscale.com"}
	st.Refresh.AllowedHosts = []string{"controlplane.tailscale.com:443", "derp1a.tailscale.com:443"}
	if err := state.NewStore(env.SandboxDir(st.ID)).Save(st); err != nil {
		t.Fatal(err)
	}
	if _, err := flow.Start(t.Context(), st.ID); err == nil || len(p.calls) != 0 {
		t.Fatalf("missing profile: err=%v calls=%v", err, p.calls)
	}
	profile := &config.Profile{TailscaleRelays: st.TailscaleRelays, NetworkAllow: map[string][]string{"test": st.Refresh.AllowedHosts}}
	if err := flow.checkStartPolicy(t.Context(), st, profile); err != nil {
		t.Fatal(err)
	}
	for _, changed := range []*config.Profile{{}, {NetworkAllow: profile.NetworkAllow}, {TailscaleRelays: st.TailscaleRelays, NetworkAllow: map[string][]string{"test": append(slices.Clone(st.Refresh.AllowedHosts), "acme-v02.api.letsencrypt.org:443")}}} {
		if err := flow.checkStartPolicy(t.Context(), st, changed); err == nil || len(p.calls) != 0 {
			t.Fatalf("stale publisher policy: err=%v calls=%v", err, p.calls)
		}
	}
}

type resizePolicyProvider struct{ policyStartProvider }

func (p *resizePolicyProvider) GetVMState(context.Context, string) (virt.VMState, error) {
	return virt.StateStopped, nil
}

func (p *resizePolicyProvider) ApplySizing(context.Context, string, int64, int64, string, int64) error {
	p.calls = append(p.calls, "size")
	return nil
}

func (p *resizePolicyProvider) ResizeDisk(context.Context, string, int64) error {
	p.calls = append(p.calls, "disk")
	return nil
}

func TestResizeChecksPolicyBeforeDiskChangesOrBoot(t *testing.T) {
	for _, tc := range []struct {
		name, disk, workspace string
		publisher             bool
	}{
		{"root stale publisher", "32G", "", true},
		{"workspace stale publisher", "", "64G", true},
		{"root firewall failure", "32G", "", false},
		{"workspace firewall failure", "", "64G", false},
		{"CPU only", "", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := startFixture(t, "sbx")
			p := &resizePolicyProvider{}
			p.fail = errors.New("filter update failed")
			p.startErr = errors.New("unexpected VM start")
			env.testProvider = p
			store := state.NewStore(env.SandboxDir("sbx"))
			st, err := store.Load()
			if err != nil {
				t.Fatal(err)
			}
			st.Config.ProfileName = "demo"
			st.Config.Sizing = state.Sizing{CPUs: 2, MemoryBytes: 4 << 30, DiskBytes: 24 << 30, WorkspaceDiskBytes: 54 << 30}
			if tc.publisher {
				st.TailscaleRelays = []string{"derp1a.tailscale.com"}
			} else {
				st.DirectRules = []state.DirectRule{{IP: "192.0.2.1", Port: 18189}}
			}
			if err := store.Save(st); err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(env.StateRoot, "profiles", "demo")
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			for file, body := range map[string]string{"profile.json": `{"distro":"ubuntu"}`, "ports.json": `{}`} {
				if err := os.WriteFile(filepath.Join(dir, file), []byte(body), 0600); err != nil {
					t.Fatal(err)
				}
			}
			err = ResizeSandbox(t.Context(), env, "sbx", 3, "", tc.disk, tc.workspace)
			switch {
			case tc.name == "CPU only":
				if err != nil || !slices.Equal(p.calls, []string{"size"}) {
					t.Fatalf("CPU resize: %v, calls=%v", err, p.calls)
				}
				return
			case tc.publisher:
				if err == nil || !strings.Contains(err.Error(), "publisher policy") || len(p.calls) != 0 {
					t.Fatalf("stale grants: %v, calls=%v", err, p.calls)
				}
			case Elevated():
				if !errors.Is(err, p.fail) || !slices.Equal(p.calls, []string{"policy"}) {
					t.Fatalf("firewall failure: %v, calls=%v", err, p.calls)
				}
			default:
				var elev *ElevationRequired
				if !errors.As(err, &elev) || len(p.calls) != 0 {
					t.Fatalf("unelevated resize: %v, calls=%v", err, p.calls)
				}
			}
			if saved, err := store.Load(); err != nil || saved.Config.Sizing != st.Config.Sizing {
				t.Fatalf("resize changed the saved sizing: %v", err)
			}
		})
	}
}
