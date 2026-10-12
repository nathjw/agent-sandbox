// Disk operations (P1): the per-clone Get-VHD reads, the template-parent
// guard, and the qemu-img base-disk conversion that used to live as inline
// PowerShell / host exec in vmfactory.
package hyperv

import (
	"context"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"asb/internal/virt"
)

// PrepareBaseDisk converts a downloaded source image into the backend's base
// disk format at dst (Hyper-V: qcow2 → dynamic VHDX via qemu-img convert
// -O vhdx -o subformat=dynamic, then the fsutil sparse flag). CONTRACT:
// conversion ONLY — the download + SHA256 verify of the source stays with
// the caller (network is provider-neutral, plan §3.2); the caller also owns
// promoting dst into place (the .tmp→rename discipline).
//
// Progress lines (throttled qemu-img percent frames + the sparse-flag
// verdict) go to Service.Status when wired; silent otherwise.
func (s *Service) PrepareBaseDisk(ctx context.Context, src, dst string) error {
	status := s.statusSink()
	if err := convertQcow2ToVhdx(ctx, src, dst, status); err != nil {
		return err
	}
	setSparseFlag(dst, status)
	return nil
}

func (s *Service) statusSink() func(string) {
	if s.Status == nil {
		return func(string) {}
	}
	return s.Status
}

// convertQcow2ToVhdx runs qemu-img convert (§vm-factory): qcow2 → dynamic
// VHDX. The -p progress output ((NN.NN/100%) \r-frames) is forwarded through
// status as throttled percent lines; stderr errors keep the last frame.
func convertQcow2ToVhdx(ctx context.Context, src, dst string, status func(string)) error {
	exe, err := exec.LookPath("qemu-img")
	if err != nil {
		return fmt.Errorf("qemu-img not found on PATH — install QEMU (e.g. 'winget install SoftwareFreedomConservancy.QEMU' or 'choco install qemu'), reopen the shell, and re-run; it is a one-time host prerequisite (§vm-factory)")
	}
	cmd := exec.CommandContext(ctx, exe,
		"convert", "-p", "-f", "qcow2", "-O", "vhdx", "-o", "subformat=dynamic", src, dst)
	// -p progress and errors both land on stderr; forward \r-frames as
	// throttled status lines ((42.00/100%) → "converting 42%").
	cmd.Stderr = &progressWriter{status: status, throttle: 2 * time.Second}
	if err := cmd.Run(); err != nil {
		tail.mu.Lock()
		last := tail.val
		tail.mu.Unlock()
		return fmt.Errorf("%w: %s", err, lastProgressLine(last))
	}
	return nil
}

// progressWriter tees qemu-img stderr: \r-separated percent frames are
// forwarded to status (throttled); everything else + the last frame is kept
// for error reporting.
type progressWriter struct {
	status   func(string)
	throttle time.Duration
	buf      strings.Builder // current \r-frame accumulator
	last     string          // last forwarded percent frame
	lastEmit time.Time
	mu       sync.Mutex
}

// tail is the last progress frame of the most recent convert (error context).
var tail struct {
	mu  sync.Mutex
	val string
}

func (w *progressWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf.Write(p)
	s := w.buf.String()
	w.buf.Reset()
	// qemu-img -p emits "(NN.NN/100%)\r" frames; errors arrive with \n.
	for _, seg := range strings.FieldsFunc(s, func(r rune) bool { return r == '\r' || r == '\n' }) {
		seg = strings.TrimSpace(seg)
		if seg == "" {
			continue
		}
		if strings.Contains(seg, "/100%)") {
			tail.mu.Lock()
			tail.val = seg
			tail.mu.Unlock()
			if time.Since(w.lastEmit) >= w.throttle && seg != w.last {
				w.last = seg
				w.lastEmit = time.Now()
				w.status("converting " + seg)
			}
			continue
		}
		// non-progress stderr (warnings/errors): pass through once
		w.status(seg)
	}
	return len(p), nil
}

