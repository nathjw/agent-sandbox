package create

import "strings"

// The netplan bodies the pipeline pushes (§04 byte-exact shapes; the
// canonical renderers live in internal/network — these use them via the
// pipeline's values without importing the package).

// PrivnetNetplanGateway renders the gateway privnet shape (no route/DNS).
func (c *Context) PrivnetNetplanGateway() string {
	mac := normalizeMACForNetplan(c.gatewayMAC)
	var b strings.Builder
	b.WriteString("network:\n  version: 2\n  ethernets:\n    privnet:\n")
	b.WriteString("      match:\n        macaddress: " + mac + "\n")
	b.WriteString("      set-name: privnet\n      dhcp4: false\n")
	b.WriteString("      addresses: [" + c.GatewayIP + "/24]\n")
	return b.String()
}

// PrivnetNetplanSandbox renders the sandbox privnet shape (route + DNS).
func (c *Context) PrivnetNetplanSandbox(mac string) string {
	m := normalizeMACForNetplan(mac)
	var b strings.Builder
	b.WriteString("network:\n  version: 2\n  ethernets:\n    privnet:\n")
	b.WriteString("      match:\n        macaddress: " + m + "\n")
	b.WriteString("      set-name: privnet\n      dhcp4: false\n")
	b.WriteString("      addresses: [" + c.SandboxIP + "/24]\n")
	b.WriteString("      routes:\n        - to: default\n          via: " + c.GatewayIP + "\n")
	b.WriteString("      nameservers:\n        addresses: [" + c.GatewayIP + "]\n")
	return b.String()
}

// EgressNetplan renders the gateway egress shape (§04: static, metric 50,
// MTU 1360, MAP-form nameservers).
func (c *Context) EgressNetplan(mac string) string {
	m := normalizeMACForNetplan(mac)
	var b strings.Builder
	b.WriteString("network:\n  version: 2\n  ethernets:\n    egress:\n")
	b.WriteString("      match:\n        macaddress: " + m + "\n")
	b.WriteString("      set-name: egress\n      dhcp4: false\n      mtu: 1360\n")
	b.WriteString("      addresses: [192.168.63." + itoa2(c.Octet) + "/24]\n")
	b.WriteString("      routes:\n        - to: 0.0.0.0/0\n          via: 192.168.63.1\n          metric: 50\n")
	b.WriteString("      nameservers:\n        addresses: [1.1.1.1, 8.8.8.8]\n")
	return b.String()
}

// normalizeMACForNetplan: 12 unseparated hex → colon-lowercase (§04).
func normalizeMACForNetplan(mac string) string {
	clean := make([]byte, 0, 12)
	for i := 0; i < len(mac); i++ {
		ch := mac[i]
		if ch == ':' || ch == '-' {
			continue
		}
		if ch >= 'A' && ch <= 'F' {
			ch += 32
		}
		clean = append(clean, ch)
	}
	if len(clean) != 12 {
		return mac
	}
	var out []byte
	for i, ch := range clean {
		if i > 0 && i%2 == 0 {
			out = append(out, ':')
		}
		out = append(out, ch)
	}
	return string(out)
}

func itoa2(n int) string {
	if n == 0 {
		return "0"
	}
	var b [4]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
