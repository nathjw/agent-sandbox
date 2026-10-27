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
