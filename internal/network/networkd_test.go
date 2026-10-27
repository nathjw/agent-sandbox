// systemd-networkd renderers: the distro-neutral counterpart of the netplan
// shapes, for guests whose boot-time netplan generator produces no units
// (Kali). networkd reads /etc/systemd/network directly, so these apply on every
// boot without a generator.
package network

import (
	"strings"
	"testing"
)

func TestPrivnetNetworkdSandbox(t *testing.T) {
	got, err := PrivnetNetworkd("525400AABBCC", "10.42.7.10", "10.42.7.2", true)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"[Match]\nMACAddress=52:54:00:aa:bb:cc\n",
		"[Network]\nAddress=10.42.7.10/24\n",
		"DNS=10.42.7.2\n",
		"[Route]\nDestination=0.0.0.0/0\nGateway=10.42.7.2\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("sandbox privnet unit missing %q:\n%s", want, got)
		}
	}
}

func TestPrivnetNetworkdGateway(t *testing.T) {
	got, err := PrivnetNetworkd("52:54:00:aa:bb:cc", "10.42.7.2", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "Address=10.42.7.2/24") {
		t.Errorf("gateway privnet unit missing its address:\n%s", got)
	}
	for _, banned := range []string{"[Route]", "DNS="} {
		if strings.Contains(got, banned) {
			t.Errorf("gateway privnet unit must carry no route/DNS (%q present):\n%s", banned, got)
		}
	}
}

func TestEgressNetworkd(t *testing.T) {
	got, err := EgressNetworkd("52:54:00:aa:bb:cc", 7)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"MTUBytes=1360",
		"Address=192.168.64.7/24",
		"DNS=1.1.1.1",
		"Gateway=192.168.64.1",
		"Metric=50",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("egress unit missing %q:\n%s", want, got)
		}
	}
}

// A malformed MAC fails loudly rather than rendering a unit that silently
// matches nothing.
func TestNetworkdRejectsBadMAC(t *testing.T) {
	if _, err := PrivnetNetworkd("nope", "10.42.7.10", "10.42.7.2", true); err == nil {
		t.Error("expected an error for a malformed MAC")
	}
	if _, err := EgressNetworkd("nope", 7); err == nil {
		t.Error("expected an error for a malformed MAC")
	}
}

// The detached apply restarts networkd (re-reading /etc/systemd/network) and is
// DETACHED — a synchronous restart would tear down the link the exec rides.
func TestNetworkdApplyCommand(t *testing.T) {
	cmd := NetworkdApplyCommand()
	if !strings.Contains(cmd, "systemd-run") || !strings.Contains(cmd, "--no-block") {
		t.Errorf("apply must be detached: %q", cmd)
	}
	if !strings.Contains(cmd, "restart systemd-networkd") {
		t.Errorf("apply must restart networkd: %q", cmd)
	}
}
