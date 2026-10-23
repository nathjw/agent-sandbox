package app

import "strings"

// agentInstallHealthScript composes the install+health shell script for ONE
// agent exec.
//
// BRACE GROUPS, not subshells. `({ cmd; } || exit 41)` runs the sentinel inside
// a SUBSHELL: `exit 41` terminates only that subshell, the health line still
// runs, and its `exit 42` OVERWRITES 41 — so an install failure was always
// reported as "failed its health check". That is precisely how the opencode
// postinstall failure surfaced (`npm error` text, then the generic health
// message). `{ cmd; } || exit 41` runs in the current shell, so the sentinel
// stops the script and remains the reported status.
//
// install may be "" (health-only agent): the sentinel is then unused.
func agentInstallHealthScript(proxyPrefix, install, health string) string {
	parts := make([]string, 0, 2)
	if install != "" {
		parts = append(parts, "{ "+proxyPrefix+" "+install+"; } || exit 41")
	}
	parts = append(parts, "{ "+proxyPrefix+" "+health+"; } || exit 42")
	return strings.Join(parts, "\n")
}

// firstLine is the first non-empty line of a captured stderr blob (agent
// installers echo a lot; a retry log line needs the gist, not the transcript).
func firstLine(s string) string {
	for _, line := range strings.Split(s, "\n") {
		if t := strings.TrimSpace(line); t != "" {
			return t
		}
	}
	return ""
}
