// Network tests (the three-plane topology + the EnsureNetwork/
// ReconcileHostNetwork/GetVMIP/GetNicMAC contracts). The XML is authored by the
// pure builders and asserted by UNMARSHALLING through libvirtxml (the
// create_test.go discipline — no string matching on markup). The ensure
// idempotency matrix, GetVMIP and GetNicMAC run against the stub virsh
// binary (service_test.go pattern; the per-name LIBVIRT_TEST_<SUB>_<NAME>
// seam serves one canned output per network within a single invocation —
// EnsureNetwork queries all three planes at once).
package libvirt

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"asb/internal/virt"
	"libvirt.org/go/libvirtxml"
)

// testPlan is the create pipeline's plan (the topology: priv 10.42.N.0/24
// never enters the network definitions — it rides the netplan push; egress
// 192.168.64.0/24 with the host at .1).
func testPlan() virt.NetworkPlan {
	return virt.NetworkPlan{
		PrivateNetwork: "asb-priv-7",
		EgressNetwork:  "asb-egress",
		EgressCIDR:     "192.168.64.0/24",
		HostIP:         "192.168.64.1",
	}
}

// Realistic `virsh net-dumpxml` renders — libvirt adds uuid/bridge/mac
// housekeeping around the authored policy; drift detection must ignore it.
const (
	mgmtDumpXML = `<network>
  <name>asb-mgmt</name>
  <uuid>11111111-2222-3333-4444-555555555555</uuid>
  <forward mode='nat'/>
  <bridge name='virbr2' stp='on' delay='0'/>
  <mac address='52:54:00:ab:cd:ef'/>
  <ip address='192.168.65.1' prefix='24'>
    <dhcp>
      <range start='192.168.65.128' end='192.168.65.254'/>
    </dhcp>
  </ip>
</network>
`

	egressDumpXML = `<network>
  <name>asb-egress</name>
  <uuid>22222222-3333-4444-5555-666666666666</uuid>
  <forward mode='nat'/>
  <bridge name='virbr3' stp='on' delay='0'/>
  <mac address='52:54:00:cd:ef:01'/>
  <ip address='192.168.64.1' prefix='24'/>
</network>
`

	privDumpXML = `<network>
  <name>asb-priv-7</name>
  <uuid>33333333-4444-5555-6666-777777777777</uuid>
  <bridge name='virbr4' stp='on' delay='0'/>
</network>
`

	// A hand-defined gateway (GetNicMAC's XML precedence: XML wins over the
	// derivation for pre-existing domains) — the mgmt/priv/egress NICs with
	// MACs that are NOT our deterministic forms.
	gwDumpXML = `<domain type='kvm'>
  <name>asb-gw-x-abc</name>
  <devices>
    <interface type='network'>
      <mac address='52:54:00:11:22:33'/>
      <source network='asb-mgmt'/>
      <model type='virtio'/>
    </interface>
    <interface type='network'>
      <mac address='00:11:22:33:44:55'/>
      <source network='asb-priv-7'/>
      <model type='virtio'/>
    </interface>
    <interface type='network'>
      <mac address='66:77:88:99:aa:bb'/>
      <source network='asb-egress'/>
      <model type='virtio'/>
    </interface>
  </devices>
</domain>
`
)

func unmarshalNet(t *testing.T, xml string) *libvirtxml.Network {
	t.Helper()
	var n libvirtxml.Network
	if err := n.Unmarshal(xml); err != nil {
		t.Fatalf("unmarshal network XML: %v\n%s", err, xml)
	}
	return &n
}

func mustPrivXML(t *testing.T, name string) string {
	t.Helper()
	xml, err := buildPrivNetworkXML(name)
	if err != nil {
		t.Fatalf("buildPrivNetworkXML: %v", err)
	}
	return xml
}

func mustEgressXML(t *testing.T, plan virt.NetworkPlan) string {
	t.Helper()
	xml, err := buildEgressNetworkXML(plan)
	if err != nil {
		t.Fatalf("buildEgressNetworkXML: %v", err)
	}
	return xml
}

// ---- XML authors (golden shapes) ----

// The private network is the ISOLATED plane: NO <forward>, NO <ip>, NO
// dhcp — the host has no presence on the sandbox private net.
func TestPrivNetworkXMLIsolated(t *testing.T) {
	n := unmarshalNet(t, mustPrivXML(t, "asb-priv-7"))
	if n.Name != "asb-priv-7" {
		t.Errorf("name = %q, want asb-priv-7", n.Name)
	}
	if n.Forward != nil {
		t.Errorf("isolated network must have NO <forward> (I2): %+v", n.Forward)
	}
	if len(n.IPs) != 0 {
		t.Errorf("isolated network must have NO <ip> element: %+v", n.IPs)
	}
	if n.DNS != nil {
		t.Errorf("isolated network must have NO <dns> block: %+v", n.DNS)
	}
}

// The mgmt network is the NAT+DHCP plane: forward nat, host .1 via the
// definition, DHCP .128–.254 — and deliberately NO <domain> (DNSDomain()
// is "" on libvirt: an IP-only contract, no name-fallback channel).
func TestMgmtNetworkXML(t *testing.T) {
	n := unmarshalNet(t, mustMgmtNetworkXML())
	if n.Name != mgmtNetworkName {
		t.Errorf("name = %q, want %q", n.Name, mgmtNetworkName)
	}
	if n.Forward == nil || n.Forward.Mode != "nat" {
		t.Fatalf("forward = %+v, want nat", n.Forward)
	}
	if len(n.IPs) != 1 {
		t.Fatalf("want exactly one <ip>, got %+v", n.IPs)
	}
	ip := n.IPs[0]
	if ip.Address != mgmtHostIP {
		t.Errorf("ip address = %q, want %q (the host IP ON the bridge)", ip.Address, mgmtHostIP)
	}
	if ip.Prefix != 24 {
		t.Errorf("ip prefix = %d, want 24 (from mgmtSubnet %q)", ip.Prefix, mgmtSubnet)
	}
	if ip.DHCP == nil || len(ip.DHCP.Ranges) != 1 {
		t.Fatalf("mgmt must carry dhcp for IP discovery: %+v", ip.DHCP)
	}
	if r := ip.DHCP.Ranges[0]; r.Start != mgmtDHCPStart || r.End != mgmtDHCPEnd {
		t.Errorf("dhcp range = %s-%s, want %s-%s", r.Start, r.End, mgmtDHCPStart, mgmtDHCPEnd)
	}
	if n.Domain != nil {
		t.Errorf("no <domain> element: DNSDomain() is \"\" on libvirt (IP-only per contract), got %+v", n.Domain)
	}
	if n.DNS != nil {
		t.Errorf("no <dns> block at all (no name-resolution channel on mgmt): %+v", n.DNS)
	}
}

