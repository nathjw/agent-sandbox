// Networks (the three-plane stack): authored as libvirt network
// XML (go/libvirtxml) and applied idempotently through virsh.
//
//	plane   name (source)                type
//	------  --------------------------   ----------------------------------
//	mgmt    asb-mgmt (package constant)  NAT + DHCP — the IP-discovery channel
//	egress  plan.EgressNetwork           NAT, no DHCP — the host's IP ON the
//	                                     bridge comes from the network
//	                                     DEFINITION (libvirt owns it — "no
//	                                     NetNat repair needed")
//	priv    plan.PrivateNetwork          ISOLATED — no <forward>, no <ip>,
//	                                     no dhcp: the host has no presence on
//	                                     the sandbox private net
//
// Drift policy: a definition that no longer matches our XML is REDEFINED —
// with the object's UUID carried in the define XML (redefineNetwork).
// libvirt semantic (verified: virNetworkObjAssignDefLocked + the API doc
// "define an inactive persistent virtual network or modify an existing
// persistent one"): the UPDATE path matches on UUID — an XML WITHOUT <uuid>
// gets a random UUID at parse time and the define FAILS with
// "network 'x' already exists with uuid …"; an XML with the object's own
// UUID replaces the persistent definition in place. That update never
// touches the live bridge (an active network is not restarted — attached
// VMs keep working, the new config takes effect on the next start) and
// leaves the object's autostart flag alone (it lives on the object, not the
// def). Drift repair never destroys a live network.
//
// Scope: only the plan's names + the mgmt constant are ever touched
// — no unfiltered net-list, no networks outside the plan.
package libvirt

import (
	"context"
	"fmt"
	"net"
	"os"
	"strings"

	"asb/internal/virt"
	"libvirt.org/go/libvirtxml"
)

// The management plane: host .1 rides the network definition, DHCP .128–.254
// (the lower half is left to static use). The mgmt network NAME is
// mgmtNetworkName (service.go).
//
// The SUBNET is chosen, not pinned: 192.168.65.0/24 is the historical default,
// but a host that already routes that network (a nested VM on a Hyper-V Default
// Switch sees exactly 192.168.65.0/24 on its own NIC) silently starves the
// guests — dnsmasq serves DHCP on only ONE interface per subnet, and the host's
// own NIC wins. The plane therefore takes the first candidate that does not
// overlap a host interface.
const (
	mgmtSubnet    = "192.168.65.0/24" // historical default (first candidate)
	mgmtHostIP    = "192.168.65.1"
	mgmtDHCPStart = "192.168.65.128"
	mgmtDHCPEnd   = "192.168.65.254"
)

// mgmtSubnetCandidates is the ordered preference: the historical subnet first
// (existing definitions and leases keep working), then a private range no
// normal host LAN uses.
var mgmtSubnetCandidates = []string{
	"192.168.65.0/24",
	"192.168.240.0/24",
	"192.168.241.0/24",
	"192.168.242.0/24",
}

// hostInterfaceNets reports the host's own IPv4 interface networks (the seam
// tests replace). Libvirt's bridges (virbr*) are skipped: asb-mgmt lives on
// one, and counting it would make every run see its own plane as a collision.
var hostInterfaceNets = func() []*net.IPNet {
	var out []*net.IPNet
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagLoopback != 0 || strings.HasPrefix(iface.Name, "virbr") {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			if ipnet, ok := a.(*net.IPNet); ok && ipnet.IP.To4() != nil {
				out = append(out, ipnet)
			}
		}
	}
	return out
}

// SetHostInterfaceNetsForTests swaps the host-interface probe (tests only; the
// returned func restores the previous probe).
func SetHostInterfaceNetsForTests(fn func() []*net.IPNet) func() {
	prev := hostInterfaceNets
	hostInterfaceNets = fn
	return func() { hostInterfaceNets = prev }
}

// mgmtPlane picks the management network's addressing: subnet, host IP (.1),
// DHCP range (.128–.254).
func mgmtPlane() (subnet, hostIP, dhcpStart, dhcpEnd string) {
	taken := hostInterfaceNets()
	for _, c := range mgmtSubnetCandidates {
		_, ipnet, err := net.ParseCIDR(c)
		if err != nil || overlapsAny(ipnet, taken) {
			continue
		}
		return addressingFor(c)
	}
	// Every candidate overlaps (pathological host): keep the historical plane
	// and let the build's failure name the collision.
	return mgmtSubnet, mgmtHostIP, mgmtDHCPStart, mgmtDHCPEnd
}

