// Egress enforcement: the four rule sections rendered as libvirt nwfilter
// XML, one filter per NIC ROLE, attached per NIC through `virsh
// update-device`. The EFFECTIVE-POLICY source of truth is
// assets/scripts/hyperv/apply-firewall.ps1 - this file renders the
// same policy section by section. Where the two vocabularies differ, the
// ps1's EFFECTIVE behaviour is the contract:
//
//   - Hyper-V -Stateful rules imply reply-traffic allows; nwfilter has no
//     "stateful outbound" shorthand, so those replies are explicit
//     `state='ESTABLISHED'` rules (without them host→guest SSH dies).
//   - Hyper-V ExtendedAcls match IP traffic only - ARP passes untouched.
//     The same holds here: NICs without clean-traffic chain `allow-arp` and
//     carry the ebtables-level `<mac protocolid='ipv4'/>` frame accepts
//     (the same plumbing clean-traffic ships for the priv/egress NICs).
//
// Mechanics: ALL filters are DEFINED before any device update (an unknown
// filterref fails update-device); a filter define failure aborts before any
// VM is touched. Each NIC's device XML (same source network + assigned MAC +
// filterref parameters) is written to a temp file (removed on all paths -
// CreateVM's define-file discipline) and applied with `virsh update-device
// <vm> <file> --config`, plus `--live` when domstate is running (a
// config-only update never reaches a running guest; a live-only one is lost
// at reboot - running domains need both legs). Re-entrant: the defines are
// idempotent (an update carries the object's UUID - libvirt rejects a
// uuid-less define against an existing name, virNWFilterObjListAssignDef's
// "filter 'x' already exists with uuid .") and re-attaching the same
// filterref is an idempotent device update.
//
// This backend NEVER shells out to iptables/ebtables. All rules live
// inside libvirt-managed chains - virtnwfilterd instantiates them in the
// host kernel at VM start (unreachable from the guest), leaving docker/ufw
// and every global chain alone.
package libvirt

import (
	"context"
	"encoding/xml"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"

	"asb/internal/virt"
	"libvirt.org/go/libvirtxml"
)

// nwfilter names (namespaced asb-* objects coexist with unrelated
// user filters on a shared daemon). clean-traffic and allow-arp are
// libvirt stock filters (auto-installed by every libvirt ≥ 0.8.1).
const (
	filterPrivSandbox = "asb-priv-sandbox" // S1 - sandbox priv NIC
	// filterPrivSandboxDirect is S1 WITH the direct-egress carve-outs
	// (profile `directAllow`). A second name for the same reason the S4
	// host-service variant has one: one shared filter's rules apply to EVERY
	// NIC that references it, and the DIRECT_IP/DIRECT_PORT parameters cannot
	// be passed empty. The rule's VALUES ride parameters, so a profile change
	// re-attaches without touching other sandboxes' effective policy.
	filterPrivSandboxDirect = "asb-priv-sandbox-direct"
	filterPrivGWDirect      = "asb-priv-gw-direct"
	filterMgmt              = "asb-mgmt"         // S2/S3 - BOTH mgmt NICs
	filterEgressGW          = "asb-egress-gw"    // S4 - gateway egress NIC, no host services
	filterEgressGWHS        = "asb-egress-gw-hs" // S4 variant WITH host-service carve-outs

	filterCleanTraffic = "clean-traffic"
	filterAllowARP     = "allow-arp"
)

// Why a second S4 name: the carve-out RULE must not exist for sandboxes
// without host services (one shared filter's rules apply to EVERY NIC that
// references it - redefining the rule away for sandbox B would silently
// strip sandbox A's allows), and a $HOST_PORTS parameter cannot be passed
// "empty" (nwfilter instantiates referenced-but-unset variables as an
// error). The rule's VALUES still ride parameters ($HOST_IP, $HOST_PORTS
// list) so hostServices changes re-attach without touching other sandboxes'
// effective policy; only the rule's PRESENCE is per-name.

// The egress-contract ports (constant, ps1 parity).
const (
	proxyPort     = 3128
	dnsPort       = 53
	dhcpPort      = 67
	dhcpBroadcast = "255.255.255.255"
)

// Rule priorities: LOWER = evaluated first (libvirt instantiates rules in
// priority order; iptables/ebtables are first-match-wins). The ps1's weights
// map onto ordering constraints only - contract tests assert the effective
// policy, not intermediate weights. One explicit requirement: the S4
// host-service carve-outs (100+) precede the /24 deny
// (500) - "evaluated BEFORE the /24 deny".
const (
	prioSandboxProxyOut = 100
	prioSandboxDNSOut   = 101
	prioSandboxProxyIn  = 102
	prioSandboxDNSIn    = 103
	// direct-egress carve-outs sit above the deny-all foundation and below
	// nothing else: the proxy/DNS rules are the only other allows.
	prioSandboxDirectOut  = 110
	prioSandboxDirectIn   = 310
	prioEgressCarveOut    = 100
	prioEgressPrefixDeny  = 500
	prioEgressInternetOut = 510
	prioEgressAllowIn     = 520

	prioMgmtDHCP           = 100
	prioMgmtTCPEstablished = 110
	prioMgmtUDPEstablished = 111
	prioMgmtAllowIn        = 500
	prioMgmtDropOut        = 600
	prioMgmtDropIPv6       = 601

	prioDropAll  = 600
	prioDropIPv6 = 601

	// prioL2IPv4 is the ebtables-level IPv4-frame accept (clean-traffic uses
	// -650 for its own); it must precede every drop so frames reach the
	// iptables layer where the policy lives.
	prioL2IPv4 = -650
)

