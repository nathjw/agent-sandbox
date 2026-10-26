package libvirt

import (
	"net"
	"os"
	"testing"
)

// TestMain pins the host-interface probe to "nothing overlaps" for the hermetic
// suite: the mgmt plane picks the historical 192.168.65.0/24 only when the HOST
// does not already route it, and the tests pin that historical XML. A dev host
// whose own NIC sits on 192.168.65.0/24 (a nested VM on a Hyper-V Default
// Switch) would otherwise flip every pinned assertion to the fallback subnet.
//
// The env-gated live contract test keeps the REAL probe: it must exercise the
// same addressing the shipped binary would choose on that host.
func TestMain(m *testing.M) {
	var restore func()
	if os.Getenv("ASB_CONTRACT_TEST") != "1" {
		restore = SetHostInterfaceNetsForTests(func() []*net.IPNet { return nil })
	}
	code := m.Run()
	if restore != nil {
		restore()
	}
	os.Exit(code)
}