// addressingFor derives a /24 plane's host + DHCP addressing from its CIDR.
func addressingFor(cidr string) (subnet, hostIP, dhcpStart, dhcpEnd string) {
	_, ipnet, err := net.ParseCIDR(cidr)
	if err != nil {
		return mgmtSubnet, mgmtHostIP, mgmtDHCPStart, mgmtDHCPEnd
	}
	b := ipnet.IP.To4()
	if b == nil {
		return mgmtSubnet, mgmtHostIP, mgmtDHCPStart, mgmtDHCPEnd
	}
	return cidr,
		net.IPv4(b[0], b[1], b[2], 1).String(),
		net.IPv4(b[0], b[1], b[2], 128).String(),
		net.IPv4(b[0], b[1], b[2], 254).String()
}

// overlapsAny reports whether n overlaps any of others (either direction).
func overlapsAny(n *net.IPNet, others []*net.IPNet) bool {
	for _, o := range others {
		if o.Contains(n.IP) || n.Contains(o.IP) {
			return true
		}
	}
	return false
}

// privNetworkPrefix is the per-sandbox private-network name prefix
// (asb-priv-<id>) — what the GetNicMAC role mapping recognises as role 1.
const privNetworkPrefix = "asb-priv-"

// EnsureNetwork creates-if-absent (and repairs) the plan's network stack:
//
//   - plan.PrivateNetwork — ISOLATED network: defined + STARTED for the VMs
//     about to attach, deliberately NOT autostarted (a per-sandbox net has
//     nothing to do at host boot);
//   - mgmtNetworkName — the NAT+DHCP management plane: defined + started +
//     autostart ON (shared, survives reboot);
//   - plan.EgressNetwork — the NAT egress plane: defined + started +
//     autostart ON. The host IP on the bridge (plan.HostIP) comes from the
//     network DEFINITION itself — there is no host vNIC to carve out and no
//     NetNat analog to repair.
//
// Idempotency matrix per network: absent → define (+autostart) + start;
// defined-inactive → start; defined-active → no-op; drifted (or transient)
// → redefine (persistent-config update, live untouched) and then apply the
// state legs. A failed start on an already-active network is benign.
func (s *Service) EnsureNetwork(ctx context.Context, plan virt.NetworkPlan) error {
	if strings.TrimSpace(plan.PrivateNetwork) == "" {
		return fmt.Errorf("EnsureNetwork: plan.PrivateNetwork is required (the per-sandbox isolated network)")
	}
	if strings.TrimSpace(plan.EgressNetwork) == "" {
		return fmt.Errorf("EnsureNetwork: plan.EgressNetwork is required (the shared egress NAT network)")
	}
	if err := validateEgressPlan(plan); err != nil {
		return err
	}
	return s.ensurePlanNetworks(ctx, plan)
}

// EnsureNetworksActive starts the plan's networks when they are not already
// active (virt.Provider contract): one `net-start` per plane, and an
// already-active network answers "already active" — the benign no-op. This
// is the start path's gate, so it stays narrow: NO drift repair, no
// define/autostart legs (EnsureNetwork owns those). A network whose
// definition is gone fails loudly — definition is create's job.
// Order: shared planes first (mgmt, egress), then the private network the
// pair attaches to; empty plan names are skipped.
func (s *Service) EnsureNetworksActive(ctx context.Context, plan virt.NetworkPlan) error {
	planes := []struct{ role, name string }{
		{"management", mgmtNetworkName},
		{"egress", strings.TrimSpace(plan.EgressNetwork)},
		{"private", strings.TrimSpace(plan.PrivateNetwork)},
	}
	for _, p := range planes {
		if p.name == "" {
			continue
		}
		if _, err := s.runner.Run(ctx, "net-start", p.name); err != nil {
			if isAlreadyActive(err) {
				continue
			}
			if isNotFound(err) {
				return fmt.Errorf("%s network %q is not defined: %w", p.role, p.name, err)
			}
			return fmt.Errorf("net-start %s (%s network): %w", p.name, p.role, err)
		}
	}
	return nil
}

