package gateway

import (
	"fmt"
	"strings"
)

// ReadinessCheck is one named gateway readiness probe (ordered):
// 1 squid active; 2 :3128 LISTEN; 3 squid -k parse; 4 bumped-HTTPS deny → 403
// (trusting the per-sandbox CA); 5 upstream egress; 6 DNS gate refuse;
// 7 DNS gate forward.
func ReadinessChecklist(gatewayIP string) []ReadinessCheck {
	return []ReadinessCheck{
		{
			Name: "squid-active",
			Cmd:  "sudo systemctl is-active squid",
			Pass: func(exit int, out string) bool { return exit == 0 && strings.TrimSpace(out) == "active" },
			Desc: "squid service active",
		},
		{
			Name: "proxy-listen",
			Cmd:  `sudo ss -ltn 'sport = :3128'`,
			// stdout CONTAINS :3128 is enough (squid binds *:3128 — no
			// word-boundary discipline; the LISTEN line suffices)
			Pass: func(exit int, out string) bool { return exit == 0 && strings.Contains(out, ":3128") },
			Desc: "proxy LISTEN on :3128",
		},
		{
			Name: "config-parse",
			Cmd:  "sudo squid -k parse",
			Pass: func(exit int, _ string) bool { return exit == 0 },
			Desc: "squid config parses",
		},
		{
			Name: "deny-fires",
			Cmd: fmt.Sprintf("sudo curl --cacert /etc/squid/ssl_cert/asb-ca.pem -sS -o /dev/null -w '%%{http_code}' "+
				"--max-time 5 -x http://%s:3128 https://probe.invalid/", gatewayIP),
			Pass: func(exit int, out string) bool { return exit == 0 && strings.TrimSpace(out) == "403" },
			Desc: "bumped HTTPS deny returns 403 (policy live end-to-end)",
		},
		{
			// upstream egress: the gateway's own internet path. WinNAT follows
			// the HOST routing table — multiple physical NICs on the same L2
			// (or a VPN) can steer NAT'd packets out the wrong interface where
			// they die. Must precede the DNS checks: dead egress voids every
			// forward verdict.
			Name: "upstream-egress",
			Cmd:  "timeout 5 bash -c 'echo > /dev/tcp/1.1.1.1/443' 2>/dev/null && echo pass || echo fail",
			Pass: func(exit int, out string) bool { return exit == 0 && strings.TrimSpace(out) == "pass" },
			Desc: "gateway -> internet (host NAT/routing; multi-NIC hosts)",
		},
		{
			// DNS gate: dnsmasq must REFUSE a
			// non-allowlisted name (the default-deny include is live). Fast-fail
			// NXDOMAIN/REFUSED — never a timeout. Header-only match
			// (+noall +comments) so the predicate is answer-shape agnostic.
			Name: "dns-gate-refuses",
			Cmd:  "dig +time=2 +tries=1 @127.0.0.1 asb-probe-$RANDOM.invalid A +noall +comments | grep -qE 'status: (NXDOMAIN|REFUSED|SERVFAIL)' && echo pass || echo fail",
			Pass: func(exit int, out string) bool { return exit == 0 && strings.TrimSpace(out) == "pass" },
			Desc: "DNS gate refuses non-allowlisted names (default-deny include live)",
		},
		{
			// DNS gate forward path — see ReadinessScript for the full
			// rationale (live-include-derived probe, journal verdict,
			// empty-policy passes). The CHECK-style detail rides the output
			// so `vm status` shows WHICH domain was probed and the verdict.
			Name: "dns-gate-forwards",
			Cmd: `n=$(grep -c '^server=/' /etc/dnsmasq.d/asb-allowlist.conf 2>/dev/null || echo 0); [ "$n" -eq 0 ] && { echo "pass (empty-include)"; exit 0; }; ` +
				`d=$(grep -m1 '^server=/[^.]' /etc/dnsmasq.d/asb-allowlist.conf | sed 's|^server=/||; s|/.*||'); ` +
				`if [ -z "$d" ]; then w=$(grep -m1 '^server=/\.' /etc/dnsmasq.d/asb-allowlist.conf | sed 's|^server=/\.||; s|/.*||'); [ -n "$w" ] && d="asb-fwd-$RANDOM.$w"; fi; ` +
				`[ -n "$d" ] || { echo "pass (empty-include)"; exit 0; }; ` +
				`dig +time=2 +tries=1 @127.0.0.1 "$d" A >/dev/null 2>&1; ` +
				`verd=$(journalctl -u dnsmasq -n 40 --no-pager 2>/dev/null | grep -E "forwarded $d to|cached $d is" | tail -1); ` +
				`if [ -n "$verd" ]; then echo "pass domain=$d"; else echo "fail domain=$d journal-verdict=none"; fi`,
			Pass: func(exit int, out string) bool { return exit == 0 && strings.HasPrefix(strings.TrimSpace(out), "pass") },
			Desc: "DNS gate forwards allowlisted names (from the live include; empty policy passes)",
		},
	}
}

