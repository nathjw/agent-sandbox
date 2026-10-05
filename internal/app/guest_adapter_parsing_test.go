package app

import (
	"testing"

	"asb/internal/config"
	"asb/internal/state"
)

// F-2 seam: GuestAdapter.WaitCloudInit's pure status parsing — the §22 gap
// (every e2e bug lived in this layer; the pure parts are testable at zero
// Hyper-V cost).
func TestParseStatusMarker(t *testing.T) {
	cases := []struct {
		in   string
		want int
	}{
		{"STATUS_MARKER_0", 0},
		{"out\nSTATUS_MARKER_2\nmore", 2},
		{"noise STATUS_MARKER_10 x", 10},
		{"no marker here", -1},
		{"STATUS_MARKER_", -1},
	}
	for _, c := range cases {
		if got := parseStatusMarker(c.in); got != c.want {
			t.Errorf("parseStatusMarker(%q) = %d, want %d", c.in, got, c.want)
		}
	}
}

func TestStatusState(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"status: done", "done"},
		{"extended_status: done", "done"},
		{"status: error", "error"},
		{"extended_status: degraded done", "degraded"},
		{"status: running\n...", "running"},
		{"", "running"},
	}
	for _, c := range cases {
		if got := statusState(c.in); got != c.want {
			t.Errorf("statusState(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// F-2 seam: helpers.sameServices (the §11 step 2.5 pre-check comparator) —
// order-insensitive name+port equality.
func TestSameServices(t *testing.T) {
	a := []state.HostService{{Name: "litellm", Port: 4000}, {Name: "sink", Port: 8000}}
	if !sameServices(a, a) {
		t.Error("identical sets differ")
	}
	if !sameServices(a, []state.HostService{{Name: "sink", Port: 8000}, {Name: "litellm", Port: 4000}}) {
		t.Error("order sensitivity")
	}
	if sameServices(a, []state.HostService{{Name: "litellm", Port: 4000}}) {
		t.Error("length mismatch accepted")
	}
	if sameServices(a, []state.HostService{{Name: "litellm", Port: 4001}, {Name: "sink", Port: 8000}}) {
		t.Error("port change accepted")
	}
	if !sameServices(nil, []state.HostService{}) {
		t.Error("nil vs empty differ")
	}
}

// F-2 seam: resolveHostServices maps the profile shape to the state shape.
func TestResolveHostServices(t *testing.T) {
	p := &config.Profile{HostServices: []config.HostService{{Name: "litellm", Port: 4000}, {Name: "sink", Port: 8000}}}
	got := resolveHostServices(p)
	if len(got) != 2 || got[0].Name != "litellm" || got[0].Port != 4000 || got[1].Name != "sink" || got[1].Port != 8000 {
		t.Errorf("resolveHostServices = %+v", got)
	}
	if got := resolveHostServices(&config.Profile{}); len(got) != 0 {
		t.Errorf("empty profile: %+v", got)
	}
}