// ReconcileHostNetwork re-asserts the plan's network definitions exist,
// carry OUR XML, and are started — the drift-repair leg of the hyperv
// reconcile-host-nat.ps1 port. On libvirt there is NO host vNIC and NO NAT
// object to mutate: the bridge IP is libvirt-owned (authored in the network
// definition), so "reconcile" degenerates to the same idempotent
// define/start/autostart matrix as EnsureNetwork — a clean no-op on a
// healthy stack. The private network is ensured only when the plan carries
// one (the create wiring reconciles egress-only; a healthy-stack no-op must
// not invent resources).
func (s *Service) ReconcileHostNetwork(ctx context.Context, plan virt.NetworkPlan) error {
	if plan.EgressNetwork != "" {
		if err := validateEgressPlan(plan); err != nil {
			return err
		}
	}
	return s.ensurePlanNetworks(ctx, plan)
}

// ensurePlanNetworks applies the ensure matrix to the plan's three planes:
// shared infra first (mgmt, egress), then the per-sandbox private net.
func (s *Service) ensurePlanNetworks(ctx context.Context, plan virt.NetworkPlan) error {
	if err := s.ensureNetwork(ctx, mgmtNetworkName, mustMgmtNetworkXML(), true); err != nil {
		return fmt.Errorf("ensure management network: %w", err)
	}
	if name := strings.TrimSpace(plan.EgressNetwork); name != "" {
		egressXML, err := buildEgressNetworkXML(plan)
		if err != nil {
			return fmt.Errorf("author egress network XML: %w", err)
		}
		if err := s.ensureNetwork(ctx, name, egressXML, true); err != nil {
			return fmt.Errorf("ensure egress network: %w", err)
		}
	}
	if name := strings.TrimSpace(plan.PrivateNetwork); name != "" {
		privXML, err := buildPrivNetworkXML(name)
		if err != nil {
			return fmt.Errorf("author private network XML: %w", err)
		}
		// started but NOT autostarted: a per-sandbox net has no business at
		// host boot (and the sandbox pair it serves may already be gone).
		if err := s.ensureNetwork(ctx, name, privXML, false); err != nil {
			return fmt.Errorf("ensure private network: %w", err)
		}
	}
	return nil
}

// validateEgressPlan fails fast on a contradictory egress plan BEFORE any
// network is mutated: HostIP must be an IPv4 inside EgressCIDR (the network
// definition needs `<ip address=… prefix=…>` and a host IP outside its own
// subnet would author a dead plane).
func validateEgressPlan(plan virt.NetworkPlan) error {
	ip := net.ParseIP(strings.TrimSpace(plan.HostIP))
	if ip == nil || ip.To4() == nil {
		return fmt.Errorf("EnsureNetwork: plan.HostIP %q is not an IPv4 address", plan.HostIP)
	}
	_, ipnet, err := net.ParseCIDR(strings.TrimSpace(plan.EgressCIDR))
	if err != nil {
		return fmt.Errorf("EnsureNetwork: plan.EgressCIDR %q is not a CIDR: %w", plan.EgressCIDR, err)
	}
	if !ipnet.Contains(ip) {
		return fmt.Errorf("EnsureNetwork: plan.HostIP %s is not inside plan.EgressCIDR %s", plan.HostIP, plan.EgressCIDR)
	}
	return nil
}

