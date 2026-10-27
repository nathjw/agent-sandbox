// Package network: systemd-networkd renderers — the distro-neutral counterpart
// of the netplan shapes, for guests whose boot-time netplan generator does not
// produce units (Kali: netplan is installed but its generator leaves networkd
// with nothing on a seedless clone, so a unit under /etc/systemd/network is the
// only config networkd actually reads).
package network

import (
	"fmt"
	"strings"
)

// PrivnetNetworkd renders the private NIC as a networkd unit: MAC-matched (the
// only stable identity across clones), static address, and — on the sandbox —
// the default route + DNS through the gateway. No rename: nothing in the guest
// depends on the interface being called `privnet`.
func PrivnetNetworkd(mac, ip, gatewayIP string, isSandbox bool) (string, error) {
	m, err := NormalizeMAC(mac)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString("[Match]\n")
	b.WriteString("MACAddress=" + m + "\n\n")
	b.WriteString("[Network]\n")
	b.WriteString("Address=" + ip + "/24\n")
	b.WriteString("IPv6AcceptRA=no\n")
	if isSandbox {
		b.WriteString("DNS=" + gatewayIP + "\n\n")
		b.WriteString("[Route]\n")
		b.WriteString("Destination=0.0.0.0/0\n")
		b.WriteString("Gateway=" + gatewayIP + "\n")
	}
	return b.String(), nil
}

// EgressNetworkd renders the gateway's egress NIC as a networkd unit: static
// 192.168.64.N/24, default route via the host at metric 50 (so it wins over
// the management DHCP route), MTU 1360, and public resolvers.
func EgressNetworkd(mac string, octet int) (string, error) {
	m, err := NormalizeMAC(mac)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString("[Match]\n")
	b.WriteString("MACAddress=" + m + "\n\n")
	b.WriteString("[Link]\n")
	b.WriteString("MTUBytes=1360\n\n")
	b.WriteString("[Network]\n")
	b.WriteString(fmt.Sprintf("Address=192.168.64.%d/24\n", octet))
	b.WriteString("IPv6AcceptRA=no\n")
	b.WriteString("DNS=1.1.1.1\n")
	b.WriteString("DNS=8.8.8.8\n\n")
	b.WriteString("[Route]\n")
	b.WriteString("Destination=0.0.0.0/0\n")
	b.WriteString("Gateway=192.168.64.1\n")
	b.WriteString("Metric=50\n")
	return b.String(), nil
}

// NetworkdApplyCommand is the detached apply for a networkd guest: restarting
// networkd re-reads /etc/systemd/network and reconfigures every link. Detached
// for the same reason netplan apply is — a synchronous restart tears down the
// management link the exec rides.
func NetworkdApplyCommand() string {
	return "sudo systemd-run --collect --quiet --no-block --unit=asb-netplan-apply systemctl restart systemd-networkd"
}
