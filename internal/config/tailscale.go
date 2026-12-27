package config

import (
	"fmt"
	"regexp"
)

const TailscaleControl = "controlplane.tailscale.com"

var derpHost = regexp.MustCompile(`^derp[1-9][0-9]{0,3}[a-z]\.tailscale\.com$`)

// ValidateTailscaleRelays checks both the opt-in and its separate HTTP
// allowlist. A wider parent domain cannot satisfy an exact grant.
func ValidateTailscaleRelays(relays, entries []string) error {
	if len(relays) == 0 {
		return nil
	}
	required := map[string]bool{TailscaleControl + ":443": false}
	for _, name := range relays {
		if !derpHost.MatchString(name) {
			return fmt.Errorf("tailscaleRelays requires exact DERP hostnames, got %q", name)
		}
		entry := name + ":443"
		if _, exists := required[entry]; exists {
			return fmt.Errorf("tailscaleRelays contains duplicate %q", name)
		}
		required[entry] = false
	}
	for _, entry := range entries {
		if entry == "acme-v02.api.letsencrypt.org:443" {
			continue
		}
		if _, ok := required[entry]; !ok {
			return fmt.Errorf("tailscaleRelays does not permit networkAllow entry %q", entry)
		}
		required[entry] = true
	}
	for _, name := range append([]string{TailscaleControl}, relays...) {
		if !required[name+":443"] {
			return fmt.Errorf("tailscaleRelays requires %s:443 in networkAllow", name)
		}
	}
	return nil
}