// ensureNetwork is the idempotency core for ONE network (the matrix on
// EnsureNetwork). wantAutostart asserts the autostart POLICY both ways:
// shared planes get it forced ON, the private plane forced OFF (a stray
// hand-enabled autostart is un-set).
func (s *Service) ensureNetwork(ctx context.Context, name, xml string, wantAutostart bool) error {
	st, err := s.netStatus(ctx, name)
	if err != nil {
		return err
	}
	if st == nil { // absent: define (+autostart) + start
		if err := s.netDefine(ctx, name, xml); err != nil {
			return err
		}
		if wantAutostart {
			if _, err := s.runner.Run(ctx, "net-autostart", name); err != nil {
				return fmt.Errorf("net-autostart %s: %w", name, err)
			}
		}
		if _, err := s.runner.Run(ctx, "net-start", name); err != nil {
			return fmt.Errorf("net-start %s: %w", name, err)
		}
		return nil
	}

	// Defined: repair drift (or persist a transient network) first — a
	// redefine is a persistent-config update, safe on an active network.
	redefined := false
	if !st.Persistent {
		// transient → persistent: the redefine carries the object's UUID,
		// which flips the object persistent without touching its live state.
		if err := s.redefineNetwork(ctx, name, xml); err != nil {
			return err
		}
		redefined = true
	} else {
		drifted, ipChanged, err := s.networkDriftDetail(ctx, name, xml)
		if err != nil {
			// an unreadable definition must never be silently accepted: the
			// uuid the redefine needs rides the same dump, so surface now.
			return err
		}
		if drifted {
			if err := s.redefineNetwork(ctx, name, xml); err != nil {
				return err
			}
			redefined = true
			// A REDEFINE never touches the live bridge: the new addressing only
			// takes effect on a restart. When the IP/DHCP policy moved (the
			// management plane shifting off a subnet the host already routes),
			// leaving the old plane live means guests cannot lease at all — so
			// restart it. Attached VMs block net-destroy; that surfaces with a
			// remediation instead of a silent starvation.
			if st.Active && ipChanged && name == mgmtNetworkName {
				if _, derr := s.runner.Run(ctx, "net-destroy", name); derr != nil {
					return fmt.Errorf("network %s must restart to apply its new addressing (the live plane still uses the old subnet, so guests cannot lease an address); stop the VMs attached to it and re-run: %w", name, derr)
				}
				if _, serr := s.runner.Run(ctx, "net-start", name); serr != nil {
					return fmt.Errorf("net-start %s after redefine: %w", name, serr)
				}
			}
		}
	}
	if !st.Active {
		if _, err := s.runner.Run(ctx, "net-start", name); err != nil && !isAlreadyActive(err) {
			return fmt.Errorf("net-start %s: %w", name, err)
		}
	}
	switch {
	case wantAutostart && (!st.Autostart || redefined):
		// a redefinition must not lose the autostart flag — re-assert it
		if _, err := s.runner.Run(ctx, "net-autostart", name); err != nil {
			return fmt.Errorf("net-autostart %s: %w", name, err)
		}
	case !wantAutostart && st.Autostart && st.Persistent:
		if _, err := s.runner.Run(ctx, "net-autostart", "--disable", name); err != nil {
			return fmt.Errorf("net-autostart --disable %s: %w", name, err)
		}
	}
	return nil
}

// netInfoState is the slice of `virsh net-info` the ensure matrix needs.
type netInfoState struct {
	Active     bool
	Persistent bool
	Autostart  bool
}

// netStatus probes one network: nil,nil = absent (isNotFound), otherwise the
// parsed state or a real failure. One name-scoped spawn.
func (s *Service) netStatus(ctx context.Context, name string) (*netInfoState, error) {
	out, err := s.runner.Run(ctx, "net-info", name)
	if err != nil {
		if isNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	st := parseNetInfo(out)
	return &st, nil
}

// parseNetInfo reads the net-info label/value pairs. Defensive: the
// colon after the label is optional (wording has drifted across virsh
// releases), unknown labels and malformed lines are skipped, yes/no is
// case-insensitive. Missing lines simply leave the flags false.
func parseNetInfo(out string) netInfoState {
	var st netInfoState
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		label := strings.TrimSuffix(fields[0], ":")
		value := strings.ToLower(strings.Join(fields[1:], " "))
		switch strings.ToLower(label) {
		case "active":
			st.Active = value == "yes"
		case "persistent":
			st.Persistent = value == "yes"
		case "autostart":
			st.Autostart = value == "yes"
		}
	}
	return st
}

