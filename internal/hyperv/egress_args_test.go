package hyperv

import (
	"context"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"asb/internal/artifacts"
	"asb/internal/virt"
)

// wireFirewallScript points the artifact loader at a marker script: the
// argument-shape tests only need the argv, not the PowerShell body (the real
// script is pinned by the artifact tree test + the libvirt golden pair).
func wireFirewallScript(t *testing.T) {
	t.Helper()
	artifacts.SetFS(fstest.MapFS{
		"scripts/hyperv/apply-firewall.ps1": {Data: []byte("# apply-firewall contract marker")},
	})
	t.Cleanup(func() { artifacts.SetFS(nil) })
}

// TestApplyEgressPolicyArgumentShape pins the 9-arg apply-firewall.ps1
// contract: the four section inputs, the host-service port CSV, and the
// direct-egress ip:port CSV. Direct rules are the ONLY way a sandbox reaches
// a non-HTTP endpoint, so a dropped/renamed positional would silently
// restore the proxy-only posture.
func TestApplyEgressPolicyArgumentShape(t *testing.T) {
	reset := SetRunnerBinaryForTests(stubBinary(t))
	t.Cleanup(reset)
	wireFirewallScript(t)
	capPath := capturePath(t, "args")
	t.Setenv("HYPERV_TEST_ARGS", capPath)

	s := NewService(NewRunner())
	spec := virt.EgressSpec{
		SandboxVM:        "asb-sbx-x-abc123",
		GatewayVM:        "asb-gw-x-abc123",
		PrivateNetwork:   "asb-priv-x",
		GatewayPrivIP:    "10.42.5.2",
		EgressNetwork:    "asb-egress",
		EgressCIDR:       "192.168.64.0/24",
		HostIP:           "192.168.64.1",
		HostServicePorts: []int{8080, 9443},
		DirectRules: []virt.DirectRule{
			{IP: "192.168.1.50", Port: 22},
			{IP: "192.168.1.50", Port: 2222},
			{IP: "192.168.1.51", Port: 22},
		},
	}
	if err := s.ApplyEgressPolicy(context.Background(), spec); err != nil {
		t.Fatalf("ApplyEgressPolicy: %v", err)
	}
	raw, rerr := os.ReadFile(capPath)
	if rerr != nil {
		t.Fatalf("stub did not capture args: %v", rerr)
	}
	want := strings.Join([]string{
		Escape("asb-sbx-x-abc123"),
		Escape("asb-gw-x-abc123"),
		Escape("asb-priv-x"),
		Escape("10.42.5.2"),
		Escape("asb-egress"),
		Escape("192.168.64.0/24"),
		Escape("192.168.64.1"),
		Escape("8080,9443"),
		Escape("192.168.1.50:22,192.168.1.50:2222,192.168.1.51:22"),
	}, "\n")
	if got := strings.ReplaceAll(string(raw), "\r\n", "\n"); got != want {
		t.Errorf("apply-firewall args mismatch:\n got %q\nwant %q", got, want)
	}
}

// TestApplyEgressPolicyEmptyCSVs: no host services and no direct targets
// still emit BOTH positionals as empty strings — the script's param block is
// positional, so a missing arg would shift every later value.
func TestApplyEgressPolicyEmptyCSVs(t *testing.T) {
	reset := SetRunnerBinaryForTests(stubBinary(t))
	t.Cleanup(reset)
	wireFirewallScript(t)
	capPath := capturePath(t, "args")
	t.Setenv("HYPERV_TEST_ARGS", capPath)

	s := NewService(NewRunner())
	if err := s.ApplyEgressPolicy(context.Background(), virt.EgressSpec{
		SandboxVM:      "sbx",
		GatewayVM:      "gw",
		PrivateNetwork: "asb-priv-x",
		GatewayPrivIP:  "10.42.5.2",
		EgressNetwork:  "asb-egress",
		EgressCIDR:     "192.168.64.0/24",
		HostIP:         "192.168.64.1",
	}); err != nil {
		t.Fatalf("ApplyEgressPolicy: %v", err)
	}
	raw, rerr := os.ReadFile(capPath)
	if rerr != nil {
		t.Fatalf("stub did not capture args: %v", rerr)
	}
	got := strings.ReplaceAll(string(raw), "\r\n", "\n")
	if !strings.HasSuffix(got, Escape("")+"\n"+Escape("")) {
		t.Errorf("both CSVs must ride as empty positionals, got %q", got)
	}
}
