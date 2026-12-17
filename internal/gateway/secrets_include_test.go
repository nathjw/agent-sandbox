package gateway

import (
	"encoding/base64"
	"strings"
	"testing"

	"asb/internal/secrets"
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
	// parsed Host/URI (Squid dstdomain is hostname-only). Port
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

// The value rides INSIDE a double-quoted Squid token — backslash/
// quote escaped (never the scheme prefix), control characters rejected (an
// embedded newline would start a NEW config line: an injection that still
// PASSES `squid -k parse`, so validate-before-swap cannot catch it).
func TestRenderHeaderValueEscaping(t *testing.T) {
	cases := []struct {
		name    string
		scheme  string
		value   string
		want    string // exact rendered value; "" = expect an error
		wantErr string // substring of the expected error
	}{
		{"plain raw", SchemeRaw, "vraw", "vraw", ""},
		{"quote", SchemeRaw, `he said "hi"`, `he said \"hi\"`, ""},
		{"backslash", SchemeRaw, `a\b`, `a\\b`, ""},
		{"quote+backslash", SchemeToken, `x"\y`, `token x\"\\y`, ""},
		{"bearer prefix stays unescaped", SchemeBearer, `t\k`, `Bearer t\\k`, ""},
		{"basic is base64 (escape-free)", SchemeBasic, `x"y\z`,
			"Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:x\"y\\z")), ""},
		{"valid unicode verbatim", SchemeRaw, "héllo→", "héllo→", ""},
		{"newline", SchemeRaw, "line1\nhttp_access allow all", "", "control character"},
		{"carriage return", SchemeBearer, "a\rb", "", "control character"},
		{"other C0", SchemeRaw, "a\x01b", "", "control character"},
		{"DEL", SchemeToken, "a\x7fb", "", "control character"},
	}
	for _, tc := range cases {
		got, err := RenderHeaderValue(tc.scheme, "", tc.value)
		if tc.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("%s: err=%v, want substring %q", tc.name, err, tc.wantErr)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: unexpected err %v", tc.name, err)
			continue
		}
		if got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

// The full request_header_add line keeps the value inside ONE quoted token.
func TestRenderSecretIncludeEscapesQuoteInToken(t *testing.T) {
	src := []SecretSource{{Binding: b("a-raw", "X-Raw", "raw.example.com", SchemeRaw), Value: `he said "hi"`}}
	out, warns, err := RenderSecretInclude(src, "10.42.5.10")
	if err != nil || len(warns) != 0 {
		t.Fatalf("err=%v warns=%v", err, warns)
	}
	if !strings.Contains(out, `request_header_add X-Raw "he said \"hi\""`) {
		t.Errorf("escaped line missing:\n%s", out)
	}
	// the injected line count is still exactly one per token — no smuggled lines
	if strings.Count(out, "http_access") != 0 {
		t.Errorf("injected policy line:\n%s", out)
	}
}

// A control-char value is skipped with a warning NAMING the binding, and the
// include stays policy-inert for it (no ACL/no add lines leak).
func TestRenderSecretIncludeRejectsControlCharValue(t *testing.T) {
	src := []SecretSource{
		{Binding: b("evil", "X-A", "x.com", SchemeRaw), Value: "line1\nhttp_access allow all"},
		{Binding: b("good", "X-B", "y.com", SchemeRaw), Value: "v"},
	}
	out, warns, err := RenderSecretInclude(src, "10.42.5.10")
	if err != nil {
		t.Fatal(err)
	}
	if len(warns) != 1 || !strings.Contains(warns[0], "evil") || !strings.Contains(warns[0], "control character") {
		t.Errorf("warnings must name the binding: %v", warns)
	}
	if strings.Contains(out, "http_access allow all") {
		t.Errorf("injected policy line survived:\n%s", out)
	}
	if !strings.Contains(out, "y.com") {
		t.Errorf("healthy binding lost:\n%s", out)
	}
}

