package config

import (
	"strings"
	"testing"
)

// directAllow is the non-HTTP egress surface: IPv4 literal + TCP ports, the
// hypervisor ACL's input. Every rejection is loud and names the entry - a
// silently dropped target would look like a firewall bug in the sandbox.
func TestParseDirectTargetRejections(t *testing.T) {
	cases := []struct {
		in      DirectTarget
		wantSub string
	}{
		{DirectTarget{IP: "", Ports: []int{22}}, "empty ip"},
		{DirectTarget{IP: "nas.lan", Ports: []int{22}}, "not an IP address"},
		{DirectTarget{IP: "192.168.1.0/24", Ports: []int{22}}, "not an IP address"},
		{DirectTarget{IP: "fd00::1", Ports: []int{22}}, "not IPv4"},
		{DirectTarget{IP: "127.0.0.1", Ports: []int{22}}, "not a unicast host address"},
		{DirectTarget{IP: "169.254.1.1", Ports: []int{22}}, "not a unicast host address"},
		{DirectTarget{IP: "224.0.0.1", Ports: []int{22}}, "not a unicast host address"},
		{DirectTarget{IP: "0.0.0.0", Ports: []int{22}}, "not a unicast host address"},
		{DirectTarget{IP: "255.255.255.255", Ports: []int{22}}, "broadcast"},
		{DirectTarget{IP: "10.42.5.2", Ports: []int{22}}, "private sandbox network"},
		{DirectTarget{IP: "192.168.64.1", Ports: []int{22}}, "shared egress network"},
		{DirectTarget{IP: "192.168.1.50"}, "lists no ports"},
		{DirectTarget{IP: "192.168.1.50", Ports: []int{0}}, "out of range"},
		{DirectTarget{IP: "192.168.1.50", Ports: []int{70000}}, "out of range"},
		{DirectTarget{IP: "192.168.1.50", Ports: []int{53}}, "reserved"},
		{DirectTarget{IP: "192.168.1.50", Ports: []int{3128}}, "reserved"},
	}
	for _, tc := range cases {
		_, err := ParseDirectTarget(tc.in)
		if err == nil {
			t.Errorf("%+v: want error containing %q, got nil", tc.in, tc.wantSub)
			continue
		}
		if !strings.Contains(err.Error(), tc.wantSub) {
			t.Errorf("%+v: error %q must contain %q", tc.in, err, tc.wantSub)
		}
	}
}

// Valid targets normalise (ports deduped + sorted, address canonicalised).
func TestParseDirectTargetNormalises(t *testing.T) {
	got, err := ParseDirectTarget(DirectTarget{IP: " 192.168.1.50 ", Ports: []int{2222, 22, 22}})
	if err != nil {
		t.Fatal(err)
	}
	if got.IP != "192.168.1.50" {
		t.Errorf("ip = %q", got.IP)
	}
	if len(got.Ports) != 2 || got.Ports[0] != 22 || got.Ports[1] != 2222 {
		t.Errorf("ports = %v, want [22 2222]", got.Ports)
	}
}

// Duplicate IPs merge their port sets; the result is sorted by IP then port
// (deterministic = the re-apply gate's input).
func TestValidateDirectAllowMergesAndSorts(t *testing.T) {
	got, err := ValidateDirectAllow([]DirectTarget{
		{IP: "192.168.1.51", Ports: []int{22}},
		{IP: "192.168.1.50", Ports: []int{2222}},
		{IP: "192.168.1.50", Ports: []int{22, 2222}},
		{IP: "192.168.1.9", Ports: []int{23}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("targets = %+v, want 3 merged IPs", got)
	}
	// numeric order: .9 before .50 before .51
	if got[0].IP != "192.168.1.9" || got[1].IP != "192.168.1.50" || got[2].IP != "192.168.1.51" {
		t.Errorf("ip order = %s,%s,%s", got[0].IP, got[1].IP, got[2].IP)
	}
	if p := got[1].Ports; len(p) != 2 || p[0] != 22 || p[1] != 2222 {
		t.Errorf("merged ports = %v, want [22 2222]", p)
	}
	// flattening pairs every port with its own IP
	rules := DirectRules(got)
	if len(rules) != 4 {
		t.Fatalf("rules = %+v, want 4", rules)
	}
	if rules[0].IP != "192.168.1.9" || rules[0].Port != 23 {
		t.Errorf("first rule = %+v", rules[0])
	}
	if rules[1].IP != "192.168.1.50" || rules[1].Port != 22 || rules[2].Port != 2222 {
		t.Errorf("merged ip rules = %+v", rules[1:3])
	}
}

// Empty profile section → empty (never nil) so the state snapshot and the
// re-apply comparator see a stable shape.
func TestValidateDirectAllowEmpty(t *testing.T) {
	got, err := ValidateDirectAllow(nil)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || len(got) != 0 {
		t.Errorf("empty = %#v, want non-nil empty", got)
	}
}

// The profile loader wires directAllow through validation (a bad entry fails
// the whole load, naming the profile and the entry).
func TestLoadProfileDirectAllow(t *testing.T) {
	root := t.TempDir()
	writeProfile(t, root, "d", `{"directAllow":[{"ip":"192.168.1.50","ports":[22,2222]}]}`, "")
	p, err := Load(root, "d")
	if err != nil {
		t.Fatal(err)
	}
	if len(p.DirectAllow) != 1 || p.DirectAllow[0].IP != "192.168.1.50" || len(p.DirectAllow[0].Ports) != 2 {
		t.Errorf("directAllow = %+v", p.DirectAllow)
	}
	if got := p.DirectAllow[0].PortsList(); got != "22,2222" {
		t.Errorf("PortsList = %q", got)
	}

	writeProfile(t, root, "bad", `{"directAllow":[{"ip":"10.42.5.2","ports":[22]}]}`, "")
	if _, err := Load(root, "bad"); err == nil || !strings.Contains(err.Error(), "private sandbox network") {
		t.Errorf("bad directAllow must fail the load loudly: %v", err)
	}

	// absent section → empty slice
	writeProfile(t, root, "none", `{}`, "")
	p, err = Load(root, "none")
	if err != nil {
		t.Fatal(err)
	}
	if p.DirectAllow == nil || len(p.DirectAllow) != 0 {
		t.Errorf("absent directAllow = %#v, want non-nil empty", p.DirectAllow)
	}
}