// ipVar authors a $VARIABLE reference. NOTE: libvirtxml's NWFilterField.Var
// is unusable for authoring - its MarshalXMLAttr renders "$"+Str (an empty
// string) for the Var case - so references carry the literal "$name" in Str.
func ipVar(name string) libvirtxml.NWFilterField { return libvirtxml.NWFilterField{Str: "$" + name} }

func strField(s string) libvirtxml.NWFilterField { return libvirtxml.NWFilterField{Str: s} }

// uint16Field authors a numeric attribute.
func uint16Field(v uint16) libvirtxml.NWFilterField {
	return libvirtxml.NWFilterField{Str: strconv.FormatUint(uint64(v), 10)}
}

// rule wraps one protocol element in an action/direction/priority rule.
func rule(action, direction string, priority int, proto *libvirtxml.NWFilterRule) libvirtxml.NWFilterEntry {
	proto.Action = action
	proto.Direction = direction
	proto.Priority = priority
	return libvirtxml.NWFilterEntry{Rule: proto}
}

func ref(filter string) libvirtxml.NWFilterEntry {
	return libvirtxml.NWFilterEntry{Ref: &libvirtxml.NWFilterRef{Filter: filter}}
}

// --- filter authors (pure; golden-asserted in egress_test.go) ---

// buildPrivSandboxFilterXML authors S1 (sandbox priv NIC, ps1 section 1):
// deny-all
// foundation + stateful proxy/DNS allows TO THE GATEWAY ONLY, plus the
// reply-traffic allows the ps1's -Stateful flags imply. GATEWAY_IP and the
// NIC's own IP (clean-traffic anti-spoof) ride filterref parameters - one
// shared definition, per-sandbox values at attach time (the nwfilter
// equivalent of the ps1's $4 GatewayIp positional).
//
//	ps1 section 1 (effective)      → this filter
//	Deny In/Out (w=1)               → final drop all + drop all-ipv6
//	Allow Out TCP gw:3128 Stateful  → accept out tcp dst $GATEWAY_IP:3128
//	Allow Out UDP gw:53 Stateful    → accept out udp dst $GATEWAY_IP:53
//	(the two stateful implies)      → accept in  tcp/udp src gw :p ESTABLISHED
//
// clean-traffic is chained (not referenced from the domain) so the IP
// parameter propagates to its no-ip-spoofing/no-arp-spoofing building
// blocks; the IPv6 drop is explicit.
// direct=true authors the direct-egress carve-outs (profile `directAllow`):
// ONE rule element whose two list variables share iterator @1, so libvirt
// instantiates one rule per (ip, port) PAIR - independent iterators would
// build the cross product (every address on every port).
func buildPrivSandboxFilterXML(direct bool) (string, error) {
	name := filterPrivSandbox
	if direct {
		name = filterPrivSandboxDirect
	}
	entries := []libvirtxml.NWFilterEntry{
		ref(filterCleanTraffic),
		// guest → gateway proxy (NEW + ESTABLISHED out; the stateful
		// mirror libvirt generates for this rule also admits the
		// replies, but the explicit inbound rules below carry the
		// policy on their own and mirror the ps1 sketch verbatim)
		rule("accept", "out", prioSandboxProxyOut, &libvirtxml.NWFilterRule{
			TCP: &libvirtxml.NWFilterRuleTCP{
				NWFilterRuleCommonIP:   libvirtxml.NWFilterRuleCommonIP{DstIPAddr: ipVar("GATEWAY_IP")},
				NWFilterRuleCommonPort: libvirtxml.NWFilterRuleCommonPort{DstPortStart: uint16Field(proxyPort)},
			},
		}),
		rule("accept", "out", prioSandboxDNSOut, &libvirtxml.NWFilterRule{
			UDP: &libvirtxml.NWFilterRuleUDP{
				NWFilterRuleCommonIP:   libvirtxml.NWFilterRuleCommonIP{DstIPAddr: ipVar("GATEWAY_IP")},
				NWFilterRuleCommonPort: libvirtxml.NWFilterRuleCommonPort{DstPortStart: uint16Field(dnsPort)},
			},
		}),
		// replies (ps1 section 1 -Stateful implies): only flows the guest
		// initiated can be ESTABLISHED - the gateway cannot push
		// unsolicited traffic in through these
		rule("accept", "in", prioSandboxProxyIn, &libvirtxml.NWFilterRule{
			TCP: &libvirtxml.NWFilterRuleTCP{
				NWFilterRuleCommonIP:   libvirtxml.NWFilterRuleCommonIP{SrcIPAddr: ipVar("GATEWAY_IP"), State: strField("ESTABLISHED")},
				NWFilterRuleCommonPort: libvirtxml.NWFilterRuleCommonPort{SrcPortStart: uint16Field(proxyPort)},
			},
		}),
		rule("accept", "in", prioSandboxDNSIn, &libvirtxml.NWFilterRule{
			UDP: &libvirtxml.NWFilterRuleUDP{
				NWFilterRuleCommonIP:   libvirtxml.NWFilterRuleCommonIP{SrcIPAddr: ipVar("GATEWAY_IP"), State: strField("ESTABLISHED")},
				NWFilterRuleCommonPort: libvirtxml.NWFilterRuleCommonPort{SrcPortStart: uint16Field(dnsPort)},
			},
		}),
	}
	if direct {
		// zipped lists: @1 on BOTH variables pairs element i of DIRECT_IP
		// with element i of DIRECT_PORT. The reply leg mirrors the
		// ps1's -Stateful implication (src is the target, ESTABLISHED only).
		entries = append(entries,
			rule("accept", "out", prioSandboxDirectOut, &libvirtxml.NWFilterRule{
				TCP: &libvirtxml.NWFilterRuleTCP{
					NWFilterRuleCommonIP:   libvirtxml.NWFilterRuleCommonIP{DstIPAddr: ipVar("DIRECT_IP[@1]")},
					NWFilterRuleCommonPort: libvirtxml.NWFilterRuleCommonPort{DstPortStart: ipVar("DIRECT_PORT[@1]")},
				},
			}),
			rule("accept", "in", prioSandboxDirectIn, &libvirtxml.NWFilterRule{
				TCP: &libvirtxml.NWFilterRuleTCP{
					NWFilterRuleCommonIP:   libvirtxml.NWFilterRuleCommonIP{SrcIPAddr: ipVar("DIRECT_IP[@1]"), State: strField("ESTABLISHED")},
					NWFilterRuleCommonPort: libvirtxml.NWFilterRuleCommonPort{SrcPortStart: ipVar("DIRECT_PORT[@1]")},
				},
			}),
		)
	}
	entries = append(entries,
		// the deny-all foundation, last ("drop all inout")
		rule("drop", "inout", prioDropAll, &libvirtxml.NWFilterRule{All: &libvirtxml.NWFilterRuleAll{}}),
		rule("drop", "inout", prioDropIPv6, &libvirtxml.NWFilterRule{AllIPv6: &libvirtxml.NWFilterRuleAllIPv6{}}),
	)
	f := &libvirtxml.NWFilter{Name: name, Chain: "root", Entries: entries}
	xml, err := f.Marshal()
	if err != nil {
		return "", fmt.Errorf("author %s filter XML: %w", name, err)
	}
	return xml, nil
}

