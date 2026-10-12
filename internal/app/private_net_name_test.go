package app

import "testing"

// TestPrivateNetworkNameFor pins the §3 topology split (T5): libvirt
// isolated networks are asb-priv-<id> (the prefix roleForNetwork buckets as
// the private NIC role); Hyper-V Internal vSwitches keep asb-net-<id>; an
// unresolved provider keeps the historical form.
func TestPrivateNetworkNameFor(t *testing.T) {
	cases := []struct {
		providerID, id, want string
	}{
		{"libvirt", "sbx1", "asb-priv-sbx1"},
		{"hyperv", "sbx1", "asb-net-sbx1"},
		{"", "sbx1", "asb-net-sbx1"},
		{"somethingelse", "sbx1", "asb-net-sbx1"},
	}
	for _, c := range cases {
		if got := privateNetworkNameFor(c.providerID, c.id); got != c.want {
			t.Errorf("privateNetworkNameFor(%q, %q) = %q, want %q", c.providerID, c.id, got, c.want)
		}
	}
}

// TestProviderIDOf covers the nil-safe provider-ID resolution.
func TestProviderIDOf(t *testing.T) {
	if got := providerIDOf(nil); got != "" {
		t.Fatalf("providerIDOf(nil) = %q, want \"\"", got)
	}
	if got := providerIDOf(failingProvider{}); got != "" {
		// failingProvider's "" keeps {{ASB_PROVIDER}} discipline; the name
		// helper must treat it as the historical form.
		t.Fatalf("failingProvider ID = %q", got)
	}
}
