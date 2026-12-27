// Egress tests: golden filter XML per role (rule order, direction,
// state attributes, priority ordering, IP-parameterisation), the
// define-before-update sequencing, --live gating on domstate, temp-file
// cleanup on failure, idempotent re-apply (UUID carry), and the pure
// helpers (sandbox priv-IP derivation, the NIC-update plan). Same harness
// as service_test.go: the stub binary, LIBVIRT_TEST_* env vars, no daemons.
package libvirt

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"

	"asb/internal/virt"
	"libvirt.org/go/libvirtxml"
)

// stubScopedEnv mirrors the stub binary's name-scoped output variable
// (LIBVIRT_TEST_<SUB>_<NAME>, upper-cased, non-alphanumerics → '_').
func stubScopedEnv(sub, name string) string {
	norm := func(s string) string {
		return strings.Map(func(r rune) rune {
			switch {
			case r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
				return r
			case r >= 'a' && r <= 'z':
				return r - 32
			default:
				return '_'
			}
		}, s)
	}
	return "LIBVIRT_TEST_" + norm(sub) + "_" + norm(name)
}

// egressSpec is the realistic input: sandbox pair on asb-priv-7 (octet 7),
// two host services, the statically-known egress IP.
func egressSpec() virt.EgressSpec {
	return virt.EgressSpec{
		SandboxVM:        "asb-sbx-x-abc123",
		GatewayVM:        "asb-gw-x-abc123",
		PrivateNetwork:   "asb-priv-7",
		GatewayPrivIP:    "10.42.7.2",
		EgressNetwork:    "asb-egress",
		EgressCIDR:       "192.168.64.0/24",
		HostIP:           "192.168.64.1",
		HostServicePorts: []int{8080, 9443},
		GatewayEgressIP:  "192.168.64.7",
	}
}

// goldenPrivSandbox is S1 verbatim (buildPrivSandboxFilterXML): clean-traffic
// chained, the two stateful outbound allows + their ESTABLISHED reply legs,
// the deny-all foundation last, IPv6 dropped.
const goldenPrivSandbox = `<filter name="asb-priv-sandbox" chain="root">
  <filterref filter="clean-traffic"></filterref>
  <rule action="accept" direction="out" priority="100">
    <tcp dstipaddr="$GATEWAY_IP" dstportstart="3128"></tcp>
  </rule>
  <rule action="accept" direction="out" priority="101">
    <udp dstipaddr="$GATEWAY_IP" dstportstart="53"></udp>
  </rule>
  <rule action="accept" direction="in" priority="102">
    <tcp srcipaddr="$GATEWAY_IP" state="ESTABLISHED" srcportstart="3128"></tcp>
  </rule>
  <rule action="accept" direction="in" priority="103">
    <udp srcipaddr="$GATEWAY_IP" state="ESTABLISHED" srcportstart="53"></udp>
  </rule>
  <rule action="drop" direction="inout" priority="600">
    <all></all>
  </rule>
  <rule action="drop" direction="inout" priority="601">
    <all-ipv6></all-ipv6>
  </rule>
</filter>`

// goldenPrivSandboxDirect is S1 WITH the direct-egress carve-outs: the proxy
// and DNS rules unchanged, then the zipped-list direct pair (out + its
// ESTABLISHED reply leg), then the deny-all foundation. The @1 iterator on
// BOTH variables is what makes libvirt pair ip[i] with port[i] instead of
// building the cross product.
const goldenPrivSandboxDirect = `<filter name="asb-priv-sandbox-direct" chain="root">
  <filterref filter="clean-traffic"></filterref>
  <rule action="accept" direction="out" priority="100">
    <tcp dstipaddr="$GATEWAY_IP" dstportstart="3128"></tcp>
  </rule>
  <rule action="accept" direction="out" priority="101">
    <udp dstipaddr="$GATEWAY_IP" dstportstart="53"></udp>
  </rule>
  <rule action="accept" direction="in" priority="102">
    <tcp srcipaddr="$GATEWAY_IP" state="ESTABLISHED" srcportstart="3128"></tcp>
  </rule>
  <rule action="accept" direction="in" priority="103">
    <udp srcipaddr="$GATEWAY_IP" state="ESTABLISHED" srcportstart="53"></udp>
  </rule>
  <rule action="accept" direction="out" priority="110">
    <tcp dstipaddr="$DIRECT_IP[@1]" dstportstart="$DIRECT_PORT[@1]"></tcp>
  </rule>
  <rule action="accept" direction="in" priority="310">
    <tcp srcipaddr="$DIRECT_IP[@1]" state="ESTABLISHED" srcportstart="$DIRECT_PORT[@1]"></tcp>
  </rule>
  <rule action="drop" direction="inout" priority="600">
    <all></all>
  </rule>
  <rule action="drop" direction="inout" priority="601">
    <all-ipv6></all-ipv6>
  </rule>
</filter>`

