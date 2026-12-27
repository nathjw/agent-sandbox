package gateway

import (
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"asb/internal/config"
)

// RenderHTTPPolicy keeps the existing policy byte-for-byte for profiles
// without relay grants. Each upgrade policy owns the final 101 reply check.
func RenderHTTPPolicy(entries []string, ws []config.WebSocketGrant, relays []string) (string, error) {
	if len(relays) == 0 {
		return RenderAllowlistWithWebSocket(entries, ws)
	}
	if len(ws) != 0 {
		return "", errors.New("tailscaleRelays and webSocketAllow cannot share a gateway")
	}
	if err := config.ValidateTailscaleRelays(relays, entries); err != nil {
		return "", err
	}
	body, err := RenderAllowlist(entries)
	if err != nil {
		return "", err
	}
	names := make([]string, len(relays))
	for i, name := range relays {
		names[i] = "^" + regexp.QuoteMeta(name) + "$"
	}
	sort.Strings(names)
	return body + fmt.Sprintf(`
acl ts_secure proto https
acl ts_port port 443
acl ts_coord dstdom_regex -i ^%s$
acl ts_post method POST
acl ts_ctrl_path urlpath_regex ^/ts2021$
acl ts_ctrl_reply rep_header Upgrade ^tailscale-control-protocol$
acl ts_switch http_status 101
http_upgrade_request_protocols tailscale-control-protocol allow ts_coord ts_secure ts_port ts_post ts_ctrl_path
http_upgrade_request_protocols tailscale-control-protocol deny all
http_reply_access allow ts_switch ts_coord ts_secure ts_port ts_post ts_ctrl_path ts_ctrl_reply

acl ts_relays dstdom_regex -i %s
acl ts_get method GET
acl ts_relay_path urlpath_regex ^/derp$
acl ts_relay_reply rep_header Upgrade ^DERP$
http_upgrade_request_protocols DERP allow ts_relays ts_secure ts_port ts_get ts_relay_path
http_upgrade_request_protocols DERP deny all
http_reply_access allow ts_switch ts_relays ts_secure ts_port ts_get ts_relay_path ts_relay_reply

http_upgrade_request_protocols OTHER deny all
http_reply_access deny ts_switch
http_reply_access allow all
`, regexp.QuoteMeta(config.TailscaleControl), strings.Join(names, " ")), nil
}