// netDefine writes the network XML to a temp file and runs `virsh net-define
// <file>` (virsh takes a path, there is no argv form — the domain define in
// create.go has the same shape). Used for NEW names: the XML carries no UUID,
// so libvirt generates one. An EXISTING name must go through redefineNetwork
// (a uuid-less define against a defined network is rejected — "network …
// already exists with uuid …").
func (s *Service) netDefine(ctx context.Context, name, xml string) error {
	f, err := os.CreateTemp("", "asb-libvirt-netdefine-*.xml")
	if err != nil {
		return fmt.Errorf("net-define %s: %w", name, err)
	}
	path := f.Name()
	defer os.Remove(path)
	if _, err := f.WriteString(xml); err != nil {
		_ = f.Close()
		return fmt.Errorf("net-define %s: %w", name, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("net-define %s: %w", name, err)
	}
	if _, err := s.runner.Run(ctx, "net-define", path); err != nil {
		return fmt.Errorf("virsh net-define %s failed: %w", name, err)
	}
	return nil
}

// redefineNetwork updates an EXISTING network's persistent definition (the
// drift-repair and transient-persist leg). libvirt's update path matches on
// UUID — a define XML without <uuid> gets a random UUID at parse time and is
// REJECTED on an existing name ("network 'x' already exists with uuid …"),
// so the object's current UUID is lifted from net-dumpxml and carried in the
// define XML. With it, the define replaces the persistent definition in
// place: an active network's live bridge is untouched (no destroy/restart —
// attached VMs keep working) and the object's autostart flag survives (it is
// not part of the def).
func (s *Service) redefineNetwork(ctx context.Context, name, xml string) error {
	cur, err := s.runner.Run(ctx, "net-dumpxml", name)
	if err != nil {
		return fmt.Errorf("net-define %s (update of an existing definition): %w", name, err)
	}
	var have libvirtxml.Network
	if err := have.Unmarshal(cur); err != nil {
		return fmt.Errorf("net-define %s (update): current definition is unparseable: %w", name, err)
	}
	if have.UUID == "" {
		return fmt.Errorf("net-define %s (update): current definition of %s carries no UUID — refusing a blind define (libvirt would reject it with \"network … already exists with uuid …\")", name, have.Name)
	}
	updated, err := injectNetworkUUID(xml, have.UUID)
	if err != nil {
		return fmt.Errorf("net-define %s (update): %w", name, err)
	}
	return s.netDefine(ctx, name, updated)
}

// injectNetworkUUID sets the object's UUID on an authored definition (the
// libvirt update path requires the define XML to carry it).
func injectNetworkUUID(xml, uuid string) (string, error) {
	var n libvirtxml.Network
	if err := n.Unmarshal(xml); err != nil {
		return "", fmt.Errorf("re-parse authored network XML: %w", err)
	}
	n.UUID = uuid
	return n.Marshal()
}

// networkDriftDetail is networkDrifts plus whether the IP/DHCP policy changed —
// the subset that needs a network RESTART (a redefine alone leaves the live
// bridge on the old addressing).
func (s *Service) networkDriftDetail(ctx context.Context, name, wantXML string) (drifted, ipChanged bool, err error) {
	out, err := s.runner.Run(ctx, "net-dumpxml", name)
	if err != nil {
		return false, false, fmt.Errorf("net-dumpxml %s (drift probe): %w", name, err)
	}
	var want, have libvirtxml.Network
	if err := want.Unmarshal(wantXML); err != nil {
		return false, false, fmt.Errorf("authored network XML for %s is unparseable: %w", name, err)
	}
	if err := have.Unmarshal(out); err != nil {
		return false, false, fmt.Errorf("live definition of %s is unparseable: %w", name, err)
	}
	return networkPolicyChanged(&want, &have), networkIPChanged(&want, &have), nil
}

// networkIPChanged reports whether the authored IPv4/DHCP addressing differs
// from the live definition.
func networkIPChanged(want, have *libvirtxml.Network) bool {
	if (len(want.IPs) == 0) != (len(have.IPs) == 0) {
		return true
	}
	if len(want.IPs) == 0 {
		return false
	}
	w, h := want.IPs[0], have.IPs[0]
	// Family is not compared: libvirt's dumpxml may omit `family='ipv4'`
	// (it is the default), which would read as a spurious change.
	if w.Address != h.Address || w.Prefix != h.Prefix {
		return true
	}
	wDHCP, hDHCP := w.DHCP != nil, h.DHCP != nil
	if wDHCP != hDHCP {
		return true
	}
	if !wDHCP || len(w.DHCP.Ranges) == 0 || len(h.DHCP.Ranges) == 0 {
		return false
	}
	return w.DHCP.Ranges[0].Start != h.DHCP.Ranges[0].Start ||
		w.DHCP.Ranges[0].End != h.DHCP.Ranges[0].End
}

// networkDrifts reports whether the live definition (net-dumpxml) no longer
// matches our authored XML. A failed/unparseable dump is an ERROR, not
// "drifted": the redefine that would repair drift needs that same dump (the
// object's UUID), so an unreadable definition must surface loudly — drift
// repair never silently accepts a definition it cannot read.
func (s *Service) networkDrifts(ctx context.Context, name, wantXML string) (bool, error) {
	out, err := s.runner.Run(ctx, "net-dumpxml", name)
	if err != nil {
		return false, fmt.Errorf("net-dumpxml %s (drift probe): %w", name, err)
	}
	var want, have libvirtxml.Network
	if err := want.Unmarshal(wantXML); err != nil {
		return false, fmt.Errorf("authored network XML for %s is unparseable: %w", name, err)
	}
	if err := have.Unmarshal(out); err != nil {
		return false, fmt.Errorf("live definition of %s is unparseable: %w", name, err)
	}
	return networkPolicyChanged(&want, &have), nil
}

// networkPolicyChanged compares the fields WE author (forward mode, ip
// address/prefix/netmask, dhcp). libvirt adds uuid/bridge/mac and other
// housekeeping to dumpxml — ignored: they are not policy.
func networkPolicyChanged(want, have *libvirtxml.Network) bool {
	if (want.Forward == nil) != (have.Forward == nil) {
		return true
	}
	if want.Forward != nil && want.Forward.Mode != have.Forward.Mode {
		return true
	}
	return !sameNetworkIPs(want.IPs, have.IPs)
}

func sameNetworkIPs(a, b []libvirtxml.NetworkIP) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Address != b[i].Address || a[i].Prefix != b[i].Prefix || a[i].Netmask != b[i].Netmask {
			return false
		}
		if !sameNetworkDHCP(a[i].DHCP, b[i].DHCP) {
			return false
		}
	}
	return true
}

