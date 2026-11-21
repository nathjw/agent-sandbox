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
		{"/data/.config/harness/dsh/.env", true}, // harness seed credentials
		{"/data/.config/harness/dsh/profiles/web/.env.local", true},
		{"/data/.config/harness/dsh/web.log", false}, // log text, not a secret file
		{"/data/.config/workspace/default/agent-home/opencode.json", false},
		{"/data/.config/workspace/default/agent-home/settings.json", false},
		// Global CLI config seeds carry provider credentials.
		{"/home/agent/.claude/settings.json", true},
		{"/home/agent/.config/opencode/opencode.json", true},
		{"/home/agent/.codex/AGENTS.md", true},
		{"/etc/squid/allowlist.candidate", false},
		{"/usr/local/share/ca-certificates/asb-ca.crt", false},
	}
	for _, tc := range cases {
		if got := restrictedPushPath(tc.path); got != tc.want {
			t.Errorf("restrictedPushPath(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}