// The egress network is plan-driven: name from the plan, forward nat, the
// host IP (plan.HostIP) authored into the definition, prefix from
// plan.EgressCIDR — and NO dhcp (gateway egress IPs are static netplan).
func TestEgressNetworkXML(t *testing.T) {
	plan := testPlan()
	n := unmarshalNet(t, mustEgressXML(t, plan))
	if n.Name != plan.EgressNetwork {
		t.Errorf("name = %q, want %q (from the plan)", n.Name, plan.EgressNetwork)
	}
	if n.Forward == nil || n.Forward.Mode != "nat" {
		t.Fatalf("forward = %+v, want nat", n.Forward)
	}
	if len(n.IPs) != 1 {
		t.Fatalf("want exactly one <ip>, got %+v", n.IPs)
	}
	ip := n.IPs[0]
	if ip.Address != plan.HostIP {
		t.Errorf("ip address = %q, want %q", ip.Address, plan.HostIP)
	}
	if ip.Prefix != 24 {
		t.Errorf("ip prefix = %d, want 24 (from EgressCIDR %q)", ip.Prefix, plan.EgressCIDR)
	}
	if ip.DHCP != nil {
		t.Errorf("egress must have NO dhcp: %+v", ip.DHCP)
	}
}

// A contradictory plan must be refused before anything is authored (the
// alternative is a network definition for a dead plane).
func TestEgressPlanValidation(t *testing.T) {
	for _, plan := range []virt.NetworkPlan{
		{HostIP: "not-an-ip", EgressCIDR: "192.168.64.0/24"},
		{HostIP: "", EgressCIDR: "192.168.64.0/24"},
		{HostIP: "192.168.64.1", EgressCIDR: "bogus/24"},
		{HostIP: "10.0.0.5", EgressCIDR: "192.168.64.0/24"}, // outside the plane
	} {
		if err := validateEgressPlan(plan); err == nil {
			t.Errorf("validateEgressPlan(%+v) must fail", plan)
		}
		if _, err := buildEgressNetworkXML(plan); err == nil {
			t.Errorf("buildEgressNetworkXML(%+v) must fail (defense in depth)", plan)
		}
	}
	if err := validateEgressPlan(testPlan()); err != nil {
		t.Fatalf("the egress plan must validate: %v", err)
	}
}

// ---- ensure idempotency matrix ----

