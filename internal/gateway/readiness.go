package gateway

import (
	"fmt"
	"strings"
)

// ReadinessCheck is one named gateway readiness probe (§gateway, ordered):
// 1 squid active; 2 :3128 LISTEN; 3 squid -k parse; 4 bumped-HTTPS deny → 403
// (trusting the per-sandbox CA — hardware-validated, PoC P10).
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
			// §gateway: stdout CONTAINS :3128 (squid binds *:3128 — no
			// word-boundary discipline, the LISTEN line is enough)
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
			// DNS gate (§gateway 2026-10-07): dnsmasq must REFUSE a
			// non-allowlisted name (the default-deny include is live). Fast-fail
			// NXDOMAIN/REFUSED — never a timeout. Header-only match
			// (+noall +comments) so the predicate is answer-shape agnostic.
			Name: "dns-gate-refuses",
			Cmd:  "dig +time=2 +tries=1 @127.0.0.1 asb-probe-$RANDOM.invalid A +noall +comments | grep -qE 'status: (NXDOMAIN|REFUSED|SERVFAIL)' && echo pass || echo fail",
			Pass: func(exit int, out string) bool { return exit == 0 && strings.TrimSpace(out) == "pass" },
			Desc: "DNS gate refuses non-allowlisted names (default-deny include live)",
		},
		{
			// DNS gate forward path: a domain FROM THE LIVE INCLUDE must reach
			// an upstream. The include legitimately varies per profile (the e2e
			// edit-cycle empties it entirely), so the probe name derives from
			// the pushed include (exact entry's apex, else a random subdomain
			// of a wildcard). With ZERO allowlisted domains there is nothing to
			// forward — the maximally-restrictive gate IS the pass state — so
			// the check passes trivially (the catch-all refusal is asserted by
			// dns-gate-refuses). The verdict reads dnsmasq's OWN log
			// (log-queries is baked into the include): `forwarded <name> to …`
			// proves the forward path; `cached <name> is …` also proves it —
			// dnsmasq's cache only holds FORWARDED answers, and the readiness
			// poll itself primes the cache on its first pass (a repeated poll
			// would otherwise read "cached" and fail on the missing
			// "forwarded" line — run-9 lesson). The catch-all verdict is
			// `config <name> is NXDOMAIN`. Bounded probes; journal scoped.
			Name: "dns-gate-forwards",
			Cmd: `n=$(grep -c '^server=/' /etc/dnsmasq.d/asb-allowlist.conf 2>/dev/null || echo 0); [ "$n" -eq 0 ] && { echo pass; exit 0; }; ` +
				`d=$(grep -m1 '^server=/[^.]' /etc/dnsmasq.d/asb-allowlist.conf | sed 's|^server=/||; s|/.*||'); ` +
				`if [ -z "$d" ]; then w=$(grep -m1 '^server=/\.' /etc/dnsmasq.d/asb-allowlist.conf | sed 's|^server=/\.||; s|/.*||'); [ -n "$w" ] && d="asb-fwd-$RANDOM.$w"; fi; ` +
				`[ -n "$d" ] || { echo pass; exit 0; }; ` +
				`dig +time=2 +tries=1 @127.0.0.1 "$d" A >/dev/null 2>&1; ` +
				`journalctl -u dnsmasq -n 40 --no-pager 2>/dev/null | grep -qE "forwarded $d to|cached $d is" && echo pass || echo fail`,
			Pass: func(exit int, out string) bool { return exit == 0 && strings.TrimSpace(out) == "pass" },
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

// ReadinessScript is the ONE-EXEC combined probe (§gateway, warm-run
// performance): all four checks in a single bash script — one SSH round-trip
// instead of four (~3s saved on every warm vm run). Output contract: one
// "CHECK <name> <pass|fail> [detail]" line per check; the caller's predicate
// walks the lines in order.
func ReadinessScript(gatewayIP string) string {
	return fmt.Sprintf(`set +e
a=$(systemctl is-active squid 2>/dev/null); [ "$a" = "active" ] && echo "CHECK squid-active pass" || echo "CHECK squid-active fail state=$a"
ss -ltn 'sport = :3128' 2>/dev/null | grep -q ':3128' && echo "CHECK proxy-listen pass" || echo "CHECK proxy-listen fail"
if squid -k parse >/dev/null 2>&1; then echo "CHECK config-parse pass"; else echo "CHECK config-parse fail"; fi
code=$(curl --cacert /etc/squid/ssl_cert/asb-ca.pem -sS -o /dev/null -w '%%{http_code}' --max-time 5 -x http://%s:3128 https://probe.invalid/ 2>/dev/null)
[ "$code" = "403" ] && echo "CHECK deny-fires pass" || echo "CHECK deny-fires fail code=$code"
# DNS gate (§gateway 2026-10-07): catch-all refuses a random name; a domain
# FROM THE LIVE INCLUDE forwards. The forward probe name is derived from the
# pushed include itself (first server=/dom/) — the allowlist legitimately
# varies per profile (the e2e edit-cycle narrows it to one domain), so a
# hardcoded name (github.com) asserted policy content, not the mechanism, and
# failed on narrowed policies. Header-only matches (+noall +comments) are
# answer-shape agnostic (CNAME chains in +short broke the IP grep); bounded
# probes — never hang the run.
if dig +time=2 +tries=1 @127.0.0.1 asb-probe-$RANDOM.invalid A +noall +comments 2>/dev/null | grep -qE 'status: (NXDOMAIN|REFUSED|SERVFAIL)'; then echo "CHECK dns-gate-refuses pass"; else echo "CHECK dns-gate-refuses fail"; fi
d=$(grep -m1 '^server=/[^.]' /etc/dnsmasq.d/asb-allowlist.conf 2>/dev/null | sed 's|^server=/||; s|/.*||')
if [ -z "$d" ]; then w=$(grep -m1 '^server=/\.' /etc/dnsmasq.d/asb-allowlist.conf 2>/dev/null | sed 's|^server=/\.||; s|/.*||'); [ -n "$w" ] && d="asb-fwd-$RANDOM.$w"; fi
if [ -z "$d" ]; then echo "CHECK dns-gate-forwards pass"; else
  if dig +time=2 +tries=1 @127.0.0.1 "$d" A >/dev/null 2>&1 && journalctl -u dnsmasq -n 40 --no-pager 2>/dev/null | grep -qE "forwarded $d to|cached $d is"; then echo "CHECK dns-gate-forwards pass"; else echo "CHECK dns-gate-forwards fail"; fi
fi
exit 0
`, gatewayIP)
}

// ReadinessVerdictFromScript parses the combined-script output: the FIRST
// failing check line short-circuits (ordered, §gateway); nil = all pass.
// Unknown/missing lines → a synthetic config-parse failure (never silently
// pass: an empty output means the exec itself failed).
func ReadinessVerdictFromScript(out string) error {
	want := []string{"squid-active", "proxy-listen", "config-parse", "deny-fires", "dns-gate-refuses", "dns-gate-forwards"}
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

// ReadinessVerdict is the outcome for one check (unit-level result struct, §22).
type ReadinessVerdict struct {
	Name   string
	Pass   bool
	Stdout string
	Err    error
}

// ShortCircuitVerdict returns the first failing verdict (§gateway:
// first-failure short-circuit) or nil when all pass.
func ShortCircuitVerdict(verdicts []ReadinessVerdict) *ReadinessVerdict {
	for i := range verdicts {
		if !verdicts[i].Pass {
			return &verdicts[i]
		}
	}
	return nil
}

// DiskHealth is the gateway rootfs health verdict (§gateway): ≥85% full →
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