func sameNetworkDHCP(a, b *libvirtxml.NetworkDHCP) bool {
	if (a == nil) != (b == nil) {
		return false
	}
	if a == nil {
		return true
	}
	if len(a.Ranges) != len(b.Ranges) || len(a.Hosts) != len(b.Hosts) || len(a.Bootp) != len(b.Bootp) {
		return false
	}
	for i := range a.Ranges {
		if a.Ranges[i].Start != b.Ranges[i].Start || a.Ranges[i].End != b.Ranges[i].End {
			return false
		}
	}
	return true
}

// --- XML authors (pure, golden-asserted in network_test.go) ---

// buildPrivNetworkXML authors the per-sandbox ISOLATED network: a bare
// <network><name>…</name></network> — NO <forward>, NO <ip>, NO dhcp. The
// host gets no presence on the sandbox private net (the Hyper-V Internal
// vSwitch analog; the guest-side statics ride the netplan push). IPv4-only
// by construction: there is nothing to leak IPv6 through.
func buildPrivNetworkXML(name string) (string, error) {
	return marshalNetwork(&libvirtxml.Network{Name: name}, name)
}

// buildMgmtNetworkXML authors the shared NAT+DHCP management plane (the
// Default Switch analog): forward nat, host .1 (192.168.65.1) via the
// definition, DHCP .128–.254. Deliberately NO <domain> element: DNSDomain()
// is "" on libvirt (IP-only per contract) and a dns domain would imply a
// name-fallback channel that does not exist. family=ipv4 keeps the
// definition IPv4-only.
func buildMgmtNetworkXML() (string, error) {
	subnet, hostIP, dhcpStart, dhcpEnd := mgmtPlane()
	prefix, err := cidrPrefixLen(subnet)
	if err != nil {
		return "", fmt.Errorf("mgmt subnet %q: %w", subnet, err)
	}
	return marshalNetwork(&libvirtxml.Network{
		Name:    mgmtNetworkName,
		Forward: &libvirtxml.NetworkForward{Mode: "nat"},
		IPs: []libvirtxml.NetworkIP{{
			Family:  "ipv4",
			Address: hostIP,
			Prefix:  prefix,
			DHCP: &libvirtxml.NetworkDHCP{Ranges: []libvirtxml.NetworkDHCPRange{{
				Start: dhcpStart,
				End:   dhcpEnd,
			}}},
		}},
	}, mgmtNetworkName)
}