// scopedVar mirrors the stub's LIBVIRT_TEST_<SUB>_<NAME> name-scoping.
func scopedVar(sub, name string) string {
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

// Healthy ACTIVE persistent AUTOSTART-on shared plane: probes only — a
// clean no-op, zero mutations.
func TestEnsureNetworkHealthyActiveNoOp(t *testing.T) {
	s := stubService(t)
	logPath := stubLog(t)
	t.Setenv("LIBVIRT_TEST_LOG", logPath)
	t.Setenv(scopedVar("net-info", "asb-mgmt"), stubFile(t, "ni-mgmt.txt",
		"Name:           asb-mgmt\nUUID:           x\nActive:         yes\nPersistent:     yes\nAutostart:      yes\nBridge:         virbr2\n"))
	t.Setenv(scopedVar("net-dumpxml", "asb-mgmt"), stubFile(t, "dx-mgmt.txt", mgmtDumpXML))

	if err := s.ensureNetwork(context.Background(), mgmtNetworkName, mustMgmtNetworkXML(), true); err != nil {
		t.Fatalf("ensure healthy mgmt: %v", err)
	}
	lines := readLog(t, logPath)
	if len(lines) != 2 ||
		!strings.HasSuffix(lines[0], " net-info "+mgmtNetworkName) ||
		!strings.HasSuffix(lines[1], " net-dumpxml "+mgmtNetworkName) {
		t.Fatalf("healthy stack must only probe (info+dumpxml): %v", lines)
	}
}

// The full matrix per state: absent → define+autostart+start; inactive →
// start; active+drifted → redefine (persistent update) + autostart
// re-assert, never a start; inactive+drifted → redefine + start; a
// transient network is persisted by the redefine.
func TestEnsureNetworkMatrix(t *testing.T) {
	const absentMsg = "error: failed to get network 'asb-mgmt'\nerror: Network not found: no network with matching name 'asb-mgmt'"

	t.Run("absent", func(t *testing.T) {
		s := stubService(t)
		logPath := stubLog(t)
		t.Setenv("LIBVIRT_TEST_LOG", logPath)
		t.Setenv("LIBVIRT_TEST_FAIL", "net-info")
		t.Setenv("LIBVIRT_TEST_ERRMSG", absentMsg)
		if err := s.ensureNetwork(context.Background(), mgmtNetworkName, mustMgmtNetworkXML(), true); err != nil {
			t.Fatalf("ensure absent: %v", err)
		}
		lines := readLog(t, logPath)
		if len(lines) != 4 { // info probe, then define+autostart+start
			t.Fatalf("want info+define+autostart+start, got %v", lines)
		}
		if !strings.Contains(lines[0], " net-info "+mgmtNetworkName) {
			t.Errorf("absence must be probed first: %v", lines)
		}
		if !strings.Contains(lines[1], " net-define ") || !strings.HasSuffix(lines[1], ".xml") {
			t.Errorf("define argv = %q", lines[1])
		}
		if !strings.HasSuffix(lines[2], " net-autostart "+mgmtNetworkName) ||
			!strings.HasSuffix(lines[3], " net-start "+mgmtNetworkName) {
			t.Errorf("autostart/start legs wrong: %v", lines)
		}
	})

	t.Run("inactive healthy", func(t *testing.T) {
		s := stubService(t)
		logPath := stubLog(t)
		t.Setenv("LIBVIRT_TEST_LOG", logPath)
		t.Setenv(scopedVar("net-info", "asb-mgmt"), stubFile(t, "ni-off.txt",
			"Name: asb-mgmt\nActive: no\nPersistent: yes\nAutostart: yes\n"))
		t.Setenv(scopedVar("net-dumpxml", "asb-mgmt"), stubFile(t, "dx.txt", mgmtDumpXML))
		if err := s.ensureNetwork(context.Background(), mgmtNetworkName, mustMgmtNetworkXML(), true); err != nil {
			t.Fatalf("ensure inactive: %v", err)
		}
		lines := readLog(t, logPath)
		if len(lines) != 3 || !strings.Contains(lines[2], " net-start "+mgmtNetworkName) {
			t.Fatalf("inactive healthy must start only: %v", lines)
		}
	})

	t.Run("active drifted", func(t *testing.T) {
		s := stubService(t)
		logPath := stubLog(t)
		t.Setenv("LIBVIRT_TEST_LOG", logPath)
		t.Setenv(scopedVar("net-info", "asb-mgmt"), stubFile(t, "ni-on.txt",
			"Name: asb-mgmt\nActive: yes\nPersistent: yes\nAutostart: yes\n"))
		// hand-mangled definition: egress forwarding where none belongs
		t.Setenv(scopedVar("net-dumpxml", "asb-mgmt"), stubFile(t, "dx-bad.txt",
			strings.Replace(mgmtDumpXML, "mode='nat'", "mode='route'", 1)))
		if err := s.ensureNetwork(context.Background(), mgmtNetworkName, mustMgmtNetworkXML(), true); err != nil {
			t.Fatalf("ensure drifted-active: %v", err)
		}
		lines := readLog(t, logPath)
		// define + autostart re-assert; NEVER a start (the live network is
		// untouched — attached VMs keep working)
		for _, l := range lines {
			if strings.Contains(l, " net-start ") || strings.Contains(l, " net-destroy ") {
				t.Errorf("drift repair must not restart/destroy a live network: %v", lines)
			}
		}
		// info, dumpxml (drift), dumpxml (uuid for the update), define, autostart
		if len(lines) != 5 || !strings.Contains(lines[3], " net-define ") || !strings.Contains(lines[4], " net-autostart "+mgmtNetworkName) {
			t.Fatalf("drifted-active must redefine with the object's uuid: %v", lines)
		}
	})

	t.Run("inactive drifted", func(t *testing.T) {
		s := stubService(t)
		logPath := stubLog(t)
		t.Setenv("LIBVIRT_TEST_LOG", logPath)
		t.Setenv(scopedVar("net-info", "asb-egress"), stubFile(t, "ni-eg.txt",
			"Name: asb-egress\nActive: no\nPersistent: yes\nAutostart: no\n"))
		t.Setenv(scopedVar("net-dumpxml", "asb-egress"), stubFile(t, "dx-eg.txt",
			`<network><name>asb-egress</name><uuid>22222222-3333-4444-5555-666666666666</uuid><forward mode='nat'/></network>`)) // dhcp/host-ip lost
		if err := s.ensureNetwork(context.Background(), "asb-egress", mustEgressXML(t, testPlan()), true); err != nil {
			t.Fatalf("ensure drifted-inactive: %v", err)
		}
		lines := readLog(t, logPath)
		want := []string{" net-info asb-egress", " net-dumpxml asb-egress", " net-dumpxml asb-egress", " net-define ", " net-start asb-egress", " net-autostart asb-egress"}
		if len(lines) != len(want) {
			t.Fatalf("want %v sequence, got %v", want, lines)
		}
		for i, w := range want {
			if !strings.Contains(lines[i], w) {
				t.Fatalf("leg %d = %q, want something containing %q (all: %v)", i, lines[i], w, lines)
			}
		}
	})

	t.Run("transient is persisted", func(t *testing.T) {
		s := stubService(t)
		logPath := stubLog(t)
		t.Setenv("LIBVIRT_TEST_LOG", logPath)
		t.Setenv(scopedVar("net-info", "asb-mgmt"), stubFile(t, "ni-tr.txt",
			"Name: asb-mgmt\nActive: yes\nPersistent: no\nAutostart: no\n"))
		t.Setenv(scopedVar("net-dumpxml", "asb-mgmt"), stubFile(t, "dx-tr.txt", mgmtDumpXML))
		if err := s.ensureNetwork(context.Background(), mgmtNetworkName, mustMgmtNetworkXML(), true); err != nil {
			t.Fatalf("ensure transient: %v", err)
		}
		lines := readLog(t, logPath)
		// !Persistent short-circuits the drift probe: info + dumpxml (the
		// uuid the update needs) + define + autostart (a live transient is
		// never restarted).
		if len(lines) != 4 || !strings.Contains(lines[1], " net-dumpxml ") || !strings.Contains(lines[2], " net-define ") {
			t.Fatalf("a transient network must be redefined persistent (with its uuid): %v", lines)
		}
		for _, l := range lines {
			if strings.Contains(l, " net-start ") {
				t.Errorf("a live transient must not be restarted: %v", lines)
			}
		}
	})

	t.Run("private net autostart forced off", func(t *testing.T) {
		s := stubService(t)
		logPath := stubLog(t)
		t.Setenv("LIBVIRT_TEST_LOG", logPath)
		t.Setenv(scopedVar("net-info", "asb-priv-7"), stubFile(t, "ni-pv.txt",
			"Name: asb-priv-7\nActive: yes\nPersistent: yes\nAutostart: yes\n"))
		t.Setenv(scopedVar("net-dumpxml", "asb-priv-7"), stubFile(t, "dx-pv.txt", privDumpXML))
		if err := s.ensureNetwork(context.Background(), "asb-priv-7", mustPrivXML(t, "asb-priv-7"), false); err != nil {
			t.Fatalf("ensure priv autostart-off: %v", err)
		}
		lines := readLog(t, logPath)
		if len(lines) != 3 || !strings.Contains(lines[2], " net-autostart --disable asb-priv-7") {
			t.Fatalf("a hand-enabled autostart on the private net must be un-set: %v", lines)
		}
	})

	t.Run("start failure surfaces", func(t *testing.T) {
		s := stubService(t)
		logPath := stubLog(t)
		t.Setenv("LIBVIRT_TEST_LOG", logPath)
		t.Setenv(scopedVar("net-info", "asb-mgmt"), stubFile(t, "ni-off2.txt",
			"Name: asb-mgmt\nActive: no\nPersistent: yes\nAutostart: yes\n"))
		t.Setenv(scopedVar("net-dumpxml", "asb-mgmt"), stubFile(t, "dx2.txt", mgmtDumpXML))
		t.Setenv("LIBVIRT_TEST_FAIL", "net-start")
		t.Setenv("LIBVIRT_TEST_ERRMSG", "error: internal error: storage daemon is broken")
		if err := s.ensureNetwork(context.Background(), mgmtNetworkName, mustMgmtNetworkXML(), true); err == nil || !strings.Contains(err.Error(), "net-start") {
			t.Errorf("a real start failure must surface, got %v", err)
		}
	})

	t.Run("start race benign", func(t *testing.T) {
		s := stubService(t)
		t.Setenv(scopedVar("net-info", "asb-mgmt"), stubFile(t, "ni-off3.txt",
			"Name: asb-mgmt\nActive: no\nPersistent: yes\nAutostart: yes\n"))
		t.Setenv(scopedVar("net-dumpxml", "asb-mgmt"), stubFile(t, "dx3.txt", mgmtDumpXML))
		t.Setenv("LIBVIRT_TEST_FAIL", "net-start")
		t.Setenv("LIBVIRT_TEST_ERRMSG", "error: network is already active")
		if err := s.ensureNetwork(context.Background(), mgmtNetworkName, mustMgmtNetworkXML(), true); err != nil {
			t.Errorf("an already-active race must be benign, got %v", err)
		}
	})
}

// injectNetworkUUID must carry the object's uuid in the define XML — the
// libvirt update path (virNetworkObjAssignDefLocked) matches on UUID; an
// XML without it gets a random uuid at parse time and is REJECTED on an
// existing name ("network … already exists with uuid …").
func TestInjectNetworkUUID(t *testing.T) {
	for _, base := range []string{mustMgmtNetworkXML(), mustPrivXML(t, "asb-priv-7"), mustEgressXML(t, testPlan())} {
		out, err := injectNetworkUUID(base, "11111111-2222-3333-4444-555555555555")
		if err != nil {
			t.Fatalf("injectNetworkUUID: %v", err)
		}
		n := unmarshalNet(t, out)
		if n.UUID != "11111111-2222-3333-4444-555555555555" {
			t.Errorf("uuid not carried: %q in %s", n.UUID, out)
		}
		// the policy fields must survive the round-trip untouched
		want := unmarshalNet(t, base)
		if networkPolicyChanged(want, n) {
			t.Errorf("uuid injection changed policy: %s", out)
		}
	}
	if _, err := injectNetworkUUID("not-xml", "x"); err == nil {
		t.Error("unparseable authored XML must error")
	}
}

// The update path REQUIRES a uuid from the current definition: a dump that
// carries none must fail loudly (a blind define would be rejected by
// libvirt with "network … already exists with uuid …").
func TestRedefineNetworkRequiresUUID(t *testing.T) {
	s := stubService(t)
	t.Setenv(scopedVar("net-dumpxml", "asb-egress"), stubFile(t, "dx-nouid.txt",
		`<network><name>asb-egress</name><forward mode='nat'/></network>`))
	if err := s.redefineNetwork(context.Background(), "asb-egress", mustEgressXML(t, testPlan())); err == nil {
		t.Error("a uuid-less current definition must fail the update loudly")
	}
}

// parseNetInfo: colon-optional labels (wording drift), case-insensitive
// yes/no, unknown labels and malformed lines skipped.
func TestParseNetInfo(t *testing.T) {
	st := parseNetInfo("Name:           asb-mgmt\nUUID:           x\nActive:         yes\nPersistent:     yes\nAutostart:      yes\nBridge:         virbr2\n")
	if !st.Active || !st.Persistent || !st.Autostart {
		t.Errorf("colon form wrong: %+v", st)
	}
	st = parseNetInfo("Active yes\nautostart NO\nPersistent\njunkline\n\n")
	if !st.Active || st.Autostart || st.Persistent {
		t.Errorf("loose form wrong: %+v (a bare label and junk must not flip flags)", st)
	}
}

// networkPolicyChanged: uuid/bridge/mac are housekeeping, not policy;
// forward/ip/dhcp changes (incl. a hand-added forward on the isolated net —
// an isolation break) ARE drift.
func TestNetworkPolicyChanged(t *testing.T) {
	want := unmarshalNet(t, mustMgmtNetworkXML())
	if networkPolicyChanged(want, unmarshalNet(t, mgmtDumpXML)) {
		t.Error("libvirt housekeeping (uuid/bridge/mac) must not count as drift")
	}
	if !networkPolicyChanged(want, unmarshalNet(t,
		strings.Replace(mgmtDumpXML, "mode='nat'", "mode='route'", 1))) {
		t.Error("forward-mode change must be drift")
	}
	if !networkPolicyChanged(want, unmarshalNet(t,
		`<network><name>asb-mgmt</name><forward mode='nat'/><ip address='192.168.65.1' prefix='24'/></network>`)) {
		t.Error("a lost dhcp block must be drift")
	}
	if !networkPolicyChanged(want, unmarshalNet(t,
		strings.Replace(mgmtDumpXML, "192.168.65.1", "192.168.65.254", 1))) {
		t.Error("a changed host IP must be drift")
	}
	priv := unmarshalNet(t, mustPrivXML(t, "asb-priv-7"))
	if !networkPolicyChanged(priv, unmarshalNet(t,
		`<network><name>asb-priv-7</name><forward mode='nat'/></network>`)) {
		t.Error("a hand-added forward on the ISOLATED net is drift (I2 break)")
	}
	if networkPolicyChanged(priv, unmarshalNet(t, privDumpXML)) {
		t.Error("bridge housekeeping on the isolated net is not drift")
	}
}

// ---- EnsureNetwork / ReconcileHostNetwork (public path) ----

// All-absent stack: three defines, autostart for the SHARED planes only
// (the private net is started but never autostarted), starts everywhere.
func TestEnsureNetworkAllAbsent(t *testing.T) {
	s := stubService(t)
	t.Setenv("LIBVIRT_TEST_FAIL", "net-info")
	t.Setenv("LIBVIRT_TEST_ERRMSG", "error: failed to get network 'asb-mgmt'\nerror: Network not found: no network with matching name 'asb-mgmt'")
	logPath := stubLog(t)
	t.Setenv("LIBVIRT_TEST_LOG", logPath)

	if err := s.EnsureNetwork(context.Background(), testPlan()); err != nil {
		t.Fatalf("EnsureNetwork: %v", err)
	}
	lines := readLog(t, logPath)
	if len(lines) != 11 { // (info+define+autostart+start)×2 shared + (info+define+start) private
		t.Fatalf("expected 11 invocations, got %d: %v", len(lines), lines)
	}
	type leg struct{ sub, arg string }
	want := []leg{
		{"net-info", "asb-mgmt"}, {"net-define", ""}, {"net-autostart", "asb-mgmt"}, {"net-start", "asb-mgmt"},
		{"net-info", "asb-egress"}, {"net-define", ""}, {"net-autostart", "asb-egress"}, {"net-start", "asb-egress"},
		{"net-info", "asb-priv-7"}, {"net-define", ""}, {"net-start", "asb-priv-7"},
	}
	for i, w := range want {
		if !strings.Contains(lines[i], " "+w.sub+" ") {
			t.Errorf("line %d = %q, want a %s leg (all: %v)", i, lines[i], w.sub, lines)
		}
		if w.arg != "" && !strings.HasSuffix(lines[i], " "+w.arg) {
			t.Errorf("line %d = %q, want %s on %s", i, lines[i], w.sub, w.arg)
		}
		if w.sub == "net-define" && (!strings.Contains(lines[i], "net-define ") || !strings.HasSuffix(lines[i], ".xml")) {
			t.Errorf("line %d = %q, want net-define <tempfile>.xml", i, lines[i])
		}
	}
}

// A contradictory/empty plan fails BEFORE any spawn (nothing half-defined).
func TestEnsureNetworkValidationBeforeSpawns(t *testing.T) {
	s := stubService(t)
	logPath := stubLog(t)
	t.Setenv("LIBVIRT_TEST_LOG", logPath)

	cases := []struct {
		name string
		plan virt.NetworkPlan
		want string
	}{
		{"no private network", virt.NetworkPlan{EgressNetwork: "asb-egress", EgressCIDR: "192.168.64.0/24", HostIP: "192.168.64.1"}, "PrivateNetwork"},
		{"no egress network", virt.NetworkPlan{PrivateNetwork: "asb-priv-7", HostIP: "192.168.64.1"}, "EgressNetwork"},
		{"bad host ip", virt.NetworkPlan{PrivateNetwork: "asb-priv-7", EgressNetwork: "asb-egress", EgressCIDR: "192.168.64.0/24", HostIP: "nope"}, "HostIP"},
		{"host ip outside cidr", virt.NetworkPlan{PrivateNetwork: "asb-priv-7", EgressNetwork: "asb-egress", EgressCIDR: "192.168.64.0/24", HostIP: "10.0.0.5"}, "not inside"},
	}
	for _, c := range cases {
		if err := s.EnsureNetwork(context.Background(), c.plan); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: want error containing %q, got %v", c.name, c.want, err)
		}
	}
	if lines := readLog(t, logPath); len(lines) != 0 {
		t.Errorf("validation failures must spawn nothing: %v", lines)
	}
}

