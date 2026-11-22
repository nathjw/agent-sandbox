package gateway

import (
	"strings"
	"testing"

	"asb/internal/config"
)

// No grants must be byte-identical to RenderAllowlist: existing sandboxes'
// warm-run hash input cannot drift when the feature is unused.
func TestRenderAllowlistWithWebSocketEmptyIsByteIdentical(t *testing.T) {
	entries := []string{"api.example.com", "*.wild.com:8443"}
	plain, err := RenderAllowlist(entries)
	if err != nil {
		t.Fatal(err)
	}
	withWS, err := RenderAllowlistWithWebSocket(entries, nil)
	if err != nil {
		t.Fatal(err)
	}
	if plain != withWS {
		t.Errorf("empty grants changed the include:\n--- plain ---\n%s\n--- with ws ---\n%s", plain, withWS)
	}
}

func TestRenderWebSocketGrantShape(t *testing.T) {
	out, err := RenderAllowlistWithWebSocket(
		[]string{"ws.example.com", "api.example.com"},
		[]config.WebSocketGrant{{
			Host:         "ws.example.com",
			Port:         443,
			PathPrefix:   "/v1/stream",
			Subprotocols: []string{"json"},
		}},
	)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`acl ws_bad_path urlpath_regex -i /(\.\.|%2e%2e|\.%2e|%2e\.)(/|%2f|$)`,
		"http_upgrade_request_protocols websocket deny ws_bad_path",
		`acl ws1_host dstdom_regex -i ^ws\.example\.com$`,
		"acl ws1_proto proto https",
		"acl ws1_port port 443",
		`acl ws1_path urlpath_regex ^/v1/stream([/?].*)?$`,
		`acl ws1_sub req_header Sec-WebSocket-Protocol ^[[:space:]]*json[[:space:]]*(,|$)|,[[:space:]]*json[[:space:]]*(,|$)`,
		"acl ws1_method method GET",
		"http_upgrade_request_protocols websocket allow ws1_host ws1_proto ws1_port ws1_path ws1_sub ws1_method",
		"http_upgrade_request_protocols websocket deny all",
		"http_upgrade_request_protocols OTHER deny all",
		`acl ws_all_hosts dstdom_regex -i ^ws\.example\.com$`,
		"acl ws_101 http_status 101",
		"http_reply_access deny ws_101 !ws_all_hosts",
		"http_reply_access allow all",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q:\n%s", want, out)
		}
	}
	// The dot-segment deny must be evaluated before any allow rule (first
	// matching rule wins).
	if strings.Index(out, "websocket deny ws_bad_path") > strings.Index(out, "websocket allow ws1_host") {
		t.Errorf("bad-path deny must precede the allow rules:\n%s", out)
	}
	// The plain HTTP/DNS policy is still the same block.
	if !strings.Contains(out, "http_access deny all") {
		t.Errorf("HTTP policy closer missing:\n%s", out)
	}
}

func TestRenderWebSocketRootPathAndNoSubprotocol(t *testing.T) {
	out, err := RenderAllowlistWithWebSocket(
		[]string{"ws.example.com"},
		[]config.WebSocketGrant{{Host: "ws.example.com", Port: 443, PathPrefix: "/"}},
	)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "acl ws1_path urlpath_regex ^/") {
		t.Errorf("root path must render the all-paths regex:\n%s", out)
	}
	if strings.Contains(out, "ws1_sub") {
		t.Errorf("no subprotocols must not declare a sub ACL:\n%s", out)
	}
	if !strings.Contains(out, "http_upgrade_request_protocols websocket allow ws1_host ws1_proto ws1_port ws1_path ws1_method") {
		t.Errorf("allow rule must omit ws1_sub:\n%s", out)
	}
}

func TestRenderWebSocketMultipleGrantsDeterministic(t *testing.T) {
	entries := []string{"a.example.com", "z.example.com"}
	grants := []config.WebSocketGrant{
		{Host: "z.example.com", PathPrefix: "/z"},
		{Host: "a.example.com", PathPrefix: "/a", Subprotocols: []string{"p2", "p1"}},
	}
	o1, err := RenderAllowlistWithWebSocket(entries, grants)
	if err != nil {
		t.Fatal(err)
	}
	o2, err := RenderAllowlistWithWebSocket(entries, []config.WebSocketGrant{grants[1], grants[0]})
	if err != nil {
		t.Fatal(err)
	}
	if o1 != o2 {
		t.Errorf("same grant set must render byte-identical output:\n--- one ---\n%s\n--- two ---\n%s", o1, o2)
	}
	if !strings.Contains(o1, `acl ws1_host dstdom_regex -i ^a\.example\.com$`) ||
		!strings.Contains(o1, `acl ws2_host dstdom_regex -i ^z\.example\.com$`) {
		t.Errorf("grants must be ordered by host:\n%s", o1)
	}
	if !strings.Contains(o1, `acl ws_all_hosts dstdom_regex -i ^a\.example\.com$`) ||
		!strings.Contains(o1, `acl ws_all_hosts dstdom_regex -i ^z\.example\.com$`) {
		t.Errorf("all-hosts ACL must dedup and sort:\n%s", o1)
	}
}

// A grant host that is a subdomain of an allowlisted wildcard must NOT become
// a dstdomain: Squid's dstdomain tree is global, and ".example.com" plus
// "sub.example.com" anywhere is the "'X' is a subdomain of 'Y'" FATAL. The
// grant host is a dstdom_regex, which lives outside that tree.
func TestRenderWebSocketSubdomainOfWildcardUsesRegex(t *testing.T) {
	out, err := RenderAllowlistWithWebSocket(
		[]string{"*.example.com"},
		[]config.WebSocketGrant{{Host: "sub.example.com", PathPrefix: "/socket"}},
	)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `acl ws1_host dstdom_regex -i ^sub\.example\.com$`) {
		t.Errorf("grant host must be a dstdom_regex:\n%s", out)
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "acl ") && strings.Contains(line, "dstdomain") && strings.Contains(line, "sub.example.com") {
			t.Errorf("grant host must not be a dstdomain (global tree collision): %s", line)
		}
	}
}

// The renderer re-validates shape, so a caller that bypasses the profile
// loader cannot inject a Squid config line through a host/path/subprotocol.
func TestRenderWebSocketRejectsInjection(t *testing.T) {
	cases := []config.WebSocketGrant{
		{Host: "ws.example.com\nhttp_access allow all", PathPrefix: "/"},
		{Host: "ws.example.com", PathPrefix: "/v1 stream"},
		{Host: "ws.example.com", PathPrefix: "/", Subprotocols: []string{"json\n"}},
		{Host: "ws.example.com", Port: 80, PathPrefix: "/"},
		{Host: "*.example.com", PathPrefix: "/"},
	}
	for _, g := range cases {
		if _, err := RenderAllowlistWithWebSocket([]string{"ws.example.com"}, []config.WebSocketGrant{g}); err == nil {
			t.Errorf("grant %+v must be rejected", g)
		}
	}
}

// A bad allowlist entry still fails even when a grant is present: the base
// renderer's error must not be masked by the WebSocket section.
func TestRenderAllowlistWithWebSocketRejectsBadBaseEntry(t *testing.T) {
	if _, err := RenderAllowlistWithWebSocket(
		[]string{"ok.com", "https://bad.example.com"},
		[]config.WebSocketGrant{{Host: "ws.example.com", PathPrefix: "/"}},
	); err == nil {
		t.Error("bad base entry must still fail")
	}
}
