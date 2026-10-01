package smbmount

import (
	"strings"
	"testing"
)

func TestNewSMBPassword(t *testing.T) {
	pw := NewSMBPassword()
	if len(pw) != 24 {
		t.Fatalf("len = %d", len(pw))
	}
	for _, r := range pw {
		if !strings.ContainsRune(smbPasswordCharset, r) {
			t.Fatalf("charset violation: %q", pw)
		}
	}
	if NewSMBPassword() == NewSMBPassword() {
		t.Error("two generations must differ")
	}
}

func TestHighestFreeDrive(t *testing.T) {
	taken := map[string]bool{}
	got := HighestFreeDrive(func(l string) bool { return taken[l] })
	if got != "Z:" {
		t.Errorf("first free = %s", got)
	}
	taken["Z:"] = true
	taken["Y:"] = true
	if got := HighestFreeDrive(func(l string) bool { return taken[l] }); got != "X:" {
		t.Errorf("after ZY taken = %s", got)
	}
	all := map[string]bool{}
	for c := byte('Z'); c >= 'D'; c-- {
		all[string(rune(c))+":"] = true
	}
	if got := HighestFreeDrive(func(l string) bool { return all[l] }); got != "" {
		t.Errorf("exhausted = %q", got)
	}
}

func TestNormalizeDrive(t *testing.T) {
	cases := map[string]string{
		"":     "",
		"x":    "X:",
		"X:":   "X:",
		`x:\`:  "X:",
		"y/":   "Y:",
		" e: ": "E:",
	}
	for in, want := range cases {
		if got := NormalizeDrive(in); got != want {
			t.Errorf("NormalizeDrive(%q) = %q, want %q", in, got, want)
		}
	}
}
