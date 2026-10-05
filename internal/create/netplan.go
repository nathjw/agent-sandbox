package create

import "asb/internal/network"

// The netplan bodies the pipeline pushes (§04 byte-exact shapes): thin
// DELEGATES to internal/network's canonical, byte-exact-tested renderers
// (F-6: the hand-copied duplicates could drift from the tested shapes; the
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

// EgressNetplan renders the gateway egress shape (§04: static, metric 50,
// MTU 1360, MAP-form nameservers).
func (c *Context) EgressNetplan(mac string) (string, error) {
	return network.EgressNetplan(mac, c.Octet)
}