// lastProgressLine returns the last non-empty segment of \r-separated
// qemu-img progress output.
func lastProgressLine(s string) string {
	out := ""
	for _, seg := range strings.FieldsFunc(s, func(r rune) bool { return r == '\r' || r == '\n' }) {
		if strings.TrimSpace(seg) != "" {
			out = seg
		}
	}
	return strings.TrimSpace(out)
}

// setSparseFlag marks the VHDX sparse (the base image's allocated clusters are
// tiny relative to its virtual size). Best-effort: fsutil needs elevation and
// the trailing-0 syntax is build-dependent — try both, never fatal.
func setSparseFlag(path string, status func(string)) {
	for _, args := range [][]string{
		{"sparse", "setflag", path, "0"},
		{"sparse", "setflag", path},
	} {
		if err := exec.Command("fsutil", args...).Run(); err == nil {
			status("sparse flag set")
			return
		}
	}
	status("sparse flag not set (non-fatal)")
}

// DiskInfo returns VirtualSize + Parent for each queried path in ONE pwsh
// spawn (§warm-run batching: the sweep's per-clone parent scan is one
// batched query, never N spawns). Paths Get-VHD cannot resolve are ABSENT
// from the map (a missing/detached clone VHDX must not fail the whole
// batch); a non-differencing disk reports Parent "". Junk lines are skipped.
// Property note (verified against Microsoft.Vhd.PowerShell.VirtualHardDisk):
// the virtual (maximum) size is Get-VHD's `Size` — there is no `VirtualSize`
// member, and a wrong name would render "" here and silently empty the map.
func (s *Service) DiskInfo(ctx context.Context, paths ...string) (map[string]virt.DiskInfo, error) {
	res := map[string]virt.DiskInfo{}
	if len(paths) == 0 {
		return res, nil
	}
	quoted := make([]string, 0, len(paths))
	for _, p := range paths {
		quoted = append(quoted, psSingleQuote(p))
	}
	script := fmt.Sprintf(`$ErrorActionPreference='SilentlyContinue'; foreach ($p in @(%s)) {
  $v = Get-VHD -Path $p
  if ($v) { "{0}|{1}|{2}" -f $p, $v.Size, $v.ParentPath }
}`, strings.Join(quoted, ","))
	out, err := s.runner.Run(ctx, script)
	if err != nil {
		return nil, err
	}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "|", 3)
		if len(parts) != 3 {
			continue
		}
		size, err := strconv.ParseInt(strings.TrimSpace(parts[1]), 10, 64)
		if err != nil {
			continue
		}
		res[parts[0]] = virt.DiskInfo{VirtualSize: size, Parent: strings.TrimSpace(parts[2])}
	}
	return res, nil
}

// DeleteCloneDisk removes a clone VHDX with the template-parent guard
// (§vm-factory): Get-VHD <clone>.ParentPath must reference a LIVE template
// VHDX under templateDir before Remove-Item (guards against deleting a
// template/base/workspace disk). Body moved verbatim from
// vmfactory.DeleteCloneVhdx — the throw texts are part of the contract
// (§15 delete surfaces them).
func (s *Service) DeleteCloneDisk(ctx context.Context, clonePath, templateDir string) error {
	script := fmt.Sprintf(`
$vhd = Get-VHD -Path %s -ErrorAction SilentlyContinue
if (-not $vhd) { return }
$parent = $vhd.ParentPath
if (-not $parent) { throw "Refusing to delete %s: not a differencing disk (no parent)." }
$templates = Get-ChildItem -LiteralPath %s -Filter *.vhdx -ErrorAction SilentlyContinue | ForEach-Object { $_.FullName }
if (-not ($templates -contains $parent)) { throw "Refusing to delete %s: parent '$parent' is not a template VHDX." }
Remove-Item -LiteralPath %s -Force
`, psSingleQuote(clonePath), psSingleQuote(clonePath), psSingleQuote(templateDir), psSingleQuote(clonePath), psSingleQuote(clonePath))
	_, err := s.runner.Run(ctx, script)
	return err
}
