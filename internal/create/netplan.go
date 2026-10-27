package create

import (
	"strings"

	"asb/internal/distro"
	"asb/internal/network"
)

// The netplan bodies the pipeline pushes (byte-exact shapes): thin
// DELEGATES to internal/network's canonical, byte-exact-tested renderers
// (hand-copied duplicates could drift from the tested shapes; the
// normalisation is also the LOUD network.NormalizeMAC, so a malformed MAC
// fails the step instead of surfacing as a confusing "netplan apply did not
// settle").

// PrivnetNetplanGateway renders the gateway privnet shape (no route/DNS).
func (c *Context) PrivnetNetplanGateway() (string, error) {
	return network.PrivnetNetplan(c.gatewayMAC, c.GatewayIP, "", false)
}

// PrivnetNetplanSandbox renders the sandbox privnet shape (route + DNS).
func (c *Context) PrivnetNetplanSandbox(mac string) (string, error) {
	return network.PrivnetNetplan(mac, c.SandboxIP, c.GatewayIP, true)
}

// EgressNetplan renders the gateway egress shape (static, metric 50,
// MTU 1360, MAP-form nameservers).
func (c *Context) EgressNetplan(mac string) (string, error) {
	return network.EgressNetplan(mac, c.Octet)
}

// networkdGuest reports whether this sandbox's distro needs systemd-networkd
// units instead of netplan. Kali ships netplan, but its boot-time generator
// produces nothing on a seedless clone (guest journal: networkd configures only
// `lo`), so a unit under /etc/systemd/network — which networkd reads directly —
// is the only config that applies.
func (c *Context) networkdGuest() bool {
	return c.Input.Profile.Distro.ID == distro.KaliID
}

// unitMode is the mode a pushed network config gets: netplan files are 0600
// (they carry no secrets but stay root-only); systemd-networkd units are 0644 —
// systemd warns about world-inaccessible unit files, and there is nothing to
// hide in them.
func unitMode(path string) string {
	if strings.HasPrefix(path, "/etc/systemd/network/") {
		return "0644"
	}
	return "0600"
}

// privnetConfig renders the private NIC's config body + guest path for this
// distro: netplan normally, a systemd-networkd unit on a distro whose boot-time
// netplan generator produces nothing (see networkdGuest).
func (c *Context) privnetConfig(netplan func(string) (string, error), mac, ip, gatewayIP string, isSandbox bool) (body, path string, err error) {
	if c.networkdGuest() {
		body, err = network.PrivnetNetworkd(mac, ip, gatewayIP, isSandbox)
		return body, "/etc/systemd/network/30-asb-privnet.network", err
	}
	body, err = netplan(mac)
	return body, "/etc/netplan/01-private-nic.yaml", err
}

// egressConfig is privnetConfig's counterpart for the gateway's egress NIC.
func (c *Context) egressConfig(netplan func(string) (string, error), mac string) (body, path string, err error) {
	if c.networkdGuest() {
		body, err = network.EgressNetworkd(mac, c.Octet)
		return body, "/etc/systemd/network/30-asb-egress.network", err
	}
	body, err = netplan(mac)
	return body, "/etc/netplan/10-egress-nic.yaml", err
}