// Forwarded replies keep the target's source address after reverse NAT.
// Admit only the selected TCP tuples from this gateway's MAC to its own
// sandbox, after no-mac-spoofing (-800) and before no-ip-spoofing (-710).
// The sandbox NIC still requires ESTABLISHED. All other gateway frames,
// including ARP, keep the stock clean-traffic checks.
func buildPrivGWDirectFilterXML() (string, error) {
	f := &libvirtxml.NWFilter{
		Name: filterPrivGWDirect, Chain: "root",
		Entries: []libvirtxml.NWFilterEntry{
			rule("accept", "out", -750, &libvirtxml.NWFilterRule{
				IP: &libvirtxml.NWFilterRuleIP{
					NWFilterRuleCommonMAC:  libvirtxml.NWFilterRuleCommonMAC{SrcMACAddr: ipVar("MAC")},
					SrcIPAddr:              ipVar("DIRECT_IP[@1]"),
					DstIPAddr:              ipVar("SANDBOX_IP"),
					Protocol:               strField("tcp"),
					NWFilterRuleCommonPort: libvirtxml.NWFilterRuleCommonPort{SrcPortStart: ipVar("DIRECT_PORT[@1]")},
				},
			}),
			ref(filterCleanTraffic),
		},
	}
	return f.Marshal()
}