// goldenMgmt is S2/S3 (buildMgmtFilterXML): L2 accepts (no clean-traffic -
// DHCP NIC), DHCP-broadcast-out only, the established reply legs the ps1's
// stateful inbound rules imply, in-all, drop-out-all, v6 dropped.
const goldenMgmt = `<filter name="asb-mgmt" chain="root">
  <rule action="accept" direction="inout" priority="-650">
    <mac protocolid="ipv4"></mac>
  </rule>
  <filterref filter="allow-arp"></filterref>
  <rule action="accept" direction="out" priority="100">
    <udp dstipaddr="255.255.255.255" dstportstart="67"></udp>
  </rule>
  <rule action="accept" direction="out" priority="110">
    <tcp state="ESTABLISHED"></tcp>
  </rule>
  <rule action="accept" direction="out" priority="111">
    <udp state="ESTABLISHED"></udp>
  </rule>
  <rule action="accept" direction="in" priority="500">
    <all></all>
  </rule>
  <rule action="drop" direction="out" priority="600">
    <all></all>
  </rule>
  <rule action="drop" direction="inout" priority="601">
    <all-ipv6></all-ipv6>
  </rule>
</filter>`

// goldenEgressBase is S4 without host services (clean-traffic chained).
const goldenEgressBase = `<filter name="asb-egress-gw" chain="root">
  <filterref filter="clean-traffic"></filterref>
  <rule action="drop" direction="out" priority="500">
    <ip dstipaddr="$EGRESS_NET" dstipmask="$EGRESS_MASK"></ip>
  </rule>
  <rule action="accept" direction="out" priority="510">
    <all></all>
  </rule>
  <rule action="accept" direction="in" priority="520">
    <all></all>
  </rule>
  <rule action="drop" direction="out" priority="600">
    <all-ipv6></all-ipv6>
  </rule>
  <rule action="drop" direction="in" priority="601">
    <all-ipv6></all-ipv6>
  </rule>
</filter>`

// goldenEgressHS is S4 WITH the host-service carve-out - which MUST be
// evaluated before the /24 deny (priority 100 < 500).
const goldenEgressHS = `<filter name="asb-egress-gw-hs" chain="root">
  <filterref filter="clean-traffic"></filterref>
  <rule action="accept" direction="out" priority="100">
    <tcp dstipaddr="$HOST_IP" dstportstart="$HOST_PORTS"></tcp>
  </rule>
  <rule action="drop" direction="out" priority="500">
    <ip dstipaddr="$EGRESS_NET" dstipmask="$EGRESS_MASK"></ip>
  </rule>
  <rule action="accept" direction="out" priority="510">
    <all></all>
  </rule>
  <rule action="accept" direction="in" priority="520">
    <all></all>
  </rule>
  <rule action="drop" direction="out" priority="600">
    <all-ipv6></all-ipv6>
  </rule>
  <rule action="drop" direction="in" priority="601">
    <all-ipv6></all-ipv6>
  </rule>
</filter>`

// goldenEgressNoClean is the S4 variant when no static egress IP is known:
// allow-arp + the L2 accepts replace the clean-traffic chain.
const goldenEgressNoClean = `<filter name="asb-egress-gw" chain="root">
  <rule action="accept" direction="inout" priority="-650">
    <mac protocolid="ipv4"></mac>
  </rule>
  <filterref filter="allow-arp"></filterref>
  <rule action="drop" direction="out" priority="500">
    <ip dstipaddr="$EGRESS_NET" dstipmask="$EGRESS_MASK"></ip>
  </rule>
  <rule action="accept" direction="out" priority="510">
    <all></all>
  </rule>
  <rule action="accept" direction="in" priority="520">
    <all></all>
  </rule>
  <rule action="drop" direction="out" priority="600">
    <all-ipv6></all-ipv6>
  </rule>
  <rule action="drop" direction="in" priority="601">
    <all-ipv6></all-ipv6>
  </rule>
</filter>`

// TestGoldenFilterXML pins each role's XML byte-for-byte - the filters are
// pure constants (all values ride filterref parameters), so the goldens are
// static and every accidental rule/priority/attribute change breaks them.
func TestGoldenFilterXML(t *testing.T) {
	cases := map[string]struct {
		xml  string
		want string
	}{
		"priv-sandbox":   {mustFilterXML("priv-sandbox", func() (string, error) { return buildPrivSandboxFilterXML(false) }), goldenPrivSandbox},
		"priv-direct":    {mustFilterXML("priv-direct", func() (string, error) { return buildPrivSandboxFilterXML(true) }), goldenPrivSandboxDirect},
		"mgmt":           {mustFilterXML("mgmt", buildMgmtFilterXML), goldenMgmt},
		"egress-base":    {mustFilterXML("egress-base", func() (string, error) { return buildEgressGWFilterXML(false, true) }), goldenEgressBase},
		"egress-hs":      {mustFilterXML("egress-hs", func() (string, error) { return buildEgressGWFilterXML(true, true) }), goldenEgressHS},
		"egress-noclean": {mustFilterXML("egress-noclean", func() (string, error) { return buildEgressGWFilterXML(false, false) }), goldenEgressNoClean},
	}
	for name, tc := range cases {
		if tc.xml != tc.want {
			t.Errorf("%s filter drifted:\n got: %s\nwant: %s", name, tc.xml, tc.want)
		}
	}
}

