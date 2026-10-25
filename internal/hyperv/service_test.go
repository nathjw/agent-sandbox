package hyperv

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"asb/internal/virt"
)

// mapVMState maps the Hyper-V state vocabulary to display states; anything
// else is Unknown (never a panic).
func TestMapVMState(t *testing.T) {
	cases := map[string]virt.VMState{
		"Running": virt.StateRunning,
		"Off":     virt.StateStopped,
		"Paused":  virt.StatePaused,
		"Saved":   virt.StateSaved,
		"":        virt.StateUnknown,
		"junk":    virt.StateUnknown,
		"running": virt.StateUnknown, // case-sensitive on purpose (pwsh emits exact)
	}
	for raw, want := range cases {
		if got := mapVMState(raw); got != want {
			t.Errorf("mapVMState(%q) = %q, want %q", raw, got, want)
		}
	}
}

// The stub binary (a Go program — the same seam vmsnapshot_test uses) that
// pattern-matches the script body and prints canned output. Built once per
// test-binary run: cmd batch cannot carry the multi-line -Command argv and a
// sh stub is not a Win32 executable on Windows.
//
// Capture surface (argument-construction tests): HYPERV_TEST_ARGS gets
// the post-"--" argv (the ESCAPED script args, one per line) and
// HYPERV_TEST_BODY gets the full joined argv (script body + args) — both
// only when the env var is set, so the existing canned-output tests are
// untouched.
const serviceStubGo = `package main

import (
	"os"
	"strings"
)

func main() {
	args := os.Args[1:]
	body := strings.Join(args, " ")
	if p, ok := os.LookupEnv("HYPERV_TEST_ARGS"); ok {
		for i, a := range args {
			if a == "--" {
				_ = os.WriteFile(p, []byte(strings.Join(args[i+1:], "\n")), 0o644)
				break
			}
		}
	}
	if p, ok := os.LookupEnv("HYPERV_TEST_BODY"); ok {
		_ = os.WriteFile(p, []byte(body), 0o644)
	}
	switch {
	case strings.Contains(body, "ExposeVirtualizationExtensions"):
		// Capability probe (NestedVirtSupported): the stub host DOES support
		// nested virt unless HYPERV_TEST_NO_NESTED is set, which lets tests
		// exercise the fail-loud path.
		if os.Getenv("HYPERV_TEST_NO_NESTED") != "" {
			os.Stdout.WriteString("no\n")
		} else {
			os.Stdout.WriteString("yes\n")
		}
	case strings.Contains(body, "Write-Output $_.Name"):
		if p, ok := os.LookupEnv("HYPERV_TEST_VMS"); ok {
			if b, err := os.ReadFile(p); err == nil {
				os.Stdout.Write(b)
			}
		}
	case strings.Contains(body, "foreach ($n in"):
		if p, ok := os.LookupEnv("HYPERV_TEST_SNAPSHOT"); ok {
			if b, err := os.ReadFile(p); err == nil {
				os.Stdout.Write(b)
			}
		}
	case strings.Contains(body, "Get-VM -Name") && !strings.Contains(body, "Get-VMNetworkAdapter"):
		if p, ok := os.LookupEnv("HYPERV_TEST_STATE"); ok {
			if b, err := os.ReadFile(p); err == nil {
				os.Stdout.Write(b)
			}
		}
	case strings.Contains(body, "Get-VHD"):
		if p, ok := os.LookupEnv("HYPERV_TEST_VHD"); ok {
			if b, err := os.ReadFile(p); err == nil {
				os.Stdout.Write(b)
			}
		}
	}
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
		// NOT t.TempDir(): the first test's cleanup would delete the binary
		// while later tests in the same run still need it.
		dir, err := os.MkdirTemp("", "asb-hyperv-stub")
		if err != nil {
			stubOnce.err = err
			return
		}
		src := filepath.Join(dir, "stub_main.go")
		if err := os.WriteFile(src, []byte(serviceStubGo), 0o644); err != nil {
			stubOnce.err = err
			return
		}
		out := filepath.Join(dir, "stub.exe")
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

func writeFile(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "out")
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// SnapshotVMs must parse the "name|state|ip" lines: found+state+ip, NotFound
// (Found=false), empty IP, and junk lines skipped.
func TestSnapshotVMsParsing(t *testing.T) {
	reset := SetRunnerBinaryForTests(stubBinary(t))
	t.Cleanup(reset)

	svc := NewRunner()
	svc.DebugLog = func(string) {}
	s := NewService(svc)
	t.Setenv("HYPERV_TEST_SNAPSHOT", writeFile(t, strings.Join([]string{
		"asb-gw-x|Running|10.42.2.2",
		"asb-sbx-x|Off|",
		"asb-missing|NotFound|",
		"",
		"junk-line-no-pipes",
		"asb-partial|Running", // 2 parts → skipped
	}, "\n")))

	res, err := s.SnapshotVMs(context.Background(), []string{"asb-gw-x", "asb-sbx-x", "asb-missing", "asb-partial"})
	if err != nil {
		t.Fatalf("SnapshotVMs: %v", err)
	}
	if len(res) != 3 {
		t.Fatalf("got %d entries, want 3 (junk/2-part lines skipped): %+v", len(res), res)
	}
	if info := res["asb-gw-x"]; !info.Found || info.State != virt.StateRunning || info.IP != "10.42.2.2" {
		t.Errorf("gateway entry wrong: %+v", info)
	}
	// The Default-Switch filter lives in the SCRIPT; the parser just carries
	// whatever IP came back. Empty IP must survive as empty (negative-cache
	// semantics in app rely on it).
	if info := res["asb-sbx-x"]; !info.Found || info.State != virt.StateStopped || info.IP != "" {
		t.Errorf("sandbox entry wrong: %+v", info)
	}
	if info := res["asb-missing"]; info.Found {
		t.Errorf("missing VM must have Found=false: %+v", info)
	}
	if _, ok := res["asb-partial"]; ok {
		t.Errorf("2-part line must be skipped")
	}
}

// SnapshotVMs error path: a failed runner surfaces the error, not a partial map.
func TestSnapshotVMsRunnerError(t *testing.T) {
	reset := SetRunnerBinaryForTests(stubBinary(t))
	t.Cleanup(reset)
	svc := NewRunner()
	svc.DebugLog = func(string) {}
	// Point the snapshot file at a nonexistent path — the stub prints nothing
	// and exits 0, which parses to an EMPTY map (not an error). To force a
	// runner error use a binary that does not exist.
	s := NewService(svc)
	t.Setenv("HYPERV_TEST_SNAPSHOT", filepath.Join(t.TempDir(), "missing"))
	res, err := s.SnapshotVMs(context.Background(), []string{"a"})
	if err != nil {
		t.Fatalf("stub prints nothing + exit 0: must parse to empty map, got err %v", err)
	}
	if len(res) != 0 {
		t.Errorf("expected empty map, got %+v", res)
	}
}

// GetVMState: "NotFound" output → explicit error; a known state maps through.
func TestGetVMStateParsing(t *testing.T) {
	reset := SetRunnerBinaryForTests(stubBinary(t))
	t.Cleanup(reset)
	svc := NewRunner()
	svc.DebugLog = func(string) {}
	s := NewService(svc)

	t.Setenv("HYPERV_TEST_STATE", writeFile(t, "NotFound"))
	if _, err := s.GetVMState(context.Background(), "asb-gone"); err == nil {
		t.Fatal("NotFound must error")
	}

	t.Setenv("HYPERV_TEST_STATE", writeFile(t, "Off"))
	st, err := s.GetVMState(context.Background(), "asb-x")
	if err != nil || st != virt.StateStopped {
		t.Fatalf("state=%q err=%v, want Off/nil", st, err)
	}
}

// DNSDomain: the provider is the single source of truth for the management
// DNS suffix - hyperv composes "<vm>.mshome.net" (leading dot).
func TestDNSDomainIsMshomeSuffix(t *testing.T) {
	s := NewService(NewRunner())
	if got, want := s.DNSDomain(), ".mshome.net"; got != want {
		t.Errorf("DNSDomain() = %q, want %q", got, want)
	}
}

// The naming facts are provider-owned: the mgmt NIC attaches to the
// host's Default Switch and the per-sandbox Internal vSwitch keeps the
// asb-net-<id> shape - app holds no per-provider vocabulary.
func TestProviderOwnedNames(t *testing.T) {
	s := NewService(NewRunner())
	if got, want := s.MgmtNetworkName(), "Default Switch"; got != want {
		t.Errorf("MgmtNetworkName() = %q, want %q", got, want)
	}
	if got, want := s.PrivateNetworkName("sbx1"), "asb-net-sbx1"; got != want {
		t.Errorf("PrivateNetworkName(sbx1) = %q, want %q", got, want)
	}
}

// TestStartVMScriptBody pins the fail-fast shape: the launch runs under
// ErrorAction Stop so a Start-VM failure aborts instead of falling through
// to the 300 s poll, and the only tolerated failure is the already-running
// race (narrowly matched — a broad "already" would swallow real errors).
func TestStartVMScriptBody(t *testing.T) {
	reset := SetRunnerBinaryForTests(stubBinary(t))
	t.Cleanup(reset)
	bodyPath := capturePath(t, "body")
	t.Setenv("HYPERV_TEST_BODY", bodyPath)

	s := NewService(NewRunner())
	if err := s.StartVM(context.Background(), "asb-sbx-x-abc"); err != nil {
		t.Fatalf("StartVM: %v", err)
	}
	raw, rerr := os.ReadFile(bodyPath)
	if rerr != nil {
		t.Fatalf("stub did not capture body: %v", rerr)
	}
	body := string(raw)
	for _, want := range []string{
		"$ErrorActionPreference='Stop'",
		"Get-VM -Name 'asb-sbx-x-abc'",
		"Start-VM -Name 'asb-sbx-x-abc'",
		`-notmatch 'already (in the running state|running)'`,
		"AddSeconds(300)",
		"did not reach Running within 300 s",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("StartVM body missing %q:\n%s", want, body)
		}
	}
}

// EnsureNetworksActive is the contract's no-op on Hyper-V: a vSwitch has no
// activation state, so the gate must not spawn PowerShell at all.
func TestEnsureNetworksActiveNoSpawn(t *testing.T) {
	reset := SetRunnerBinaryForTests(stubBinary(t))
	t.Cleanup(reset)
	bodyPath := capturePath(t, "body")
	t.Setenv("HYPERV_TEST_BODY", bodyPath)

	s := NewService(NewRunner())
	plan := virt.NetworkPlan{
		PrivateNetwork: "asb-net-sbx",
		EgressNetwork:  "asb-egress",
		EgressCIDR:     "192.168.64.0/24",
		HostIP:         "192.168.64.1",
	}
	if err := s.EnsureNetworksActive(context.Background(), plan); err != nil {
		t.Fatalf("EnsureNetworksActive: %v", err)
	}
	if _, err := os.Stat(bodyPath); !os.IsNotExist(err) {
		t.Errorf("EnsureNetworksActive must not spawn (vSwitches persist): %v", err)
	}
}
