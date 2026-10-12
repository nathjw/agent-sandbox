// T5b: the per-sandbox private-network name is PROVIDER-OWNED
// (virt.Provider.PrivateNetworkName) — app holds no per-provider vocabulary,
// so there is no resolver left to pin here. These tests pin the WIRING: the
// dispatch hands through the right backend names (the backends' own
// service_test.go pin the values; this pins that constructProvider routes
// them).

package app

import "testing"

// TestConstructProviderNamesDispatch: the naming facts ride the interface —
// hyperv keeps the Internal vSwitch + Default Switch, libvirt the isolated
// asb-priv- network + asb-mgmt (§3 topology).
func TestConstructProviderNamesDispatch(t *testing.T) {
	hv := (&Env{}).constructProvider(providerHyperv)
	if got, want := hv.PrivateNetworkName("sbx1"), "asb-net-sbx1"; got != want {
		t.Errorf("hyperv PrivateNetworkName(sbx1) = %q, want %q", got, want)
	}
	if got, want := hv.MgmtNetworkName(), "Default Switch"; got != want {
		t.Errorf("hyperv MgmtNetworkName() = %q, want %q", got, want)
	}
	lv := (&Env{}).constructProvider(providerLibvirt)
	if got, want := lv.PrivateNetworkName("sbx1"), "asb-priv-sbx1"; got != want {
		t.Errorf("libvirt PrivateNetworkName(sbx1) = %q, want %q", got, want)
	}
	if got, want := lv.MgmtNetworkName(), "asb-mgmt"; got != want {
		t.Errorf("libvirt MgmtNetworkName() = %q, want %q", got, want)
	}
}