// buildMgmtFilterXML authors S2/S3 (BOTH mgmt NICs - the ps1's sections 2
// and 3 are
// rule-identical, so one filter serves both):
//
//	ps1 sections 2/3 (effective)        → this filter
//	Allow Inbound all (w=100)           → accept in  all
//	Allow Inbound TCP/UDP Stateful      → accept out tcp/udp ESTABLISHED
//	                                     (the reply leg of stateful-in)
//	Deny Outbound (w=1)                 → drop out all
//	Allow Out UDP → bcast:67 (w=100)    → accept out udp dst 255.255.255.255 67
//
// The L2 accepts are explicit: clean-traffic is NOT chained here (no static
// IP to pin - mgmt is DHCP; attaching it without an IP would silently
// activate libvirt's 'any' learning mode) so the filter carries
// the same `<mac protocolid='ipv4'/>` frame accepts clean-traffic would
// have provided, plus allow-arp (Hyper-V ACLs match IP only - ARP passes
// untouched there; the same here). Residual risk (documented): without
// no-arp-spoofing the guest can ARP-spoof within its own
// mgmt segment - a two-guest + host-dnsmasq blast radius with no egress
// channel (drop out all).
func buildMgmtFilterXML() (string, error) {
	f := &libvirtxml.NWFilter{
		Name:  filterMgmt,
		Chain: "root",
		Entries: []libvirtxml.NWFilterEntry{
			// L2 plumbing: IPv4 frames must pass ebtables to reach the
			// iptables layer this policy lives in; ARP passes like under
			// Hyper-V (which cannot filter it either).
			rule("accept", "inout", prioL2IPv4, &libvirtxml.NWFilterRule{
				MAC: &libvirtxml.NWFilterRuleMAC{ProtocolID: strField("ipv4")},
			}),
			ref(filterAllowARP),
			// DHCP discover/request out - broadcast only, exactly the ps1
			// (unicast RENEW at T1 is blocked; the client falls back to
			// broadcast REBIND at T2, which dnsmasq answers - parity over
			// widening)
			rule("accept", "out", prioMgmtDHCP, &libvirtxml.NWFilterRule{
				UDP: &libvirtxml.NWFilterRuleUDP{
					NWFilterRuleCommonIP:   libvirtxml.NWFilterRuleCommonIP{DstIPAddr: strField(dhcpBroadcast)},
					NWFilterRuleCommonPort: libvirtxml.NWFilterRuleCommonPort{DstPortStart: uint16Field(dhcpPort)},
				},
			}),
			// the reply legs of host-initiated connections (ps1 sections 2/3
			// "Allow Inbound TCP/UDP Stateful"): only flows an inbound
			// packet created can be ESTABLISHED out - the guest cannot open
			// outbound connections through these (a guest SYN is NEW)
			rule("accept", "out", prioMgmtTCPEstablished, &libvirtxml.NWFilterRule{
				TCP: &libvirtxml.NWFilterRuleTCP{
					NWFilterRuleCommonIP: libvirtxml.NWFilterRuleCommonIP{State: strField("ESTABLISHED")},
				},
			}),
			rule("accept", "out", prioMgmtUDPEstablished, &libvirtxml.NWFilterRule{
				UDP: &libvirtxml.NWFilterRuleUDP{
					NWFilterRuleCommonIP: libvirtxml.NWFilterRuleCommonIP{State: strField("ESTABLISHED")},
				},
			}),
			// the IP-discovery channel is inbound (host → guest SSH/SFTP);
			// everything outbound beyond DHCP + replies is denied
			rule("accept", "in", prioMgmtAllowIn, &libvirtxml.NWFilterRule{All: &libvirtxml.NWFilterRuleAll{}}),
			rule("drop", "out", prioMgmtDropOut, &libvirtxml.NWFilterRule{All: &libvirtxml.NWFilterRuleAll{}}),
			rule("drop", "inout", prioMgmtDropIPv6, &libvirtxml.NWFilterRule{AllIPv6: &libvirtxml.NWFilterRuleAllIPv6{}}),
		},
	}
	xml, err := f.Marshal()
	if err != nil {
		return "", fmt.Errorf("author %s filter XML: %w", filterMgmt, err)
	}
	return xml, nil
}

// buildEgressGWFilterXML authors S4 (gateway egress NIC, ps1 section 4):
// internet
// default-allow, the egress plane isolated except the host-service
// carve-outs (which MUST be evaluated before the /24 deny - lower nwfilter
// priority is evaluated first; ps1 weights 121+ > 120 > 110
// > 1). hs=true authors the carve-out rule ($HOST_IP + $HOST_PORTS list
// parameter - one rule instantiates per port, ps1's per-port loop); its
// ABSENCE is exactly the base variant. clean=true chains clean-traffic (the
// gateway's static egress IP is known - spec.GatewayEgressIP); false chains
// allow-arp + the L2 accepts instead (no IP to pin - documented residual,
// same trade-off as the mgmt NIC).
func buildEgressGWFilterXML(hs, clean bool) (string, error) {
	name := filterEgressGW
	if hs {
		name = filterEgressGWHS
	}
	entries := []libvirtxml.NWFilterEntry{}
	if clean {
		entries = append(entries, ref(filterCleanTraffic))
	} else {
		entries = append(entries,
			rule("accept", "inout", prioL2IPv4, &libvirtxml.NWFilterRule{
				MAC: &libvirtxml.NWFilterRuleMAC{ProtocolID: strField("ipv4")},
			}),
			ref(filterAllowARP),
		)
	}
	if hs {
		// the carve-out: TCP to the host on the host-service ports -
		// evaluated BEFORE the /24 deny below (priorities 100 < 500)
		entries = append(entries, rule("accept", "out", prioEgressCarveOut, &libvirtxml.NWFilterRule{
			TCP: &libvirtxml.NWFilterRuleTCP{
				NWFilterRuleCommonIP:   libvirtxml.NWFilterRuleCommonIP{DstIPAddr: ipVar("HOST_IP")},
				NWFilterRuleCommonPort: libvirtxml.NWFilterRuleCommonPort{DstPortStart: ipVar("HOST_PORTS")},
			},
		}))
	}
	entries = append(entries,
		// the egress plane isolated (ps1 section 4 Deny Out → $6
		// EgressPrefix, weight 120): everything else in the /24 - other
		// sandboxes'
		// egress IPs, the bridge's non-carve-out ports - is denied.
		// NOTE: NWFilterRuleIP carries its IP fields directly (no
		// NWFilterRuleCommonIP embedding).
		rule("drop", "out", prioEgressPrefixDeny, &libvirtxml.NWFilterRule{
			IP: &libvirtxml.NWFilterRuleIP{
				DstIPAddr: ipVar("EGRESS_NET"),
				DstIPMask: ipVar("EGRESS_MASK"),
			},
		}),
		// gateway egress is default-allow (ps1 section 4 Allow Outbound
		// w=110): the internet leg; replies ride accept-in-all (the ps1's
		// inbound allow is stateless too)
		rule("accept", "out", prioEgressInternetOut, &libvirtxml.NWFilterRule{All: &libvirtxml.NWFilterRuleAll{}}),
		rule("accept", "in", prioEgressAllowIn, &libvirtxml.NWFilterRule{All: &libvirtxml.NWFilterRuleAll{}}),
		// IPv6 cannot reopen the channel
		rule("drop", "out", prioDropAll, &libvirtxml.NWFilterRule{AllIPv6: &libvirtxml.NWFilterRuleAllIPv6{}}),
		rule("drop", "in", prioDropIPv6, &libvirtxml.NWFilterRule{AllIPv6: &libvirtxml.NWFilterRuleAllIPv6{}}),
	)
	f := &libvirtxml.NWFilter{Name: name, Chain: "root", Entries: entries}
	xml, err := f.Marshal()
	if err != nil {
		return "", fmt.Errorf("author %s filter XML: %w", name, err)
	}
	return xml, nil
}

