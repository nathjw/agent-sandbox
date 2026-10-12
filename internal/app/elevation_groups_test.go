// Elevation-matrix tests for the pure membership core (isLibvirtMember):
// the group→name LOOKUP is injected, so the libvirt-group grant, its
// failure modes and the error-tolerance rule are testable from any host
// (the linux-tagged elevatedToken wiring calls this with os/user).
package app

import (
	"errors"
	"testing"
)

func lookupFor(names map[string]string) func(string) (string, error) {
	return func(gid string) (string, error) {
		if name, ok := names[gid]; ok {
			return name, nil
		}
		return "", errors.New("unknown group id: " + gid)
	}
}

func TestIsLibvirtMember(t *testing.T) {
	lookup := lookupFor(map[string]string{
		"1000": "nathan",
		"1001": "docker",
		"998":  "libvirt",
		"1002": "LibVirt", // wrong case is NOT the group
	})
	cases := []struct {
		name string
		gids []string
		want bool
	}{
		{"member via supplementary group", []string{"1000", "998"}, true},
		{"member as the only group", []string{"998"}, true},
		{"primary gid counts too", []string{"998", "1000"}, true},
		{"not a member", []string{"1000", "1001"}, false},
		{"no groups", nil, false},
		{"all lookups fail", []string{"2000", "2001"}, false},
		{"wrong case is not a match", []string{"1002"}, false},
		{"empty gid string", []string{""}, false},
	}
	for _, c := range cases {
		if got := isLibvirtMember(c.gids, lookup); got != c.want {
			t.Errorf("%s: isLibvirtMember = %v, want %v", c.name, got, c.want)
		}
	}
}

// One unresolvable/broken gid must not mask a good one (a deleted group in
// /etc/group must not strip the user's elevation).
func TestIsLibvirtMemberToleratesLookupErrors(t *testing.T) {
	lookup := func(gid string) (string, error) {
		if gid == "998" {
			return "libvirt", nil
		}
		return "", errors.New("record unwritable")
	}
	if !isLibvirtMember([]string{"5", "998", "7"}, lookup) {
		t.Error("a broken lookup before/after the libvirt gid must not mask membership")
	}
	if isLibvirtMember([]string{"5", "7"}, lookup) {
		t.Error("no libvirt gid → false")
	}
}

// The group name constant is exactly what install.sh creates (plan §6) —
// pinned so a rename cannot silently break the elevation grant.
func TestLibvirtGroupName(t *testing.T) {
	if libvirtGroupName != "libvirt" {
		t.Errorf("libvirtGroupName = %q, want \"libvirt\"", libvirtGroupName)
	}
}
