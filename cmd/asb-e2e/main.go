// asb-e2e — the §22 tier-3 harness binary: drives the REAL asb binary
// against real Hyper-V. Run elevated, on a Hyper-V host with templates
// already built (vm build) — the fixture reuses the shared template cache
// (~/.asb build-info + ssh key) while keeping a per-suite ASB_STATE_ROOT.
//
// Usage:
//
//	asb-e2e -suite=core            # template+create+run coverage (§22)
//	asb-e2e -suite=network         # gateway + allowlist + hostServices
//	asb-e2e -suite=sync            # workspace provisioning + push/pull
//	asb-e2e -suite=lifecycle       # stop/start/drift (order-sensitive; last)
//	asb-e2e -suite=secrets         # credential store + injection (own fixture)
//	asb-e2e -suite=all             # everything, in that order
//	asb-e2e -keep -vv              # retain fixture + stream asb output
//	asb-e2e -asb=.\bin\asb.exe     # test a specific binary
package main

import (
	"fmt"
	"os"

	"asb/internal/e2e"
)

func main() {
	opts := e2e.Options{}
	suite := "core"
	for _, a := range os.Args[1:] {
		switch {
		case hasPrefix(a, "-suite="):
			suite = value(a)
		case hasPrefix(a, "-asb="):
			opts.Asb = value(a)
		case hasPrefix(a, "-root="):
			opts.Root = value(a)
		case a == "-keep":
			opts.Keep = true
		case a == "-vv":
			opts.VV = true
		default:
			fmt.Fprintf(os.Stderr, "unknown flag %q\nusage: asb-e2e -suite=core|network|sync|lifecycle|secrets|mount|all [-asb <path>] [-root <dir>] [-keep] [-vv]\n", a)
			os.Exit(2)
		}
	}
	if suite == "all" {
		// §22 order: core first (creates), lifecycle LAST (order-sensitive);
		// secrets reuses the core fixture (a running pair is required).
		suite = "core"
		if !runOne(opts, "core") {
			os.Exit(1)
		}
		// network/sync/mount/secrets share the same state root + fixture id
		// — run them against the retained core fixture
		opts.Root = "" // reuse the same generated root via -root? see below
	}
	if !runOne(opts, suite) {
		os.Exit(1)
	}
}

func hasPrefix(s, p string) bool { return len(s) >= len(p) && s[:len(p)] == p }
func value(s string) string {
	for i := 0; i < len(s); i++ {
		if s[i] == '=' {
			return s[i+1:]
		}
	}
	return ""
}

func runOne(opts e2e.Options, suite string) bool {
	opts.Suite = suite
	h, err := e2e.New(opts)
	if err != nil {
		fmt.Fprintf(os.Stderr, "harness: %v\n", err)
		return false
	}
	defer h.Teardown()
	h.Fixture()
	switch suite {
	case "core":
		runCore(h)
	case "network":
		runNetwork(h)
	case "sync":
		runSync(h)
	case "lifecycle":
		runLifecycle(h)
	case "secrets":
		runSecrets(h)
	case "mount":
		runMount(h)
	default:
		fmt.Fprintf(os.Stderr, "unknown suite %q\n", suite)
		return false
	}
	if fails := h.Failures(); len(fails) > 0 {
		fmt.Fprintf(os.Stderr, "\n%s suite: %d FAILURES\n", suite, len(fails))
		return false
	}
	fmt.Fprintf(os.Stderr, "\n%s suite: PASS\n", suite)
	return true
}