// rulePriorities re-reads a golden through libvirtxml and returns the rules'
// priorities in document order (the first-match-wins spine).
func rulePriorities(t *testing.T, xml string) []int {
	t.Helper()
	var f libvirtxml.NWFilter
	if err := f.Unmarshal(xml); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	var got []int
	for _, e := range f.Entries {
		if e.Rule != nil {
			got = append(got, e.Rule.Priority)
		}
	}
	return got
}

// hasEstablishedRule reports whether the filter carries a state=ESTABLISHED
// rule in the given direction (the reply-traffic legs).
func hasEstablishedRule(t *testing.T, xml, direction string) bool {
	t.Helper()
	var f libvirtxml.NWFilter
	if err := f.Unmarshal(xml); err != nil {
		t.Fatal(err)
	}
	for _, e := range f.Entries {
		if e.Rule == nil || e.Rule.Direction != direction {
			continue
		}
		var proto *libvirtxml.NWFilterRuleCommonIP
		if e.Rule.TCP != nil {
			proto = &e.Rule.TCP.NWFilterRuleCommonIP
		} else if e.Rule.UDP != nil {
			proto = &e.Rule.UDP.NWFilterRuleCommonIP
		}
		if proto != nil && proto.State.Str != "" {
			if proto.State.Str != "ESTABLISHED" {
				t.Errorf("%s: %s state = %q, want ESTABLISHED", f.Name, direction, proto.State.Str)
			}
			return true
		}
	}
	return false
}

// TestEgressFilterRuleOrder asserts the ORDERING CONTRACTS structurally:
// allow rules precede their drops (lower priority = evaluated first), the
// S4 carve-out precedes the /24 deny, and the state
// attributes sit exactly where the ps1's -Stateful semantics imply.
func TestEgressFilterRuleOrder(t *testing.T) {
	cases := map[string]struct {
		xml string
		// non-decreasing priorities = first-match-wins in our favour
		want []int
	}{
		"priv-sandbox": {goldenPrivSandbox, []int{100, 101, 102, 103, 600, 601}},
		"mgmt":         {goldenMgmt, []int{-650, 100, 110, 111, 500, 600, 601}},
		"egress-hs":    {goldenEgressHS, []int{100, 500, 510, 520, 600, 601}},
	}
	for name, tc := range cases {
		got := rulePriorities(t, tc.xml)
		if len(got) != len(tc.want) {
			t.Fatalf("%s: rule priorities %v, want %v", name, got, tc.want)
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Errorf("%s: rule %d priority = %d, want %d (full: %v)", name, i, got[i], tc.want[i], got)
			}
		}
	}
	// S1: the reply legs are explicit (in, ESTABLISHED); the outbound
	// allows carry no state attr (nwfilter's default statematch adds
	// NEW,ESTABLISHED at instantiation - the explicit form is the sketch's)
	if !hasEstablishedRule(t, goldenPrivSandbox, "in") {
		t.Error("priv-sandbox must allow ESTABLISHED inbound (the ps1's -Stateful replies)")
	}
	if hasEstablishedRule(t, goldenPrivSandbox, "out") {
		t.Error("priv-sandbox outbound allows must not carry a state attr")
	}
	// S2/S3: the reply legs of host-initiated connections
	if !hasEstablishedRule(t, goldenMgmt, "out") {
		t.Error("mgmt must allow ESTABLISHED outbound or host→guest SSH dies")
	}
	// S4: stateless by ps1 parity (in-all + out-all)
	if hasEstablishedRule(t, goldenEgressBase, "in") || hasEstablishedRule(t, goldenEgressBase, "out") {
		t.Error("egress policy is stateless (ps1 parity: no -Stateful)")
	}
}

// TestGoldenNicDeviceXML pins the update-device payload: full interface with
// the source network, MAC, virtio model, and the parameterised filterref.
func TestGoldenNicDeviceXML(t *testing.T) {
	xml, err := buildNicDeviceXML("asb-priv-7", "52:54:00:aa:bb:cc", filterPrivSandbox,
		[]libvirtxml.DomainInterfaceFilterParam{
			param("GATEWAY_IP", "10.42.7.2"),
			param("IP", "10.42.7.10"),
		})
	if err != nil {
		t.Fatal(err)
	}
	want := `<interface type="network">
  <mac address="52:54:00:aa:bb:cc"></mac>
  <source network="asb-priv-7"></source>
  <model type="virtio"></model>
  <filterref filter="asb-priv-sandbox">
    <parameter name="GATEWAY_IP" value="10.42.7.2"></parameter>
    <parameter name="IP" value="10.42.7.10"></parameter>
  </filterref>
</interface>`
	if xml != want {
		t.Errorf("device XML drifted:\n got: %s\nwant: %s", xml, want)
	}
	// and it round-trips: the filterref + params survive libvirtxml
	var nic libvirtxml.DomainInterface
	if err := nic.Unmarshal(xml); err != nil {
		t.Fatal(err)
	}
	if nic.FilterRef == nil || nic.FilterRef.Filter != filterPrivSandbox || len(nic.FilterRef.Parameters) != 2 {
		t.Errorf("filterref round-trip broken: %+v", nic.FilterRef)
	}
}

