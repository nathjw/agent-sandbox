package network

import (
	"strings"
	"testing"
)

// Byte-exact YAML for the post-clone shapes (template-string assertions).
func TestPrivnetNetplanSandboxByteExact(t *testing.T) {
	got, err := PrivnetNetplan("00155D012345", "10.42.5.10", "10.42.5.2", true)
	if err != nil {
		t.Fatal(err)
	}
	want := `network:
  version: 2
  ethernets:
    privnet:
      match:
        macaddress: 00:15:5d:01:23:45
      set-name: privnet
      dhcp4: false
      addresses: [10.42.5.10/24]
      routes:
        - to: default
          via: 10.42.5.2
      nameservers:
        addresses: [10.42.5.2]
`
	if got != want {
		t.Errorf("sandbox privnet:\n got %q\nwant %q", got, want)
	}
}

func TestPrivnetNetplanGatewayByteExact(t *testing.T) {
	got, err := PrivnetNetplan("00155D012345", "10.42.5.2", "", false)
	if err != nil {
		t.Fatal(err)
	}
	want := `network:
  version: 2
  ethernets:
    privnet:
      match:
        macaddress: 00:15:5d:01:23:45
      set-name: privnet
      dhcp4: false
      addresses: [10.42.5.2/24]
`
	if got != want {
		t.Errorf("gateway privnet:\n got %q\nwant %q", got, want)
	}
}

func TestEgressNetplanByteExact(t *testing.T) {
	got, err := EgressNetplan("00155D012345", 5)
	if err != nil {
		t.Fatal(err)
	}
	want := `network:
  version: 2
  ethernets:
    egress:
      match:
        macaddress: 00:15:5d:01:23:45
      set-name: egress
      dhcp4: false
      mtu: 1360
      addresses: [192.168.64.5/24]
      routes:
        - to: 0.0.0.0/0
          via: 192.168.64.1
          metric: 50
      nameservers:
        addresses: [1.1.1.1, 8.8.8.8]
`
	if got != want {
		t.Errorf("egress:\n got %q\nwant %q", got, want)
	}
}

func TestNormalizeMACTable(t *testing.T) {
	cases := []struct{ in, want string }{
		{"00155D012345", "00:15:5d:01:23:45"},
		{"00:15:5D:01:23:45", "00:15:5d:01:23:45"},
		{"00-15-5d-01-23-45", "00:15:5d:01:23:45"},
	}
	for _, c := range cases {
		got, err := NormalizeMAC(c.in)
		if err != nil || got != c.want {
			t.Errorf("NormalizeMAC(%q) = %q, %v; want %q", c.in, got, err, c.want)
		}
	}
	for _, bad := range []string{"", "abc", "zz155d012345", "00155d0123456"} {
		if _, err := NormalizeMAC(bad); err == nil {
			t.Errorf("NormalizeMAC(%q) must error", bad)
		}
	}
}

func TestDetachedApplyCommand(t *testing.T) {
	got := DetachedApplyCommand()
	for _, want := range []string{"systemd-run", "--no-block", "netplan apply"} {
		if !strings.Contains(got, want) {
			t.Errorf("detached apply missing %q: %s", want, got)
		}
	}
	if strings.Contains(got, "netplan apply &&") {
		t.Error("apply must be detached, not chained")
	}
}

func TestAddressHelpers(t *testing.T) {
	if SubnetFor(5) != "10.42.5.0/24" || SandboxIP(5) != "10.42.5.10" ||
		GatewayIP(5) != "10.42.5.2" || EgressIP(5) != "192.168.64.5" {
		t.Fatal("address helpers drifted from the documented values")
	}
}

func TestAllocateOctet(t *testing.T) {
	n, err := AllocateOctet(nil)
	if err != nil || n != 2 {
		t.Errorf("first = %d, %v", n, err)
	}
	n, err = AllocateOctet([]int{2, 3, 5})
	if err != nil || n != 4 {
		t.Errorf("scan = %d, %v", n, err)
	}
	// bounds: [2..254]
	all := make([]int, 0, 253)
	for i := 2; i <= 254; i++ {
		all = append(all, i)
	}
	if _, err := AllocateOctet(all); err == nil || !strings.Contains(err.Error(), "no free subnet octet") {
		t.Errorf("exhaustion: %v", err)
	}
	// 1-reserved: an allocation must never return 1
	n, _ = AllocateOctet(nil)
	if n < 2 {
		t.Errorf("allocation below MinOctet: %d", n)
	}
}