// egressCIDRParams splits spec.EgressCIDR into the parameter pair the S4
// drop rule consumes (dstipaddr takes a bare address; the mask is the CIDR
// form nwfilter's IP_MASK type accepts, "0-32").
func egressCIDRParams(cidr string) (netAddr, mask string, err error) {
	_, ipnet, err := net.ParseCIDR(strings.TrimSpace(cidr))
	if err != nil {
		return "", "", fmt.Errorf("EgressCIDR %q is not a CIDR: %w", cidr, err)
	}
	ones, _ := ipnet.Mask.Size()
	return ipnet.IP.String(), strconv.Itoa(ones), nil
}

// deriveSandboxPrivIP applies the pipeline's priv-net convention
// (internal/network.SandboxIP / .GatewayIP: the sandbox is .10, the gateway
// .2, one shared /24) to the spec's gateway IP. The convention is pinned in
// internal/network and the netplan push consumes the same constants - if it
// ever moves, the golden convention test there and the e2e IP assertions
// move with it; this derivation stays an internal/network consumer, not a
// second source of the constant.
func deriveSandboxPrivIP(gatewayPrivIP string) (string, error) {
	ip := net.ParseIP(strings.TrimSpace(gatewayPrivIP))
	if ip == nil || ip.To4() == nil {
		return "", fmt.Errorf("GatewayPrivIP %q is not an IPv4 address", gatewayPrivIP)
	}
	o := ip.To4()
	return fmt.Sprintf("%d.%d.%d.10", o[0], o[1], o[2]), nil
}

// validateEgressSpec fails closed BEFORE any mutation (the ApplyEgressPolicy
// shape of validateEgressPlan): names present, the gateway priv IP is IPv4
// (S1's destination + both priv NICs' clean-traffic pin), and the host IP
// sits inside the egress CIDR (S4's carve-out destination must be a member
// of the isolated plane, or the carve-out would allow nothing).
func validateEgressSpec(spec virt.EgressSpec) error {
	switch {
	case strings.TrimSpace(spec.SandboxVM) == "":
		return fmt.Errorf("SandboxVM is required")
	case strings.TrimSpace(spec.GatewayVM) == "":
		return fmt.Errorf("GatewayVM is required")
	case strings.TrimSpace(spec.PrivateNetwork) == "":
		return fmt.Errorf("PrivateNetwork is required")
	case strings.TrimSpace(spec.EgressNetwork) == "":
		return fmt.Errorf("EgressNetwork is required")
	}
	gw := net.ParseIP(strings.TrimSpace(spec.GatewayPrivIP))
	if gw == nil || gw.To4() == nil {
		return fmt.Errorf("GatewayPrivIP %q is not an IPv4 address", spec.GatewayPrivIP)
	}
	host := net.ParseIP(strings.TrimSpace(spec.HostIP))
	if host == nil || host.To4() == nil {
		return fmt.Errorf("HostIP %q is not an IPv4 address", spec.HostIP)
	}
	_, ipnet, err := net.ParseCIDR(strings.TrimSpace(spec.EgressCIDR))
	if err != nil {
		return fmt.Errorf("EgressCIDR %q is not a CIDR: %w", spec.EgressCIDR, err)
	}
	if !ipnet.Contains(host) {
		return fmt.Errorf("HostIP %s is not inside EgressCIDR %s", spec.HostIP, spec.EgressCIDR)
	}
	for _, p := range spec.HostServicePorts {
		if p <= 0 || p > 65535 {
			return fmt.Errorf("HostServicePorts contains %d - TCP ports are 1-65535", p)
		}
	}
	for _, r := range spec.DirectRules {
		ip := net.ParseIP(strings.TrimSpace(r.IP))
		if ip == nil || ip.To4() == nil {
			return fmt.Errorf("DirectRules ip %q is not an IPv4 address", r.IP)
		}
		if r.Port <= 0 || r.Port > 65535 {
			return fmt.Errorf("DirectRules %s port %d is out of range 1-65535", r.IP, r.Port)
		}
	}
	return nil
}

