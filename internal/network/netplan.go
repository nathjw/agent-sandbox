// Package network: netplan renderers (byte-exact shapes §04), MAC
// normalisation, CIDR-octet allocator, detached-apply command form.
package network

import (
	"fmt"
	"strings"
)

// NormalizeMAC converts Hyper-V's 12 unseparated hex chars to
// colon-lowercase (§04) for netplan match and guest scripts.
func NormalizeMAC(mac string) (string, error) {
	mac = strings.ReplaceAll(mac, ":", "")
	mac = strings.ReplaceAll(mac, "-", "")
	mac = strings.ToLower(mac)
	mac = strings.TrimSpace(mac)
	if len(mac) != 12 {
		return "", fmt.Errorf("MAC %q is not 12 hex chars", mac)
	}
	for _, c := range mac {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return "", fmt.Errorf("MAC %q has non-hex characters", mac)
		}
	}
	var b strings.Builder
	for i, r := range mac {
		if i > 0 && i%2 == 0 {
			b.WriteByte(':')
		}
		b.WriteRune(r)
	}
	return b.String(), nil
}

// PrivnetNetplan renders the byte-exact privnet shape (§04) for the sandbox
// (route + DNS via gateway) or the gateway (no route, no DNS).
func PrivnetNetplan(mac, ip, gatewayIP string, isSandbox bool) (string, error) {
	m, err := NormalizeMAC(mac)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString("network:\n")
	b.WriteString("  version: 2\n")
	b.WriteString("  ethernets:\n")
	b.WriteString("    privnet:\n")
	b.WriteString(fmt.Sprintf("      match:\n        macaddress: %s\n", m))
	b.WriteString("      set-name: privnet\n")
	b.WriteString("      dhcp4: false\n")
	b.WriteString(fmt.Sprintf("      addresses: [%s/24]\n", ip))
	if isSandbox {
		b.WriteString("      routes:\n        - to: default\n          via: " + gatewayIP + "\n")
		b.WriteString("      nameservers:\n        addresses: [" + gatewayIP + "]\n")
	}
	return b.String(), nil
}

// EgressNetplan renders the gateway egress shape (§04): static 192.168.63.N/24,
// metric-50 default via the host, MTU 1360, MAP-form nameservers
// (netplan's schema requires the map form).
func EgressNetplan(mac string, octet int) (string, error) {
	m, err := NormalizeMAC(mac)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString("network:\n")
	b.WriteString("  version: 2\n")
	b.WriteString("  ethernets:\n")
	b.WriteString("    egress:\n")
	b.WriteString(fmt.Sprintf("      match:\n        macaddress: %s\n", m))
	b.WriteString("      set-name: egress\n")
	b.WriteString("      dhcp4: false\n")
	b.WriteString("      mtu: 1360\n")
	b.WriteString(fmt.Sprintf("      addresses: [192.168.63.%d/24]\n", octet))
	b.WriteString("      routes:\n        - to: 0.0.0.0/0\n          via: 192.168.63.1\n          metric: 50\n")
	b.WriteString("      nameservers:\n        addresses: [1.1.1.1, 8.8.8.8]\n")
	return b.String(), nil
}

// DetachedApplyCommand is the ONE detached netplan apply form (§04):
// a synchronous apply restarts networkd and tears down the control channel
// NIC mid-exec — never run synchronously.
func DetachedApplyCommand() string {
	return "sudo systemd-run --collect --quiet --no-block --unit=asb-netplan-apply netplan apply"
}

// SubnetFor renders the per-sandbox subnet string from the octet (§constants:
// 10.42.<N>.0/24, N in [2..254]).
func SubnetFor(octet int) string { return fmt.Sprintf("10.42.%d.0/24", octet) }

// SandboxIP / GatewayIP / EgressIP map the octet to the pinned addresses.
func SandboxIP(octet int) string { return fmt.Sprintf("10.42.%d.10", octet) }
func GatewayIP(octet int) string { return fmt.Sprintf("10.42.%d.2", octet) }
func EgressIP(octet int) string  { return fmt.Sprintf("192.168.63.%d", octet) }
