package firstrun

import (
	"strings"
	"testing"
)

// TestDockerBlobCDNHostIsSeeded pins the Docker blob CDN host.
//
// Docker's registry answers a blob GET with a 307 whose Location is
// production.cloudfront.docker.com (verified 2026-10-23: the redirect target
// for library/alpine layer sha256:25f1d6b1... was
// https://production.cloudfront.docker.com/registry-v2/...). That host is what
// Docker's own enterprise allowlist documents for Pull/Push.
//
// The seed previously carried "production.cloudflare.docker.com" — a
// one-character typo that resolves (Cloudflare serves it) but is NOT the
// redirect target, so `docker pull` authenticated, fetched the manifest, and
// then failed on the first layer with a 403. The symptom looked like a
// registry failure rather than a firewall gap, which is exactly the kind of
// silent breakage a test should pin.
func TestDockerBlobCDNHostIsSeeded(t *testing.T) {
	if !strings.Contains(SeededPortsJSON(), `"production.cloudfront.docker.com"`) {
		t.Fatal("seed allowlist is missing production.cloudfront.docker.com — docker pull will 403 on the first blob")
	}
}

// TestDockerGroupCarriesRegistryAndCDN pins the rest of the pull path: the
// token service, the registry, and the CDN all have to be reachable, or the
// failure just moves one step earlier.
func TestDockerGroupCarriesRegistryAndCDN(t *testing.T) {
	body := SeededPortsJSON()
	for _, host := range []string{
		"auth.docker.io",
		"registry-1.docker.io",
		"production.cloudfront.docker.com",
		"download.docker.com",
		"ghcr.io",
	} {
		if !strings.Contains(body, `"`+host+`"`) {
			t.Errorf("seed allowlist is missing %q", host)
		}
	}
}
