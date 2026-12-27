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
	"asb/internal/gateway"
	"asb/internal/secrets"
	"asb/internal/state"
)

// The gateway can have a new HTTP include and old DNS after a failed refresh.
type publisherGateway struct {
	refreshGateway
	t         *testing.T
	store     *state.Store
	http, dns string
	fail      error
	swaps     []string
}

func (g *publisherGateway) verifyPending() {
	g.t.Helper()
	st, err := g.store.Load()
	if err != nil || !st.Refresh.PublisherPolicyPending || st.Refresh.AllowlistHash != "" {
		g.t.Fatalf("swap without durable pending state: %v", err)
	}
}

func (g *publisherGateway) withCurrentSecretInclude(_ string, f func(string) error) error {
	return f("")
}

func (g *publisherGateway) swapSecretInclude(context.Context, string) error {
	g.verifyPending()
	return nil
}

func (g *publisherGateway) PushAllowlistInclude(_ context.Context, body string) error {
	g.verifyPending()
	g.swaps = append(g.swaps, "http")
	g.http = body
	return nil
}

func (g *publisherGateway) PushDNSAllowlist(_ context.Context, body string) error {
	g.verifyPending()
	g.swaps = append(g.swaps, "dns")
	if g.fail != nil {
		return g.fail
	}
	g.dns = body
	return nil
}

func TestInterruptedPublisherRefreshRequiresExplicitRepair(t *testing.T) {
	for _, tc := range []struct {
		name       string
		old, added int
		joint      bool
	}{
		{"add relay", 1, 2, false},
		{"joint secret and HTTP swap", 1, 2, true},
		{"first publisher grant", 0, 1, true},
		{"remove all", 1, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := startFixture(t, "sbx")
			provider := &policyStartProvider{}
			flow := startFlow(env, provider)
			store := state.NewStore(env.SandboxDir("sbx"))
			load := func() *state.State {
				s, err := store.Load()
				if err != nil {
					t.Fatal(err)
				}
				return s
			}
			relays := []string{"derp1a.tailscale.com", "derp2b.tailscale.com"}
			profile := func(count int) *config.Profile {
				var hosts []string
				if count > 0 {
					hosts = append(hosts, "controlplane.tailscale.com:443")
				}
				for _, r := range relays[:count] {
					hosts = append(hosts, r+":443")
				}
				return &config.Profile{TailscaleRelays: relays[:count], NetworkAllow: map[string][]string{"ts": hosts}}
			}
			original := profile(tc.old)
			entries, err := config.EffectiveAllowlist(original, "")
			if err != nil {
				t.Fatal(err)
			}
			http, err := gateway.RenderHTTPPolicy(entries, nil, original.TailscaleRelays)
			if err != nil {
				t.Fatal(err)
			}
			dns, err := gateway.RenderDNSAllowlist(entries)
			if err != nil {
				t.Fatal(err)
			}
			initial := load()
			initial.TailscaleRelays = original.TailscaleRelays
			initial.Refresh.AllowedHosts = entries
			initial.Refresh.AllowlistHash = state.AllowlistHash(http, dns)
			if !tc.joint {
				initial.Security.SecretsHash = secrets.ResolvedHash(nil)
			}
			if err := store.Save(initial); err != nil {
				t.Fatal(err)
			}
			gw := &publisherGateway{t: t, store: store, http: http, dns: dns, fail: errors.New("DNS swap failed")}
			err = flow.warmRefresh(t.Context(), load(), profile(tc.added), oauthProviders{}, gw)
			if !errors.Is(err, gw.fail) || gw.http == http || gw.dns != dns {
				t.Fatalf("expected interrupted HTTP/DNS update: %v, swaps=%v", err, gw.swaps)
			}
			if err := store.Save(initial); err == nil {
				t.Error("stale writer clears pending state")
			}
			pending := load()
			if err := flow.checkStartPolicy(t.Context(), pending, original); err == nil || !strings.Contains(err.Error(), "incomplete") || len(provider.calls) > 0 {
				t.Fatalf("rollback allows start before repair: %v, calls=%v", err, provider.calls)
			}
			gw.swaps = nil
			gw.fail = nil
			if err := flow.warmRefresh(t.Context(), pending, original, oauthProviders{}, gw); err != nil {
				t.Fatal(err)
			}
			after := load()
			if !slices.Equal(gw.swaps, []string{"http", "dns"}) || gw.http != http || gw.dns != dns || after.Refresh.PublisherPolicyPending || after.Refresh.AllowlistHash != initial.Refresh.AllowlistHash {
				t.Fatalf("repair incomplete, swaps=%v pending=%t", gw.swaps, after.Refresh.PublisherPolicyPending)
			}
			if err := flow.checkStartPolicy(t.Context(), after, original); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestPublisherPendingSurvivesFinalSaveFailure(t *testing.T) {
	env := startFixture(t, "sbx")
	store := state.NewStore(env.SandboxDir("sbx"))
	st, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	release, err := store.BeginPublisherRefresh(t.Context(), st)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	st.Refresh.AllowlistHash = "new"
	if err := os.Mkdir(filepath.Join(env.SandboxDir("sbx"), "state.json.tmp"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := store.FinishPublisherRefresh(st); err == nil {
		t.Fatal("expected final save failure")
	}
	if saved, err := store.Load(); err != nil || !saved.Refresh.PublisherPolicyPending || !st.Refresh.PublisherPolicyPending {
		t.Fatalf("save failure clears pending marker: %v", err)
	}
}

func TestCompletedPublisherRefreshRejectsStaleWriters(t *testing.T) {
	env := startFixture(t, "sbx")
	store := state.NewStore(env.SandboxDir("sbx"))
	load := func() *state.State {
		st, err := store.Load()
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	st := load()
	st.TailscaleRelays = []string{"derp1a.tailscale.com"}
	st.Refresh.AllowedHosts = []string{"controlplane.tailscale.com:443", "derp1a.tailscale.com:443"}
	st.Refresh.AllowlistHash = "old"
	if err := store.Save(st); err != nil {
		t.Fatal(err)
	}
	stale, current := load(), load()
	release, err := store.BeginPublisherRefresh(t.Context(), current)
	if err != nil {
		t.Fatal(err)
	}
	current.TailscaleRelays = append(current.TailscaleRelays, "derp2b.tailscale.com")
	current.Refresh.AllowedHosts = append(current.Refresh.AllowedHosts, "derp2b.tailscale.com:443")
	current.Refresh.AllowlistHash = "new"
	err = store.FinishPublisherRefresh(current)
	release()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Save(stale); err == nil {
		t.Error("saved snapshot from before completed refresh")
	}
	saved := load()
	if !slices.Equal(saved.TailscaleRelays, current.TailscaleRelays) || !slices.Equal(saved.Refresh.AllowedHosts, current.Refresh.AllowedHosts) || saved.Refresh.AllowlistHash != "new" || saved.Refresh.PublisherPolicyPending {
		t.Error("stale save restored previous inventory or hash")
	}
	old := &config.Profile{TailscaleRelays: stale.TailscaleRelays, NetworkAllow: map[string][]string{"publisher": stale.Refresh.AllowedHosts}}
	if checkPublisherPolicy(saved, old) == nil {
		t.Error("profile rollback allows a start under a different live policy")
	}
	if unlock, err := store.BeginPublisherRefresh(t.Context(), stale); err == nil {
		unlock()
		t.Error("stale writer can start another deployment")
	}
	saved.Config.Sizing.CPUs = 4
	if err := store.Save(saved); err != nil {
		t.Errorf("fresh unrelated save: %v", err)
	}
}