// TestPlanNicUpdates: MAC precedence (domain XML WINS, deterministicMAC is
// the fallback), the per-NIC filter/parameter assignment, and the
// host-services list parameterisation.
func TestPlanNicUpdates(t *testing.T) {
	spec := egressSpec()
	// the sandbox domain XML carries NON-deterministic MACs on mgmt+priv -
	// those must win; the gateway doc is empty - deterministic fallback
	sandboxDoc := `<domain><devices>` +
		`<interface type='network'><mac address='52:54:00:de:ad:01'/><source network='asb-mgmt'/></interface>` +
		`<interface type='network'><mac address='52:54:00:de:ad:02'/><source network='asb-priv-7'/></interface>` +
		`</devices></domain>`
	got := planNicUpdates(spec, "10.42.7.10", "192.168.64.0", "24", map[string]string{
		spec.SandboxVM: sandboxDoc,
		spec.GatewayVM: "",
	})
	if len(got) != 5 {
		t.Fatalf("plan has %d NICs, want 5 (4 ps1 sections + the priv anti-spoof): %+v", len(got), got)
	}
	type want struct {
		vm, network, filter, mac string
		params                   map[string][]string
	}
	wants := []want{
		{spec.SandboxVM, "asb-priv-7", filterPrivSandbox, "52:54:00:de:ad:02", map[string][]string{
			"GATEWAY_IP": {"10.42.7.2"}, "IP": {"10.42.7.10"},
		}},
		{spec.SandboxVM, "asb-mgmt", filterMgmt, "52:54:00:de:ad:01", nil},
		{spec.GatewayVM, "asb-mgmt", filterMgmt, deterministicMAC(spec.GatewayVM, 0), nil},
		{spec.GatewayVM, "asb-priv-7", filterCleanTraffic, deterministicMAC(spec.GatewayVM, 1), map[string][]string{
			"IP": {"10.42.7.2"},
		}},
		{spec.GatewayVM, "asb-egress", filterEgressGWHS, deterministicMAC(spec.GatewayVM, 2), map[string][]string{
			"EGRESS_NET":  {"192.168.64.0"},
			"EGRESS_MASK": {"24"},
			"HOST_IP":     {"192.168.64.1"},
			"HOST_PORTS":  {"8080", "9443"},
			"IP":          {"192.168.64.7"},
		}},
	}
	for i, w := range wants {
		u := got[i]
		if u.vm != w.vm || u.network != w.network || u.filter != w.filter || u.mac != w.mac {
			t.Errorf("update %d = {%s %s filter=%s mac=%s}, want {%s %s filter=%s mac=%s}",
				i, u.vm, u.network, u.filter, u.mac, w.vm, w.network, w.filter, w.mac)
		}
		gotParams := map[string][]string{}
		for _, p := range u.params {
			gotParams[p.Name] = append(gotParams[p.Name], p.Value)
		}
		if len(gotParams) != len(w.params) {
			t.Errorf("update %d (%s) params = %v, want %v", i, w.network, gotParams, w.params)
		}
		for k, v := range w.params {
			if strings.Join(gotParams[k], ",") != strings.Join(v, ",") {
				t.Errorf("update %d (%s) param %s = %v, want %v", i, w.network, k, gotParams[k], v)
			}
		}
	}

	// no host services → the base filter, no HOST_* parameters
	spec.HostServicePorts = nil
	got = planNicUpdates(spec, "10.42.7.10", "192.168.64.0", "24", nil)
	if got[4].filter != filterEgressGW {
		t.Errorf("empty host services: filter = %s, want %s", got[4].filter, filterEgressGW)
	}
	for _, p := range got[4].params {
		if p.Name == "HOST_IP" || p.Name == "HOST_PORTS" {
			t.Errorf("empty host services must not carry %s", p.Name)
		}
	}

	// no GatewayEgressIP → no IP parameter on the egress NIC (no clean-traffic)
	spec = egressSpec()
	spec.GatewayEgressIP = ""
	got = planNicUpdates(spec, "10.42.7.10", "192.168.64.0", "24", nil)
	for _, p := range got[4].params {
		if p.Name == "IP" {
			t.Error("empty GatewayEgressIP must not pin an IP on the egress NIC")
		}
	}
}

