// Unit tests (hyperv service_test.go pattern): the stub binary is a Go
// program built ONCE per test-binary run — virsh mode iff argv[0] == "-c"
// (the runner always prepends `-c qemu:///system`), qemu-img mode
// otherwise. Canned stdout per subcommand comes from env-var-named files,
// LIBVIRT_TEST_FAIL lists subcommands that exit 1 with LIBVIRT_TEST_ERRMSG
// on stderr, LIBVIRT_TEST_LOG appends one argv line per invocation (spawn
// counts + sequencing), LIBVIRT_TEST_ARGS gets the last argv one element
// per line (exact shapes). Fully hermetic: no virsh, no daemons, no KVM.
package libvirt

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"asb/internal/virt"
)

// The stub (built once per test run — NOT t.TempDir(): the first test's
// cleanup would delete the binary while later tests still need it).
const libvirtStubGo = `package main

import (
	"os"
	"strconv"
	"strings"
)

func main() {
	args := os.Args[1:]
	if p, ok := os.LookupEnv("LIBVIRT_TEST_ENV"); ok {
		_ = os.WriteFile(p, []byte("LC_ALL="+os.Getenv("LC_ALL")+" LANG="+os.Getenv("LANG")), 0o644)
	}
	if p, ok := os.LookupEnv("LIBVIRT_TEST_LOG"); ok {
		if f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
			_, _ = f.WriteString(strings.Join(args, " ") + "\n")
			_ = f.Close()
		}
	}
	// LIBVIRT_TEST_CAPTURE_DEFINE copies the domain XML passed to the virsh
	// define subcommand to the given path (the tempfile is removed by the
	// caller, so this is the only way to assert the authored XML).
	if p, ok := os.LookupEnv("LIBVIRT_TEST_CAPTURE_DEFINE"); ok {
		if len(args) > 3 && args[0] == "-c" && args[2] == "define" {
			if data, err := os.ReadFile(args[3]); err == nil {
				_ = os.WriteFile(p, data, 0o644)
			}
		}
	}
	// LIBVIRT_TEST_FAIL_NTH fails exactly the Nth invocation (1-based,
	// counted over the LIBVIRT_TEST_LOG line count, which this process has
	// already appended to): scripted ONE-SHOT failures for retry/fallback
	// sequences (the ApplySizing refused-maximum-leg fallback).
	if nth := os.Getenv("LIBVIRT_TEST_FAIL_NTH"); nth != "" {
		if n, err := strconv.Atoi(nth); err == nil {
			if p, ok := os.LookupEnv("LIBVIRT_TEST_LOG"); ok {
				if b, err := os.ReadFile(p); err == nil {
					lines := 0
					for _, l := range strings.Split(string(b), "\n") {
						if l != "" {
							lines++
						}
					}
					if lines == n {
						_, _ = os.Stderr.WriteString(os.Getenv("LIBVIRT_TEST_ERRMSG") + "\n")
						os.Exit(1)
					}
				}
			}
		}
	}
	if p, ok := os.LookupEnv("LIBVIRT_TEST_ARGS"); ok {
		_ = os.WriteFile(p, []byte(strings.Join(args, "\n")), 0o644)
	}
	sub := ""
	if len(args) > 2 && args[0] == "-c" { // virsh mode: the runner pins -c qemu:///system
		sub = args[2]
	} else if len(args) > 0 { // qemu-img mode
		sub = args[0]
	}
	for _, f := range strings.Split(os.Getenv("LIBVIRT_TEST_FAIL"), ",") {
		if f != "" && f == sub {
			msg := os.Getenv("LIBVIRT_TEST_ERRMSG")
			if msg == "" {
				msg = "error: fake failure for " + sub
			}
			_, _ = os.Stderr.WriteString(msg + "\n")
			os.Exit(1)
		}
	}
	// Name-scoped queries: LIBVIRT_TEST_<SUB>_<NAME> (both upper-cased,
	// non-alphanumerics → _) wins over the generic LIBVIRT_TEST_<SUB> —
	// one invocation may query SEVERAL networks (EnsureNetwork's per-plane
	// matrix needs a different dumpxml per name).
	if len(args) > 3 && args[0] == "-c" {
		if p, ok := os.LookupEnv(stubScopedVar(sub, args[3])); ok {
			if data, err := os.ReadFile(p); err == nil {
				_, _ = os.Stdout.Write(data)
			}
			return
		}
	}
	// LIBVIRT_TEST_TOUCH_DST makes a qemu-img convert/create actually
	// materialise its output path (the stub has no image machinery; callers
	// that assert the post-conditions need a file to exist).
	if p, ok := os.LookupEnv("LIBVIRT_TEST_TOUCH_DST"); ok && p != "" &&
		(sub == "convert" || sub == "create") && len(args) > 0 {
		_ = os.WriteFile(args[len(args)-1], []byte("stub-image"), 0o644)
	}
	out := map[string]string{
		"uri":            "LIBVIRT_TEST_URI",
		"domstate":       "LIBVIRT_TEST_DOMSTATE",
		"list":           "LIBVIRT_TEST_LIST",
		"nwfilter-list":  "LIBVIRT_TEST_NWFILTERS",
		"dumpxml":        "LIBVIRT_TEST_DUMPXML",
		"info":           "LIBVIRT_TEST_QEMUINFO",
		"net-info":       "LIBVIRT_TEST_NETINFO",
		"net-dumpxml":    "LIBVIRT_TEST_NETDUMPXML",
		"domifaddr":      "LIBVIRT_TEST_DOMIFADDR",
	}[sub]
	if out != "" {
		if p, ok := os.LookupEnv(out); ok {
			if b, err := os.ReadFile(p); err == nil {
				_, _ = os.Stdout.Write(b)
			}
		}
	}
}

// stubScopedVar builds LIBVIRT_TEST_<SUB>_<NAME> (upper-cased,
// non-alphanumerics → '_') for name-scoped canned output.
func stubScopedVar(sub, name string) string {
	return "LIBVIRT_TEST_" + normKey(sub) + "_" + normKey(name)
}

func normKey(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			return r
		case r >= 'a' && r <= 'z':
			return r - 32
		default:
			return '_'
		}
	}, s)
}
`