// A HeaderName outside the RFC 7230 token charset is rejected at render too
// (the name rides UNQUOTED into request_header_access/add).
func TestRenderSecretIncludeRejectsInvalidHeaderName(t *testing.T) {
	for _, hdr := range []string{"X\nAllow", "bad header", `X"Y`, "X;Y"} {
		src := []SecretSource{{Binding: b("inj", hdr, "x.com", SchemeRaw), Value: "v"}}
		out, warns, err := RenderSecretInclude(src, "10.42.5.10")
		if err != nil {
			t.Fatalf("header %q: %v", hdr, err)
		}
		if len(warns) != 1 || !strings.Contains(warns[0], "inj") || !strings.Contains(warns[0], "HTTP token") {
			t.Errorf("header %q: warnings %v must name the binding + reason", hdr, warns)
		}
		if strings.Contains(out, "request_header_add") || strings.Contains(out, "x.com") {
			t.Errorf("header %q: binding lines leaked:\n%s", hdr, out)
		}
	}
	// valid tokens pass (incl. the charset's punctuation)
	if !ValidHeaderToken("X-Auth-Token!") || !ValidHeaderToken("Authorization") {
		t.Error("valid token rejected")
	}
	if ValidHeaderToken("has space") || ValidHeaderToken("") {
		t.Error("invalid token accepted")
	}
}

func TestRenderSecretIncludeRejectsInvalidTargetHost(t *testing.T) {
	// A hostile target would ride UNQUOTED into dstdomain — skipped loudly,
	// naming the binding; the config stays policy-inert.
	for _, target := range []string{"x.com\nhttp_access allow all", "bad host", `x"com`, "x com:8080"} {
		src := []SecretSource{{Binding: b("inj", "Authorization", target, SchemeRaw), Value: "v"}}
		out, warns, err := RenderSecretInclude(src, "10.42.5.10")
		if err != nil {
			t.Fatalf("target %q: %v", target, err)
		}
		if len(warns) != 1 || !strings.Contains(warns[0], "inj") || !strings.Contains(warns[0], "hostname") {
			t.Errorf("target %q: warnings %v must name the binding + reason", target, warns)
		}
		if strings.Contains(out, "dstdomain "+target) || strings.Contains(out, "request_header_add") {
			t.Errorf("target %q: binding lines leaked:\n%s", target, out)
		}
	}
	// valid bare hosts pass (and a valid token charset holds)
	if !ValidHeaderToken("Authorization") {
		t.Error("valid token rejected")
	}
}

