package cli

import (
	"runtime/debug"
	"strings"
)

// Version returns the CLI version string (§first-run-and-outputs):
// ldflags -X main.version takes precedence; dev builds print 0.0.0-dev
// (+ short commit from VCS build info when present).
var versionOverride string

// SetVersion wires the ldflags-stamped version (called from main).
func SetVersion(v string) { versionOverride = v }

// Version prints "<semver>+<short-commit>" (dev: 0.0.0-dev).
func Version() string {
	v := versionOverride
	if v == "" {
		v = "0.0.0-dev"
	}
	commit := ""
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, s := range info.Settings {
			if s.Key == "vcs.revision" && len(s.Value) >= 7 {
				commit = s.Value[:7]
				break
			}
		}
	}
	if commit != "" && !strings.Contains(v, "+") {
		return v + "+" + commit
	}
	return v
}
