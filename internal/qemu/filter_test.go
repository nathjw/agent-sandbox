package qemu

import (
	"bytes"
	"encoding/binary"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	"asb/internal/virt"
)

func testSpec() virt.EgressSpec {
	return virt.EgressSpec{
		SandboxVM: "sandbox", GatewayVM: "gateway",
		PrivateNetwork: "priv", EgressNetwork: "asb-egress",
		GatewayPrivIP: "10.42.2.2", GatewayEgressIP: "192.168.64.2",
		EgressCIDR: "192.168.64.0/24", HostIP: "192.168.64.1",
		HostServicePorts: []int{4000},
		DirectRules:      []virt.DirectRule{{IP: "192.0.2.1", Port: 22}, {IP: "192.0.2.2", Port: 23}},
	}
}

func packet(src, dst peer, proto byte, sp, dp uint16) []byte {
	frame := make([]byte, 54)
	copy(frame, dst.mac)
	copy(frame[6:], src.mac)
	frame[12] = 8
	frame[14] = 0x45
	frame[17] = 40
	frame[23] = proto
	copy(frame[26:], src.ip.AsSlice())
	copy(frame[30:], dst.ip.AsSlice())
	binary.BigEndian.PutUint16(frame[34:], sp)
	binary.BigEndian.PutUint16(frame[36:], dp)
	if proto == 6 {
		frame[46] = 0x50
		frame[47] = 2
	} else {
		frame[39] = 20
	}
	return frame
}

func TestPrivatePolicy(t *testing.T) {
	f, err := newFilter(testSpec())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		dst   string
		proto byte
		port  uint16
		want  bool
	}{
		{"10.42.2.2", 6, 3128, true}, {"10.42.2.2", 17, 53, true}, {"10.42.2.2", 6, 53, false},
		{"10.42.2.2", 6, 22, false}, {"10.42.3.2", 6, 3128, false}, {"10.42.3.2", 17, 53, false},
		{"192.0.2.1", 6, 22, true}, {"192.0.2.1", 6, 23, false}, {"192.0.2.2", 6, 22, false},
		{"192.0.2.2", 6, 23, true}, {"192.0.2.2", 17, 23, false}, {"192.168.64.1", 6, 4000, false},
		{"8.8.8.8", 17, 53, false}, {"1.1.1.1", 6, 443, false},
	} {
		dst := f.gateway
		dst.ip = netip.MustParseAddr(tc.dst)
		request := packet(f.sandbox, dst, tc.proto, 34567, tc.port)
		reply := packet(dst, f.sandbox, tc.proto, tc.port, 34567)
		if tc.proto == 6 {
			reply[47] = 0x12
		}
		if f.allow(toSandbox, reply) {
			t.Fatalf("unsolicited reply from %v", tc)
		}
		if got := f.allow(fromSandbox, request); got != tc.want {
			t.Errorf("request %v allowed=%t", tc, got)
		}
		if got := f.allow(toSandbox, reply); got != tc.want {
			t.Errorf("reply %v allowed=%t", tc, got)
		}
	}
	for k := range f.flows {
		f.flows[k] = time.Now().Add(-time.Hour)
	}
	if f.allow(toSandbox, packet(f.gateway, f.sandbox, 6, 3128, 34567)) {
		t.Fatal("expired reply")
	}
}

func TestRejectMalformedOrSpoofed(t *testing.T) {
	f, err := newFilter(testSpec())
	if err != nil {
		t.Fatal(err)
	}
	p := packet(f.sandbox, f.gateway, 6, 3333, 3128)
	for i := 0; i < len(p); i++ {
		if f.allow(fromSandbox, p[:i]) {
			t.Errorf("accepted truncated packet of length %d", i)
		}
	}
	for offset, value := range map[int]byte{0: 0, 6: 0, 12: 0x86, 14: 0x46, 20: 0x20, 21: 1, 23: 1, 29: 11, 46: 0, 47: 16} {
		b := bytes.Clone(p)
		b[offset] = value
		if f.allow(fromSandbox, b) {
			t.Errorf("accepted packet altered at byte %d", offset)
		}
	}
	arp := make([]byte, 42)
	copy(arp[6:], f.sandbox.mac)
	copy(arp[12:], []byte{8, 6, 0, 1, 8, 0, 6, 4, 0, 1})
	copy(arp[22:], f.sandbox.mac)
	copy(arp[28:], f.sandbox.ip.AsSlice())
	copy(arp[38:], f.gateway.ip.AsSlice())
	if !f.allow(fromSandbox, arp) {
		t.Fatal("legitimate ARP denied")
	}
	arp[31]++
	if f.allow(fromSandbox, arp) {
		t.Fatal("spoofed ARP")
	}
}

func TestGatewayPolicy(t *testing.T) {
	f, err := newFilter(testSpec())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		dst  string
		port uint16
		want bool
	}{
		{"192.168.64.1", 4000, true}, {"192.168.64.1", 4001, false}, {"192.168.64.3", 4000, false},
		{"127.0.0.1", 4000, false}, {"10.42.2.10", 443, false}, {"1.1.1.1", 443, true},
	} {
		dst := peer{ip: netip.MustParseAddr(tc.dst)}
		b := packet(f.egress, dst, 6, 34567, tc.port)
		if got := f.allow(toNAT, b); got != tc.want {
			t.Errorf("gateway %v allowed=%t", tc, got)
		}
		b[29]++
		if f.allow(toNAT, b) {
			t.Fatal("spoofed gateway")
		}
	}
}

func TestFilterPolicyValidation(t *testing.T) {
	for _, rule := range []virt.DirectRule{{IP: "invalid", Port: 80}, {IP: "192.168.64.5", Port: 80}, {IP: "10.42.1.2", Port: 22}, {IP: "1.1.1.1", Port: 53}, {IP: "1.1.1.1", Port: 65536}} {
		spec := testSpec()
		spec.DirectRules = []virt.DirectRule{rule}
		if _, err := newFilter(spec); err == nil {
			t.Errorf("invalid grant: %v", rule)
		}
	}
}

func TestStreamFrames(t *testing.T) {
	var current atomic.Pointer[filter]
	f, err := newFilter(testSpec())
	if err != nil {
		t.Fatal(err)
	}
	current.Store(f)
	framed := func(port uint16) []byte {
		p := packet(f.sandbox, f.gateway, 6, 3333, port)
		return append(binary.BigEndian.AppendUint32(nil, uint32(len(p))), p...)
	}
	var out bytes.Buffer
	allowed := framed(3128)
	in := append(framed(22), allowed...)
	in = append(in, 255, 255, 255, 255)
	if err := forward(&current, bytes.NewReader(in), &out, fromSandbox); err == nil || !bytes.Equal(out.Bytes(), allowed) {
		t.Fatalf("unexpected stream result: %v, %x", err, out.Bytes())
	}
}
