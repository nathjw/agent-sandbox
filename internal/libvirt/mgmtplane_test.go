// Management-plane addressing: the subnet is CHOSEN (never pinned) so it cannot
// collide with the host's own networks, and an address change restarts the
// live plane (a redefine alone leaves the old bridge address in place).
package libvirt

import (
	"context"
	"net"
	"strings"
	"testing"

	"asb/internal/virt"
)

func cidr(t *testing.T, s string) *net.IPNet {
	t.Helper()
	_, n, err := net.ParseCIDR(s)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// A host already routing 192.168.65.0/24 (a nested VM on a Hyper-V Default
// Switch) makes dnsmasq serve DHCP on the host's own NIC instead of virbr1, so
// the plane shifts to the first free candidate. A clean host keeps the
// historical subnet (existing definitions and leases stay valid).
func TestMgmtPlaneAvoidsHostSubnet(t *testing.T) {
	t.Run("clean host keeps the historical plane", func(t *testing.T) {
		restore := SetHostInterfaceNetsForTests(func() []*net.IPNet {
			return []*net.IPNet{cidr(t, "10.0.0.5/24"), cidr(t, "192.168.1.20/24")}
		})
		defer restore()
		subnet, host, start, end := mgmtPlane()
		if subnet != "192.168.65.0/24" || host != "192.168.65.1" ||
			start != "192.168.65.128" || end != "192.168.65.254" {
			t.Fatalf("clean host plane = %s %s %s-%s, want the historical 192.168.65.0/24", subnet, host, start, end)
		}
	})

	t.Run("colliding host shifts to the fallback", func(t *testing.T) {
		restore := SetHostInterfaceNetsForTests(func() []*net.IPNet {
			return []*net.IPNet{cidr(t, "192.168.65.199/24")}
		})
		defer restore()
		subnet, host, start, end := mgmtPlane()
		if subnet != "192.168.240.0/24" || host != "192.168.240.1" ||
			start != "192.168.240.128" || end != "192.168.240.254" {
			t.Fatalf("colliding host plane = %s %s %s-%s, want 192.168.240.0/24", subnet, host, start, end)
		}
	})

	t.Run("both candidates taken shifts again", func(t *testing.T) {
		restore := SetHostInterfaceNetsForTests(func() []*net.IPNet {
			return []*net.IPNet{cidr(t, "192.168.65.199/24"), cidr(t, "192.168.240.10/24")}
		})
		defer restore()
		if subnet, _, _, _ := mgmtPlane(); subnet != "192.168.241.0/24" {
			t.Fatalf("plane = %s, want 192.168.241.0/24", subnet)
		}
	})
}

// An ADDRESS change on the management plane must restart the live network: the
// redefine is persistent-only, so without the restart the bridge keeps the old
// (colliding) address and guests can never lease.
func TestEnsureNetworkRestartsMgmtOnAddressChange(t *testing.T) {
	s := stubService(t)
	logPath := stubLog(t)
	t.Setenv("LIBVIRT_TEST_LOG", logPath)
	t.Setenv(scopedVar("net-info", "asb-mgmt"), stubFile(t, "ni-ip.txt",
		"Name: asb-mgmt\nActive: yes\nPersistent: yes\nAutostart: yes\n"))
	t.Setenv(scopedVar("net-dumpxml", "asb-mgmt"), stubFile(t, "dx-ip.txt",
		strings.Replace(mgmtDumpXML, "192.168.65.1", "192.168.64.1", 1)))

	if err := s.ensureNetwork(context.Background(), mgmtNetworkName, mustMgmtNetworkXML(), true); err != nil {
		t.Fatalf("ensureNetwork: %v", err)
	}
	var destroyed, started bool
	for _, l := range readLog(t, logPath) {
		if strings.Contains(l, " net-destroy "+mgmtNetworkName) {
			destroyed = true
		}
		if strings.Contains(l, " net-start "+mgmtNetworkName) {
			started = true
		}
	}
	if !destroyed || !started {
		t.Fatalf("an address change must destroy+start the mgmt plane: %v", readLog(t, logPath))
	}
}

// When VMs are still attached, libvirt refuses net-destroy: surface a
// remediation instead of leaving a silently starved plane.
func TestEnsureNetworkMgmtRestartBlockedByAttachedVMs(t *testing.T) {
	s := stubService(t)
	logPath := stubLog(t)
	t.Setenv("LIBVIRT_TEST_LOG", logPath)
	t.Setenv(scopedVar("net-info", "asb-mgmt"), stubFile(t, "ni-ip2.txt",
		"Name: asb-mgmt\nActive: yes\nPersistent: yes\nAutostart: yes\n"))
	t.Setenv(scopedVar("net-dumpxml", "asb-mgmt"), stubFile(t, "dx-ip2.txt",
		strings.Replace(mgmtDumpXML, "192.168.65.1", "192.168.64.1", 1)))
	t.Setenv("LIBVIRT_TEST_FAIL", "net-destroy")
	t.Setenv("LIBVIRT_TEST_ERRMSG", "error: network 'asb-mgmt' is still in use by interface vnet3")

	err := s.ensureNetwork(context.Background(), mgmtNetworkName, mustMgmtNetworkXML(), true)
	if err == nil {
		t.Fatal("expected the restart to fail when VMs are attached")
	}
	for _, want := range []string{"must restart", "stop the VMs"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("remediation missing %q: %v", want, err)
		}
	}
}

// The egress/private planes never restart on an address change: their drift
// repair stays persistent-only (attached VMs keep working).
func TestEnsureNetworkDoesNotRestartEgressOnAddressChange(t *testing.T) {
	s := stubService(t)
	logPath := stubLog(t)
	t.Setenv("LIBVIRT_TEST_LOG", logPath)
	t.Setenv(scopedVar("net-info", "asb-egress"), stubFile(t, "ni-eg2.txt",
		"Name: asb-egress\nActive: yes\nPersistent: yes\nAutostart: yes\n"))
	t.Setenv(scopedVar("net-dumpxml", "asb-egress"), stubFile(t, "dx-eg2.txt",
		`<network><name>asb-egress</name><uuid>22222222-3333-4444-5555-666666666666</uuid><forward mode='nat'/><ip address='192.168.64.1' prefix='24'/></network>`))
	xml, err := buildEgressNetworkXML(virt.NetworkPlan{
		EgressNetwork: "asb-egress", EgressCIDR: "192.168.64.0/24", HostIP: "192.168.64.1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ensureNetwork(context.Background(), "asb-egress", xml, true); err != nil {
		t.Fatalf("ensureNetwork: %v", err)
	}
	for _, l := range readLog(t, logPath) {
		if strings.Contains(l, " net-destroy ") || strings.Contains(l, " net-start ") {
			t.Errorf("egress drift must not restart a live network: %v", readLog(t, logPath))
		}
	}
}