// TestPlanNicUpdatesDirect: a profile with direct targets switches the
// sandbox priv NIC to the direct filter variant and carries the pairs as
// PARALLEL lists (all DIRECT_IP values, then all DIRECT_PORT values in the
// same order) - the filter's @1 iterator zips them into one rule per pair.
// Without targets the base filter and no DIRECT_* parameters ride.
func TestPlanNicUpdatesDirect(t *testing.T) {
	spec := egressSpec()
	spec.DirectRules = []virt.DirectRule{
		{IP: "192.168.1.50", Port: 22},
		{IP: "192.168.1.50", Port: 2222},
		{IP: "192.168.1.51", Port: 22},
	}
	got := planNicUpdates(spec, "10.42.7.10", "192.168.64.0", "24", nil)
	priv := got[0]
	if priv.filter != filterPrivSandboxDirect {
		t.Errorf("filter = %s, want %s", priv.filter, filterPrivSandboxDirect)
	}
	params := map[string][]string{}
	for _, p := range priv.params {
		params[p.Name] = append(params[p.Name], p.Value)
	}
	if strings.Join(params["GATEWAY_IP"], ",") != "10.42.7.2" || strings.Join(params["IP"], ",") != "10.42.7.10" {
		t.Errorf("gateway/self parameters changed: %v", params)
	}
	if got := strings.Join(params["DIRECT_IP"], ","); got != "192.168.1.50,192.168.1.50,192.168.1.51" {
		t.Errorf("DIRECT_IP = %q (order must mirror DIRECT_PORT)", got)
	}
	if got := strings.Join(params["DIRECT_PORT"], ","); got != "22,2222,22" {
		t.Errorf("DIRECT_PORT = %q (index i must pair with DIRECT_IP[i])", got)
	}
	gw := got[3]
	expected := append([]libvirtxml.DomainInterfaceFilterParam{
		param("IP", spec.GatewayPrivIP), param("SANDBOX_IP", "10.42.7.10"),
	}, priv.params[2:]...)
	if gw.filter != filterPrivGWDirect || !slices.Equal(gw.params, expected) {
		t.Errorf("gateway return parameters do not match the sandbox pairs: %+v", gw)
	}

	// no targets → base variant, no DIRECT_* parameters
	spec.DirectRules = nil
	got = planNicUpdates(spec, "10.42.7.10", "192.168.64.0", "24", nil)
	if got[3].filter != filterCleanTraffic || len(got[3].params) != 1 || got[3].params[0] != param("IP", spec.GatewayPrivIP) {
		t.Errorf("empty directAllow must restore clean-traffic on the gateway: %+v", got[3])
	}
	if got[0].filter != filterPrivSandbox {
		t.Errorf("empty directAllow: filter = %s, want %s", got[0].filter, filterPrivSandbox)
	}
	for _, p := range got[0].params {
		if strings.HasPrefix(p.Name, "DIRECT_") {
			t.Errorf("empty directAllow must not carry %s", p.Name)
		}
	}
}

func TestPrivGatewayDirectReplies(t *testing.T) {
	const want = `<filter name="asb-priv-gw-direct" chain="root">
  <rule action="accept" direction="out" priority="-750">
    <ip srcmacaddr="$MAC" srcipaddr="$DIRECT_IP[@1]" dstipaddr="$SANDBOX_IP" protocol="tcp" srcportstart="$DIRECT_PORT[@1]"></ip>
  </rule>
  <filterref filter="clean-traffic"></filterref>
</filter>`
	got, err := buildPrivGWDirectFilterXML()
	if err != nil || got != want {
		t.Fatalf("gateway private reply filter: %v\n%s", err, got)
	}
}

