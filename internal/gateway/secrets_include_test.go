package gateway

import (
	"encoding/base64"
	"strings"
	"testing"

	"asb/internal/state"
)

func b(logical, header, target, scheme string) state.BindingRecord {
	return state.BindingRecord{LogicalName: logical, HeaderName: header, TargetHostPattern: target, Scheme: scheme}
}

func TestRenderSecretIncludeSchemes(t *testing.T) {
	src := []SecretSource{
		{Binding: b("a-raw", "X-Raw", "raw.example.com", SchemeRaw), Value: "vraw"},
		{Binding: b("b-bearer", "Authorization", "bearer.example.com", SchemeBearer), Value: "tok"},
		{Binding: b("c-token", "Authorization", "token.example.com", SchemeToken), Value: "pat"},
		{Binding: b("d-basic", "Authorization", "basic.example.com", SchemeBasic), Value: "sec"},
	}
	out, warns, err := RenderSecretInclude(src, "10.42.5.10")
	if err != nil {
		t.Fatal(err)
	}
	if len(warns) != 0 {
		t.Fatalf("warnings: %v", warns)
	}
	if !strings.Contains(out, `acl asb_src src 10.42.5.10`) {
		t.Errorf("src ACL missing:\n%s", out)
	}
	// asb_src must appear before the first request_header_add
	firstAdd := strings.Index(out, "request_header_add")
	srcPos := strings.Index(out, "acl asb_src")
	if srcPos > firstAdd {
		t.Errorf("asb_src must precede first injection:\n%s", out)
	}
	if !strings.Contains(out, `request_header_add X-Raw "vraw"`) {
		t.Errorf("raw scheme:\n%s", out)
	}
	if !strings.Contains(out, `request_header_add Authorization "Bearer tok"`) {
		t.Errorf("bearer scheme:\n%s", out)
	}
	if !strings.Contains(out, `request_header_add Authorization "token pat"`) {
		t.Errorf("token scheme:\n%s", out)
	}
	// basic: base64(x-access-token:sec)
	want := "Basic " + b64("x-access-token:sec")
	if !strings.Contains(out, `request_header_add Authorization "`+want+`"`) {
		t.Errorf("basic scheme (default user):\n%s", out)
	}
	// every request_header_add line ends with asb_src
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "request_header_add") && !strings.HasSuffix(line, "asb_src") {
			t.Errorf("injection not source-scoped: %s", line)
		}
	}
	// strip-before-add ordering per binding
	if strings.Count(out, "request_header_access") != 4 {
		t.Errorf("expected 4 deny lines:\n%s", out)
	}
}

func TestRenderSecretIncludePortScoped(t *testing.T) {
	bind := b("svc", "Authorization", "host.agent-sbx.internal", SchemeToken)
	bind.TargetPort = 4000
	out, _, err := RenderSecretInclude([]SecretSource{{Binding: bind, Value: "v"}}, "10.42.5.10")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "port 4000") {
		t.Errorf("port ACL missing:\n%s", out)
	}
	// dstdomain must carry the BARE host — a host:port value never matches a
	// parsed Host/URI (Squid dstdomain is hostname-only; e2e-verified
	// 2026-10-07: the port-scoped injection silently never fired). Port
	// scoping rides the separate port ACL.
	if strings.Contains(out, "dstdomain host.agent-sbx.internal:4000") {
		t.Errorf("dstdomain must NOT embed the port:\n%s", out)
	}
	if !strings.Contains(out, "dstdomain host.agent-sbx.internal\n") {
		t.Errorf("bare-host dstdomain missing:\n%s", out)
	}
}

func TestRenderSecretIncludeMissingValueSkipped(t *testing.T) {
	src := []SecretSource{
		{Binding: b("gone", "Authorization", "x.com", SchemeToken), Missing: true},
		{Binding: b("here", "Authorization", "y.com", SchemeToken), Value: "v"},
	}
	out, warns, err := RenderSecretInclude(src, "10.42.5.10")
	if err != nil {
		t.Fatal(err)
	}
	if len(warns) != 1 || !strings.Contains(warns[0], "sha256_8=") {
		t.Errorf("warnings: %v", warns)
	}
	if strings.Contains(out, "x.com") {
		t.Errorf("missing-value binding must be skipped:\n%s", out)
	}
	if !strings.Contains(out, "y.com") {
		t.Errorf("present binding lost:\n%s", out)
	}
}