var stubOnce struct {
	sync.Once
	path string
	err  error
}

func stubBinary(t *testing.T) string {
	t.Helper()
	stubOnce.Do(func() {
		dir, err := os.MkdirTemp("", "asb-libvirt-stub")
		if err != nil {
			stubOnce.err = err
			return
		}
		src := filepath.Join(dir, "stub_main.go")
		if err := os.WriteFile(src, []byte(libvirtStubGo), 0o644); err != nil {
			stubOnce.err = err
			return
		}
		out := filepath.Join(dir, "stub")
		if runtime.GOOS == "windows" {
			out += ".exe"
		}
		cmd := exec.Command("go", "build", "-o", out, src)
		if b, err := cmd.CombinedOutput(); err != nil {
			stubOnce.err = fmt.Errorf("go build stub: %w: %s", err, b)
			return
		}
		stubOnce.path = out
	})
	if stubOnce.err != nil {
		t.Fatalf("stub build: %v", stubOnce.err)
	}
	return stubOnce.path
}

// stubService wires both binary paths at the stub and shrinks the poll
// budgets so the loops stay hermetic (production defaults are pinned in
// NewService; these are in-package test knobs — the hyperv backend hides
// its loops inside the scripts, but there is no script here).
func stubService(t *testing.T) *Service {
	t.Helper()
	reset := SetRunnerBinaryForTests(stubBinary(t))
	t.Cleanup(reset)
	resetImg := SetQemuImgBinaryForTests(stubBinary(t))
	t.Cleanup(resetImg)
	s := NewService(NewRunner())
	s.startBudget = 250 * time.Millisecond
	s.stopGrace = 20 * time.Millisecond
	s.pollInterval = 5 * time.Millisecond
	return s
}

// stubFile writes one canned-output file (distinct name per use — several
// may be alive in the same test).
func stubFile(t *testing.T, name, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// stubLog returns a fresh log path for LIBVIRT_TEST_LOG (append-mode, so
// each phase gets its own file) and registers a read helper.
func stubLog(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "invocations.log")
}

func readLog(t *testing.T, path string) []string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		t.Fatal(err)
	}
	var lines []string
	for _, l := range strings.Split(string(raw), "\n") {
		if l != "" {
			lines = append(lines, l)
		}
	}
	return lines
}

func captureArgv(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "argv.txt")
}

func readArgv(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("stub did not capture argv: %v", err)
	}
	return strings.ReplaceAll(string(raw), "\r\n", "\n")
}

// overrideKvmDevice points the Probe accelerator check at `path` and
// restores the real /dev/kvm afterwards (no /dev/kvm on the Windows dev
// host; the daemon stubs cannot fake an open(2)).
func overrideKvmDevice(t *testing.T, path string) {
	t.Helper()
	old := kvmDevice
	kvmDevice = path
	t.Cleanup(func() { kvmDevice = old })
}

// overrideLeaseDir points the lease-file dir at `dir` and restores it.
func overrideLeaseDir(t *testing.T, dir string) {
	t.Helper()
	old := leaseDir
	leaseDir = dir
	t.Cleanup(func() { leaseDir = old })
}

// TestServiceIdentity pins the static provider facts (no spawn): the
// provider id, the guest agent package, and the "" DNS domain (IP-only — callers
// treat "" as "no name fallback", never append an empty suffix).
func TestServiceIdentity(t *testing.T) {
	s := NewService(NewRunner())
	if got := s.ID(); got != "libvirt" {
		t.Errorf("ID() = %q, want libvirt", got)
	}
	if got := s.GuestAgentPackage(); got != "qemu-guest-agent" {
		t.Errorf("GuestAgentPackage() = %q, want qemu-guest-agent", got)
	}
	if got := s.DNSDomain(); got != "" {
		t.Errorf("DNSDomain() = %q, want \"\" (IP-only)", got)
	}
	// The naming facts are provider-owned - the mgmt attach target and
	// the private-network prefix (shared with roleForNetwork's bucketing).
	if got := s.MgmtNetworkName(); got != mgmtNetworkName {
		t.Errorf("MgmtNetworkName() = %q, want %q", got, mgmtNetworkName)
	}
	if got, want := s.PrivateNetworkName("sbx1"), "asb-priv-sbx1"; got != want {
		t.Errorf("PrivateNetworkName(sbx1) = %q, want %q", got, want)
	}
}

// mapVMState: the virsh vocabulary → display states; anything else Unknown
// (never a panic). "shut off" is the two-word inactive spelling.
func TestMapVMState(t *testing.T) {
	cases := map[string]virt.VMState{
		"running":      virt.StateRunning,
		"shut off":     virt.StateStopped,
		"paused":       virt.StatePaused,
		"saved":        virt.StateSaved,
		"pmsuspended":  virt.StateUnknown,
		"crashed":      virt.StateUnknown,
		"":             virt.StateUnknown,
		"junk":         virt.StateUnknown,
		"Running":      virt.StateUnknown, // case-sensitive on purpose (virsh emits exact)
		"shutoff":      virt.StateUnknown, // the no-space spelling is NOT the virsh form
		" running\n":   virt.StateRunning, // trailing newline trimmed (domstate output)
		"  shut off  ": virt.StateStopped,
	}
	for raw, want := range cases {
		if got := mapVMState(raw); got != want {
			t.Errorf("mapVMState(%q) = %q, want %q", raw, got, want)
		}
	}
}

