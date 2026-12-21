package vmfactory

import (
	"runtime"
	"strings"
	"testing"
)

// Size-string grammar: K/M/G/T/bare/≤0/invalid.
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
		{"1.5G", 0, false}, // non-integer invalid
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

// Shrink detection vs the 15G template baseline (grow-only).
func TestResolveSizingShrinkRefused(t *testing.T) {
	_, err := ResolveSizing(0, "", "10G", nil)
	if err == nil || !strings.Contains(err.Error(), "grow-only") {
		t.Errorf("shrink below 15G: %v", err)
	}
	if !strings.Contains(err.Error(), "15") {
		t.Errorf("error must carry both values: %v", err)
	}
}

func TestSizingForHost(t *testing.T) {
	for _, tc := range []struct {
		cpus                 int
		ram                  uint64
		wantCPUs, wantMemory int64
	}{
		{12, 32 << 30, 11, 16 << 30},
		{20, 64900 << 20, 19, 31 << 30},
		{8, 15 << 30, 7, 7 << 30},
		{2, (8193 << 20) + 4096, 1, 4096 << 20},
		{1, 4 << 30, 1, 2 << 30},
		{2, (2 << 30) - 1, 1, 1023 << 20},
		{6, 0, 5, 4 << 30},
	} {
		got := sizingForHost(tc.cpus, tc.ram)
		if got.CPUs != tc.wantCPUs || got.MemoryBytes != tc.wantMemory ||
			got.DiskBytes != 50<<30 || got.WorkspaceDiskBytes != 50<<30 {
			t.Errorf("host %d CPUs, %d bytes: %+v", tc.cpus, tc.ram, got)
		}
	}
}

func TestResolveSizingDefaultsAndFlags(t *testing.T) {
	total := hostMemoryBytes()
	if total == 0 {
		t.Fatal("host physical memory probe failed")
	}
	s, err := ResolveSizing(0, "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if s != sizingForHost(runtime.NumCPU(), total) {
		t.Errorf("defaults: %+v", s)
	}
	partial, err := ResolveSizing(3, "", "", nil)
	if err != nil || partial.CPUs != 3 || partial.MemoryBytes != s.MemoryBytes {
		t.Fatalf("CPU override changed host memory default: %+v, %v", partial, err)
	}
	// persisted wins when flags absent
	p := &Sizing{CPUs: 4, MemoryBytes: 4608 << 20, DiskBytes: 20 << 30, WorkspaceDiskBytes: 30 << 30}
	s, err = ResolveSizing(0, "", "", p)
	if err != nil {
		t.Fatal(err)
	}
	if s != *p {
		t.Errorf("persisted reuse: %+v", s)
	}
	// explicit flags override persisted
	s, err = ResolveSizing(12, "7680M", "60G", p)
	if err != nil {
		t.Fatal(err)
	}
	if s.CPUs != 12 || s.MemoryBytes != 7680<<20 || s.DiskBytes != 60<<30 {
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
	// unparseable falls back to 50G, never blocks create
	if got := ResolveWorkspaceDiskSize("garbage"); got != DefaultWorkspaceDiskSizeBytes {
		t.Errorf("garbage: %d", got)
	}
}

// The gateway's memory baseline is 2 GiB: the Squid/dnsmasq stack fits (and
// memory is dynamic on Hyper-V, so a burst can double). Pinned so a future
// change is a conscious one — the gateway's sizing is what a host budgets for.
func TestGatewayMemoryBaseline(t *testing.T) {
	if TemplateGatewayMemoryBytes != 2<<30 {
		t.Errorf("TemplateGatewayMemoryBytes = %d, want 2 GiB", TemplateGatewayMemoryBytes)
	}
	if TemplateGatewayCPUs != 4 {
		t.Errorf("TemplateGatewayCPUs = %d, want 4 (unchanged)", TemplateGatewayCPUs)
	}
}