// Reconcile on a healthy stack (the create wiring's egress-only plan shape):
// probes only, no mutations, and NO private network invented (the plan does
// not carry one).
func TestReconcileHostNetworkHealthyNoOp(t *testing.T) {
	s := stubService(t)
	logPath := stubLog(t)
	t.Setenv("LIBVIRT_TEST_LOG", logPath)
	t.Setenv(scopedVar("net-info", "asb-mgmt"), stubFile(t, "ni-m2.txt",
		"Name: asb-mgmt\nActive: yes\nPersistent: yes\nAutostart: yes\n"))
	t.Setenv(scopedVar("net-dumpxml", "asb-mgmt"), stubFile(t, "dx-m2.txt", mgmtDumpXML))
	t.Setenv(scopedVar("net-info", "asb-egress"), stubFile(t, "ni-e2.txt",
		"Name: asb-egress\nActive: yes\nPersistent: yes\nAutostart: yes\n"))
	t.Setenv(scopedVar("net-dumpxml", "asb-egress"), stubFile(t, "dx-e2.txt", egressDumpXML))

	if err := s.ReconcileHostNetwork(context.Background(), virt.NetworkPlan{
		EgressNetwork: "asb-egress", EgressCIDR: "192.168.64.0/24", HostIP: "192.168.64.1",
	}); err != nil {
		t.Fatalf("ReconcileHostNetwork healthy: %v", err)
	}
	lines := readLog(t, logPath)
	if len(lines) != 4 { // info+dumpxml × 2
		t.Fatalf("healthy reconcile must only probe: %v", lines)
	}
	for _, l := range lines {
		if strings.Contains(l, "net-define") || strings.Contains(l, "net-start") || strings.Contains(l, "net-autostart") || strings.Contains(l, "asb-priv") {
			t.Errorf("healthy reconcile must not mutate (nor invent the private net): %v", lines)
		}
	}
}