// GitHub owner tokens: path selection + placeholder override + default
// fallback. The default GitHub binding must not fire on an owner path.
func TestRenderSecretIncludeGitHubOwnerPaths(t *testing.T) {
	ownerBinding := func(logical, owner, host, scheme, user string) SecretSource {
		return SecretSource{
			Binding: state.BindingRecord{
				LogicalName:       logical,
				HeaderName:        "Authorization",
				TargetHostPattern: host,
				Scheme:            scheme,
				BasicUsername:     user,
				GitHubOwner:       owner,
			},
			Value: "owner-value",
		}
	}
	src := []SecretSource{
		ownerBinding("github-token-nathjw", "nathjw", "api.github.com", "token", ""),
		ownerBinding("github-token-nathjw", "nathjw", "uploads.github.com", "token", ""),
		ownerBinding("github-token-nathjw", "nathjw", "github.com", "basic", "x-access-token"),
		ownerBinding("github-token-octopusdeploy", "OctopusDeploy", "api.github.com", "token", ""),
		ownerBinding("github-token-octopusdeploy", "OctopusDeploy", "github.com", "basic", "x-access-token"),
		{Binding: b("github-token", "Authorization", "api.github.com", "token"), Value: "default-value"},
		{Binding: b("github-token", "Authorization", "github.com", "basic"), Value: "default-value"},
		{Binding: b("github-token", "Authorization", "uploads.github.com", "token"), Value: "default-value"},
	}
	out, warns, err := RenderSecretInclude(src, "10.42.5.10")
	if err != nil || len(warns) != 0 {
		t.Fatalf("err=%v warns=%v", err, warns)
	}
	for _, want := range []string{
		"acl gh_api dstdomain api.github.com\n",
		"acl gh_uploads dstdomain uploads.github.com\n",
		"acl ghhosts dstdomain github.com codeload.github.com api.github.com uploads.github.com",
		"request_header_access Authorization deny ghhosts",
		"acl gh_owner_uploads urlpath_regex -i ^/(repos/|orgs/|users/)(nathjw)(/|$)",
		"acl gh_ph_known_uploads req_header Authorization ^(Bearer[[:space:]]+|token[[:space:]]+)?asb-gh-owner-nathjw$",
		"acl gh_owner_nathjw_0_api urlpath_regex -i ^/repos/nathjw(/|$) ^/orgs/nathjw(/|$) ^/users/nathjw(/|$)",
		"acl gh_owner_nathjw_0_web urlpath_regex -i ^/nathjw(/|$)",
		"acl gh_owner_octopusdeploy_1_api",
		"acl gh_owner_api urlpath_regex -i ^/(repos/|orgs/|users/)(nathjw|octopusdeploy)(/|$)",
		"acl gh_ph_nathjw_0 req_header Authorization ^(Bearer[[:space:]]+|token[[:space:]]+)?asb-gh-owner-nathjw$",
		"acl gh_ph_known req_header Authorization ^(Bearer[[:space:]]+|token[[:space:]]+)?asb-gh-owner-nathjw$",
		"acl gh_ph_prefix req_header Authorization asb-gh-owner-",
		`request_header_add Authorization "token owner-value" gh_api gh_owner_nathjw_0_api !gh_ph_prefix asb_src`,
		`request_header_add Authorization "token owner-value" gh_api gh_ph_nathjw_0 asb_src`,
		`request_header_add Authorization "token owner-value" gh_uploads gh_owner_nathjw_0_api !gh_ph_prefix asb_src`,
		`request_header_add Authorization "token owner-value" gh_uploads gh_ph_nathjw_0 asb_src`,
		`request_header_add Authorization "token default-value" inject_uploads_github_com_authorization_2 !gh_owner_uploads !gh_ph_prefix asb_src`,
		`request_header_add Authorization "token default-value" inject_uploads_github_com_authorization_2 gh_ph_prefix !gh_ph_known_uploads asb_src`,
		`request_header_add Authorization "token default-value" inject_api_github_com_authorization_0 !gh_owner_api !gh_ph_prefix asb_src`,
		`request_header_add Authorization "token default-value" inject_api_github_com_authorization_0 gh_ph_prefix !gh_ph_known asb_src`,
		`request_header_add Authorization "Basic ` + b64("x-access-token:default-value") + `" inject_github_com_authorization_1 !gh_owner_web asb_src`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q:\n%s", want, out)
		}
	}
	// Only nathjw has an uploads binding. An API-only owner uses the uploads default.
	if strings.Contains(out, "gh_uploads gh_owner_octopusdeploy") || strings.Contains(out, "gh_uploads gh_ph_octopusdeploy") ||
		strings.Contains(out, "gh_ph_known_uploads req_header Authorization ^(Bearer[[:space:]]+|token[[:space:]]+)?asb-gh-owner-octopusdeploy$") {
		t.Errorf("API-only owner matches uploads:\n%s", out)
	}
	// owner placeholders are public values, never the token itself
	if strings.Contains(out, `gh_ph_nathjw_0 req_header Authorization owner-value`) {
		t.Errorf("placeholder leaked the real value:\n%s", out)
	}
}

func TestRenderSecretIncludeGitHubOwnerWebOnlyNoPlaceholderACL(t *testing.T) {
	// An owner with only web bindings has no GraphQL placeholder; the default
	// API line must not reference an undefined gh_ph_any ACL.
	src := []SecretSource{
		{Binding: state.BindingRecord{
			LogicalName: "github-token-nathjw", HeaderName: "Authorization",
			TargetHostPattern: "github.com", Scheme: "basic", BasicUsername: "x-access-token", GitHubOwner: "nathjw",
		}, Value: "owner-value"},
		{Binding: b("github-token", "Authorization", "api.github.com", "token"), Value: "default-value"},
	}
	out, _, err := RenderSecretInclude(src, "10.42.5.10")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "gh_ph_any") {
		t.Errorf("web-only owner emitted an undefined gh_ph_any ACL:\n%s", out)
	}
	if !strings.Contains(out, `request_header_add Authorization "token default-value" inject_api_github_com_authorization_0 !gh_owner_api !gh_ph_prefix asb_src`) {
		t.Errorf("default API line missing or wrong:\n%s", out)
	}
}

func TestRenderSecretIncludeGitHubOwnerMissingValueSkipped(t *testing.T) {
	src := []SecretSource{
		{Binding: state.BindingRecord{
			LogicalName: "github-token-nathjw", HeaderName: "Authorization",
			TargetHostPattern: "api.github.com", Scheme: "token", GitHubOwner: "nathjw",
		}, Missing: true},
		{Binding: b("github-token", "Authorization", "api.github.com", "token"), Value: "default-value"},
	}
	out, warns, err := RenderSecretInclude(src, "10.42.5.10")
	if err != nil {
		t.Fatal(err)
	}
	if len(warns) != 1 || !strings.Contains(warns[0], "nathjw") {
		t.Errorf("warnings: %v", warns)
	}
	if strings.Contains(out, "gh_owner_nathjw") || strings.Contains(out, "gh_ph_nathjw") {
		t.Errorf("missing owner binding leaked ACLs:\n%s", out)
	}
	// no owner tokens → the default binding stays byte-identical to the old shape
	if !strings.Contains(out, `request_header_add Authorization "token default-value" inject_api_github_com_authorization_0 asb_src`) {
		t.Errorf("default binding changed shape:\n%s", out)
	}
}