// mustMgmtNetworkXML panics on authoring failure — the mgmt constants are
// compile-time data, so a failure is a programmer error, not a runtime one.
func mustMgmtNetworkXML() string {
	xml, err := buildMgmtNetworkXML()
	if err != nil {
		panic(fmt.Sprintf("buildMgmtNetworkXML: %v", err))
	}
	return xml
}

// buildEgressNetworkXML authors the shared egress NAT plane: forward
// nat, NO dhcp (gateway egress IPs are static via the netplan push), and the
// host IP ON the bridge (plan.HostIP, 192.168.64.1) authored into the
// definition — the libvirt-owned replacement for the hyperv host vNIC +
// NetNat pair. Prefix comes from plan.EgressCIDR; the plan is validated
// here so a direct call can never author a dead plane.
func buildEgressNetworkXML(plan virt.NetworkPlan) (string, error) {
	if err := validateEgressPlan(plan); err != nil {
		return "", err
	}
	prefix, err := cidrPrefixLen(plan.EgressCIDR)
	if err != nil {
		return "", fmt.Errorf("egress CIDR %q: %w", plan.EgressCIDR, err)
	}
	return marshalNetwork(&libvirtxml.Network{
		Name:    plan.EgressNetwork,
		Forward: &libvirtxml.NetworkForward{Mode: "nat"},
		IPs: []libvirtxml.NetworkIP{{
			Family:  "ipv4",
			Address: strings.TrimSpace(plan.HostIP),
			Prefix:  prefix,
		}},
	}, plan.EgressNetwork)
}

// marshalNetwork marshals one network definition (the libvirtxml document
// contract: Marshal returns the XML string).
func marshalNetwork(n *libvirtxml.Network, name string) (string, error) {
	xml, err := n.Marshal()
	if err != nil {
		return "", fmt.Errorf("author network XML for %s: %w", name, err)
	}
	return xml, nil
}

// cidrPrefixLen returns the prefix length of a /nn CIDR (the network def's
// prefix attribute).
func cidrPrefixLen(cidr string) (uint, error) {
	_, ipnet, err := net.ParseCIDR(cidr)
	if err != nil {
		return 0, err
	}
	ones, _ := ipnet.Mask.Size()
	if ones < 0 {
		return 0, fmt.Errorf("cidr %q has a non-contiguous mask", cidr)
	}
	return uint(ones), nil
}

// --- IP + MAC resolution (GetVMIP / GetNicMAC) ---

// GetVMIP returns the management-network IPv4 (virt.Provider contract): the
// mgmt network's DHCP lease records keyed by the DETERMINISTIC mgmt MAC
// (deterministicMAC(name, 0) — one net-dumpxml + the lease file, the
// spawn-free hot path; leasesForNetwork), falling back to one `virsh
// domifaddr <name> --source lease` (parse
// defensively). CONTRACT: a VM that exists but has no lease yet
// returns ("", nil) — callers decide (VMSnapshot negative-caches an empty
// result); a MISSING VM errors, matching GetVMState's absent ≠ unknown
// discipline.
func (s *Service) GetVMIP(ctx context.Context, name string) (string, error) {
	if _, err := s.GetVMState(ctx, name); err != nil {
		return "", err // missing VM errors; the lease lookup below is for real VMs
	}
	if ip, ok := s.leasesForNetwork(ctx, mgmtNetworkName)[deterministicMAC(name, 0)]; ok {
		return ip, nil
	}
	out, err := s.runner.Run(ctx, "domifaddr", name, "--source", "lease")
	if err != nil {
		return "", fmt.Errorf("domifaddr %s: %w", name, err)
	}
	// unresolved → ("", nil) — the contract's other acceptable shape
	return domifAddrIP(out, deterministicMAC(name, 0)), nil
}