func TestRenderSecretIncludeNameSanitisation(t *testing.T) {
	bind := b("n", "Authorization", "Target.Host-Example.com", SchemeRaw)
	out, _, err := RenderSecretInclude([]SecretSource{{Binding: bind, Value: "v"}}, "1.2.3.4")
	if err != nil {
		t.Fatal(err)
	}
	// [A-Za-z0-9_] only; others → _; deterministic _<seq> suffix
	if !strings.Contains(out, "acl inject_target_host_example_com_authorization_0 dstdomain Target.Host-Example.com") {
		t.Errorf("sanitised ACL name:\n%s", out)
	}
}

func TestRenderSecretIncludeRequiresSandboxIP(t *testing.T) {
	if _, _, err := RenderSecretInclude(nil, ""); err == nil {
		t.Error("sandbox IP required for source-scoped injection")
	}
}

func TestRenderHeaderValueErrors(t *testing.T) {
	if _, err := RenderHeaderValue("weird", "", "v"); err == nil {
		t.Error("unknown scheme must error")
	}
}

func TestDiskHealth(t *testing.T) {
	ok, warn := DiskHealth("/dev/sda1      7968M  6000M  1968M  76% /")
	if !ok || warn != "" {
		t.Errorf("76%% must be ok: %v %q", ok, warn)
	}
	ok, warn = DiskHealth("/dev/sda1      7968M  7000M  968M  88% /")
	if ok || !strings.Contains(warn, "88% full") || !strings.Contains(warn, "Squid aborts") {
		t.Errorf("88%% must warn: %v %q", ok, warn)
	}
}

func TestReadinessChecklistOrder(t *testing.T) {
	checks := ReadinessChecklist("10.42.5.2")
	// 4 base + upstream-egress + 2 DNS-gate checks (§gateway 2026-10-07/08)
	if len(checks) != 7 {
		t.Fatalf("want 7 checks, got %d", len(checks))
	}
	if checks[0].Name != "squid-active" || checks[3].Name != "deny-fires" ||
		checks[4].Name != "upstream-egress" ||
		checks[5].Name != "dns-gate-refuses" || checks[6].Name != "dns-gate-forwards" {
		t.Errorf("check order: %v", checks)
	}
	// deny-fires trusts the CA (hardware-validated)
	if !strings.Contains(checks[3].Cmd, "--cacert /etc/squid/ssl_cert/asb-ca.pem") {
		t.Errorf("deny probe must trust the CA: %s", checks[3].Cmd)
	}
	// DNS-gate checks: bounded (never hang the run), default-deny asserted
	if !strings.Contains(checks[5].Cmd, "+time=2") || !strings.Contains(checks[6].Cmd, "+time=2") {
		t.Errorf("dns probes must be time-bounded")
	}
	if !strings.Contains(checks[5].Cmd, "$RANDOM") {
		t.Errorf("refuse probe must use a random non-allowlisted name: %s", checks[5].Cmd)
	}
	// the forward probe derives its name from the LIVE include (policy-agnostic)
	if !strings.Contains(checks[6].Cmd, "dnsmasq.d/asb-allowlist.conf") || !strings.Contains(checks[6].Cmd, "server=/") {
		t.Errorf("forward probe must derive its name from the live include: %s", checks[6].Cmd)
	}
	// the egress probe is TCP (not ICMP/dig): dead host routing must fail it
	if !strings.Contains(checks[4].Cmd, "/dev/tcp/1.1.1.1/443") {
		t.Errorf("egress probe must test TCP to an upstream: %s", checks[4].Cmd)
	}
	// short-circuit: first failure wins
	verdicts := []ReadinessVerdict{
		{Name: "a", Pass: true},
		{Name: "b", Pass: false},
		{Name: "c", Pass: false},
	}
	if sc := ShortCircuitVerdict(verdicts); sc == nil || sc.Name != "b" {
		t.Errorf("short-circuit: %+v", sc)
	}
	if sc := ShortCircuitVerdict([]ReadinessVerdict{{Pass: true}}); sc != nil {
		t.Errorf("all-pass: %+v", sc)
	}
}

func b64(s string) string {
	const enc = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
	// small base64 helper without importing encoding/base64 twice
	return stdBase64(s)
}

func stdBase64(s string) string {
	// use encoding/base64 directly
	return base64.StdEncoding.EncodeToString([]byte(s))
}
