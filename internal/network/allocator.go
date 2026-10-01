package network

import (
	"fmt"
)

// MinOctet / MaxOctet are the allocation bounds (§constants: N in [2..254];
// .1 is reserved rationale: host-side addressing headroom on the /24).
const (
	MinOctet = 2
	MaxOctet = 254
)

// AllocateOctet scans [2..254] for the first octet not in used (§22: scan
// from state list, bounds, exhaustion error).
func AllocateOctet(used []int) (int, error) {
	usedSet := map[int]bool{}
	for _, u := range used {
		usedSet[u] = true
	}
	for n := MinOctet; n <= MaxOctet; n++ {
		if !usedSet[n] {
			return n, nil
		}
	}
	return 0, fmt.Errorf("no free subnet octet in [%d..%d] — all %d sandboxes' subnets allocated; delete unused sandboxes", MinOctet, MaxOctet, MaxOctet-MinOctet+1)
}
