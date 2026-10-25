package app

import (
	"context"
	"strings"
	"testing"

	"asb/internal/config"
	"asb/internal/state"
)

// A nested sandbox cannot reach direct targets: its only path out is its own
// gateway, which chains to the outer proxy. The outer sandbox's private NIC
// admits only that proxy and DNS, so the flow would die two layers up with no
// in-guest diagnostic. The create path refuses up front instead.
func TestValidateDirectEgressPlacement(t *testing.T) {
	lan := &config.Profile{Name: "lan", DirectAllow: []config.DirectTarget{{IP: "192.168.1.50", Ports: []int{22}}}}
	proxyOnly := &config.Profile{Name: "default"}

	if err := validateDirectEgressPlacement(false, lan); err != nil {
		t.Errorf("host-level sandbox with directAllow must be allowed: %v", err)
	}
	if err := validateDirectEgressPlacement(true, proxyOnly); err != nil {
		t.Errorf("nested sandbox with a proxy-only profile must be allowed: %v", err)
	}
	if err := validateDirectEgressPlacement(true, nil); err != nil {
		t.Errorf("nil profile must be allowed: %v", err)
	}
	err := validateDirectEgressPlacement(true, lan)
	if err == nil {
		t.Fatal("nested + directAllow must fail loudly")
	}
	for _, want := range []string{"directAllow", "nested", "proxy", `"lan"`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q must name %q", err, want)
		}
	}
}

// The refusal happens before any state is written or any provider is touched
// (Run's guard is the first statement), so a refused create leaves nothing
// behind to clean up.
func TestCreateRefusesNestedWithDirectAllowBeforeAnyWork(t *testing.T) {
	o := &CreateOrchestrator{Env: &Env{StateRoot: t.TempDir()}, adoptingOctet: -1}
	_, err := o.Run(context.Background(), &CreateInput{
		ID:     "nested-demo",
		Nested: true,
		Profile: &config.Profile{Name: "lan", DirectAllow: []config.DirectTarget{
			{IP: "192.168.1.50", Ports: []int{22}},
		}},
	})
	if err == nil {
		t.Fatal("nested + directAllow must fail loudly")
	}
	if !strings.Contains(err.Error(), "directAllow") {
		t.Errorf("error = %v", err)
	}
	if st, lerr := state.NewStore(o.Env.SandboxDir("nested-demo")).Load(); lerr == nil && st != nil {
		t.Errorf("refused create must not persist state, got %+v", st)
	}
}
