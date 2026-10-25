package create

import (
	"context"
	"testing"
)

// The firewall step must render the profile's direct targets: they are the
// ONLY path to a non-HTTP endpoint (SSH and friends), so a dropped pair
// silently restores the proxy-only posture. The manifest is the transport
// (same shape as hostServices), flattened one row per (ip, port).
func TestFirewallStepRendersDirectRules(t *testing.T) {
	f := &fakeDeps{}
	c := &Context{
		Hyperv: &fakeHyperv{f},
		Input: Input{Profile: &ProfileManifest{
			Name: "lan",
			DirectAllow: []DirectTargetRef{
				{IP: "192.168.1.50", Ports: []int{22, 2222}},
				{IP: "192.168.1.51", Ports: []int{22}},
			},
			HostServices: []HostServiceRef{{Name: "litellm", Port: 4000}},
		}},
	}
	// the network step is what stamps the snapshots onto the context
	c.HostServices = c.Input.Profile.HostServices
	c.directRules = flattenDirectTargets(c.Input.Profile.DirectAllow)

	if err := stepFirewall(context.Background(), c); err != nil {
		t.Fatalf("stepFirewall: %v", err)
	}
	want := []string{
		"firewall-direct:192.168.1.50:22",
		"firewall-direct:192.168.1.50:2222",
		"firewall-direct:192.168.1.51:22",
		"firewall",
	}
	if len(f.calls) != len(want) {
		t.Fatalf("calls = %v, want %v", f.calls, want)
	}
	for i := range want {
		if f.calls[i] != want[i] {
			t.Errorf("call %d = %q, want %q (full: %v)", i, f.calls[i], want[i], f.calls)
		}
	}
}

// No direct targets → no direct calls (the proxy-only posture is the default,
// and an empty rule must never reach the script as a phantom entry).
func TestFirewallStepNoDirectRules(t *testing.T) {
	f := &fakeDeps{}
	c := &Context{
		Hyperv: &fakeHyperv{f},
		Input:  Input{Profile: &ProfileManifest{Name: "default"}},
	}
	c.directRules = flattenDirectTargets(c.Input.Profile.DirectAllow)
	if err := stepFirewall(context.Background(), c); err != nil {
		t.Fatalf("stepFirewall: %v", err)
	}
	if len(f.calls) != 1 || f.calls[0] != "firewall" {
		t.Errorf("calls = %v, want just the firewall apply", f.calls)
	}
}