// TestVMExists: present → true; virsh not-found → false,nil (absence is an
// ANSWER here); a real failure → error. Argv shape pinned: -c pair, then
// the subcommand — byte-exact via the stub capture.
func TestVMExists(t *testing.T) {
	s := stubService(t)
	argvPath := captureArgv(t)
	t.Setenv("LIBVIRT_TEST_ARGS", argvPath)
	t.Setenv("LIBVIRT_TEST_DOMSTATE", stubFile(t, "running", "running\n"))

	exists, err := s.VMExists(context.Background(), "asb-sbx-x")
	if err != nil || !exists {
		t.Fatalf("exists=%v err=%v, want true/nil", exists, err)
	}
	if got := readArgv(t, argvPath); got != "-c\nqemu:///system\ndomstate\nasb-sbx-x" {
		t.Errorf("domstate argv = %q, want -c/qemu:///system/domstate/name", got)
	}

	t.Setenv("LIBVIRT_TEST_FAIL", "domstate")
	t.Setenv("LIBVIRT_TEST_ERRMSG", "error: Domain not found: no domain with matching name 'asb-gone'")
	exists, err = s.VMExists(context.Background(), "asb-gone")
	if err != nil || exists {
		t.Fatalf("absent VM: exists=%v err=%v, want false/nil", exists, err)
	}

	t.Setenv("LIBVIRT_TEST_ERRMSG", "error: internal error: daemon is wedged")
	if _, err := s.VMExists(context.Background(), "asb-x"); err == nil || !strings.Contains(err.Error(), "wedged") {
		t.Errorf("real failure must surface: got %v", err)
	}
}

// A GENUINE host-side failure must never classify as benign: a missing
// virsh binary yields exec `executable file not found in $PATH` — text that
// WOULD satisfy isNotFound's keywords if the exec error were part of the
// classification surface. It must surface, never masquerade as an absent VM
// silently no-op'ing VMExists/DestroyVM/TeardownSandbox.
func TestMissingBinarySurfacesNotClassifiedBenign(t *testing.T) {
	reset := SetRunnerBinaryForTests("asb-no-such-virsh-binary")
	t.Cleanup(reset)
	s := NewService(NewRunner())
	s.startBudget = 50 * time.Millisecond // StartVM's (correctly NOT not-found) exec failure falls to the wait — keep it hermetic
	s.pollInterval = 5 * time.Millisecond
	ctx := context.Background()

	if exists, err := s.VMExists(ctx, "asb-x"); err == nil {
		t.Errorf("VMExists on a missing binary = (%v, nil) — genuine failure masqueraded as not-found", exists)
	}
	if err := s.DestroyVM(ctx, "asb-x"); err == nil {
		t.Error("DestroyVM on a missing binary returned nil (destroy+undefine classified benign)")
	}
	if err := s.TeardownSandbox(ctx, "asb-sbx-x", "asb-gw-x", "asb-priv-7", 0); err == nil {
		t.Error("TeardownSandbox on a missing binary returned nil (domstate classified not-found)")
	}
	if err := s.StartVM(ctx, "asb-x"); err == nil {
		t.Error("StartVM on a missing binary returned nil")
	}
}

// The runner pins the C locale: virsh gettext-translates state strings AND
// error wordings, so a non-English host would map every state to Unknown and
// defeat isNotFound/isNotRunning. The pin is part of the ONE invocation
// contract (runBinary).
func TestRunnerPinsCLocale(t *testing.T) {
	reset := SetRunnerBinaryForTests(stubBinary(t))
	t.Cleanup(reset)
	envPath := filepath.Join(t.TempDir(), "env.txt")
	t.Setenv("LIBVIRT_TEST_ENV", envPath)
	r := NewRunner()
	if _, err := r.Run(context.Background(), "uri"); err != nil {
		t.Fatalf("run: %v", err)
	}
	raw, err := os.ReadFile(envPath)
	if err != nil {
		t.Fatalf("stub did not capture env: %v", err)
	}
	if got := string(raw); !strings.Contains(got, "LC_ALL=C") {
		t.Errorf("runner must pin LC_ALL=C, stub saw %q", got)
	}
}

// GetVMState: known states map through; a MISSING VM errors (contract:
// absent ≠ unknown — it must never degrade to StateUnknown); an
// unmappable-but-present state → StateUnknown, nil.
func TestGetVMStateParsing(t *testing.T) {
	s := stubService(t)
	for raw, want := range map[string]virt.VMState{
		"running\n":     virt.StateRunning,
		"shut off\n":    virt.StateStopped,
		"paused\n":      virt.StatePaused,
		"saved\n":       virt.StateSaved,
		"pmsuspended\n": virt.StateUnknown,
	} {
		t.Setenv("LIBVIRT_TEST_DOMSTATE", stubFile(t, "state.txt", raw))
		st, err := s.GetVMState(context.Background(), "asb-x")
		if err != nil || st != want {
			t.Fatalf("domstate %q: state=%q err=%v, want %q/nil", raw, st, err, want)
		}
	}

	// missing VM → loud error naming the VM
	t.Setenv("LIBVIRT_TEST_FAIL", "domstate")
	t.Setenv("LIBVIRT_TEST_ERRMSG", "error: Domain not found: no domain with matching name 'asb-gone'")
	if _, err := s.GetVMState(context.Background(), "asb-gone"); err == nil || !strings.Contains(err.Error(), "asb-gone") {
		t.Errorf("missing VM must error naming it: got %v", err)
	}
}

