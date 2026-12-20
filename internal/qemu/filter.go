package qemu

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"net"
	"net/netip"
	"sync"
	"time"

	"asb/internal/network"
	"asb/internal/virt"
)

// The private link has exactly two peers. Frames are inspected on the
// host, including return traffic. Only the trusted gateway has a NAT link.
type direction int

const (
	fromSandbox direction = iota
	toSandbox
	toNAT
	fromNAT
)

type peer struct {
	ip  netip.Addr
	mac net.HardwareAddr
}

type flow struct {
	remote netip.AddrPort
	local  uint16
	proto  byte
}

type filter struct {
	sync.Mutex
	sandbox, gateway, egress, host peer
	direct                         map[netip.AddrPort]bool
	services                       map[uint16]bool
	flows                          map[flow]time.Time
	nextSweep                      time.Time
}

var egressPrefix = netip.MustParsePrefix("192.168.64.0/24")
var privatePrefix = netip.MustParsePrefix("10.42.0.0/16")

func newFilter(spec virt.EgressSpec) (*filter, error) {
	ip, err := netip.ParseAddr(spec.GatewayPrivIP)
	if err != nil || !privatePrefix.Contains(ip) {
		return nil, fmt.Errorf("invalid private gateway %q", spec.GatewayPrivIP)
	}
	n := int(ip.As4()[2])
	if n < network.MinOctet || n > network.MaxOctet || spec.GatewayPrivIP != network.GatewayIP(n) || spec.GatewayEgressIP != network.EgressIP(n) || spec.HostIP != "192.168.64.1" || spec.EgressCIDR != egressPrefix.String() || spec.PrivateNetwork == "" || spec.EgressNetwork == "" || spec.SandboxVM == "" || spec.GatewayVM == "" || spec.SandboxVM == spec.GatewayVM {
		return nil, fmt.Errorf("invalid pair or network for %s", spec.PrivateNetwork)
	}
	nic := func(name, link, addr string) peer {
		mac, _ := net.ParseMAC(macFor(name, link))
		return peer{netip.MustParseAddr(addr), mac}
	}
	f := &filter{
		sandbox: nic(spec.SandboxVM, spec.PrivateNetwork, network.SandboxIP(n)),
		gateway: nic(spec.GatewayVM, spec.PrivateNetwork, spec.GatewayPrivIP),
		egress:  nic(spec.GatewayVM, spec.EgressNetwork, spec.GatewayEgressIP),
		host:    peer{ip: netip.MustParseAddr(spec.HostIP)},
		direct:  map[netip.AddrPort]bool{}, services: map[uint16]bool{}, flows: map[flow]time.Time{},
	}
	for _, p := range spec.HostServicePorts {
		if p <= 0 || p > 65535 {
			return nil, fmt.Errorf("invalid host service port %d", p)
		}
		f.services[uint16(p)] = true
	}
	for _, rule := range spec.DirectRules {
		addr, err := netip.ParseAddr(rule.IP)
		if err != nil || !addr.Is4() || !addr.IsGlobalUnicast() || privatePrefix.Contains(addr) || egressPrefix.Contains(addr) || rule.Port <= 0 || rule.Port > 65535 || rule.Port == 53 || rule.Port == 3128 {
			return nil, fmt.Errorf("invalid direct rule %v", rule)
		}
		f.direct[netip.AddrPortFrom(addr, uint16(rule.Port))] = true
	}
	return f, nil
}

func addr(b []byte) netip.Addr { return netip.AddrFrom4([4]byte(b)) }
func u16(b []byte) uint16      { return binary.BigEndian.Uint16(b) }

// Allow only ARP between the pinned neighbours. The user-mode NAT backend
// owns its MAC, so only its IP is pinned on the host side.
func arp(frame []byte, src, dst peer) bool {
	if len(frame) < 42 || !bytes.Equal(frame[14:20], []byte{0, 1, 8, 0, 6, 4}) {
		return false
	}
	op := u16(frame[20:])
	return (op == 1 || op == 2) && bytes.Equal(frame[22:28], frame[6:12]) && addr(frame[28:]) == src.ip && addr(frame[38:]) == dst.ip
}

func (f *filter) allow(d direction, b []byte) bool {
	var src, dst peer
	switch d {
	case fromSandbox:
		src, dst = f.sandbox, f.gateway
	case toSandbox:
		src, dst = f.gateway, f.sandbox
	case toNAT:
		src, dst = f.egress, f.host
	case fromNAT:
		src, dst = f.host, f.egress
	default:
		return false
	}
	if len(b) < 14 || src.mac != nil && !bytes.Equal(src.mac, b[6:12]) {
		return false
	}
	if u16(b[12:]) == 0x806 {
		return arp(b, src, dst)
	}
	// Reject VLAN, IPv6, IP options, fragments and inconsistent lengths.
	if u16(b[12:]) != 0x800 || len(b) < 34 || b[14] != 0x45 || u16(b[20:])&0xbfff != 0 || dst.mac != nil && !bytes.Equal(dst.mac, b[:6]) {
		return false
	}
	n := int(u16(b[16:]))
	if n < 20 || n > len(b)-14 {
		return false
	}
	source, target := addr(b[26:]), addr(b[30:])
	if d == fromNAT {
		return target == f.egress.ip
	}
	if d != toSandbox && source != src.ip {
		return false
	}
	proto := b[23]
	payload := b[34 : 14+n]
	if d == toNAT {
		if egressPrefix.Contains(target) {
			return target == f.host.ip && proto == 6 && len(payload) >= 20 && f.services[u16(payload[2:])]
		}
		return target.IsGlobalUnicast() && !privatePrefix.Contains(target)
	}
	if proto == 6 {
		if len(payload) < 20 || payload[12]>>4 < 5 || int(payload[12]>>4)*4 > len(payload) {
			return false
		}
	} else if proto != 17 || len(payload) < 8 || int(u16(payload[4:])) != len(payload) {
		return false
	}
	local, remote := u16(payload), u16(payload[2:])
	if d == toSandbox {
		if target != f.sandbox.ip {
			return false
		}
		local, remote, target = remote, local, source
	}
	key := flow{netip.AddrPortFrom(target, remote), local, proto}
	if !(target == f.gateway.ip && (proto == 6 && remote == 3128 || proto == 17 && remote == 53) || proto == 6 && f.direct[key.remote]) {
		return false
	}
	return f.track(d, key, payload, time.Now())
}

// Only a sandbox SYN or DNS request can establish a reverse path.
// Expire idle entries and bound memory even for a hostile sender.
func (f *filter) track(d direction, key flow, payload []byte, now time.Time) bool {
	f.Lock()
	defer f.Unlock()
	if now.After(f.nextSweep) {
		for k, deadline := range f.flows {
			if !deadline.After(now) {
				delete(f.flows, k)
			}
		}
		f.nextSweep = now.Add(30 * time.Second)
	}
	if d == toSandbox && key.proto == 6 && payload[13]&0x12 == 2 {
		return false // a SYN without ACK initiates a new connection
	}
	if !f.flows[key].After(now) {
		if d != fromSandbox || len(f.flows) >= 65536 || key.proto == 6 && payload[13]&0x17 != 2 {
			return false
		}
	}
	if key.proto == 17 {
		if d == toSandbox {
			delete(f.flows, key)
		} else {
			f.flows[key] = now.Add(30 * time.Second)
		}
	} else if payload[13]&4 != 0 {
		delete(f.flows, key)
	} else {
		f.flows[key] = now.Add(time.Hour)
	}
	return true
}
