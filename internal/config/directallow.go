package config

import (
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
)

// DirectTarget is one profile `directAllow` entry: a host IP and the TCP
// ports the sandbox may reach on it WITHOUT the proxy. This is the
// non-HTTP egress surface (SSH and friends): the hypervisor ACL on the
// sandbox's private NIC admits exactly these (ip, port) pairs and drops
// everything else.
type DirectTarget struct {
	IP    string `json:"ip"`
	Ports []int  `json:"ports"`
}

// DirectRule is one flattened (ip, port) pair - the enforcement unit both
// backends render.
type DirectRule struct {
	IP   string `json:"ip"`
	Port int    `json:"port"`
}

// PortsList renders the target's ports as a comma-separated list (state
// snapshot + display).
func (t DirectTarget) PortsList() string {
	parts := make([]string, len(t.Ports))
	for i, p := range t.Ports {
		parts[i] = strconv.Itoa(p)
	}
	return strings.Join(parts, ",")
}

// reservedDirectPorts are the ports the gateway's FORWARD path already owns
// (proxy 3128, DNS 53). Port 53 is REJECTed by apply-egress-masquerade.sh
// (a forwarded resolver would reopen the DNS gate) and 3128 would let the
// sandbox dial the proxy on another host - both would be silently dead or
// policy-widening rules, so the config refuses them loudly.
var reservedDirectPorts = map[int]string{
	53:   "the gateway's DNS gate REJECTs forwarded port 53 (a direct resolver reopens the arbitrary-resolution channel)",
	3128: "port 3128 is the egress proxy's own port",
}

// ParseDirectTarget validates one `directAllow` entry. IPv4 unicast only
// (the enforcement path is the IPv4 privnet ACL), no CIDR, no hostnames.
// Targets inside the private subnet or the shared egress subnet are
// rejected: the gateway's own SSH control plane and other sandboxes' egress
// addresses are not sandbox-reachable by design (the host itself is reached
// through `hostServices`, not here).
func ParseDirectTarget(t DirectTarget) (DirectTarget, error) {
	ipStr := strings.TrimSpace(t.IP)
	if ipStr == "" {
		return DirectTarget{}, fmt.Errorf("directAllow entry with empty ip")
	}
	ip := net.ParseIP(ipStr)
	if ip == nil {
		return DirectTarget{}, fmt.Errorf("directAllow ip %q is not an IP address (IPv4 literal only — no hostnames, no CIDR)", t.IP)
	}
	v4 := ip.To4()
	if v4 == nil {
		return DirectTarget{}, fmt.Errorf("directAllow ip %q is not IPv4 (the private-NIC ACL is IPv4)", t.IP)
	}
	if v4.IsLoopback() || v4.IsUnspecified() || v4.IsMulticast() || v4.IsLinkLocalUnicast() || v4.IsLinkLocalMulticast() {
		return DirectTarget{}, fmt.Errorf("directAllow ip %q is not a unicast host address", t.IP)
	}
	if v4.Equal(net.IPv4bcast) {
		return DirectTarget{}, fmt.Errorf("directAllow ip %q is the broadcast address", t.IP)
	}
	for _, reserved := range []struct {
		cidr string
		why  string
	}{
		{"10.42.0.0/16", "the private sandbox network — the gateway's own control plane lives there; reach host services with `hostServices` instead"},
		{"192.168.64.0/24", "the shared egress network — other sandboxes' gateway addresses live there and the gateway NIC ACL denies the prefix; reach the host with `hostServices` instead"},
	} {
		_, ipnet, err := net.ParseCIDR(reserved.cidr)
		if err != nil {
			return DirectTarget{}, err
		}
		if ipnet.Contains(v4) {
			return DirectTarget{}, fmt.Errorf("directAllow ip %q is inside %s: %s", t.IP, reserved.cidr, reserved.why)
		}
	}
	if len(t.Ports) == 0 {
		return DirectTarget{}, fmt.Errorf("directAllow ip %q lists no ports (give at least one TCP port, e.g. 22)", t.IP)
	}
	seen := map[int]bool{}
	ports := make([]int, 0, len(t.Ports))
	for _, p := range t.Ports {
		if p < 1 || p > 65535 {
			return DirectTarget{}, fmt.Errorf("directAllow ip %q port %d out of range 1-65535", t.IP, p)
		}
		if why, reserved := reservedDirectPorts[p]; reserved {
			return DirectTarget{}, fmt.Errorf("directAllow ip %q port %d is reserved: %s", t.IP, p, why)
		}
		if seen[p] {
			continue
		}
		seen[p] = true
		ports = append(ports, p)
	}
	sort.Ints(ports)
	return DirectTarget{IP: v4.String(), Ports: ports}, nil
}

// ValidateDirectAllow normalises and validates the profile's direct targets:
// every entry parsed, duplicate IPs merged (their port sets united), the
// result sorted by IP then port. Deterministic output is the re-apply gate's
// input (state snapshot vs profile), so ordering can never flap.
func ValidateDirectAllow(targets []DirectTarget) ([]DirectTarget, error) {
	if len(targets) == 0 {
		return []DirectTarget{}, nil
	}
	merged := map[string]map[int]bool{}
	for _, t := range targets {
		norm, err := ParseDirectTarget(t)
		if err != nil {
			return nil, err
		}
		set := merged[norm.IP]
		if set == nil {
			set = map[int]bool{}
			merged[norm.IP] = set
		}
		for _, p := range norm.Ports {
			set[p] = true
		}
	}
	ips := make([]string, 0, len(merged))
	for ip := range merged {
		ips = append(ips, ip)
	}
	sort.Slice(ips, func(i, j int) bool { return ipLess(ips[i], ips[j]) })
	out := make([]DirectTarget, 0, len(ips))
	for _, ip := range ips {
		ports := make([]int, 0, len(merged[ip]))
		for p := range merged[ip] {
			ports = append(ports, p)
		}
		sort.Ints(ports)
		out = append(out, DirectTarget{IP: ip, Ports: ports})
	}
	return out, nil
}

// DirectRules flattens the normalised targets into the (ip, port) pairs the
// backends enforce.
func DirectRules(targets []DirectTarget) []DirectRule {
	out := make([]DirectRule, 0, len(targets))
	for _, t := range targets {
		for _, p := range t.Ports {
			out = append(out, DirectRule{IP: t.IP, Port: p})
		}
	}
	return out
}

// ipLess orders IPv4 addresses numerically (not lexically: .9 before .10).
func ipLess(a, b string) bool {
	ia, ib := net.ParseIP(a).To4(), net.ParseIP(b).To4()
	if ia == nil || ib == nil {
		return a < b
	}
	for i := 0; i < 4; i++ {
		if ia[i] != ib[i] {
			return ia[i] < ib[i]
		}
	}
	return false
}
