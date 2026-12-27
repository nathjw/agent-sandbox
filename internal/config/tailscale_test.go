package config

import (
	"slices"
	"strings"
	"testing"
)

func TestPublisherProfile(t *testing.T) {
	const ports = `{"networkAllow":{"service":["controlplane.tailscale.com:443","derp2b.tailscale.com:443","derp1a.tailscale.com:443","acme-v02.api.letsencrypt.org:443"]},"tailscaleRelays":["derp2b.tailscale.com","derp1a.tailscale.com"]}`
	root := t.TempDir()
	writeProfile(t, root, "publisher", ports, "")
	p, err := Load(root, "publisher")
	if err != nil || !slices.Equal(p.TailscaleRelays, []string{"derp1a.tailscale.com", "derp2b.tailscale.com"}) {
		t.Fatalf("publisher: %+v, %v", p, err)
	}
	for _, tc := range []struct{ from, to, manifest string }{
		{"derp1a.tailscale.com:443", "*.tailscale.com:443", ""},
		{"derp1a.tailscale.com:443", "derp1a.tailscale.com", ""},
		{"controlplane.tailscale.com:443", "controlplane.tailscale.com:80", ""},
		{"acme-v02.api.letsencrypt.org:443", "other.example:443", ""},
		{"derp2b.tailscale.com", "derp1a.tailscale.com", ""},
		{"derp2b.tailscale.com", "derp2-all.tailscale.com", ""},
		{"derp2b.tailscale.com", "derp2b.tailscale.com.evil", ""},
		{`"networkAllow"`, `"hostServices":[{"name":"test","port":8080}],"networkAllow"`, ""},
		{"", "", `{"injectGitCredentials":true}`},
		{"", "", `{"globalAgents":{"cli":"default"}}`},
	} {
		writeProfile(t, root, "bad", strings.ReplaceAll(ports, tc.from, tc.to), tc.manifest)
		if _, err := Load(root, "bad"); err == nil || !strings.Contains(err.Error(), "tailscaleRelays") {
			t.Errorf("%+v: got %v", tc, err)
		}
	}
}
