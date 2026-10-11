package gateway

import (
	"strings"
	"testing"
)

// ReadinessVerdictFromScript parses combined-script CHECK lines into a
// first-failure verdict; a missing check must NEVER silently pass.
func TestReadinessVerdictFromScript(t *testing.T) {
	allPass := strings.Join([]string{
		"CHECK squid-active pass",
		"CHECK proxy-listen pass",
		"CHECK config-parse pass",
		"CHECK deny-fires pass",
		"CHECK upstream-egress pass",
		"CHECK dns-gate-refuses pass",
		"CHECK dns-gate-forwards pass domain=x verdict=y",
	}, "\n")
	if err := ReadinessVerdictFromScript(allPass); err != nil {
		t.Errorf("all-pass output must return nil, got %v", err)
	}

	// a failing check names the check + carries the verdict tail
	failing := strings.Replace(allPass, "CHECK deny-fires pass", "CHECK deny-fires fail code=000", 1)
	err := ReadinessVerdictFromScript(failing)
	if err == nil || !strings.Contains(err.Error(), "deny-fires") {
		t.Errorf("failing check must name it, got %v", err)
	}

	// a MISSING check = exec died mid-script → error, never silent pass
	missing := strings.Replace(allPass, "CHECK dns-gate-refuses pass\n", "", 1)
	err = ReadinessVerdictFromScript(missing)
	if err == nil || !strings.Contains(err.Error(), "probe output missing") {
		t.Errorf("missing check must error, got %v", err)
	}

	// empty output (exec itself failed) → error
	if err := ReadinessVerdictFromScript(""); err == nil {
		t.Error("empty output must error")
	}

	// first failure wins (ordered): the FIRST failing check names itself
	both := strings.Replace(allPass, "CHECK squid-active pass", "CHECK squid-active fail state=dead", 1)
	both = strings.Replace(both, "CHECK config-parse pass", "CHECK config-parse fail", 1)
	err = ReadinessVerdictFromScript(both)
	if err == nil || !strings.Contains(err.Error(), "squid-active") {
		t.Errorf("first failure must win, got %v", err)
	}
}

// validateNoDohDoT: provider hosts and wildcard covers of them are rejected;
// legit hosts pass; the error names only the bad entries.
func TestValidateNoDohDoT(t *testing.T) {
	if err := validateNoDohDoT([]string{"cloudflare-dns.com"}); err == nil {
		t.Error("exact provider host must be rejected")
	}
	if err := validateNoDohDoT([]string{"*.cloudflare-dns.com"}); err == nil {
		t.Error("wildcard covering a provider must be rejected")
	}
	if err := validateNoDohDoT([]string{"api.github.com"}); err != nil {
		t.Errorf("legit host must pass: %v", err)
	}
	err := validateNoDohDoT([]string{"api.github.com", "dns.google"})
	if err == nil || !strings.Contains(err.Error(), "dns.google") || strings.Contains(err.Error(), "api.github.com") {
		t.Errorf("error must name the bad entry only, got %v", err)
	}
}