// Reconcile repairs a drifted plane: the egress definition lost its host IP
// → redefine; the healthy mgmt plane is probed only. (On libvirt there is
// NO host vNIC/NAT mutation here — the bridge IP is libvirt-owned.)
func TestReconcileHostNetworkRepairsDrift(t *testing.T) {
	s := stubService(t)
	logPath := stubLog(t)
	t.Setenv("LIBVIRT_TEST_LOG", logPath)
	t.Setenv(scopedVar("net-info", "asb-mgmt"), stubFile(t, "ni-m3.txt",
		"Name: asb-mgmt\nActive: yes\nPersistent: yes\nAutostart: yes\n"))
	t.Setenv(scopedVar("net-dumpxml", "asb-mgmt"), stubFile(t, "dx-m3.txt", mgmtDumpXML))
	t.Setenv(scopedVar("net-info", "asb-egress"), stubFile(t, "ni-e3.txt",
		"Name: asb-egress\nActive: yes\nPersistent: yes\nAutostart: yes\n"))
	t.Setenv(scopedVar("net-dumpxml", "asb-egress"), stubFile(t, "dx-e3.txt",
		`<network><name>asb-egress</name><uuid>x</uuid><bridge name='virbr3' stp='on' delay='0'/></network>`))

	if err := s.ReconcileHostNetwork(context.Background(), virt.NetworkPlan{
		EgressNetwork: "asb-egress", EgressCIDR: "192.168.64.0/24", HostIP: "192.168.64.1",
	}); err != nil {
		t.Fatalf("ReconcileHostNetwork drift: %v", err)
	}
	lines := readLog(t, logPath)
	var defined bool
	for _, l := range lines {
		if strings.Contains(l, " net-define ") {
			defined = true
		}
		if strings.Contains(l, " net-start ") || strings.Contains(l, " net-destroy ") {
			t.Errorf("reconcile must never restart/destroy a live network: %v", lines)
		}
	}
	if !defined {
		t.Errorf("drifted egress must be redefined: %v", lines)
	}
	// mgmt info+dumpxml (healthy) + egress info+dumpxml (drift)+dumpxml
	// (uuid)+define+autostart re-assert (a redefinition must not lose the
	// autostart flag).
	if len(lines) != 7 {
		t.Fatalf("expected 7 invocations, got %d: %v", len(lines), lines)
	}
	if !strings.Contains(lines[6], " net-autostart asb-egress") {
		t.Errorf("the redefine leg must re-assert autostart: %v", lines)
	}
}

// ---- GetVMIP (lease file, domifaddr fallback) ----