// ReadinessCheck pairs the probe command with its pass predicate.
type ReadinessCheck struct {
	Name string
	Cmd  string
	Pass func(exitCode int, stdout string) bool
	Desc string
}

// ReadinessDiagScript is the diagnostic bundle executed ON READINESS
// FAILURE: everything needed to see WHY a check failed, in one exec —
// include contents, dnsmasq config test, resolver state, live journal tail,
// and the dig probes with full output. Logged to the invocation log (never
// the console); contains no secret material (allowlist domains + journal
// lines are policy data, not credentials).
func ReadinessDiagScript() string {
	return `set +x
echo "=== dnsmasq unit ==="
systemctl is-active dnsmasq 2>&1
ps aux | grep '[d]nsmasq' | head -2
echo "=== /etc/dnsmasq.d listing ==="
ls -la /etc/dnsmasq.d/ 2>&1
echo "=== internal.conf ==="
cat /etc/dnsmasq.d/internal.conf 2>&1
echo "=== asb-allowlist.conf (head 25) ==="
head -25 /etc/dnsmasq.d/asb-allowlist.conf 2>&1
echo "=== server= line count ==="
grep -c '^server=/' /etc/dnsmasq.d/asb-allowlist.conf 2>&1
echo "=== dnsmasq --test ==="
dnsmasq --test 2>&1 | tail -3
echo "=== listeners :53 ==="
ss -lunp 2>/dev/null | grep ':53' | head -6
echo "=== resolv.conf (gateway) ==="
cat /run/dnsmasq/resolv.conf 2>/dev/null || cat /etc/resolv.conf 2>&1 | head -4
echo "=== journal tail (dnsmasq, last 30) ==="
journalctl -u dnsmasq -n 30 --no-pager 2>&1 | tail -30
echo "=== dig: include-derived domain ==="
d=$(grep -m1 '^server=/[^.]' /etc/dnsmasq.d/asb-allowlist.conf 2>/dev/null | sed 's|^server=/||; s|/.*||')
echo "derived-domain=$d"
if [ -n "$d" ]; then
  dig +time=2 +tries=1 @127.0.0.1 "$d" A +noall +comments 2>&1 | grep -E 'status:|ANSWER:|AUTHORITY:' | head -3
fi
echo "=== dig: github.com ==="
dig +time=2 +tries=1 @127.0.0.1 github.com A +noall +comments 2>&1 | grep -E 'status:|ANSWER:|AUTHORITY:' | head -3
echo "=== dig: random (expect NXDOMAIN) ==="
dig +time=2 +tries=1 @127.0.0.1 asb-diag-$RANDOM.invalid A +noall +comments 2>&1 | grep -E 'status:' | head -2
echo "=== dig: upstream direct from gateway ==="
dig +time=2 +tries=1 @1.1.1.1 github.com A +noall +comments 2>&1 | grep -E 'status:' | head -2
echo "=== egress check ==="
ping -c1 -W2 1.1.1.1 2>&1 | tail -1
echo "=== END DIAG ==="
`
}

// ReadinessScript renders all checks as ONE bash script — a single SSH
// round-trip instead of one per check. Output contract: one
// "CHECK <name> <pass|fail> [detail]" line per check; the caller's predicate
// walks the lines in order.
func ReadinessScript(gatewayIP string) string {
	return ReadinessScriptWithParent(gatewayIP, "")
}

