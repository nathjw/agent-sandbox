package app

import "testing"

// The push-log redaction predicate must cover every secret-carrying staging
// path (F: /root/.asb-smbpasswd logged the SMB password verbatim because the
// predicate was a bare "secret" filename grep).
func TestRestrictedPushPath(t *testing.T) {
	cases := []struct {
		path string
		want bool
	}{
		{"/root/.asb-smbpasswd", true},
		{"/root/.asb-chpasswd", true},
		{"/root/.asb/secret-include/x", true},
		{"/etc/squid/ssl_cert/asb-ca.pem", true},
		{"/etc/squid/ssl_cert/private.key", true},
		{"/tmp/asb-sync.bundle", true},
		{"/data/.config/workspace/default/agent-home/opencode.json", false},
		{"/data/.config/workspace/default/agent-home/settings.json", false},
		{"/etc/squid/allowlist.candidate", false},
		{"/usr/local/share/ca-certificates/asb-ca.crt", false},
	}
	for _, tc := range cases {
		if got := restrictedPushPath(tc.path); got != tc.want {
			t.Errorf("restrictedPushPath(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}