// ListVMs: `virsh list --all --name` (argv pinned), name-per-line parse,
// prefix filter ("" = all), blank lines skipped.
func TestListVMsAllAndPrefix(t *testing.T) {
	s := stubService(t)
	argvPath := captureArgv(t)
	t.Setenv("LIBVIRT_TEST_ARGS", argvPath)
	t.Setenv("LIBVIRT_TEST_LIST", stubFile(t, "names.txt",
		"asb-sbx-x-abc\nasb-gw-x-abc\n\nunrelated-vm\n"))

	names, err := s.ListVMs(context.Background(), "")
	if err != nil {
		t.Fatalf("ListVMs(all): %v", err)
	}
	if len(names) != 3 || names[0] != "asb-sbx-x-abc" || names[2] != "unrelated-vm" {
		t.Errorf("all-names = %v", names)
	}

	names, err = s.ListVMs(context.Background(), "asb-sbx-")
	if err != nil {
		t.Fatalf("ListVMs(prefix): %v", err)
	}
	if len(names) != 1 || names[0] != "asb-sbx-x-abc" {
		t.Errorf("prefixed names = %v", names)
	}

	if got := readArgv(t, argvPath); got != "-c\nqemu:///system\nlist\n--all\n--name" {
		t.Errorf("list argv = %q, want -c/qemu:///system/list/--all/--name", got)
	}
}

// parseListAll: header + dashed separator skipped, two-word state joined,
// malformed lines dropped.
func TestParseListAll(t *testing.T) {
	out := " Id   Name                    State\n" +
		"----------------------------------------------------\n" +
		" 1    asb-sbx-x-abc           running\n" +
		" -    asb-gw-x-abc            shut off\n" +
		" 3    asb-gw-y                pmsuspended\n" +
		"onlyonefield\n" +
		"\n"
	got := parseListAll(out)
	if len(got) != 3 {
		t.Fatalf("parsed %d rows: %+v", len(got), got)
	}
	if got["asb-sbx-x-abc"] != virt.StateRunning ||
		got["asb-gw-x-abc"] != virt.StateStopped ||
		got["asb-gw-y"] != virt.StateUnknown {
		t.Errorf("state mapping wrong: %+v", got)
	}
}

// parseLeases (defensive parse): mac→ip from "<expiry> <mac> <ip> <hostname>
// <clientid>"; short lines, colon-less MACs, non-IPs and IPv6 skipped;
// MACs lowercased; a missing file is an empty map, never an error.
func TestParseLeases(t *testing.T) {
	data := "1760000000 52:54:00:aa:bb:cc 192.168.65.3 asb-sbx-x-abc 01:aa:bb:cc\n" +
		"1760000001 52:54:00:aa:bb:cd 192.168.65.4 *\n" +
		"junk\n" +
		"1760000002 nocolonmac 192.168.65.5\n" +
		"1760000003 52:54:00:aa:bb:ce not-an-ip\n" +
		"1760000004 52:54:00:aa:bb:cf fe80::1\n" +
		"1760000005 52:54:00:AA:BB:C0 192.168.65.9\n"
	got := parseLeases([]byte(data))
	if len(got) != 3 {
		t.Fatalf("parsed %d leases: %+v", len(got), got)
	}
	if got["52:54:00:aa:bb:cc"] != "192.168.65.3" || got["52:54:00:aa:bb:cd"] != "192.168.65.4" {
		t.Errorf("valid leases wrong: %+v", got)
	}
	if got["52:54:00:aa:bb:c0"] != "192.168.65.9" {
		t.Errorf("mac not lowercased: %+v", got)
	}
	if got := loadLeases("no-such-network"); len(got) != 0 {
		t.Errorf("missing lease file must tolerate: %+v", got)
	}
}

// parseStatusLeases: mac→ip from the MODERN bridge-keyed <bridge>.status
// JSON array (leaseshelper.c/virLeaseNew's exact shape, pinned against
// libvirt v10.0.0 AND observed live on Ubuntu 24.04). IPv4 rows resolve,
// IPv6/junk rows and malformed documents are skipped to an empty map,
// MACs are lowercased, and expired entries (expiry-time in the
// past, bridges get recycled) never resolve.
func TestParseStatusLeases(t *testing.T) {
	// The REAL helper output shape: a JSON array; ipv4 lease + an ipv6
	// lease (iaid/server-duid, no To4-able ip-address) + a junk row +
	// an expired row + an upper-case MAC (the valid row's MAC is upper-case
	// so the lowercase map key — the deterministicMAC lookup key — proves
	// the ToLower normalization is load-bearing).
	data := `[
  {
    "ip-address": "192.168.65.3",
    "mac-address": "52:54:00:AA:BB:CC",
    "expiry-time": 4000000000,
    "hostname": "asb-sbx-x",
    "client-id": "01:52:54:00:aa:bb:cc"
  },
  {
    "iaid": "123456",
    "ip-address": "fd00::3",
    "mac-address": "52:54:00:aa:bb:cd",
    "expiry-time": 4000000000,
    "client-id": "00:04:ab:cd",
    "server-duid": "00:01:00:01:aa:bb"
  },
  {
    "ip-address": "not-an-ip",
    "mac-address": "52:54:00:aa:bb:ce",
    "expiry-time": 4000000000
  },
  {
    "ip-address": "192.168.65.9",
    "mac-address": "52:54:00:AA:BB:C0",
    "expiry-time": 1760000000
  }
]`
	got := parseStatusLeases([]byte(data))
	if len(got) != 1 {
		t.Fatalf("parsed %d leases, want 1 (ipv6/junk/expired rows skipped): %+v", len(got), got)
	}
	if got["52:54:00:aa:bb:cc"] != "192.168.65.3" {
		t.Errorf("valid lease wrong: %+v", got)
	}

	// Malformed documents (junk, wrong shape) are an empty map, never an error.
	for _, bad := range []string{"", "not json", `{"ip-address": "1.2.3.4"}`, `["string-not-object"]`} {
		if got := parseStatusLeases([]byte(bad)); len(got) != 0 {
			t.Errorf("parseStatusLeases(%q) = %+v, want empty", bad, got)
		}
	}
}