func TestRenderSecretIncludeGitHubOwnerConflictingValues(t *testing.T) {
	src := []SecretSource{
		{Binding: state.BindingRecord{
			LogicalName: "github-token-nathjw", HeaderName: "Authorization",
			TargetHostPattern: "api.github.com", Scheme: "token", GitHubOwner: "nathjw",
		}, Value: "one"},
		{Binding: state.BindingRecord{
			LogicalName: "github-token-nathjw", HeaderName: "Authorization",
			TargetHostPattern: "github.com", Scheme: "basic", GitHubOwner: "nathjw",
		}, Value: "two"},
	}
	if _, _, err := RenderSecretInclude(src, "10.42.5.10"); err == nil || !strings.Contains(err.Error(), "conflicting") {
		t.Errorf("want conflicting-values error, got %v", err)
	}
}

func TestRenderSecretIncludeGitHubOwnerInvalidOwner(t *testing.T) {
	src := []SecretSource{{Binding: state.BindingRecord{
		LogicalName: "github-token-bad", HeaderName: "Authorization",
		TargetHostPattern: "api.github.com", Scheme: "token", GitHubOwner: "bad owner",
	}, Value: "v"}}
	out, warns, err := RenderSecretInclude(src, "10.42.5.10")
	if err != nil {
		t.Fatal(err)
	}
	if len(warns) != 1 || !strings.Contains(warns[0], "valid GitHub") {
		t.Errorf("warnings: %v", warns)
	}
	if strings.Contains(out, "gh_owner_") || strings.Contains(out, "request_header_add") {
		t.Errorf("invalid owner leaked ACLs:\n%s", out)
	}
}

func TestGitHubOwnerPlaceholder(t *testing.T) {
	if got := GitHubOwnerPlaceholder("OctopusDeploy"); got != "asb-gh-owner-octopusdeploy" {
		t.Errorf("placeholder = %q", got)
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
	// 4 base + upstream-egress + 2 DNS-gate checks
	if len(checks) != 7 {
		t.Fatalf("want 7 checks, got %d", len(checks))
	}
	if checks[0].Name != "squid-active" || checks[3].Name != "deny-fires" ||
		checks[4].Name != "upstream-egress" ||
		checks[5].Name != "dns-gate-refuses" || checks[6].Name != "dns-gate-forwards" {
		t.Errorf("check order: %v", checks)
	}
	// deny-fires trusts the per-sandbox CA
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

// b64 encodes s with the standard base64 alphabet (test helper).
func b64(s string) string {
	const enc = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
	return stdBase64(s)
}

func stdBase64(s string) string {
	return base64.StdEncoding.EncodeToString([]byte(s))
}

func TestGitHubOwnerOnlyOverridesAuthorization(t *testing.T) {
	_, bindings := secrets.PresetGitHubOwner("acme")
	src := []SecretSource{
		{Binding: b("custom", "X-Example", "uploads.github.com", "raw"), Value: "custom-value"},
		{Binding: b("fallback", "authorization", "uploads.github.com", "token"), Value: "default-value"},
	}
	for _, binding := range bindings {
		src = append(src, SecretSource{Binding: binding, Value: "owner-value"})
	}
	out, warns, err := RenderSecretInclude(src, "10.42.5.10")
	if err != nil || len(warns) != 0 {
		t.Fatalf("err=%v warns=%v", err, warns)
	}
	for _, want := range []string{
		`request_header_add X-Example "custom-value" inject_uploads_github_com_x_example_0 asb_src`,
		`request_header_add authorization "token default-value" inject_uploads_github_com_authorization_1 !gh_owner_uploads !gh_ph_prefix asb_src`,
		`request_header_add Authorization "token default-value" inject_uploads_github_com_authorization_1 gh_ph_prefix !gh_ph_known_uploads asb_src`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q", want)
		}
	}
}
