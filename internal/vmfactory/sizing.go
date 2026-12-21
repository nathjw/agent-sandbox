// Package vmfactory: base image acquisition, template build, clone creation,
// and sizing.
package vmfactory

import (
	"fmt"
	"math"
	"runtime"
	"strings"
)

// Template baselines (VM defaults).
const (
	TemplateSandboxDiskBytes = 15 << 30 // 15 GiB grow-only baseline
	TemplateGatewayDiskBytes = 8 << 30
	TemplateMemoryBytes      = 2 << 30
	TemplateCPUs             = 2

	// Gateway clone sizing: the gateway needs more than the
	// template-build baseline — ssl_bump minting under parallel restores and
	// the readiness window both starve on 2 vCPU / 2 GiB — but 2 GiB is enough
	// for the Squid/dnsmasq stack (measured), and memory is dynamic on
	// Hyper-V, so the ceiling can double when a restore bursts.
	TemplateGatewayMemoryBytes = 2 << 30
	TemplateGatewayCPUs        = 4

	DefaultWorkspaceDiskSizeBytes = 50 << 30
	DefaultSandboxDiskBytes       = 50 << 30
)

// ParseSize implements the size-string grammar: trailing
// K/M/G/T (case-insensitive) → IEC binary; bare integer = bytes; numeric ≤ 0
// or non-integer → invalid.
func ParseSize(s string) (int64, error) {
	v := strings.TrimSpace(s)
	if v == "" {
		return 0, fmt.Errorf("empty size")
	}
	mult := int64(1)
	last := v[len(v)-1]
	switch last | 0x20 { // lowercase fold for ASCII letters
	case 'k':
		mult, v = 1<<10, v[:len(v)-1]
	case 'm':
		mult, v = 1<<20, v[:len(v)-1]
	case 'g':
		mult, v = 1<<30, v[:len(v)-1]
	case 't':
		mult, v = 1<<40, v[:len(v)-1]
	}
	var n int64
	neg := false
	if strings.HasPrefix(v, "-") {
		neg = true
		v = v[1:]
	}
	if v == "" {
		return 0, fmt.Errorf("size %q is not a number", s)
	}
	for _, c := range v {
		if c < '0' || c > '9' {
			return 0, fmt.Errorf("size %q is not a valid byte count", s)
		}
		// digit-parse overflow: n*10+d must stay in range — a wrap can land
		// back POSITIVE (the n<0 check below would miss it).
		const maxQ = math.MaxInt64 / 10
		if n > maxQ || n == maxQ && int64(c-'0') > math.MaxInt64%10 {
			return 0, fmt.Errorf("size %q overflows", s)
		}
		n = n*10 + int64(c-'0')
	}
	if neg {
		n = -n
	}
	p := n * mult
	// the *mult step can also wrap back POSITIVE (e.g. 9999999999999999T) —
	// the ≤0 gate alone only catches negative wrap. Divide-back detects any
	// wrap direction (exact for non-overflowing products).
	if p/mult != n {
		return 0, fmt.Errorf("size %q overflows", s)
	}
	if p <= 0 {
		return 0, fmt.Errorf("size %q must be > 0", s)
	}
	return p, nil
}

// DefaultSizing is shared by fresh sandbox creation and the desktop form.
func DefaultSizing() Sizing {
	return sizingForHost(runtime.NumCPU(), hostMemoryBytes())
}

func sizingForHost(cpus int, memoryBytes uint64) Sizing {
	const mib, gib = 1 << 20, 1 << 30
	memory := int64(memoryBytes / 2)
	switch {
	case memory >= gib:
		memory = memory / gib * gib
	case memory >= mib:
		// Keep a positive, whole-MiB value for QEMU on small hosts.
		memory = memory / mib * mib
	default:
		memory = 4 << 30
	}
	return Sizing{
		CPUs:               int64(max(1, cpus-1)),
		MemoryBytes:        memory,
		DiskBytes:          DefaultSandboxDiskBytes,
		WorkspaceDiskBytes: DefaultWorkspaceDiskSizeBytes,
	}
}

// ResolveSizing applies saved values over host defaults, then explicit flags.
func ResolveSizing(cpusFlag int64, memFlag, diskFlag string, persisted *Sizing) (Sizing, error) {
	out := DefaultSizing()
	if persisted != nil {
		if persisted.CPUs > 0 {
			out.CPUs = persisted.CPUs
		}
		if persisted.MemoryBytes > 0 {
			out.MemoryBytes = persisted.MemoryBytes
		}
		if persisted.DiskBytes > 0 {
			out.DiskBytes = persisted.DiskBytes
		}
		if persisted.WorkspaceDiskBytes > 0 {
			out.WorkspaceDiskBytes = persisted.WorkspaceDiskBytes
		}
	}
	if cpusFlag > 0 {
		out.CPUs = cpusFlag
	}
	if memFlag != "" {
		n, err := ParseSize(memFlag)
		if err != nil {
			return out, fmt.Errorf("--memory: %w", err)
		}
		out.MemoryBytes = n
	}
	if diskFlag != "" {
		n, err := ParseSize(diskFlag)
		if err != nil {
			return out, fmt.Errorf("--disk: %w", err)
		}
		if n < TemplateSandboxDiskBytes {
			return out, fmt.Errorf("--disk %d bytes (%s) is below the sandbox template disk baseline of %d bytes (15G) — disks are grow-only",
				n, diskFlag, TemplateSandboxDiskBytes)
		}
		out.DiskBytes = n
	}
	return out, nil
}

// ResolveWorkspaceDiskSize resolves --workspace-disk; unparseable falls back
// to the 50 GiB default and never blocks create.
func ResolveWorkspaceDiskSize(flag string) int64 {
	if flag == "" {
		return DefaultWorkspaceDiskSizeBytes
	}
	n, err := ParseSize(flag)
	if err != nil {
		return DefaultWorkspaceDiskSizeBytes
	}
	return n
}

// Sizing mirrors state.config.sizing (kept local to avoid an import cycle
// with internal/state at this layer; the create pipeline converts).
type Sizing struct {
	CPUs               int64
	MemoryBytes        int64
	DiskBytes          int64
	WorkspaceDiskBytes int64
}
