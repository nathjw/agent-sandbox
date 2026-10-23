package app

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestAgentInstallScriptUsesBraceGroups pins the shell shape.
//
// `({ cmd; } || exit 41)` is a SUBSHELL: `exit 41` kills only the subshell, the
// health line still runs, and its `exit 42` overwrites the status — so an
// install failure is misreported as a health-check failure. The fix is brace
// groups (`{ cmd; } || exit N`), which run in the current shell. This test
// asserts no subshell form can come back.
func TestAgentInstallScriptUsesBraceGroups(t *testing.T) {
	script := agentInstallHealthScript("env X=y", "install-cmd", "health-cmd")
	if strings.Contains(script, "({") {
		t.Fatalf("script uses a SUBSHELL wrapper (the sentinel is swallowed):\n%s", script)
	}
	if !strings.Contains(script, "{ env X=y install-cmd; } || exit 41") {
		t.Errorf("install line not in brace-group form:\n%s", script)
	}
	if !strings.Contains(script, "{ env X=y health-cmd; } || exit 42") {
		t.Errorf("health line not in brace-group form:\n%s", script)
	}
}

// TestAgentInstallScriptHealthOnly pins the ""-install case: no 41 line, just
// the health sentinel (a health-only agent such as one already on PATH).
func TestAgentInstallScriptHealthOnly(t *testing.T) {
	script := agentInstallHealthScript("env X=y", "", "health-cmd")
	if strings.Contains(script, "exit 41") {
		t.Errorf("health-only script must not carry the install sentinel:\n%s", script)
	}
	if !strings.Contains(script, "exit 42") {
		t.Errorf("health-only script must carry the health sentinel:\n%s", script)
	}
}

// TestAgentInstallScriptSemantics EXECUTES the generated script and asserts the
// reported status. This is the assertion that would have caught the original
// bug: with the subshell form, an install failure reports 42 (health), not 41
// (install).
func TestAgentInstallScriptSemantics(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}
	for _, tc := range []struct {
		name     string
		install  string
		health   string
		wantCode int
	}{
		{"both succeed", "true", "true", 0},
		{"install fails (must NOT be masked by health)", "false", "false", 41},
		{"install fails, health would pass", "false", "true", 41},
		{"install succeeds, health fails", "true", "false", 42},
		{"health only fails", "", "false", 42},
	} {
		t.Run(tc.name, func(t *testing.T) {
			script := agentInstallHealthScript("env", tc.install, tc.health)
			dir := t.TempDir()
			path := filepath.Join(dir, "run.sh")
			if err := os.WriteFile(path, []byte(script+"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("bash", path)
			err := cmd.Run()
			got := 0
			if ee, ok := err.(*exec.ExitError); ok {
				got = ee.ExitCode()
			} else if err != nil {
				t.Fatalf("run script: %v", err)
			}
			if got != tc.wantCode {
				t.Errorf("exit code = %d, want %d\nscript:\n%s", got, tc.wantCode, script)
			}
		})
	}
}
