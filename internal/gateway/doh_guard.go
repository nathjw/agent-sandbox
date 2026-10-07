package gateway

import (
	"fmt"
	"strings"

	"asb/internal/config"
)

// dohDotProviders are the well-known DNS-over-HTTPS / DNS-over-TLS resolver
// hostnames (§gateway DNS gate). A DoH domain on the HTTP allowlist — or in
// the DNS render — hands the arbitrary-resolution channel back over TLS:
// from the MITM enforcer's seat a DoH flow is indistinguishable from any
// other allowed HTTPS session except by SNI, and the inner protocol escapes
// dnsmasq entirely. The seed allowlist (§13) must never carry these, and the
// renderer fails loudly if an operator adds one.
var dohDotProviders = map[string]bool{
	// Cloudflare
	"cloudflare-dns.com": true, "mozilla.cloudflare-dns.com": true, "one.one.one.one": true,
	// Google
	"dns.google": true, "dns.google.com": true, "dot.google": true,
	// Quad9
	"dns.quad9.net": true,
	// Quad101 / Trend (TW)
	"dns.twnic.tw": true,
	// AdGuard
	"dns.adguard.com": true, "dns.adguard-dns.com": true,
	// OpenDNS
	"doh.opendns.com": true,
	// NextDNS
	"dns.nextdns.io": true,
	// ControlD
	"freedns.controld.com": true,
	// Mullvad
	"dns.mullvad.net": true,
	// dnscrypt.uk etc. (keep the list to mainstream defaults; the seed never
	// needs any of them — gateway-side resolution is the asb answer to DoH)
	"dns.dnscrypt.uk": true,
}

// validateNoDohDoT rejects allowlist entries that name a DoH/DoT provider.
// Entries are matched on the entry's host (wildcards on these providers are
// rejected too — *.cloudflare-dns.com has no legitimate toolchain use).
func validateNoDohDoT(entries []string) error {
	var bad []string
	for _, e := range entries {
		a, err := config.ParseAllowEntry(e)
		if err != nil {
			continue // shape errors are reported by the real renderers
		}
		host := strings.ToLower(a.Host)
		if dohDotProviders[host] {
			bad = append(bad, e)
			continue
		}
		if a.Wild {
			for p := range dohDotProviders {
				if strings.HasSuffix("."+p, "."+host) || p == host {
					bad = append(bad, e)
					break
				}
			}
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("DoH/DoT provider domains are never allowlisted (they re-open the arbitrary-resolution channel over HTTPS; resolve gateway-side instead): %s",
			strings.Join(bad, ", "))
	}
	return nil
}
