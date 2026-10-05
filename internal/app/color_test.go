package app

import (
	"strings"
	"testing"
)

// F-17: anchored field matching (field 4 = verdict/status in the asbnohdr
// layout) — a duration or size containing " 30"/" 200" must NOT colour.
func TestColorAccessLineAnchored(t *testing.T) {
	green := "1697779200.123 10.42.5.10 TCP_TUNNEL/200 5124 CONNECT api.anthropic.com:443 -"
	red := "1697779200.123 10.42.5.10 TCP_DENIED/403 0 CONNECT probe.invalid:443 -"
	if got := ColorAccessLine(green, true); !strings.Contains(got, "\x1b[32m") {
		t.Errorf("200 not green: %q", got)
	}
	if got := ColorAccessLine(red, true); !strings.Contains(got, "BLOCKED") {
		t.Errorf("403 not BLOCKED: %q", got)
	}
	// a size/duration that contains 30/200 must NOT trigger colouring
	plain := "1697779200.123 10.42.5.10 TCP_MISS/000 30 CONNECT x -"
	if got := ColorAccessLine(plain, true); got != plain {
		t.Errorf("loose match coloured a non-2xx/3xx: %q", got)
	}
	if got := ColorAccessLine(green, false); got != green {
		t.Errorf("color=false must pass through: %q", got)
	}
}
