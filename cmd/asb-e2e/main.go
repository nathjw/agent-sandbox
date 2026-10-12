// asb-e2e — the §22 tier-3 harness binary: drives the REAL asb binary
// against the resolved VM runtime (provider.go: ASB_PROVIDER override, else
// the host-OS default — Hyper-V on windows, KVM/libvirt on linux). Run
// elevated / in the libvirt group, with templates already built (vm build) —
// the fixture reuses the shared template cache (~/.asb build-info + ssh
// key) while keeping a per-suite ASB_STATE_ROOT.
//
// Two-root runs (T6b): the harness honors the SAME root envs the asb binary
// under test does — ASB_STATE_ROOT (per-run state root) and ASB_DISK_ROOT
// (per-run disk root: base/, .templates/, clone disks, workspaces/). Without
// them everything stays under the harness-generated single root, exactly as
// on windows. The template cache is split the same way (state side from
// ~/.asb; disk side from the platform default / E2E_TEMPLATE_DISK_CACHE).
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
//	asb-e2e -asb=./bin/asb.exe     # test a specific binary (./bin/asb on Linux)
//
// mount is windows-host-only (the SMB/MPR client; plan §6) and SKIPs with a
// reason everywhere else.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"asb/internal/e2e"
)

func main() {
	opts := e2e.Options{}
	suite := "core"
	for _, a := range os.Args[1:] {
		switch {
		case hasPrefix(a, "-suite="):
			suite = value(a)
			if suite == "full" {
				// §22 names the full sweep -suite=full; the usage text says all
				suite = "all"
			}
		case hasPrefix(a, "-asb="):
			opts.Asb = value(a)
		case hasPrefix(a, "-root="):
			opts.Root = value(a)
		case a == "-keep":
			opts.Keep = true
		case a == "-vv":
			opts.VV = true
		default:
			fmt.Fprintf(os.Stderr, "unknown flag %q\nusage: asb-e2e -suite=core|network|sync|lifecycle|secrets|mount|full|all [-asb <path>] [-root <dir>] [-keep] [-vv]\n       (mount: windows-host-only, SKIPped elsewhere)\n", a)
			os.Exit(2)
		}
	}
	if suite == "all" {
		// §22 order: core first (creates the fixture), lifecycle LAST
		// (order-sensitive: stop/start cycles). ONE harness + ONE fixture is
		// shared: network/sync/secrets/mount run against the retained core
		// fixture (F-11: the old dispatch set suite="core" and fell through —
		// core ran twice and no other suite was reachable).
		os.Exit(runAll(opts))
	}
	if !runOne(opts, suite) {
		os.Exit(1)
	}
}