// nicUpdate is one planned filterref attachment: the (VM, NIC role) pair,
// the role filter, its parameters, and the resolved device MAC.
type nicUpdate struct {
	vm      string
	network string
	filter  string
	params  []libvirtxml.DomainInterfaceFilterParam
	mac     string
}

func param(name, value string) libvirtxml.DomainInterfaceFilterParam {
	return libvirtxml.DomainInterfaceFilterParam{Name: name, Value: value}
}

// buildNicDeviceXML authors the FULL <interface type='network'> device
// update: same source network + the assigned MAC + the filterref with its
// parameters. Model virtio matches buildDomainXML's authoring - update-device
// replaces the device definition, and an omitted model would regress it.
func buildNicDeviceXML(network, mac, filter string, params []libvirtxml.DomainInterfaceFilterParam) (string, error) {
	doc, err := xml.MarshalIndent(&libvirtxml.DomainInterface{
		MAC:       &libvirtxml.DomainInterfaceMAC{Address: mac},
		Source:    &libvirtxml.DomainInterfaceSource{Network: &libvirtxml.DomainInterfaceSourceNetwork{Network: network}},
		Model:     &libvirtxml.DomainInterfaceModel{Type: "virtio"},
		FilterRef: &libvirtxml.DomainInterfaceFilterRef{Filter: filter, Parameters: params},
	}, "", "  ")
	if err != nil {
		return "", fmt.Errorf("author device XML for %s on %s: %w", mac, network, err)
	}
	return string(doc), nil
}

// injectFilterUUID sets the object's UUID on an authored filter definition
// (the libvirt update path requires the define XML to carry it).
func injectFilterUUID(filterXML, uuid string) (string, error) {
	var f libvirtxml.NWFilter
	if err := f.Unmarshal(filterXML); err != nil {
		return "", fmt.Errorf("re-parse authored filter XML: %w", err)
	}
	f.UUID = uuid
	return f.Marshal()
}

// defineFilter nwfilter-defines one filter. nwfilter-define is
// define-or-update, but libvirt's update path matches on UUID: a uuid-less
// define against an EXISTING name is rejected ("filter 'x' already exists
// with uuid .") - so the current object's UUID is lifted from
// nwfilter-dumpxml and carried (redefineNetwork's discipline). An ABSENT
// filter defines bare (libvirt generates the UUID). Idempotent either way:
// re-defining the SAME content with the SAME UUID is a no-op-equivalent
// update, and running guests referencing the filter get their rules rebuilt
// (libvirt's documented update semantics).
func (s *Service) defineFilter(ctx context.Context, name, filterXML string) error {
	cur, err := s.runner.Run(ctx, "nwfilter-dumpxml", name)
	switch {
	case err == nil:
		var have libvirtxml.NWFilter
		if uerr := have.Unmarshal(cur); uerr != nil {
			return fmt.Errorf("nwfilter-define %s (update): current definition is unparseable: %w", name, uerr)
		}
		if have.UUID == "" {
			return fmt.Errorf("nwfilter-define %s (update): current definition carries no UUID - refusing a blind define (libvirt would reject it with \"filter . already exists with uuid .\")", name)
		}
		var uerr error
		if filterXML, uerr = injectFilterUUID(filterXML, have.UUID); uerr != nil {
			return fmt.Errorf("nwfilter-define %s (update): %w", name, uerr)
		}
	case isNotFound(err):
		// fresh define - no UUID to carry
	default:
		return fmt.Errorf("nwfilter-dumpxml %s: %w", name, err)
	}
	fh, err := os.CreateTemp("", "asb-libvirt-nwfilter-*.xml")
	if err != nil {
		return fmt.Errorf("nwfilter-define %s: %w", name, err)
	}
	path := fh.Name()
	defer os.Remove(path)
	if _, err := fh.WriteString(filterXML); err != nil {
		_ = fh.Close()
		return fmt.Errorf("nwfilter-define %s: %w", name, err)
	}
	if err := fh.Close(); err != nil {
		return fmt.Errorf("nwfilter-define %s: %w", name, err)
	}
	if _, err := s.runner.Run(ctx, "nwfilter-define", path); err != nil {
		return fmt.Errorf("virsh nwfilter-define %s failed: %w", name, err)
	}
	return nil
}