func TestDirectGatewayFilterDefinedBeforeAttach(t *testing.T) {
	s := stubService(t)
	logPath := stubEgressEnv(t, "running")
	spec := egressSpec()
	spec.DirectRules = []virt.DirectRule{{IP: "192.0.2.10", Port: 18189}}
	if err := s.ApplyEgressPolicy(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	lines := readLog(t, logPath)
	for i, line := range lines {
		if strings.Contains(line, " update-device ") {
			defines, _, probes, _, _, _ := logCounts(t, lines[:i])
			if defines != 6 || probes != 6 || !strings.Contains(strings.Join(lines[:i], "\n"), filterPrivGWDirect) {
				t.Fatalf("direct gateway filter missing before device updates: %v", lines[:i])
			}
			return
		}
	}
	t.Fatal("no NIC updates")
}

// domainDumpXML is the canned dumpxml for both VMs: explicit (foreign) MACs
// prove the XML-wins precedence end to end.
const domainDumpXML = `<domain type='kvm'><name>%s</name><devices>` +
	`<interface type='network'><mac address='52:54:00:11:22:33'/><source network='asb-mgmt'/></interface>` +
	`<interface type='network'><mac address='52:54:00:44:55:66'/><source network='asb-priv-7'/></interface>` +
	`<interface type='network'><mac address='52:54:00:77:88:99'/><source network='asb-egress'/></interface>` +
	`</devices></domain>`

// stubEgressEnv wires the happy-path canned outputs: both domains in the
// given state, explicit MACs, and (unless overridden) NO existing filters -
// nwfilter-dumpxml fails with virsh's REAL not-found stderr (two lines,
// verified against libvirt 8.x/10.x source: virsh's own
// "failed to get nwfilter 'x'" + the daemon's "Network filter not found:
// no nwfilter with matching name 'x'" printed by vshReportError),
// scripting fresh defines.
func stubEgressEnv(t *testing.T, state string) string {
	t.Helper()
	logPath := stubLog(t)
	t.Setenv("LIBVIRT_TEST_LOG", logPath)
	t.Setenv("LIBVIRT_TEST_FAIL", "nwfilter-dumpxml")
	t.Setenv("LIBVIRT_TEST_ERRMSG", "error: failed to get nwfilter 'asb-mgmt'\n"+
		"error: Network filter not found: no nwfilter with matching name 'asb-mgmt'")
	for _, vm := range []string{"asb-sbx-x-abc123", "asb-gw-x-abc123"} {
		t.Setenv(stubScopedEnv("domstate", vm), stubFile(t, "state-"+vm+".txt", state+"\n"))
		t.Setenv(stubScopedEnv("dumpxml", vm), stubFile(t, "dom-"+vm+".xml", domainDumpXML))
	}
	return logPath
}

// logCounts partitions the invocation log by subcommand.
func logCounts(t *testing.T, lines []string) (defines, updates, probes, states, dumps int, iptables []string) {
	t.Helper()
	for _, l := range lines {
		switch {
		case strings.Contains(l, " nwfilter-define "):
			defines++
		case strings.Contains(l, " update-device "):
			updates++
		case strings.Contains(l, " nwfilter-dumpxml "):
			probes++
		case strings.Contains(l, " domstate "):
			states++
		case strings.Contains(l, " dumpxml "):
			dumps++
		case strings.Contains(l, "iptables"), strings.Contains(l, "ebtables"):
			iptables = append(iptables, l)
		}
	}
	return
}

// TestApplyEgressPolicySequence pins the load-bearing mechanics: ALL five
// filter defines (the four role filters + the direct-egress S1 variant)
// precede ANY update-device (an unknown filterref fails the device update),
// five NICs updated (the ps1's four sections + the gateway priv anti-spoof),
// --config --live for running domains, and NEVER an iptables/ebtables
// invocation (nwfilter only).
func TestApplyEgressPolicySequence(t *testing.T) {
	s := stubService(t)
	logPath := stubEgressEnv(t, "running")

	if err := s.ApplyEgressPolicy(context.Background(), egressSpec()); err != nil {
		t.Fatalf("ApplyEgressPolicy: %v", err)
	}
	lines := readLog(t, logPath)
	defines, updates, probes, states, dumps, iptables := logCounts(t, lines)
	if len(iptables) > 0 {
		t.Errorf("global firewall mutation attempted: %v (nwfilter only)", iptables)
	}
	if defines != 5 {
		t.Errorf("expected 5 nwfilter-define (priv-sandbox, priv-sandbox-direct, mgmt, egress-gw, egress-gw-hs), got %d: %v", defines, lines)
	}
	if updates != 5 {
		t.Errorf("expected 5 update-device (sandbox priv/mgmt + gw mgmt/priv/egress), got %d: %v", updates, lines)
	}
	if probes != 5 || states != 2 || dumps != 2 {
		t.Errorf("expected 5 uuid probes + 2 domstate + 2 dumpxml, got %d/%d/%d: %v", probes, states, dumps, lines)
	}
	// sequencing: every define precedes every update
	lastDefine, firstUpdate := -1, len(lines)
	for i, l := range lines {
		if strings.Contains(l, " nwfilter-define ") {
			lastDefine = i
		}
		if strings.Contains(l, " update-device ") && firstUpdate == len(lines) {
			firstUpdate = i
		}
	}
	if lastDefine > firstUpdate {
		t.Errorf("a define (line %d) came after the first update (line %d): %v", lastDefine, firstUpdate, lines)
	}
	// running domains: both legs; and the sandbox's NICs update first
	var sawUpdate int
	for _, l := range lines {
		if !strings.Contains(l, " update-device ") {
			continue
		}
		if !strings.Contains(l, " --config") || !strings.Contains(l, " --live") {
			t.Errorf("running domain update argv missing --config --live: %q", l)
		}
		isSandbox := strings.Contains(l, "asb-sbx-x-abc123")
		if sawUpdate < 2 && !isSandbox {
			t.Errorf("sandbox NICs must update before the gateway's: %v", lines)
		}
		sawUpdate++
	}
}

// TestApplyEgressPolicyLiveGating: a SHUT OFF domain gets --config only
// (passing --live to an inactive domain fails outright).
func TestApplyEgressPolicyLiveGating(t *testing.T) {
	s := stubService(t)
	logPath := stubEgressEnv(t, "shut off")

	if err := s.ApplyEgressPolicy(context.Background(), egressSpec()); err != nil {
		t.Fatalf("ApplyEgressPolicy: %v", err)
	}
	for _, l := range readLog(t, logPath) {
		if strings.Contains(l, " update-device ") {
			if !strings.Contains(l, " --config") {
				t.Errorf("persistent update missing --config: %q", l)
			}
			if strings.Contains(l, "--live") {
				t.Errorf("stopped domain must not get --live: %q", l)
			}
		}
	}
}

// TestApplyEgressPolicyDefineFailureAbortsBeforeVMs: a filter DEFINE failure
// (or an unclassifiable probe failure) aborts BEFORE any VM is probed or
// touched — no domstate, no dumpxml, no update-device (fail-closed: the
// define loop returns before the per-VM probes; a daemon wedged hard enough
// to fail the probes must never leave a half-applied policy behind).
func TestApplyEgressPolicyDefineFailureAbortsBeforeVMs(t *testing.T) {
	s := stubService(t)
	logPath := stubEgressEnv(t, "running")
	// the uuid probes now fail with a wording isNotFound does NOT classify as
	// absent — defineFilter refuses the blind define and the apply aborts
	t.Setenv("LIBVIRT_TEST_ERRMSG", "error: internal error: daemon unavailable")

	err := s.ApplyEgressPolicy(context.Background(), egressSpec())
	if err == nil {
		t.Fatal("want the define-probe failure")
	}
	if !strings.Contains(err.Error(), "nwfilter-dumpxml") {
		t.Errorf("error must name the failing probe, got %v", err)
	}
	for _, l := range readLog(t, logPath) {
		for _, forbidden := range []string{" domstate ", " dumpxml ", " update-device "} {
			if strings.Contains(l, forbidden) {
				t.Errorf("VM touched after define failure: %q", l)
			}
		}
	}
}

// TestApplyEgressPolicyValidationFailClosed: a malformed spec errors BEFORE
// any spawn - no half-applied policy, no global mutation.
func TestApplyEgressPolicyValidationFailClosed(t *testing.T) {
	s := stubService(t)
	logPath := stubLog(t)
	t.Setenv("LIBVIRT_TEST_LOG", logPath)

	bad := egressSpec()
	bad.GatewayPrivIP = "not-an-ip"
	if err := s.ApplyEgressPolicy(context.Background(), bad); err == nil {
		t.Fatal("want a validation error")
	} else if !strings.Contains(err.Error(), "GatewayPrivIP") {
		t.Errorf("error must name the field: %v", err)
	}

	bad = egressSpec()
	bad.HostIP = "10.0.0.1" // outside the egress CIDR: the carve-out would allow nothing
	if err := s.ApplyEgressPolicy(context.Background(), bad); err == nil || !strings.Contains(err.Error(), "EgressCIDR") {
		t.Errorf("want HostIP-not-in-CIDR refusal, got %v", err)
	}

	if lines := readLog(t, logPath); len(lines) != 0 {
		t.Errorf("validation failures must spawn nothing, got %v", lines)
	}
}

// TestApplyEgressPolicyFirstErrorBestEffort: the FIRST update failure is
// reported with (VM, network, filter) context while the remaining NICs are
// still attempted - hyperv's ApplyFirewall error shape (loud, never a
// silently half-applied policy, caller aborts).
func TestApplyEgressPolicyFirstErrorBestEffort(t *testing.T) {
	s := stubService(t)
	stubEgressEnv(t, "running")
	// the filters pre-exist (uuid probes succeed - the re-apply scenario);
	// only the device updates fail
	t.Setenv("LIBVIRT_TEST_FAIL", "update-device")
	t.Setenv("LIBVIRT_TEST_ERRMSG", "error: update-device failed: some virsh stderr")
	for _, name := range []string{filterPrivSandbox, filterPrivSandboxDirect, filterMgmt, filterEgressGW, filterEgressGWHS} {
		t.Setenv(stubScopedEnv("nwfilter-dumpxml", name), stubFile(t, "filter-"+name+".xml",
			"<filter name='"+name+"' chain='root'><uuid>11111111-2222-3333-4444-555555555555</uuid></filter>"))
	}

	err := s.ApplyEgressPolicy(context.Background(), egressSpec())
	if err == nil {
		t.Fatal("want the first update-device failure")
	}
	for _, want := range []string{"ApplyEgressPolicy", "asb-sbx-x-abc123", "asb-priv-7", filterPrivSandbox} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q must name %q", err, want)
		}
	}
	if _, updates, _, _, _, _ := logCounts(t, readLog(t, stubLogPath(t))); updates != 5 {
		t.Errorf("all five NICs must still be attempted after the first failure, got %d", updates)
	}
}

