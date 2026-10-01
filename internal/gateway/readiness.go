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
			Pass: func(exit int, out string) bool { return exit == 0 && out == "active" },
			Desc: "squid service active",
		},
		{
			Name: "proxy-listen",
			Cmd:  `sudo ss -ltn 'sport = :3128'`,
			Pass: func(exit int, out string) bool { return exit == 0 && containsToken(out, ":3128") },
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
			Pass: func(exit int, out string) bool { return exit == 0 && out == "403" },
			Desc: "bumped HTTPS deny returns 403 (policy live end-to-end)",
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

// containsToken reports whether the ss output contains the LISTEN line token.
func containsToken(out, tok string) bool {
	for _, line := range splitLines(out) {
		if hasWord(line, tok) {
			return true
		}
	}
	return false
}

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

func hasWord(line, word string) bool {
	for i := 0; i+len(word) <= len(line); i++ {
		if line[i:i+len(word)] == word {
			before, after := byte(' '), byte(' ')
			if i > 0 {
				before = line[i-1]
			}
			if i+len(word) < len(line) {
				after = line[i+len(word)]
			}
			if before == ' ' || before == ':' {
				if after == ' ' || after == 0 {
					return true
				}
			}
		}
	}
	return false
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
