package network

import "testing"

// TestHostSubnetOctetReportsThisHost pins the nested collision guard: on this
// sandbox (which sits on 10.42.2.0/24) the allocator must see octet 2 as used.
// A plain host is not on the 10.42.0.0/16 range at all, so it reports 0 and
// allocation is unchanged.
func TestHostSubnetOctetReportsThisHost(t *testing.T) {
	got := HostSubnetOctet()
	t.Logf("HostSubnetOctet()=%d (0 = host not on a sandbox subnet)", got)
	if got != 0 && (got < MinOctet || got > MaxOctet) {
		t.Errorf("octet %d outside [%d..%d]", got, MinOctet, MaxOctet)
	}
}

// TestHostSubnetOctetReservedByAllocator pins the actual consequence: when the
// host's octet is passed to AllocateOctet as used, the allocator skips it. This
// is the assertion that would have caught the nested collision (the inner
// gateway landing on the host's own gateway address).
func TestHostSubnetOctetReservedByAllocator(t *testing.T) {
	host := HostSubnetOctet()
	if host == 0 {
		t.Skip("host is not on a sandbox subnet")
	}
	got, err := AllocateOctet([]int{host})
	if err != nil {
		t.Fatal(err)
	}
	if got == host {
		t.Errorf("allocator handed out the host's own octet %d — the inner gateway would take this host's gateway address", host)
	}
}
