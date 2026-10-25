package app

import (
	"testing"

	"asb/internal/config"
	"asb/internal/state"
)

// sameDirectRules is the direct-egress half of the warm-run pre-check
// comparator: order-insensitive ip+port equality. A false NEGATIVE would
// skip a needed firewall re-apply (the sandbox silently keeps the old
// policy); a false POSITIVE only costs one re-apply.
func TestSameDirectRules(t *testing.T) {
	a := []state.DirectRule{{IP: "192.168.1.50", Port: 22}, {IP: "192.168.1.51", Port: 23}}
	if !sameDirectRules(a, a) {
		t.Error("identical sets differ")
	}
	if !sameDirectRules(a, []state.DirectRule{{IP: "192.168.1.51", Port: 23}, {IP: "192.168.1.50", Port: 22}}) {
		t.Error("order sensitivity")
	}
	if sameDirectRules(a, []state.DirectRule{{IP: "192.168.1.50", Port: 22}}) {
		t.Error("length mismatch accepted")
	}
	if sameDirectRules(a, []state.DirectRule{{IP: "192.168.1.50", Port: 22}, {IP: "192.168.1.51", Port: 22}}) {
		t.Error("port change accepted")
	}
	if sameDirectRules(a, []state.DirectRule{{IP: "192.168.1.50", Port: 22}, {IP: "192.168.1.52", Port: 23}}) {
		t.Error("ip change accepted")
	}
	if !sameDirectRules(nil, []state.DirectRule{}) {
		t.Error("nil vs empty differ")
	}
}

// directRulesSnapshot flattens targets into the persisted shape: one row per
// (ip, port) pair, so a port added to an existing target is a visible delta.
func TestDirectRulesSnapshot(t *testing.T) {
	got := directRulesSnapshot([]config.DirectTarget{
		{IP: "192.168.1.50", Ports: []int{22, 2222}},
		{IP: "192.168.1.51", Ports: []int{22}},
	})
	want := []state.DirectRule{
		{IP: "192.168.1.50", Port: 22},
		{IP: "192.168.1.50", Port: 2222},
		{IP: "192.168.1.51", Port: 22},
	}
	if len(got) != len(want) {
		t.Fatalf("snapshot = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("snapshot[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
	if got := directRulesSnapshot(nil); got == nil || len(got) != 0 {
		t.Errorf("empty profile = %#v, want non-nil empty", got)
	}
}

// The re-apply spec must carry the persisted direct set verbatim: the
// create-time and warm-run paths render the same policy (a drop here would
// silently revert to the proxy-only posture on the first `asb run`).
func TestEgressSpecForReapplyCarriesDirectRules(t *testing.T) {
	st := &state.State{
		VMS: &state.VMS{Gateway: state.VMRef{IP: "10.42.5.2"}, VSwitch: "asb-net-x", CIDROctet: 5},
		DirectRules: []state.DirectRule{
			{IP: "192.168.1.50", Port: 22},
			{IP: "192.168.1.50", Port: 2222},
		},
	}
	spec := egressSpecForReapply(st, []int{4000}, st.DirectRules)
	if len(spec.DirectRules) != 2 {
		t.Fatalf("DirectRules = %+v, want 2", spec.DirectRules)
	}
	if spec.DirectRules[0].IP != "192.168.1.50" || spec.DirectRules[0].Port != 22 ||
		spec.DirectRules[1].Port != 2222 {
		t.Errorf("DirectRules = %+v", spec.DirectRules)
	}
}
