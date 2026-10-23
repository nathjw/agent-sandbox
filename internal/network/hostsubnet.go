package network

import (
	"net"
	"strings"
)

// subnetOctetPrefix is the first two octets of every sandbox privnet
// (10.42.<N>.0/24, N in [MinOctet..MaxOctet]).
const subnetOctetPrefix = "10.42."

// HostSubnetOctet reports the octet of a sandbox subnet THIS HOST is already
// on, or 0 when the host is not on one.
//
// It exists for the nested case: a sandbox running `asb` creates sandboxes of
// its own, and the octet allocator must not hand out the subnet the host itself
// occupies. If it did, the inner gateway would take the host's gateway address,
// and every chained egress request would route back to itself — a silent
// total-egress failure whose symptoms (readiness fail, no internet) look
// nothing like an address collision.
//
// Detection is interface-based (no config): any up interface holding an address
// inside 10.42.0.0/16 names the octet. A plain host is not on that range, so
// this returns 0 and allocation is unchanged.
func HostSubnetOctet() int {
	ifaces, err := net.Interfaces()
	if err != nil {
		return 0
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipNet, ok := addr.(*net.IPNet)
			if !ok || ipNet.IP.To4() == nil {
				continue
			}
			s := ipNet.IP.To4().String()
			if !strings.HasPrefix(s, subnetOctetPrefix) {
				continue
			}
			parts := strings.Split(s, ".")
			if len(parts) != 4 {
				continue
			}
			n := 0
			for _, c := range parts[2] {
				if c < '0' || c > '9' {
					n = 0
					break
				}
				n = n*10 + int(c-'0')
			}
			if n >= MinOctet && n <= MaxOctet {
				return n
			}
		}
	}
	return 0
}