// stubLogPath re-derives the log path recorded by stubEgressEnv (the env
// var survives; the t.TempDir-backed file is already wired).
func stubLogPath(t *testing.T) string {
	t.Helper()
	return os.Getenv("LIBVIRT_TEST_LOG")
}

// TestApplyEgressPolicyTempCleanup: the device/filter temp files are removed
// on EVERY path (CreateVM's define-file discipline) - point TMP at a watched
// dir and fail the updates.
func TestApplyEgressPolicyTempCleanup(t *testing.T) {
	s := stubService(t)
	stubEgressEnv(t, "running")
	t.Setenv("LIBVIRT_TEST_FAIL", "nwfilter-dumpxml,update-device")
	t.Setenv("LIBVIRT_TEST_ERRMSG", "error: update-device failed: nope")

	watch := t.TempDir()
	t.Setenv("TMP", watch)
	t.Setenv("TMPDIR", watch)

	if err := s.ApplyEgressPolicy(context.Background(), egressSpec()); err == nil {
		t.Fatal("want the update failure")
	}
	entries, err := os.ReadDir(watch)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "asb-libvirt-") {
			t.Errorf("temp file leaked: %s", e.Name())
		}
	}
}

// TestApplyEgressPolicyIdempotentUUIDCarry: the SECOND apply lifts the
// existing filters' UUIDs (a dumpxml probe precedes every define) -
// libvirt rejects a uuid-less define against an existing name ("filter 'x'
// already exists with uuid ."). Run 1 = fresh defines (probe fails
// not-found); run 2 = probes succeed with canned UUIDs.
func TestApplyEgressPolicyIdempotentUUIDCarry(t *testing.T) {
	s := stubService(t)
	logPath := stubEgressEnv(t, "running")

	if err := s.ApplyEgressPolicy(context.Background(), egressSpec()); err != nil {
		t.Fatalf("first apply: %v", err)
	}
	// now the filters exist: every nwfilter-dumpxml probe succeeds with a
	// canned definition carrying a UUID
	for _, name := range []string{filterPrivSandbox, filterPrivSandboxDirect, filterMgmt, filterEgressGW, filterEgressGWHS} {
		t.Setenv(stubScopedEnv("nwfilter-dumpxml", name), stubFile(t, "filter-"+name+".xml",
			"<filter name='"+name+"' chain='root'><uuid>11111111-2222-3333-4444-555555555555</uuid></filter>"))
	}
	t.Setenv("LIBVIRT_TEST_FAIL", "")
	t.Setenv("LIBVIRT_TEST_ERRMSG", "")

	// the log is append-mode: the second run's lines follow the first's
	offset := len(readLog(t, logPath))
	if err := s.ApplyEgressPolicy(context.Background(), egressSpec()); err != nil {
		t.Fatalf("re-apply: %v", err)
	}
	lines := readLog(t, logPath)[offset:]
	defines, _, probes, _, _, _ := logCounts(t, lines)
	lastProbe := -1
	for i, l := range lines {
		if strings.Contains(l, " nwfilter-dumpxml ") {
			lastProbe = i
		}
		if strings.Contains(l, " nwfilter-define ") && (lastProbe < 0 || lastProbe > i) {
			t.Errorf("define at %d without a preceding uuid probe: %v", i, lines)
		}
	}
	if defines != 5 || probes != 5 {
		t.Errorf("re-apply must probe+define all five filters, got probes=%d defines=%d: %v", probes, defines, lines)
	}
}

