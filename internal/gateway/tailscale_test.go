package gateway

import (
	"strings"
	"testing"

	"asb/internal/config"
)

func TestTailscaleHTTPPolicy(t *testing.T) {
	entries := []string{"derp2b.tailscale.com:443", "derp1a.tailscale.com:443", "controlplane.tailscale.com:443"}
	relays := []string{"derp2b.tailscale.com", "derp1a.tailscale.com"}
	plain, err := RenderAllowlist(entries)
	if err != nil {
		t.Fatal(err)
	}
	off, err := RenderHTTPPolicy(entries, nil, nil)
	if err != nil || off != plain {
		t.Fatal("plain policy changed without opt-in")
	}
	body, err := RenderHTTPPolicy(entries, nil, relays)
	if err != nil || !strings.HasPrefix(body, plain) {
		t.Fatalf("underlying HTTP policy changed: %v", err)
	}
	reversed, err := RenderHTTPPolicy(entries, nil, []string{relays[1], relays[0]})
	if err != nil || reversed != body {
		t.Fatal("order changes the policy hash")
	}
	for _, rule := range []string{
		`acl ts_coord dstdom_regex -i ^controlplane\.tailscale\.com$`,
		`acl ts_relays dstdom_regex -i ^derp1a\.tailscale\.com$ ^derp2b\.tailscale\.com$`,
		"acl ts_secure proto https", "acl ts_port port 443", "acl ts_post method POST", "acl ts_get method GET",
		"acl ts_ctrl_path urlpath_regex ^/ts2021$", "acl ts_relay_path urlpath_regex ^/derp$",
		"http_upgrade_request_protocols tailscale-control-protocol allow ts_coord ts_secure ts_port ts_post ts_ctrl_path",
		"http_upgrade_request_protocols DERP allow ts_relays ts_secure ts_port ts_get ts_relay_path",
		"http_reply_access allow ts_switch ts_coord ts_secure ts_port ts_post ts_ctrl_path ts_ctrl_reply",
		"http_reply_access allow ts_switch ts_relays ts_secure ts_port ts_get ts_relay_path ts_relay_reply",
		"http_upgrade_request_protocols OTHER deny all\nhttp_reply_access deny ts_switch\nhttp_reply_access allow all",
	} {
		if !strings.Contains(body, "\n"+rule+"\n") {
			t.Errorf("missing %q", rule)
		}
	}
	if _, err := RenderHTTPPolicy(entries, []config.WebSocketGrant{{}}, relays); err == nil {
		t.Fatal("accepted competing upgrade grants")
	}
	for _, invalid := range [][]string{relays[:1], {"derp2b.tailscale.com\nhttp_access allow all"}, {"*.tailscale.com"}} {
		if _, err := RenderHTTPPolicy(entries, nil, invalid); err == nil {
			t.Fatalf("accepted %q", invalid)
		}
	}
}
