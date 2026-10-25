package app

import (
	"testing"

	"asb/internal/create"
	"asb/internal/state"
	"asb/internal/vmfactory"
)

// Wiring contract: the gateway's EGRESS IP must ride GatewayEgressIP in BOTH
// call sites that build virt.EgressSpec (the libvirt backend pins
// clean-traffic to it; Hyper-V ignores the field). The value is sourced
// from the CIDR octet via network.EgressIP - the same constant the egress
// netplan push rendered at create time, so a re-apply can never drift from
// the create-time address.

// TestCreateWiringEgressSpecCarriesGatewayEgressIP: the create pipeline's
// ApplyFirewall adapter derives the egress IP from the allocated octet.
func TestCreateWiringEgressSpecCarriesGatewayEgressIP(t *testing.T) {
	o := &CreateOrchestrator{Env: nil} // egressSpec is pure - no Env touch
	names := create.VMNames{
		SandboxVM: "asb-sbx-sbx-abc123",
		GatewayVM: "asb-gw-sbx-abc123",
		PrivateSw: "asb-net-sbx",
		EgressSw:  "asb-egress",
	}
	cx := c2(o, names, 7, vmfactory.Sizing{}, nil)
	spec := (&createHyperv{o: o, cx: cx}).egressSpec([]int{4000, 8443}, []create.DirectRuleRef{{IP: "192.168.1.50", Port: 22}})

	if spec.GatewayEgressIP != "192.168.64.7" {
		t.Errorf("GatewayEgressIP = %q, want 192.168.64.7 (network.EgressIP of octet 7)", spec.GatewayEgressIP)
	}
	if spec.GatewayPrivIP != "10.42.7.2" {
		t.Errorf("GatewayPrivIP = %q, want 10.42.7.2", spec.GatewayPrivIP)
	}
	if spec.SandboxVM != names.SandboxVM || spec.GatewayVM != names.GatewayVM ||
		spec.PrivateNetwork != names.PrivateSw || spec.EgressNetwork != names.EgressSw {
		t.Errorf("names not carried: %+v", spec)
	}
	if len(spec.HostServicePorts) != 2 || spec.HostServicePorts[0] != 4000 {
		t.Errorf("ports not carried: %v", spec.HostServicePorts)
	}
	if len(spec.DirectRules) != 1 || spec.DirectRules[0].IP != "192.168.1.50" || spec.DirectRules[0].Port != 22 {
		t.Errorf("direct rules not carried: %+v", spec.DirectRules)
	}
}

// TestEgressSpecForReapplyCarriesGatewayEgressIP: the warm-run re-apply
// sources the egress IP from the persisted state's CIDROctet.
func TestEgressSpecForReapplyCarriesGatewayEgressIP(t *testing.T) {
	st := &state.State{
		ID: "sbx",
		VMS: &state.VMS{
			Sandbox:   state.VMRef{Name: "asb-sbx-sbx-abc123"},
			Gateway:   state.VMRef{Name: "asb-gw-sbx-abc123", IP: "10.42.5.2"},
			VSwitch:   "asb-net-sbx",
			CIDROctet: 5,
		},
	}
	spec := egressSpecForReapply(st, []int{3000}, nil)

	if spec.GatewayEgressIP != "192.168.64.5" {
		t.Errorf("GatewayEgressIP = %q, want 192.168.64.5 (network.EgressIP of CIDROctet 5)", spec.GatewayEgressIP)
	}
	if spec.GatewayPrivIP != "10.42.5.2" {
		t.Errorf("GatewayPrivIP = %q, want the persisted mgmt-record IP", spec.GatewayPrivIP)
	}
	if spec.SandboxVM != "asb-sbx-sbx-abc123" || spec.GatewayVM != "asb-gw-sbx-abc123" ||
		spec.PrivateNetwork != "asb-net-sbx" || spec.EgressNetwork != "asb-egress" {
		t.Errorf("state fields not carried: %+v", spec)
	}
}

// The re-apply spec must be field-identical in shape to the create-time one
// (one policy source, two enforcement points - a drift would make every
// warm run re-render different rules than create did).
func TestEgressSpecCreateAndReapplyAgree(t *testing.T) {
	o := &CreateOrchestrator{Env: nil}
	names := create.VMNames{SandboxVM: "sbx", GatewayVM: "gw", PrivateSw: "asb-net-x", EgressSw: "asb-egress"}
	createSpec := (&createHyperv{o: o, cx: c2(o, names, 3, vmfactory.Sizing{}, nil)}).egressSpec(nil, nil)
	reapplySpec := egressSpecForReapply(&state.State{
		VMS: &state.VMS{Gateway: state.VMRef{IP: "10.42.3.2"}, VSwitch: "asb-net-x", CIDROctet: 3},
	}, nil, nil)

	if createSpec.EgressCIDR != reapplySpec.EgressCIDR ||
		createSpec.HostIP != reapplySpec.HostIP ||
		createSpec.EgressNetwork != reapplySpec.EgressNetwork ||
		createSpec.GatewayEgressIP != reapplySpec.GatewayEgressIP {
		t.Errorf("create %+v and reapply %+v disagree on the shared constants", createSpec, reapplySpec)
	}
}