// ReadinessScriptWithParent is ReadinessScript with the nested-egress parent
// proxy made explicit.
//
// The upstream-egress check is topologically dependent. A DIRECT-egress
// gateway reaches the internet over the host's NAT, probed with a raw TCP dial
// (no TLS-verify dependency — WinNAT follows the HOST routing table, so
// multi-NIC hosts can steer NAT'd packets out the wrong interface). A NESTED
// gateway has NO direct path at all: its only egress is the parent proxy
// (cache_peer in /etc/squid/parent.conf), so the raw dial can never succeed and
// the poll would abort a perfectly healthy create. With parentHost set the
// probe goes THROUGH this gateway to the parent instead, which is the actual
// contract for that topology (000 = parent unreachable; any status = live).
func ReadinessScriptWithParent(gatewayIP, parentHost string) string {
	var upstream string
	if strings.TrimSpace(parentHost) == "" {
		upstream = fmt.Sprintf(`# upstream egress: the gateway's own path to the internet — TCP 1.1.1.1:443
# via bash /dev/tcp (no TLS-verify dependency). WinNAT follows the HOST routing
# table: multiple physical NICs on the same L2 (or a VPN) can steer NAT'd packets
# out the wrong interface where they die. Must precede the DNS checks: dead
# egress voids every forward verdict, and the downstream npm-503-style failure
# it produces is opaque (fix is host-side: 'asb host diag' / routing metrics).
if timeout 5 bash -c 'echo > /dev/tcp/1.1.1.1/443' 2>/dev/null; then echo "CHECK upstream-egress pass"; else echo "CHECK upstream-egress fail (no gateway->internet path: host NAT/routing — run 'asb host diag')"; fi
`)
	} else {
		upstream = fmt.Sprintf(`# upstream egress: NESTED gateway. There is no direct path — every origin
# request chains to the parent proxy. Probe the chain end-to-end (through this
# gateway to the parent) rather than a raw dial that can never succeed here.
# 000 = the parent is unreachable (a real failure); any HTTP status = live.
code=$(curl -sS -o /dev/null -w '%%{http_code}' --max-time 8 -x http://%s:3128 https://github.com/ 2>/dev/null)
[ "$code" != "000" ] && echo "CHECK upstream-egress pass (via parent %s)" || echo "CHECK upstream-egress fail (parent proxy %s unreachable from the gateway)"
`, gatewayIP, parentHost, parentHost)
	}
	return fmt.Sprintf(`set +e
a=$(systemctl is-active squid 2>/dev/null); [ "$a" = "active" ] && echo "CHECK squid-active pass" || echo "CHECK squid-active fail state=$a"
ss -ltn 'sport = :3128' 2>/dev/null | grep -q ':3128' && echo "CHECK proxy-listen pass" || echo "CHECK proxy-listen fail"
if squid -k parse >/dev/null 2>&1; then echo "CHECK config-parse pass"; else echo "CHECK config-parse fail"; fi
code=$(curl --cacert /etc/squid/ssl_cert/asb-ca.pem -sS -o /dev/null -w '%%{http_code}' --max-time 5 -x http://%s:3128 https://probe.invalid/ 2>/dev/null)
[ "$code" = "403" ] && echo "CHECK deny-fires pass" || echo "CHECK deny-fires fail code=$code"
%s
# DNS gate: catch-all refuses a random name; a domain
# FROM THE LIVE INCLUDE forwards. The forward probe name is derived from the
# pushed include itself (first server=/dom/) — the allowlist legitimately
# varies per profile (the e2e edit-cycle narrows it to one domain), so a
# hardcoded name asserted policy content, not the mechanism. Header-only
# matches (+noall +comments) are answer-shape agnostic (CNAME chains in +short
# broke the IP grep); bounded probes — never hang the run.
if dig +time=2 +tries=1 @127.0.0.1 asb-probe-$RANDOM.invalid A +noall +comments 2>/dev/null | grep -qE 'status: (NXDOMAIN|REFUSED|SERVFAIL)'; then echo "CHECK dns-gate-refuses pass"; else echo "CHECK dns-gate-refuses fail"; fi
d=$(grep -m1 '^server=/[^.]' /etc/dnsmasq.d/asb-allowlist.conf 2>/dev/null | sed 's|^server=/||; s|/.*||')
if [ -z "$d" ]; then w=$(grep -m1 '^server=/\.' /etc/dnsmasq.d/asb-allowlist.conf 2>/dev/null | sed 's|^server=/\.||; s|/.*||'); [ -n "$w" ] && d="asb-fwd-$RANDOM.$w"; fi
if [ -z "$d" ]; then echo "CHECK dns-gate-forwards pass (empty-include)"; else
  dig +time=2 +tries=1 @127.0.0.1 "$d" A >/dev/null 2>&1
  verd=$(journalctl -u dnsmasq -n 40 --no-pager 2>/dev/null | grep -E "forwarded $d to|cached $d is" | tail -1)
  if [ -n "$verd" ]; then echo "CHECK dns-gate-forwards pass domain=$d verdict=$(echo "$verd" | sed 's/.*dnsmasq\[[0-9]*\]: //')"; else echo "CHECK dns-gate-forwards fail domain=$d journal-verdict=none"; fi
fi
exit 0
`, gatewayIP, upstream)
}