func writeLeaseFile(t *testing.T, entries ...string) {
	t.Helper()
	dir := t.TempDir()
	overrideLeaseDir(t, dir)
	body := strings.Join(entries, "\n")
	if body != "" {
		body += "\n"
	}
	if err := os.WriteFile(filepath.Join(dir, mgmtNetworkName+".leases"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Lease hit: the lease leg is ONE net-dumpxml (the bridge-keyed .status
// lookup; the stub serves no body, so the LEGACY <net>.leases fixture
// resolves) — exactly domstate + net-dumpxml, never domifaddr (the
// hot-path discipline).
func TestGetVMIPLeaseHit(t *testing.T) {
	s := stubService(t)
	t.Setenv("LIBVIRT_TEST_DOMSTATE", stubFile(t, "running.txt", "running\n"))
	logPath := stubLog(t)
	t.Setenv("LIBVIRT_TEST_LOG", logPath)
	writeLeaseFile(t,
		"1760000000 "+deterministicMAC("asb-sbx-x", 0)+" 192.168.65.3 asb-sbx-x",
		"nonsense line",
		"1760000000 52:54:00:99:99:99 192.168.65.9 other",
	)

	ip, err := s.GetVMIP(context.Background(), "asb-sbx-x")
	if err != nil || ip != "192.168.65.3" {
		t.Fatalf("GetVMIP = (%q, %v), want 192.168.65.3/nil", ip, err)
	}
	lines := readLog(t, logPath)
	if len(lines) != 2 ||
		!strings.HasSuffix(lines[0], " domstate asb-sbx-x") ||
		!strings.HasSuffix(lines[1], " net-dumpxml "+mgmtNetworkName) {
		t.Errorf("lease hit must be domstate + the net's lease lookup, never domifaddr: %v", lines)
	}
}

// The MODERN lease path: the mgmt network's net-dumpxml names the bridge,
// and the bridge-keyed <bridge>.status JSON resolves the IP (the Ubuntu
// 24.04 reality - no <net>.leases is ever written there). .status WINS over
// a coexisting legacy <net>.leases (precedence pin). One net-dumpxml spawn,
// no domifaddr.
func TestGetVMIPStatusLeases(t *testing.T) {
	s := stubService(t)
	t.Setenv("LIBVIRT_TEST_DOMSTATE", stubFile(t, "running.txt", "running\n"))
	// Name-scoped net-dumpxml: LIBVIRT_TEST_NET_DUMPXML_ASB_MGMT (the stub's
	// normKey upper-cases and underscores both the subcommand and the name).
	t.Setenv("LIBVIRT_TEST_NET_DUMPXML_ASB_MGMT", stubFile(t, "mgmt.xml",
		"<network><name>asb-mgmt</name><forward mode='nat'/>"+
			"<bridge name='virbr9' stp='on' delay='0'/></network>"))
	logPath := stubLog(t)
	t.Setenv("LIBVIRT_TEST_LOG", logPath)
	// A coexisting LEGACY <net>.leases with a DIFFERENT IP: the bridge-keyed
	// .status file must WIN (precedence pin — on an upgraded host a stale
	// legacy file must never shadow the modern lease records).
	writeLeaseFile(t, "4000000000 "+deterministicMAC("asb-sbx-x", 0)+" 192.168.65.99 asb-sbx-x")
	status := `[
  {"ip-address": "192.168.65.3", "mac-address": "` + deterministicMAC("asb-sbx-x", 0) + `", "expiry-time": 4000000000},
  {"ip-address": "192.168.65.9", "mac-address": "52:54:00:99:99:99", "expiry-time": 4000000000},
  {"ip-address": "fd00::9", "mac-address": "52:54:00:aa:aa:aa", "expiry-time": 4000000000}
]`
	if err := os.WriteFile(filepath.Join(leaseDir, "virbr9.status"), []byte(status), 0o644); err != nil {
		t.Fatal(err)
	}

	ip, err := s.GetVMIP(context.Background(), "asb-sbx-x")
	if err != nil || ip != "192.168.65.3" {
		t.Fatalf("GetVMIP = (%q, %v), want 192.168.65.3/nil via the .status file", ip, err)
	}
	for _, line := range readLog(t, logPath) {
		if strings.Contains(line, " domifaddr ") {
			t.Errorf("the .status hit must not spawn domifaddr: %v", readLog(t, logPath))
		}
	}
}

// Lease miss → ONE domifaddr fallback; the deterministic-MAC row wins.
// Fixture is the REAL virsh output shape (libvirt's cmdDomIfAddr): columns
// Name / MAC address / Protocol / Address, Protocol is "ipv4", and the
// Address carries a CIDR suffix ("%s/%d" since libvirt 4.6).
func TestGetVMIPDomifAddrFallback(t *testing.T) {
	s := stubService(t)
	t.Setenv("LIBVIRT_TEST_DOMSTATE", stubFile(t, "running.txt", "running\n"))
	argvPath := captureArgv(t)
	t.Setenv("LIBVIRT_TEST_ARGS", argvPath)
	t.Setenv("LIBVIRT_TEST_DOMIFADDR", stubFile(t, "addr.txt",
		" Name       MAC address      Protocol     Address\n"+
			"-------------------------------------------------------------------------------\n"+
			" vnet0      52:54:00:de:ad:be    ipv4       192.168.65.7/24\n"+
			" vnet1      "+deterministicMAC("asb-sbx-x", 0)+"    ipv4       192.168.65.3/24\n"))
	writeLeaseFile(t) // empty/absent lease file

	ip, err := s.GetVMIP(context.Background(), "asb-sbx-x")
	if err != nil || ip != "192.168.65.3" {
		t.Fatalf("GetVMIP = (%q, %v), want the MAC row's 192.168.65.3/nil", ip, err)
	}
	want := "-c\nqemu:///system\ndomifaddr\nasb-sbx-x\n--source\nlease"
	if got := readArgv(t, argvPath); got != want {
		t.Errorf("domifaddr argv = %q, want %q", got, want)
	}
}

// Exists-but-unresolved → ("", nil) per the contract (VMSnapshot
// negative-caches an empty result; callers decide).
func TestGetVMIPUnresolved(t *testing.T) {
	s := stubService(t)
	t.Setenv("LIBVIRT_TEST_DOMSTATE", stubFile(t, "running.txt", "running\n"))
	t.Setenv("LIBVIRT_TEST_DOMIFADDR", stubFile(t, "addr-empty.txt",
		" Name       MAC address      Protocol     Address\n"+
			"-------------------------------------------------------------------------------\n"))
	writeLeaseFile(t)

	ip, err := s.GetVMIP(context.Background(), "asb-sbx-x")
	if err != nil || ip != "" {
		t.Fatalf("GetVMIP unresolved = (%q, %v), want \"\"/nil (callers decide)", ip, err)
	}
}

// A missing VM ERRORS (GetVMState discipline: absent ≠ unknown) and never
// reaches the lease/domifaddr legs.
func TestGetVMIPMissingVM(t *testing.T) {
	s := stubService(t)
	t.Setenv("LIBVIRT_TEST_FAIL", "domstate")
	t.Setenv("LIBVIRT_TEST_ERRMSG", "error: Domain not found: no domain with matching name 'asb-gone'")
	logPath := stubLog(t)
	t.Setenv("LIBVIRT_TEST_LOG", logPath)
	writeLeaseFile(t, "1760000000 "+deterministicMAC("asb-gone", 0)+" 192.168.65.3 asb-gone")

	if ip, err := s.GetVMIP(context.Background(), "asb-gone"); err == nil || !strings.Contains(err.Error(), "asb-gone") {
		t.Fatalf("missing VM must error naming it, got (%q, %v)", ip, err)
	}
	if lines := readLog(t, logPath); len(lines) != 1 {
		t.Errorf("missing VM must not probe leases via spawns: %v", lines)
	}
}

// A failed domifaddr spawn is an error (a wedged daemon must not silently
// read as "no IP yet").
func TestGetVMIPDomifAddrFailureSurfaces(t *testing.T) {
	s := stubService(t)
	t.Setenv("LIBVIRT_TEST_DOMSTATE", stubFile(t, "running.txt", "running\n"))
	t.Setenv("LIBVIRT_TEST_FAIL", "domifaddr")
	t.Setenv("LIBVIRT_TEST_ERRMSG", "error: internal error: client socket is closed")
	if _, err := s.GetVMIP(context.Background(), "asb-sbx-x"); err == nil {
		t.Fatal("domifaddr failure must surface")
	}
}

// domifAddrIP: header/separator/junk lines never match; the exact-MAC row
// wins over the first-IPv4 fallback; IPv6 rows are skipped; the REAL Address
// column ("IP/prefix" — libvirt's cmdDomIfAddr prints "%s/%d") parses to the
// bare IP; a bare-IP column (older virsh) still parses.
func TestDomifAddrIPParsing(t *testing.T) {
	mac := deterministicMAC("asb-sbx-x", 0)
	out := " Name       MAC address      Protocol     Address\n" +
		"-------------------------------------------------------------------------------\n" +
		" vnet0      " + mac + "    ipv4       192.168.65.3/24\n" +
		" vnet2      52:54:00:aa:bb:cc    ipv6       fe80::1/64\n" +
		" lo         00:00:00:00:00:00        arp       127.0.0.1\n" +
		" vnet1      52:54:00:de:ad:be    ipv4       192.168.65.9/24\n"
	if got := domifAddrIP(out, mac); got != "192.168.65.3" {
		t.Errorf("exact-MAC row must win (bare IP out of the /24 column): %q", got)
	}
	// MAC miss → first IPv4 row (lease rows only exist for DHCP'd networks,
	// and asb-mgmt is the only DHCP plane — the fallback is still mgmt);
	// the ipv6 row is skipped both as protocol and as address.
	if got := domifAddrIP(out, "52:54:00:ff:ff:ff"); got != "192.168.65.3" {
		t.Errorf("fallback row = %q, want the first IPv4 row", got)
	}
	// older virsh printed the address WITHOUT the prefix
	legacy := " Name       MAC address      Protocol     Address\n" +
		"----------------------------------------------------------\n" +
		" vnet0      " + mac + "    ip       192.168.65.3\n"
	if got := domifAddrIP(legacy, mac); got != "192.168.65.3" {
		t.Errorf("bare-IP column must still parse: %q", got)
	}
	// an interface with NO addresses prints N/A placeholders — skipped
	na := " Name       MAC address      Protocol     Address\n" +
		"----------------------------------------------------------\n" +
		" vnet0      " + mac + "    N/A       N/A\n"
	if got := domifAddrIP(na, mac); got != "" {
		t.Errorf("N/A rows must not resolve: %q", got)
	}
	if got := domifAddrIP("", mac); got != "" {
		t.Errorf("empty output = %q, want \"\"", got)
	}
	if got := domifAddrIP(" Name       MAC address      Protocol     Address\n---\n\n", mac); got != "" {
		t.Errorf("header-only output = %q, want \"\"", got)
	}
}

// ---- GetNicMAC (deterministic assignment, XML precedence) ----

func TestRoleForNetwork(t *testing.T) {
	cases := map[string]int{
		mgmtNetworkName: 0,
		"asb-priv-7":    1,
		"asb-priv-123":  1,
		"asb-egress":    2,
		"asb-something": 2, // anything else is the egress plane
		"":              2,
	}
	for net, want := range cases {
		if got := roleForNetwork(net); got != want {
			t.Errorf("roleForNetwork(%q) = %d, want %d", net, got, want)
		}
	}
}

// Missing domain → the deterministic derivation (absence is an answer, not
// an error — that MAC is what define-time will author for this VM).
func TestGetNicMACDerivedWhenAbsent(t *testing.T) {
	s := stubService(t)
	t.Setenv("LIBVIRT_TEST_FAIL", "dumpxml")
	t.Setenv("LIBVIRT_TEST_ERRMSG", "error: failed to get domain 'asb-gw-x-abc'\nerror: Domain not found: no domain with matching name 'asb-gw-x-abc'")

	for net, role := range map[string]int{"asb-mgmt": 0, "asb-priv-7": 1, "asb-egress": 2} {
		mac, err := s.GetNicMAC(context.Background(), "asb-gw-x-abc", net)
		if err != nil {
			t.Fatalf("GetNicMAC(absent, %s): %v", net, err)
		}
		if want := deterministicMAC("asb-gw-x-abc", role); mac != want {
			t.Errorf("GetNicMAC(absent, %s) = %q, want the role-%d derivation %q", net, mac, role, want)
		}
	}
}

// A present domain's XML WINS when it shows a NIC on the asked network with
// a different MAC (pre-existing/hand-defined domains); a network absent
// from the XML falls back to the derivation.
func TestGetNicMACXMLPrecedence(t *testing.T) {
	s := stubService(t)
	t.Setenv(scopedVar("dumpxml", "asb-gw-x-abc"), stubFile(t, "gw.xml", gwDumpXML))

	if mac, err := s.GetNicMAC(context.Background(), "asb-gw-x-abc", "asb-priv-7"); err != nil || mac != "00:11:22:33:44:55" {
		t.Errorf("priv MAC = (%q, %v), want the XML's 00:11:22:33:44:55", mac, err)
	}
	if mac, err := s.GetNicMAC(context.Background(), "asb-gw-x-abc", "asb-egress"); err != nil || mac != "66:77:88:99:aa:bb" {
		t.Errorf("egress MAC = (%q, %v), want the XML's 66:77:88:99:aa:bb", mac, err)
	}
	if mac, err := s.GetNicMAC(context.Background(), "asb-gw-x-abc", "asb-mgmt"); err != nil || mac != "52:54:00:11:22:33" {
		t.Errorf("mgmt MAC = (%q, %v), want the XML's 52:54:00:11:22:33", mac, err)
	}

	// A domain WITHOUT an egress NIC: the derivation fills in.
	t.Setenv(scopedVar("dumpxml", "asb-sbx-x"), stubFile(t, "sbx.xml",
		`<domain type='kvm'><name>asb-sbx-x</name><devices>
<interface type='network'><mac address='aa:aa:aa:aa:aa:aa'/><source network='asb-mgmt'/></interface>
</devices></domain>`))
	if mac, err := s.GetNicMAC(context.Background(), "asb-sbx-x", "asb-egress"); err != nil || mac != deterministicMAC("asb-sbx-x", 2) {
		t.Errorf("sandbox egress MAC = (%q, %v), want derivation %q (network not in the XML)", mac, err, deterministicMAC("asb-sbx-x", 2))
	}
}

// A real dumpxml failure (not not-found) is loud — a wedged daemon must
// never silently produce a derived MAC for a domain we could not inspect.
func TestGetNicMACRealFailureSurfaces(t *testing.T) {
	s := stubService(t)
	t.Setenv("LIBVIRT_TEST_FAIL", "dumpxml")
	t.Setenv("LIBVIRT_TEST_ERRMSG", "error: internal error: daemon is wedged")
	if _, err := s.GetNicMAC(context.Background(), "asb-gw-x-abc", "asb-priv-7"); err == nil || !strings.Contains(err.Error(), "wedged") {
		t.Errorf("want a loud failure, got %v", err)
	}
}

// macFromDomainXML: interface/ source/MAC-less entries skipped; first
// network match wins; unparseable docs report not-found.
func TestMacFromDomainXMLDefensive(t *testing.T) {
	if _, ok := macFromDomainXML("not-xml-at-all", "asb-mgmt"); ok {
		t.Error("an unparseable doc must not match")
	}
	doc := `<domain><devices>
<interface type='network'/>
<interface type='network'><source network='asb-mgmt'/></interface>
<interface type='network'><mac address='aa:bb:cc:dd:ee:ff'/></interface>
<interface type='network'><mac address='11:22:33:44:55:66'/><source network='asb-priv-7'/></interface>
</devices></domain>`
	if mac, ok := macFromDomainXML(doc, "asb-priv-7"); !ok || mac != "11:22:33:44:55:66" {
		t.Errorf("mac = (%q, %v), want the one matching interface", mac, ok)
	}
	if _, ok := macFromDomainXML(doc, "asb-egress"); ok {
		t.Error("a network with no interface must not match")
	}
}

// The stub's scoped-var name builder and the test helper must agree.
func TestScopedVarNaming(t *testing.T) {
	if got, want := scopedVar("net-info", "asb-priv-7"), "LIBVIRT_TEST_NET_INFO_ASB_PRIV_7"; got != want {
		t.Errorf("scopedVar = %q, want %q", got, want)
	}
	if scopedVar("net-dumpxml", "asb-mgmt") == scopedVar("net-info", "asb-mgmt") {
		t.Error("different subcommands must map to different vars")
	}
}

// EnsureNetworksActive is the START path's gate: one net-start per plane in
// shared-first order, an already-active network is the benign no-op, and a
// missing definition fails loudly instead of being silently skipped.
func TestEnsureNetworksActive(t *testing.T) {
	t.Run("all planes started in order", func(t *testing.T) {
		s := stubService(t)
		logPath := stubLog(t)
		t.Setenv("LIBVIRT_TEST_LOG", logPath)
		if err := s.EnsureNetworksActive(context.Background(), testPlan()); err != nil {
			t.Fatalf("EnsureNetworksActive: %v", err)
		}
		lines := readLog(t, logPath)
		want := []string{" net-start asb-mgmt", " net-start asb-egress", " net-start asb-priv-7"}
		if len(lines) != len(want) {
			t.Fatalf("invocations = %v, want %v", lines, want)
		}
		for i := range want {
			if !strings.HasSuffix(lines[i], want[i]) {
				t.Errorf("invocation[%d] = %q, want suffix %q", i, lines[i], want[i])
			}
		}
	})

	t.Run("already active is benign and does not stop the rest", func(t *testing.T) {
		s := stubService(t)
		logPath := stubLog(t)
		t.Setenv("LIBVIRT_TEST_LOG", logPath)
		t.Setenv("LIBVIRT_TEST_FAIL_NTH", "1")
		t.Setenv("LIBVIRT_TEST_ERRMSG", "error: network 'asb-mgmt' is already active")
		if err := s.EnsureNetworksActive(context.Background(), testPlan()); err != nil {
			t.Fatalf("an already-active network must be a no-op, got %v", err)
		}
		if lines := readLog(t, logPath); len(lines) != 3 {
			t.Errorf("every plane must still be attempted: %v", lines)
		}
	})

	t.Run("undefined network fails loudly", func(t *testing.T) {
		s := stubService(t)
		logPath := stubLog(t)
		t.Setenv("LIBVIRT_TEST_LOG", logPath)
		t.Setenv("LIBVIRT_TEST_FAIL_NTH", "3")
		t.Setenv("LIBVIRT_TEST_ERRMSG", "error: failed to get network 'asb-priv-7'")
		err := s.EnsureNetworksActive(context.Background(), testPlan())
		if err == nil || !strings.Contains(err.Error(), "not defined") || !strings.Contains(err.Error(), "asb-priv-7") {
			t.Fatalf("want a loud not-defined error naming the network, got %v", err)
		}
		if lines := readLog(t, logPath); len(lines) != 3 {
			t.Errorf("the failure must be the LAST attempt (no retries): %v", lines)
		}
	})

	t.Run("real start failure surfaces with the plane role", func(t *testing.T) {
		s := stubService(t)
		logPath := stubLog(t)
		t.Setenv("LIBVIRT_TEST_LOG", logPath)
		t.Setenv("LIBVIRT_TEST_FAIL_NTH", "2")
		t.Setenv("LIBVIRT_TEST_ERRMSG", "error: internal error: bridge virbr3 already exists")
		err := s.EnsureNetworksActive(context.Background(), testPlan())
		if err == nil || !strings.Contains(err.Error(), "asb-egress") || !strings.Contains(err.Error(), "egress network") {
			t.Fatalf("want a loud egress failure, got %v", err)
		}
		if lines := readLog(t, logPath); len(lines) != 2 {
			t.Errorf("fail fast: no further plane may be started: %v", lines)
		}
	})

	t.Run("empty plan names are skipped", func(t *testing.T) {
		s := stubService(t)
		logPath := stubLog(t)
		t.Setenv("LIBVIRT_TEST_LOG", logPath)
		if err := s.EnsureNetworksActive(context.Background(), virt.NetworkPlan{PrivateNetwork: "asb-priv-7"}); err != nil {
			t.Fatalf("EnsureNetworksActive: %v", err)
		}
		lines := readLog(t, logPath)
		if len(lines) != 2 || !strings.HasSuffix(lines[0], " net-start asb-mgmt") ||
			!strings.HasSuffix(lines[1], " net-start asb-priv-7") {
			t.Errorf("invocations = %v, want mgmt then private only", lines)
		}
	})
}