// runAll chains every suite against ONE retained fixture/state root.
func runAll(opts e2e.Options) int {
	// the root must survive across suites (Teardown removes it on success
	// when it was harness-generated) — pass it explicitly. Honored like the
	// asb binary under test: the -root flag, else ASB_STATE_ROOT, else the
	// harness-generated root.
	root := opts.Root
	if root == "" {
		root = strings.TrimSpace(os.Getenv("ASB_STATE_ROOT"))
	}
	if root == "" {
		r, err := e2e.DefaultRoot()
		if err != nil {
			fmt.Fprintf(os.Stderr, "harness: %v\n", err)
			return 1
		}
		root = r
	}
	opts.Root = root
	// the fixture's disk root rides the SAME two-root resolution the spawned
	// asb children get (Options.DiskRoot > ASB_DISK_ROOT > Root, e2e.New):
	// pin it here so every chained suite lands on the SAME disk side.
	disk := opts.DiskRoot
	if disk == "" {
		disk = strings.TrimSpace(os.Getenv("ASB_DISK_ROOT"))
	}
	opts.DiskRoot = disk
	chain := []string{"core", "network", "sync", "mount", "secrets", "lifecycle", "config"}
	total := 0
	// Reseed the default profile: the config suite (LAST) leaves its test
	// ports.json behind, and a stale `networkAllow` poisons the NEXT sweep's
	// allowlist/DNS render (runs 9-10 lesson: a cfg-e2e.test-only include
	// failed the network suite's github.com assertions). Deleting the file
	// makes firstrun reseed it (never-overwrite only guards EXISTING files).
	if err := os.Remove(filepath.Join(root, "profiles", "default", "ports.json")); err != nil && !os.IsNotExist(err) {
		fmt.Fprintf(os.Stderr, "harness: reseed profile: %v\n", err)
		return 1
	}
	for i, s := range chain {
		// host-bound suites (mount) SKIP with a reason on a non-windows
		// host and ride on: the fixture is shared, later suites still run.
		// The teardown rider is config (the LAST suite, never host-bound),
		// so the fixture pair is always cleaned up.
		if reason := e2e.SuiteSkipReason(s); reason != "" {
			fmt.Fprintf(os.Stderr, "\n%s suite: SKIP (%s)\n", s, reason)
			continue
		}
		opts.Suite = s
		if i > 0 {
			// the root already carries the shared template cache after the
			// first suite — re-copying it OVER the running fixture's parent
			// VHDXs corrupts the clones (VMMS drops them to Unknown). Point
			// the cache at the root itself: wireTemplateCache short-circuits
			// on cache==root (both sides: state and disk).
			opts.SetCacheRoot = root
			if disk != "" {
				opts.SetCacheDiskRoot = disk
			} else {
				opts.SetCacheDiskRoot = root
			}
		}
		h, err := e2e.New(opts)
		if err != nil {
			fmt.Fprintf(os.Stderr, "harness: %v\n", err)
			return 1
		}
		h.Chained = true
		// the fixture is created ONCE (first suite); later suites reuse it
		if s == "core" {
			h.Fixture()
		} else {
			// reuse the core fixture id (state root shared)
			h.FixtureID = coreFixtureID(root)
			if h.FixtureID == "" {
				fmt.Fprintf(os.Stderr, "all: no core fixture found in %s\n", root)
				h.Teardown()
				return 1
			}
		}
		runSuite(h, s)
		fails := len(h.Failures())
		if fails > 0 {
			fmt.Fprintf(os.Stderr, "\n%s suite: %d FAILURES\n", s, fails)
		} else {
			fmt.Fprintf(os.Stderr, "\n%s suite: PASS\n", s)
		}
		total += fails
		// -keep retains everything; otherwise the VM pair + state root are
		// removed ONLY after the last suite (the fixture rides across)
		if s == chain[len(chain)-1] {
			h.Teardown()
		}
	}
	if total > 0 {
		fmt.Fprintf(os.Stderr, "\nall suites: %d FAILURES\n", total)
		return 1
	}
	fmt.Fprintf(os.Stderr, "\nall suites: PASS\n")
	return 0
}

// coreFixtureID finds the asb-e2e-core-* sandbox dir in the shared root.
func coreFixtureID(root string) string {
	entries, err := os.ReadDir(filepath.Join(root, "sandboxes"))
	if err != nil {
		return ""
	}
	// NEWEST state.json wins, MINUS the core suite's throwaway ("-tw") and
	// any stale corpses: the first-match pick resurrected a deleted-VM corpse
	// (run-7 lesson); newest-mtime alone picked the throwaway whose teardown
	// leaves its dir behind (run-8 lesson).
	var best string
	var bestTime time.Time
	for _, e := range entries {
		n := e.Name()
		if len(n) <= len("asb-e2e-core-") || n[:len("asb-e2e-core-")] != "asb-e2e-core-" {
			continue
		}
		if strings.HasSuffix(n, "-tw") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if best == "" || info.ModTime().After(bestTime) {
			best, bestTime = n, info.ModTime()
		}
	}
	return best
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

// suiteNames is the known-suite set (usage + dispatch validation).
var suiteNames = map[string]bool{
	"core": true, "network": true, "sync": true,
	"lifecycle": true, "secrets": true, "mount": true,
	"config": true,
}

// runSuite dispatches one suite's test body.
func runSuite(h *e2e.Harness, suite string) {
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
	case "config":
		runConfig(h)
	}
}

func runOne(opts e2e.Options, suite string) bool {
	// host-bound suites SKIP before any harness/fixture work (exit 0: a
	// skip is not a failure)
	if _, known := suiteNames[suite]; !known {
		fmt.Fprintf(os.Stderr, "unknown suite %q\n", suite)
		return false
	}
	if reason := e2e.SuiteSkipReason(suite); reason != "" {
		fmt.Fprintf(os.Stderr, "%s suite: SKIP (%s)\n", suite, reason)
		return true
	}
	opts.Suite = suite
	h, err := e2e.New(opts)
	if err != nil {
		fmt.Fprintf(os.Stderr, "harness: %v\n", err)
		return false
	}
	defer h.Teardown()
	h.Fixture()
	runSuite(h, suite)
	if fails := h.Failures(); len(fails) > 0 {
		fmt.Fprintf(os.Stderr, "\n%s suite: %d FAILURES\n", suite, len(fails))
		return false
	}
	fmt.Fprintf(os.Stderr, "\n%s suite: PASS\n", suite)
	return true
}