// ReadinessVerdictFromScript parses the combined-script output: the FIRST
// failing check line short-circuits (ordered); nil = all pass.
// Unknown/missing lines → a synthetic config-parse failure (never silently
// pass: an empty output means the exec itself failed).
func ReadinessVerdictFromScript(out string) error {
	want := []string{"squid-active", "proxy-listen", "config-parse", "deny-fires", "upstream-egress", "dns-gate-refuses", "dns-gate-forwards"}
	seen := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(strings.TrimSpace(line))
		if len(f) >= 3 && f[0] == "CHECK" {
			seen[f[1]] = f[2]
		}
	}
	for _, name := range want {
		v, ok := seen[name]
		if !ok {
			return fmt.Errorf("%s: probe output missing (exec failed?)", name)
		}
		if v != "pass" {
			return fmt.Errorf("%s: %s", name, v)
		}
	}
	return nil
}

// ReadinessVerdict is the outcome for one check (unit-level result struct).
type ReadinessVerdict struct {
	Name   string
	Pass   bool
	Stdout string
	Err    error
}

// ShortCircuitVerdict returns the first failing verdict (first-failure
// short-circuit) or nil when all pass.
func ShortCircuitVerdict(verdicts []ReadinessVerdict) *ReadinessVerdict {
	for i := range verdicts {
		if !verdicts[i].Pass {
			return &verdicts[i]
		}
	}
	return nil
}

// DiskHealth is the gateway rootfs health verdict: ≥85% full →
// warning text naming the Squid abort-on-full behavior.
func DiskHealth(dfOut string) (ok bool, warning string) {
	// parse "Use%" column of `df -BM /` output
	pct, free := parseDF(dfOut)
	if pct < 0 {
		return true, ""
	}
	if pct >= 85 {
		return false, fmt.Sprintf("Gateway rootfs is %d%% full (%dM free). Squid aborts rather than degrades when the disk fills — clear /var/spool/squid before it does.", pct, free)
	}
	return true, ""
}

// parseDF extracts Use% and Available(M) from the last data row.
func parseDF(dfOut string) (pct, availM int) {
	pct, availM = -1, -1
	rows := splitLines(dfOut)
	for i := len(rows) - 1; i >= 0; i-- {
		f := strings.Fields(rows[i])
		if len(f) >= 6 {
			p := strings.TrimSuffix(f[4], "%")
			n := 0
			okP := true
			for _, c := range p {
				if c < '0' || c > '9' {
					okP = false
					break
				}
				n = n*10 + int(c-'0')
			}
			if okP {
				pct = n
				availM = atoiSafe(f[3])
				return pct, availM
			}
		}
	}
	return pct, availM
}

func atoiSafe(s string) int {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return -1
		}
		n = n*10 + int(c-'0')
	}
	return n
}

// splitLines splits on \n keeping no terminators (df parsing helper).
func splitLines(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	out = append(out, s[start:])
	return out
}