// domifAddrIP extracts a management IPv4 from `virsh domifaddr --source
// lease` output. The table is "Name / MAC address / Protocol / Address"
// (libvirt's cmdDomIfAddr), where the Address column carries a CIDR suffix —
// the source prints the address as "%s/%d" ("192.168.65.7/24", since libvirt
// 4.6) and the Protocol column is "ipv4"/"ipv6". The parse is defensive:
// a row is any line whose SECOND field is a colon-carrying MAC; the
// address is the first following field whose PREFIX-STRIPPED form parses as
// IPv4 (headers, dashed separators, the protocol column and junk lines never
// match). Rows matching wantMAC (our deterministic mgmt MAC) win; otherwise
// the first IPv4 row is the answer — lease rows only exist for DHCP'd
// networks, and asb-mgmt is the only DHCP plane in our topology, so the
// fallback is still a management address (hand-defined domains with foreign
// MACs resolve too). The returned address is always the BARE IP.
func domifAddrIP(out, wantMAC string) string {
	fallback := ""
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		mac := strings.ToLower(fields[1])
		if !strings.Contains(mac, ":") {
			continue
		}
		for _, f := range fields[2:] {
			// "192.168.65.7/24" → "192.168.65.7"; a bare IP (older virsh
			// releases) is unchanged by the cut.
			addr, _, _ := strings.Cut(f, "/")
			ip := net.ParseIP(addr)
			if ip == nil || ip.To4() == nil {
				continue
			}
			if mac == strings.ToLower(wantMAC) {
				return addr
			}
			if fallback == "" {
				fallback = addr
			}
			break
		}
	}
	return fallback
}

// GetNicMAC returns the MAC of vm's NIC on `network` (virt.Provider
// contract — the netplan push's match set). The PRIMARY source is the
// deterministic assignment (deterministicMAC keyed by the network's NIC
// ROLE: mgmt → 0, private → 1, egress → 2; the role indices are the
// spec.NICs order create.go authors), which is also what a pre-clone caller
// gets — no VM needed, no spawn. When the domain EXISTS, `virsh dumpxml`
// cross-checks and the XML WINS when it shows a NIC on that network with a
// different MAC: the precedence that keeps hand-defined/pre-existing domains
// honest (their MACs are not ours to derive). A dumpxml failure other than
// not-found is loud (a wedged daemon must not silently produce a derived
// MAC for a domain we could not inspect); an absent VM falls back to the
// derivation (absence is an answer, not an error — derive from spec/state;
// query XML only as fallback).
func (s *Service) GetNicMAC(ctx context.Context, vm, network string) (string, error) {
	role := roleForNetwork(network)
	out, err := s.runner.Run(ctx, "dumpxml", vm)
	if err != nil {
		if !isNotFound(err) {
			return "", fmt.Errorf("GetNicMAC %s (dumpxml): %w", vm, err)
		}
		// absent VM: the deterministic MAC is what define-time will author
		return deterministicMAC(vm, role), nil
	}
	if mac, ok := macFromDomainXML(out, network); ok {
		return mac, nil
	}
	return deterministicMAC(vm, role), nil
}

// roleForNetwork maps a network name to the NIC role index (the index in
// virt.VMSpec.NICs, which deterministicMAC hashes): the mgmt constant → 0,
// a private net (asb-priv-<id>) → 1, anything else → 2 (the egress plane is
// the only remaining NIC role). Dumpxml precedence in GetNicMAC covers any
// name that does not follow the vocabulary.
func roleForNetwork(network string) int {
	switch {
	case network == mgmtNetworkName:
		return 0
	case strings.HasPrefix(network, privNetworkPrefix):
		return 1
	default:
		return 2
	}
}

// macFromDomainXML extracts the MAC of the interface sourced on `network`
// from a `virsh dumpxml <vm>` document. Defensive: interfaces without
// a network source or a MAC are skipped; the first matching interface wins.
func macFromDomainXML(doc, network string) (string, bool) {
	var dom libvirtxml.Domain
	if err := dom.Unmarshal(doc); err != nil {
		return "", false
	}
	for _, nic := range dom.Devices.Interfaces {
		if nic.Source == nil || nic.Source.Network == nil || nic.MAC == nil {
			continue
		}
		if nic.Source.Network.Network == network && nic.MAC.Address != "" {
			return nic.MAC.Address, true
		}
	}
	return "", false
}
