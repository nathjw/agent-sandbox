package vmfactory

import (
	"strings"
	"testing"
)

// Size-string grammar (§22): K/M/G/T/bare/≤0/invalid.
func TestParseSize(t *testing.T) {
	cases := []struct {
		in   string
		want int64
		ok   bool
	}{
		{"16G", 16 << 30, true},
		{"16g", 16 << 30, true},
		{"512M", 512 << 20, true},
		{"2K", 1 << 10 * 2, true},
		{"1T", 1 << 40, true},
		{"8T", 8 << 40, true},
		{"9223372036854775807", 1<<63 - 1, true},
		{"1073741824", 1 << 30, true},
		{"0", 0, false},
		{"-5G", 0, false},
		{"abc", 0, false},
		{"1.5G", 0, false}, // non-integer invalid (§constants)
		{"", 0, false},
		{"G", 0, false},
		// overflow must be rejected in BOTH wrap directions: the digit parse
		// can wrap back POSITIVE ("20246833620000000000"), and so can the
		// *mult step ("9999999999999999T").
		{"9999999999999999T", 0, false},
		{"9223372036854776K", 0, false},
		{"99999999999999999999999", 0, false},
		{"20246833620000000000", 0, false},
	}
	for _, c := range cases {
		got, err := ParseSize(c.in)
		if c.ok && (err != nil || got != c.want) {
			t.Errorf("ParseSize(%q) = %d, %v; want %d", c.in, got, err, c.want)
		}
		if !c.ok && err == nil {
			t.Errorf("ParseSize(%q) = %d; expected error", c.in, got)
		}
	}
}

// Shrink detection vs the 15G template baseline (§constants/§03).
func TestResolveSizingShrinkRefused(t *testing.T) {
	_, err := ResolveSizing(0, "", "10G", nil)
	if err == nil || !strings.Contains(err.Error(), "grow-only") {
		t.Errorf("shrink below 15G: %v", err)
	}
	if !strings.Contains(err.Error(), "15") {
		t.Errorf("error must carry both values: %v", err)
	}
}

func TestResolveSizingDefaultsAndFlags(t *testing.T) {
	s, err := ResolveSizing(0, "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if s.CPUs != DefaultSandboxCPUs || s.MemoryBytes != DefaultSandboxMemoryBytes || s.DiskBytes != DefaultSandboxDiskBytes {
		t.Errorf("defaults: %+v", s)
	}
	// persisted wins when flags absent
	p := &Sizing{CPUs: 4, MemoryBytes: 4 << 30, DiskBytes: 20 << 30, WorkspaceDiskBytes: 30 << 30}
	s, err = ResolveSizing(0, "", "", p)
	if err != nil {
		t.Fatal(err)
	}
	if s != *p {
		t.Errorf("persisted reuse: %+v", s)
	}
	// explicit flags override persisted
	s, err = ResolveSizing(12, "8G", "60G", p)
	if err != nil {
		t.Fatal(err)
	}
	if s.CPUs != 12 || s.MemoryBytes != 8<<30 || s.DiskBytes != 60<<30 {
		t.Errorf("flag override: %+v", s)
	}
	// workspace disk default
	if s.WorkspaceDiskBytes != 30<<30 {
		t.Errorf("persisted workspace disk lost: %+v", s)
	}
}

func TestResolveWorkspaceDiskFallback(t *testing.T) {
	if got := ResolveWorkspaceDiskSize(""); got != DefaultWorkspaceDiskSizeBytes {
		t.Errorf("empty: %d", got)
	}
	if got := ResolveWorkspaceDiskSize("30G"); got != 30<<30 {
		t.Errorf("30G: %d", got)
	}
	// unparseable falls back to 50G, never blocks create (§constants)
	if got := ResolveWorkspaceDiskSize("garbage"); got != DefaultWorkspaceDiskSizeBytes {
		t.Errorf("garbage: %d", got)
	}
}