// applyNic writes the device XML to a temp file (removed on all paths -
// CreateVM's define-file discipline) and runs `virsh update-device <vm>
// <file> --config` (+ --live iff the domain is RUNNING: check domstate
// first - a stopped domain gets --config only, and passing --live to an
// inactive domain fails outright).
func (s *Service) applyNic(ctx context.Context, vm, deviceXML string, live bool) error {
	f, err := os.CreateTemp("", "asb-libvirt-updatedev-*.xml")
	if err != nil {
		return fmt.Errorf("update-device %s: %w", vm, err)
	}
	path := f.Name()
	defer os.Remove(path)
	if _, err := f.WriteString(deviceXML); err != nil {
		_ = f.Close()
		return fmt.Errorf("update-device %s: %w", vm, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("update-device %s: %w", vm, err)
	}
	args := []string{"update-device", vm, path, "--config"}
	if live {
		args = append(args, "--live")
	}
	if _, err := s.runner.Run(ctx, args...); err != nil {
		return fmt.Errorf("virsh update-device %s: %w", vm, err)
	}
	return nil
}

// ApplyEgressPolicy enforces the egress contract (the four ps1
// sections) on the libvirt backend:
//
//  1. fail-closed validation (no mutation on a malformed spec);
//  2. define ALL role filters - an unknown filterref would fail every
//     update-device; a define failure aborts BEFORE any VM is touched;
//  3. per VM: domstate (the --live gate) + one dumpxml for the MACs (the
//     XML wins for pre-existing domains - GetNicMAC's precedence);
//  4. attach/update the filterrefs with `virsh update-device`, all NICs
//     best-effort-sequenced, the FIRST failure returned with context
//     (hyperv's ApplyFirewall error shape: loud, fail-closed at the
//     caller's pipeline, never a silently half-applied policy).
func (s *Service) ApplyEgressPolicy(ctx context.Context, spec virt.EgressSpec) error {
	if err := validateEgressSpec(spec); err != nil {
		return fmt.Errorf("ApplyEgressPolicy: %w", err)
	}
	sandboxPrivIP, err := deriveSandboxPrivIP(spec.GatewayPrivIP)
	if err != nil {
		return fmt.Errorf("ApplyEgressPolicy: %w", err)
	}
	egressNet, egressMask, err := egressCIDRParams(spec.EgressCIDR)
	if err != nil {
		return fmt.Errorf("ApplyEgressPolicy: %w", err)
	}

	// --- 1. ALL filter definitions BEFORE any device update ---
	// clean-traffic on the egress NIC iff the static egress IP is known;
	// otherwise allow-arp + L2 accepts (no IP to pin - documented residual).
	cleanEgress := strings.TrimSpace(spec.GatewayEgressIP) != ""
	filters := []struct {
		name string
		xml  string
	}{
		{filterPrivSandbox, mustFilterXML("priv-sandbox", func() (string, error) { return buildPrivSandboxFilterXML(false) })},
		{filterPrivSandboxDirect, mustFilterXML("priv-sandbox-direct", func() (string, error) { return buildPrivSandboxFilterXML(true) })},
		{filterMgmt, mustFilterXML("mgmt", buildMgmtFilterXML)},
		{filterEgressGW, mustFilterXML("egress-gw", func() (string, error) { return buildEgressGWFilterXML(false, cleanEgress) })},
		{filterEgressGWHS, mustFilterXML("egress-gw-hs", func() (string, error) { return buildEgressGWFilterXML(true, cleanEgress) })},
	}
	for _, f := range filters {
		if err := s.defineFilter(ctx, f.name, f.xml); err != nil {
			return fmt.Errorf("ApplyEgressPolicy: %w", err)
		}
	}
	if len(spec.DirectRules) != 0 {
		xml := mustFilterXML("priv-gw-direct", buildPrivGWDirectFilterXML)
		if err := s.defineFilter(ctx, filterPrivGWDirect, xml); err != nil {
			return fmt.Errorf("ApplyEgressPolicy: %w", err)
		}
	}

	// --- 2. per-VM state + MACs (fail-closed: a missing VM is a caller bug) ---
	type vmState struct {
		live bool
		doc  string
	}
	vms := map[string]*vmState{}
	for _, vm := range []string{spec.SandboxVM, spec.GatewayVM} {
		if _, seen := vms[vm]; seen {
			continue // a sandbox pair that collapsed onto one name
		}
		st, err := s.GetVMState(ctx, vm)
		if err != nil {
			return fmt.Errorf("ApplyEgressPolicy: %w", err)
		}
		doc, err := s.runner.Run(ctx, "dumpxml", vm)
		if err != nil {
			return fmt.Errorf("ApplyEgressPolicy: dumpxml %s: %w", vm, err)
		}
		vms[vm] = &vmState{live: st == virt.StateRunning, doc: doc}
	}

	// --- 3. the five NICs (the ps1's four sections + the priv NICs'
	// anti-spoof), best-effort sequenced ---
	updates := planNicUpdates(spec, sandboxPrivIP, egressNet, egressMask, map[string]string{
		spec.SandboxVM: vms[spec.SandboxVM].doc,
		spec.GatewayVM: vms[spec.GatewayVM].doc,
	})

	var firstErr error
	for _, u := range updates {
		xml, err := buildNicDeviceXML(u.network, u.mac, u.filter, u.params)
		if err == nil {
			err = s.applyNic(ctx, u.vm, xml, vms[u.vm].live)
		}
		if err != nil && firstErr == nil {
			firstErr = fmt.Errorf("ApplyEgressPolicy: %s NIC on %s (filter %s): %w", u.vm, u.network, u.filter, err)
		}
		// best-effort sequencing: keep applying the remaining NICs so the
		// report names the FIRST failure, not the first one we happened to
		// hit - the caller aborts the pipeline either way (fail-closed)
	}
	return firstErr
}

// planNicUpdates is the pure core of ApplyEgressPolicy: the ordered list of
// per-NIC filterref attachments. The ps1's four sections map onto five
// NICs (the anti-spoof requirement adds clean-traffic to the gateway priv
// NIC, which the ps1 leaves unfiltered) - order matters only for reporting.
//
// The MAC per (VM, NIC role): the domain XML WINS when it shows a NIC on
// that network (pre-existing/hand-defined domains - GetNicMAC's
// precedence), else the deterministic assignment (deterministicMAC keyed by
// roleForNetwork).
func planNicUpdates(spec virt.EgressSpec, sandboxPrivIP, egressNet, egressMask string, docs map[string]string) []nicUpdate {
	macFor := func(vm, network, doc string) string {
		if doc != "" {
			if mac, ok := macFromDomainXML(doc, network); ok {
				return mac
			}
		}
		return deterministicMAC(vm, roleForNetwork(network))
	}

	// clean-traffic on the egress NIC iff the static egress IP is known;
	// otherwise the S4 filters chain allow-arp + L2 accepts instead (no IP
	// to pin - documented residual, the same trade-off as the mgmt NICs).
	cleanEgress := strings.TrimSpace(spec.GatewayEgressIP) != ""
	egressFilter := filterEgressGW
	egressParams := []libvirtxml.DomainInterfaceFilterParam{
		param("EGRESS_NET", egressNet),
		param("EGRESS_MASK", egressMask),
	}
	if cleanEgress {
		egressParams = append(egressParams, param("IP", strings.TrimSpace(spec.GatewayEgressIP)))
	}
	if len(spec.HostServicePorts) > 0 {
		// the carve-out variant: $HOST_IP + the $HOST_PORTS LIST (repeated
		// NAME parameters - one element instantiates one carve-out rule,
		// ps1 section 4's per-port loop)
		egressFilter = filterEgressGWHS
		egressParams = append(egressParams, param("HOST_IP", strings.TrimSpace(spec.HostIP)))
		for _, p := range spec.HostServicePorts {
			egressParams = append(egressParams, param("HOST_PORTS", strconv.Itoa(p)))
		}
	}

	sandboxDoc, gatewayDoc := docs[spec.SandboxVM], docs[spec.GatewayVM]
	// The sandbox priv NIC switches to the direct variant iff the profile
	// declares direct targets. Values ride repeated parameters (one
	// DIRECT_IP per DIRECT_PORT, same order) - the filter's @1 iterator
	// zips them into one rule per pair.
	privFilter := filterPrivSandbox
	privParams := []libvirtxml.DomainInterfaceFilterParam{
		param("GATEWAY_IP", strings.TrimSpace(spec.GatewayPrivIP)),
		param("IP", sandboxPrivIP),
	}
	gwFilter := filterCleanTraffic
	gwParams := []libvirtxml.DomainInterfaceFilterParam{param("IP", strings.TrimSpace(spec.GatewayPrivIP))}
	if len(spec.DirectRules) > 0 {
		privFilter = filterPrivSandboxDirect
		gwFilter = filterPrivGWDirect
		gwParams = append(gwParams, param("SANDBOX_IP", sandboxPrivIP))
		var pairs []libvirtxml.DomainInterfaceFilterParam
		for _, r := range spec.DirectRules {
			pairs = append(pairs, param("DIRECT_IP", strings.TrimSpace(r.IP)))
		}
		for _, r := range spec.DirectRules {
			pairs = append(pairs, param("DIRECT_PORT", strconv.Itoa(r.Port)))
		}
		privParams = append(privParams, pairs...)
		gwParams = append(gwParams, pairs...)
	}
	return []nicUpdate{
		{
			vm: spec.SandboxVM, network: spec.PrivateNetwork, filter: privFilter,
			params: privParams,
			mac:    macFor(spec.SandboxVM, spec.PrivateNetwork, sandboxDoc),
		},
		{
			vm: spec.SandboxVM, network: mgmtNetworkName, filter: filterMgmt,
			mac: macFor(spec.SandboxVM, mgmtNetworkName, sandboxDoc),
		},
		{
			vm: spec.GatewayVM, network: mgmtNetworkName, filter: filterMgmt,
			mac: macFor(spec.GatewayVM, mgmtNetworkName, gatewayDoc),
		},
		{
			vm: spec.GatewayVM, network: spec.PrivateNetwork, filter: gwFilter,
			params: gwParams,
			mac:    macFor(spec.GatewayVM, spec.PrivateNetwork, gatewayDoc),
		},
		{
			vm: spec.GatewayVM, network: spec.EgressNetwork, filter: egressFilter,
			params: egressParams,
			mac:    macFor(spec.GatewayVM, spec.EgressNetwork, gatewayDoc),
		},
	}
}

// mustFilterXML panics on authoring failure of a PURE builder - the filter
// shapes are compile-time data (golden-tested), so a failure is a programmer
// error, not a runtime one (mustMgmtNetworkXML's discipline).
func mustFilterXML(role string, build func() (string, error)) string {
	xml, err := build()
	if err != nil {
		panic(fmt.Sprintf("build %s filter XML: %v", role, err))
	}
	return xml
}