// TestInjectFilterUUID: the update define carries the object's UUID.
func TestInjectFilterUUID(t *testing.T) {
	out, err := injectFilterUUID(goldenPrivSandbox, "abcdefab-cdef-abcd-efab-cdefabcdefab")
	if err != nil {
		t.Fatal(err)
	}
	var f libvirtxml.NWFilter
	if err := f.Unmarshal(out); err != nil {
		t.Fatal(err)
	}
	if f.UUID != "abcdefab-cdef-abcd-efab-cdefabcdefab" {
		t.Errorf("uuid not carried: %q", f.UUID)
	}
	if f.Name != filterPrivSandbox || len(f.Entries) == 0 {
		t.Error("uuid injection must not disturb name/entries")
	}
}

// TestDeriveSandboxPrivIP: the pipeline convention (internal/network:
// sandbox .10, gateway .2, one /24) applied to the spec's gateway IP.
func TestDeriveSandboxPrivIP(t *testing.T) {
	cases := []struct {
		gw, want string
		wantErr  bool
	}{
		{"10.42.7.2", "10.42.7.10", false},
		{"10.42.0.2", "10.42.0.10", false},
		{"192.168.1.2", "192.168.1.10", false},
		{"", "", true},
		{"nope", "", true},
		{"::1", "", true},
	}
	for _, tc := range cases {
		got, err := deriveSandboxPrivIP(tc.gw)
		if (err != nil) != tc.wantErr {
			t.Errorf("deriveSandboxPrivIP(%q) err=%v, wantErr %v", tc.gw, err, tc.wantErr)
		}
		if !tc.wantErr && got != tc.want {
			t.Errorf("deriveSandboxPrivIP(%q) = %q, want %q", tc.gw, got, tc.want)
		}
	}
}

// TestEgressCIDRParams: the /24 deny's parameter pair.
func TestEgressCIDRParams(t *testing.T) {
	netAddr, mask, err := egressCIDRParams("192.168.64.0/24")
	if err != nil || netAddr != "192.168.64.0" || mask != "24" {
		t.Errorf("egressCIDRParams = %q/%q, %v", netAddr, mask, err)
	}
	if _, _, err := egressCIDRParams("garbage"); err == nil {
		t.Error("garbage CIDR must error")
	}
}