// SnapshotVMs: TWO virsh spawns per batch (list --all + ONE net-dumpxml for
// the mgmt network's lease records) — never a spawn per VM (the
// hot-path contract). States come from the table, the IP from
// name→deterministic-MAC→lease, absent VMs report Found=false (never an
// error), malformed lease lines are ignored. The stub serves no net-dumpxml
// body here, so the bridge-keyed .status lookup misses and the LEGACY
// <net>.leases fixture resolves (the fallback path is exercised for real).
func TestSnapshotVMsOneBatch(t *testing.T) {
	s := stubService(t)
	logPath := stubLog(t)
	t.Setenv("LIBVIRT_TEST_LOG", logPath)
	t.Setenv("LIBVIRT_TEST_LIST", stubFile(t, "list.txt",
		" Id   Name                    State\n"+
			"----------------------------------------------------\n"+
			" 1    asb-sbx-x-abc           running\n"+
			" -    asb-gw-x-abc            shut off\n"))

	overrideLeaseDir(t, t.TempDir())
	lease := "1760000000 " + deterministicMAC("asb-sbx-x-abc", 0) + " 192.168.65.3 asb-sbx-x-abc\n" +
		"nonsense line\n" +
		"1760000000 nocolon 192.168.65.9\n" +
		"1760000000 52:54:00:99:99:99 not-an-ip\n"
	if err := os.WriteFile(filepath.Join(leaseDir, mgmtNetworkName+".leases"), []byte(lease), 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := s.SnapshotVMs(context.Background(), []string{"asb-sbx-x-abc", "asb-gw-x-abc", "asb-gone"})
	if err != nil {
		t.Fatalf("SnapshotVMs: %v", err)
	}
	lines := readLog(t, logPath)
	if len(lines) != 2 {
		t.Fatalf("batch must be exactly 2 spawns (list + the net's lease lookup), got %d: %v", len(lines), lines)
	}
	if lines[0] != "-c qemu:///system list --all" {
		t.Errorf("batch argv[0] = %q", lines[0])
	}
	if lines[1] != "-c qemu:///system net-dumpxml "+mgmtNetworkName {
		t.Errorf("batch argv[1] = %q", lines[1])
	}

	if info := res["asb-sbx-x-abc"]; !info.Found || info.State != virt.StateRunning || info.IP != "192.168.65.3" {
		t.Errorf("sandbox entry wrong: %+v", info)
	}
	// shut off → no lease → IP "" but Found=true (negative-cache semantics)
	if info := res["asb-gw-x-abc"]; !info.Found || info.State != virt.StateStopped || info.IP != "" {
		t.Errorf("gateway entry wrong: %+v", info)
	}
	// absent from list → Found=false, still IN the map
	if info, ok := res["asb-gone"]; !ok || info.Found {
		t.Errorf("absent VM must be present with Found=false: got %+v ok=%v", info, ok)
	}
}

// StartVM: start then wait-domstate; a MISSING domain fails fast at the
// start (no budget burn — the repointed log must show no domstate poll).
func TestStartVM(t *testing.T) {
	s := stubService(t)
	happyLog := stubLog(t)
	t.Setenv("LIBVIRT_TEST_LOG", happyLog)
	t.Setenv("LIBVIRT_TEST_DOMSTATE", stubFile(t, "state.txt", "running\n"))
	if err := s.StartVM(context.Background(), "asb-sbx-x"); err != nil {
		t.Fatalf("StartVM: %v", err)
	}
	lines := readLog(t, happyLog)
	if len(lines) < 2 || !strings.HasSuffix(lines[0], " start asb-sbx-x") || !strings.HasSuffix(lines[1], " domstate asb-sbx-x") {
		t.Errorf("sequence = %v", lines)
	}

	missingLog := stubLog(t)
	t.Setenv("LIBVIRT_TEST_LOG", missingLog)
	t.Setenv("LIBVIRT_TEST_FAIL", "start")
	t.Setenv("LIBVIRT_TEST_ERRMSG", "error: Domain not found: no domain with matching name 'asb-gone'")
	if err := s.StartVM(context.Background(), "asb-gone"); err == nil || !strings.Contains(err.Error(), "asb-gone") {
		t.Errorf("missing VM must fail fast: got %v", err)
	}
	if lines := readLog(t, missingLog); len(lines) != 1 || !strings.HasSuffix(lines[0], " start asb-gone") {
		t.Errorf("fail-fast must not poll domstate: %v", lines)
	}
}

// StartVM surfaces a LAUNCH failure immediately — the virsh error, not a
// five-minute "did not reach running" timeout that hides it. An
// already-running domain (a concurrent start won the race) is the one benign
// failure: the wait that follows still proves the state.
func TestStartVMLaunchFailureFailsFast(t *testing.T) {
	s := stubService(t)
	logPath := stubLog(t)
	t.Setenv("LIBVIRT_TEST_LOG", logPath)
	t.Setenv("LIBVIRT_TEST_DOMSTATE", stubFile(t, "state.txt", "shut off\n"))
	t.Setenv("LIBVIRT_TEST_FAIL", "start")
	t.Setenv("LIBVIRT_TEST_ERRMSG", "error: Failed to start domain 'asb-sbx-x': internal error: unable to execute QEMU command 'blockdev-add': Permission denied")

	err := s.StartVM(context.Background(), "asb-sbx-x")
	if err == nil || !strings.Contains(err.Error(), "Permission denied") {
		t.Fatalf("the launch error must surface verbatim, got %v", err)
	}
	if lines := readLog(t, logPath); len(lines) != 1 {
		t.Errorf("fail fast: the launch error must not fall through to a domstate poll, got %v", lines)
	}

	// A network-flavoured "already active" inside a start failure must NOT be
	// read as "VM already running" — that would swallow the launch error into
	// the budget, the very bug this path fixes.
	netLog := stubLog(t)
	t.Setenv("LIBVIRT_TEST_LOG", netLog)
	t.Setenv("LIBVIRT_TEST_ERRMSG", "error: Failed to start domain 'asb-sbx-x': network 'asb-priv-x' is already active")
	if err := s.StartVM(context.Background(), "asb-sbx-x"); err == nil || !strings.Contains(err.Error(), "asb-priv-x") {
		t.Fatalf("a network-flavoured start failure must surface, got %v", err)
	}
	if lines := readLog(t, netLog); len(lines) != 1 {
		t.Errorf("fail fast: no domstate poll on a network-flavoured start failure, got %v", lines)
	}

	// An already-running domain is benign: the start is a no-op and the wait
	// confirms the state.
	for _, wording := range []string{
		"error: Domain 'asb-sbx-x' is already running",
		"error: Domain is already active",
	} {
		happyLog := stubLog(t)
		t.Setenv("LIBVIRT_TEST_LOG", happyLog)
		t.Setenv("LIBVIRT_TEST_DOMSTATE", stubFile(t, "state-running.txt", "running\n"))
		t.Setenv("LIBVIRT_TEST_ERRMSG", wording)
		if err := s.StartVM(context.Background(), "asb-sbx-x"); err != nil {
			t.Errorf("already running (%q) must be tolerated, got %v", wording, err)
		}
		if lines := readLog(t, happyLog); len(lines) != 2 || !strings.HasSuffix(lines[1], " domstate asb-sbx-x") {
			t.Errorf("already running (%q): want start then the running wait, got %v", wording, lines)
		}
	}
}

// StartVM budget: a domain that never reaches running errors naming the
// last observation (shrunk budget keeps this hermetic).
func TestStartVMBudgetExhausted(t *testing.T) {
	s := stubService(t)
	s.startBudget = 15 * time.Millisecond
	t.Setenv("LIBVIRT_TEST_DOMSTATE", stubFile(t, "state.txt", "paused\n"))
	err := s.StartVM(context.Background(), "asb-sbx-x")
	if err == nil || !strings.Contains(err.Error(), "did not reach running") || !strings.Contains(err.Error(), "paused") {
		t.Errorf("want budget error with last observation, got %v", err)
	}
}

// StopVM: already-off → a single domstate probe, no shutdown/destroy at
// all; grace expiry → shutdown, poll, destroy (destroy last).
func TestStopVM(t *testing.T) {
	s := stubService(t)

	offLog := stubLog(t)
	t.Setenv("LIBVIRT_TEST_LOG", offLog)
	t.Setenv("LIBVIRT_TEST_DOMSTATE", stubFile(t, "off.txt", "shut off\n"))
	if err := s.StopVM(context.Background(), "asb-sbx-x"); err != nil {
		t.Fatalf("StopVM(already off): %v", err)
	}
	lines := readLog(t, offLog)
	if len(lines) != 1 || !strings.HasSuffix(lines[0], " domstate asb-sbx-x") {
		t.Errorf("already-off must be a single probe: %v", lines)
	}

	t.Setenv("LIBVIRT_TEST_DOMSTATE", stubFile(t, "running.txt", "running\n"))
	graceLog := stubLog(t)
	t.Setenv("LIBVIRT_TEST_LOG", graceLog)
	if err := s.StopVM(context.Background(), "asb-sbx-x"); err != nil {
		t.Fatalf("StopVM(grace expiry): %v", err)
	}
	lines = readLog(t, graceLog)
	shutdownIdx, destroyIdx := -1, -1
	for i, l := range lines {
		if strings.Contains(l, " shutdown asb-sbx-x") && shutdownIdx == -1 {
			shutdownIdx = i
		}
		if strings.Contains(l, " destroy asb-sbx-x") {
			destroyIdx = i
		}
	}
	if shutdownIdx == -1 || destroyIdx == -1 || shutdownIdx >= destroyIdx {
		t.Errorf("shutdown must precede destroy: %v", lines)
	}
	if lines[len(lines)-1] != "-c qemu:///system destroy asb-sbx-x" {
		t.Errorf("destroy must be the last leg: %v", lines)
	}
}

// StopVM on a VANISHED domain is a silent no-op (the provider-neutral
// contract: a state record may outlive its deleted VMs, and the stop --all
// sweep relies on the stop staying best-effort — the Hyper-V backend's
// Get-VM -ErrorAction SilentlyContinue shape). Only the domstate probe runs;
// no shutdown/destroy legs may follow.
func TestStopVMVanishedNoOp(t *testing.T) {
	s := stubService(t)
	goneLog := stubLog(t)
	t.Setenv("LIBVIRT_TEST_LOG", goneLog)
	t.Setenv("LIBVIRT_TEST_FAIL", "domstate")
	t.Setenv("LIBVIRT_TEST_ERRMSG", "error: failed to get domain 'asb-gone'")
	if err := s.StopVM(context.Background(), "asb-gone"); err != nil {
		t.Fatalf("StopVM(vanished) = %v, want nil", err)
	}
	lines := readLog(t, goneLog)
	if len(lines) != 1 || !strings.HasSuffix(lines[0], " domstate asb-gone") {
		t.Errorf("vanished stop must be a single domstate probe: %v", lines)
	}
}

// DestroyVM: destroy + undefine --nvram (in that order); an already-
// inactive or vanished VM is a benign no-op; a real failure surfaces and
// stops the sequence.
func TestDestroyVM(t *testing.T) {
	s := stubService(t)

	logPath := stubLog(t)
	t.Setenv("LIBVIRT_TEST_LOG", logPath)
	if err := s.DestroyVM(context.Background(), "asb-sbx-x"); err != nil {
		t.Fatalf("DestroyVM: %v", err)
	}
	lines := readLog(t, logPath)
	if len(lines) != 2 ||
		lines[0] != "-c qemu:///system destroy asb-sbx-x" ||
		lines[1] != "-c qemu:///system undefine --nvram asb-sbx-x" {
		t.Errorf("destroy+undefine(--nvram) sequence wrong: %v", lines)
	}

	// destroy on an already-shut-off domain: benign, undefine still runs
	t.Setenv("LIBVIRT_TEST_FAIL", "destroy")
	t.Setenv("LIBVIRT_TEST_ERRMSG", "error: Domain is not running")
	benignLog := stubLog(t)
	t.Setenv("LIBVIRT_TEST_LOG", benignLog)
	if err := s.DestroyVM(context.Background(), "asb-sbx-x"); err != nil {
		t.Fatalf("benign destroy must proceed: %v", err)
	}
	if lines := readLog(t, benignLog); len(lines) != 2 || !strings.Contains(lines[1], "undefine --nvram") {
		t.Errorf("benign destroy must still undefine: %v", lines)
	}

	// vanished VM: undefine not-found is benign
	t.Setenv("LIBVIRT_TEST_FAIL", "undefine")
	t.Setenv("LIBVIRT_TEST_ERRMSG", "error: Domain not found: no domain with matching name 'asb-gone'")
	if err := s.DestroyVM(context.Background(), "asb-gone"); err != nil {
		t.Errorf("vanished VM must be a clean no-op: %v", err)
	}

	// a REAL failure surfaces (the caller decides)
	t.Setenv("LIBVIRT_TEST_ERRMSG", "error: storage pool is broken")
	if err := s.DestroyVM(context.Background(), "asb-x"); err == nil || !strings.Contains(err.Error(), "storage pool is broken") {
		t.Errorf("real undefine failure must surface: got %v", err)
	}
}

// TeardownSandbox: per-VM Remove-VmStrict shape (graceful leg → destroy →
// undefine --nvram), then net-destroy + net-undefine of the PRIVATE network
// ONLY. With graceSeconds=0 the graceful window lapses immediately, so the
// sequence is fully visible on the log.
func TestTeardownSandboxSequence(t *testing.T) {
	s := stubService(t)
	t.Setenv("LIBVIRT_TEST_DOMSTATE", stubFile(t, "running.txt", "running\n"))
	logPath := stubLog(t)
	t.Setenv("LIBVIRT_TEST_LOG", logPath)

	if err := s.TeardownSandbox(context.Background(), "asb-sbx-x", "asb-gw-x", "asb-priv-7", 0); err != nil {
		t.Fatalf("TeardownSandbox: %v", err)
	}
	lines := readLog(t, logPath)
	if len(lines) != 12 { // 5 per VM (domstate, shutdown, domstate, destroy, undefine) + 2 net ops
		t.Fatalf("expected 12 invocations, got %d: %v", len(lines), lines)
	}
	last := lines[len(lines)-2:]
	if last[0] != "-c qemu:///system net-destroy asb-priv-7" ||
		last[1] != "-c qemu:///system net-undefine asb-priv-7" {
		t.Errorf("private-net teardown wrong: %v", last)
	}
	for _, l := range lines {
		if strings.Contains(l, "asb-mgmt") || strings.Contains(l, "asb-egress") {
			t.Errorf("shared network touched: %v", lines)
		}
	}
	for _, vm := range []string{"asb-sbx-x", "asb-gw-x"} {
		var shutdownIdx, destroyIdx, undefineIdx = -1, -1, -1
		for i, l := range lines {
			if strings.Contains(l, " shutdown "+vm) && shutdownIdx == -1 {
				shutdownIdx = i
			}
			if strings.Contains(l, " destroy "+vm) {
				destroyIdx = i
			}
			if strings.Contains(l, " undefine --nvram "+vm) {
				undefineIdx = i
			}
		}
		if shutdownIdx == -1 || destroyIdx == -1 || undefineIdx == -1 ||
			!(shutdownIdx < destroyIdx && destroyIdx < undefineIdx) {
			t.Errorf("%s teardown order wrong: %v", vm, lines)
		}
	}
}

// TeardownSandbox on already-stopped VMs: no shutdown/destroy legs, just
// undefine ×2 + the private-network ops.
func TestTeardownSandboxAlreadyOff(t *testing.T) {
	s := stubService(t)
	t.Setenv("LIBVIRT_TEST_DOMSTATE", stubFile(t, "off.txt", "shut off\n"))
	logPath := stubLog(t)
	t.Setenv("LIBVIRT_TEST_LOG", logPath)

	if err := s.TeardownSandbox(context.Background(), "asb-sbx-x", "asb-gw-x", "asb-priv-7", 30); err != nil {
		t.Fatalf("TeardownSandbox: %v", err)
	}
	lines := readLog(t, logPath)
	if len(lines) != 6 { // domstate probe + undefine per VM, + net-destroy + net-undefine
		t.Fatalf("expected 6 invocations, got %d: %v", len(lines), lines)
	}
	for _, l := range lines {
		if strings.Contains(l, " shutdown ") || strings.Contains(l, " destroy ") {
			t.Errorf("stopped VMs must not be shut down again: %v", lines)
		}
	}
}

// TeardownSandbox idempotency on ABSENT resources: vanished VMs are
// per-VM no-ops (no shutdown/destroy/undefine spawns) and an absent private
// network makes the net-destroy leg benign while net-undefine still runs —
// the whole call is a clean no-op, never an error.
func TestTeardownSandboxAbsentResources(t *testing.T) {
	s := stubService(t)

	t.Run("absent VMs", func(t *testing.T) {
		t.Setenv("LIBVIRT_TEST_FAIL", "domstate")
		t.Setenv("LIBVIRT_TEST_ERRMSG", "error: Domain not found: no domain with matching name 'asb-sbx-x'")
		logPath := stubLog(t)
		t.Setenv("LIBVIRT_TEST_LOG", logPath)
		if err := s.TeardownSandbox(context.Background(), "asb-sbx-x", "asb-gw-x", "asb-priv-7", 30); err != nil {
			t.Fatalf("TeardownSandbox(absent VMs): %v", err)
		}
		lines := readLog(t, logPath)
		if len(lines) != 4 { // 2× domstate probe (the absence verdict) + net-destroy + net-undefine
			t.Fatalf("expected 4 invocations, got %d: %v", len(lines), lines)
		}
		for _, l := range lines[:2] {
			if !strings.HasPrefix(l, "-c qemu:///system domstate ") {
				t.Fatalf("absent VMs must only be probed (no shutdown/destroy/undefine): %v", lines)
			}
		}
		if lines[2] != "-c qemu:///system net-destroy asb-priv-7" ||
			lines[3] != "-c qemu:///system net-undefine asb-priv-7" {
			t.Errorf("absent VMs must no-op per-VM (net legs only): %v", lines)
		}
	})

	t.Run("absent private network", func(t *testing.T) {
		t.Setenv("LIBVIRT_TEST_DOMSTATE", stubFile(t, "off.txt", "shut off\n"))
		t.Setenv("LIBVIRT_TEST_FAIL", "net-destroy")
		t.Setenv("LIBVIRT_TEST_ERRMSG", "error: Network not found: no network with matching name 'asb-priv-7'")
		logPath := stubLog(t)
		t.Setenv("LIBVIRT_TEST_LOG", logPath)
		if err := s.TeardownSandbox(context.Background(), "asb-sbx-x", "asb-gw-x", "asb-priv-7", 30); err != nil {
			t.Fatalf("TeardownSandbox(absent network): %v", err)
		}
		lines := readLog(t, logPath)
		if len(lines) != 6 { // 2×(domstate+undefine) + net-destroy (benign) + net-undefine
			t.Fatalf("expected 6 invocations, got %d: %v", len(lines), lines)
		}
		if lines[4] != "-c qemu:///system net-destroy asb-priv-7" ||
			lines[5] != "-c qemu:///system net-undefine asb-priv-7" {
			t.Errorf("absent-network legs wrong: %v", lines)
		}
	})
}

// Probe failure modes: every failure is actionable — it
// names qemu:///system (or /dev/kvm) + the check that failed.
func TestProbe(t *testing.T) {
	t.Run("all green", func(t *testing.T) {
		s := stubService(t)
		overrideKvmDevice(t, stubFile(t, "kvm", ""))
		t.Setenv("LIBVIRT_TEST_URI", stubFile(t, "uri.txt", "qemu:///system\n"))
		t.Setenv("LIBVIRT_TEST_NWFILTERS", stubFile(t, "filters.txt", ""))
		logPath := stubLog(t)
		t.Setenv("LIBVIRT_TEST_LOG", logPath)
		if err := s.Probe(context.Background()); err != nil {
			t.Fatalf("Probe: %v", err)
		}
		lines := readLog(t, logPath)
		if len(lines) != 2 || !strings.Contains(lines[0], " uri") || !strings.Contains(lines[1], " nwfilter-list") {
			t.Errorf("probe calls wrong: %v", lines)
		}
	})

	t.Run("system daemon unreachable", func(t *testing.T) {
		s := stubService(t)
		overrideKvmDevice(t, stubFile(t, "kvm", ""))
		t.Setenv("LIBVIRT_TEST_FAIL", "uri")
		err := s.Probe(context.Background())
		if err == nil || !strings.Contains(err.Error(), "libvirt unavailable") || !strings.Contains(err.Error(), "qemu:///system") {
			t.Errorf("uri failure must name the check + uri: %v", err)
		}
	})

	t.Run("session URI rejected", func(t *testing.T) {
		s := stubService(t)
		overrideKvmDevice(t, stubFile(t, "kvm", ""))
		t.Setenv("LIBVIRT_TEST_URI", stubFile(t, "uri.txt", "qemu:///session\n"))
		err := s.Probe(context.Background())
		if err == nil || !strings.Contains(err.Error(), "session URI") || !strings.Contains(err.Error(), "qemu:///system is required") {
			t.Errorf("session URI must be rejected with the session-mode message: %v", err)
		}
	})

	t.Run("no /dev/kvm", func(t *testing.T) {
		s := stubService(t)
		overrideKvmDevice(t, filepath.Join(t.TempDir(), "missing-kvm"))
		t.Setenv("LIBVIRT_TEST_URI", stubFile(t, "uri.txt", "qemu:///system\n"))
		err := s.Probe(context.Background())
		if err == nil || !strings.Contains(err.Error(), "/dev/kvm") {
			t.Errorf("kvm failure must name /dev/kvm: %v", err)
		}
	})

	t.Run("virtnwfilterd missing", func(t *testing.T) {
		s := stubService(t)
		overrideKvmDevice(t, stubFile(t, "kvm", ""))
		t.Setenv("LIBVIRT_TEST_URI", stubFile(t, "uri.txt", "qemu:///system\n"))
		t.Setenv("LIBVIRT_TEST_FAIL", "nwfilter-list")
		err := s.Probe(context.Background())
		if err == nil || !strings.Contains(err.Error(), "virtnwfilterd") || !strings.Contains(err.Error(), "qemu:///system") {
			t.Errorf("nwfilter failure must name virtnwfilterd + the system URI: %v", err)
		}
	})
}

// isNotFound covers the NETWORK plane too: virsh's two-line stderr for a
// missing network ("failed to get network 'x'" + "Network not found: …")
// must classify (the net-status absent verdict rides it). A genuine
// host-side exec failure is the REAL runnerError shape (empty stderr, the
// PathError as err) — errText then has no stderr to match, so it must NOT
// classify as not-found (runner.go's masquerade guard).
func TestIsNotFoundNetworkWording(t *testing.T) {
	cases := map[string]bool{
		"error: failed to get network 'asb-mgmt'\nerror: Network not found: no network with matching name 'asb-mgmt'": true,
		"error: unknown network asb-mgmt":         true,
		"error: internal error: daemon is wedged": false,
	}
	for text, want := range cases {
		if got := isNotFound(&runnerError{stderr: text}); got != want {
			t.Errorf("isNotFound(%q) = %v, want %v", text, got, want)
		}
	}
	// the real missing-binary shape: exec failure, NO stderr at all
	execFail := &runnerError{binary: "virsh", err: errors.New(`exec: "virsh": executable file not found in $PATH`)}
	if isNotFound(execFail) {
		t.Error("a host-side exec failure (empty stderr) must never classify as not-found")
	}
}
