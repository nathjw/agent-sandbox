package app

import (
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
)

// runHarnessHomeScript runs the guest script with recording runuser/chown
// stand-ins, so ownership decisions are observable without root.
func runHarnessHomeScript(t *testing.T, home, owner string) []string {
	t.Helper()
	bin := t.TempDir()
	log := filepath.Join(t.TempDir(), "calls.log")
	fakes := map[string]string{
		"runuser": "echo \"runuser $*\" >> \"$ASB_TEST_LOG\"\nwhile [ \"$1\" != -- ]; do shift; done\nshift\nexec \"$@\"\n",
		"chown":   "echo \"chown $*\" >> \"$ASB_TEST_LOG\"\n",
	}
	for name, body := range fakes {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("bash", "-c", harnessHomeScript(home, owner), "harness-home")
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "ASB_TEST_LOG="+log)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("harness home script: %v: %s", err, out)
	}
	if info, err := os.Stat(home); err != nil || !info.IsDir() {
		t.Fatalf("home not created: %v", err)
	}
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

func TestHarnessHomeCreatesParentsAsOwningUser(t *testing.T) {
	me, err := user.Current()
	if err != nil {
		t.Skip(err)
	}
	// The ancestor (a temp dir) belongs to the current user, like /home/agent.
	home := filepath.Join(t.TempDir(), "new parent", ".ao", "host")
	calls := runHarnessHomeScript(t, home, me.Username)
	want := []string{
		"runuser -u " + me.Username + " -- mkdir -p -- " + home,
		"chown " + me.Username + ":" + me.Username + " -- " + home,
	}
	if strings.Join(calls, "\n") != strings.Join(want, "\n") {
		t.Fatalf("calls = %q, want %q", calls, want)
	}
}

func TestHarnessHomeUnderForeignAncestorStaysRootCreated(t *testing.T) {
	// The ancestor belongs to someone other than the harness user, like the
	// root-owned /data/.config: directories are created directly, then only
	// the home is handed over.
	home := filepath.Join(t.TempDir(), "harness", "orchestrator")
	calls := runHarnessHomeScript(t, home, "asb-test-harness-user")
	want := []string{"chown asb-test-harness-user:asb-test-harness-user -- " + home}
	if strings.Join(calls, "\n") != strings.Join(want, "\n") {
		t.Fatalf("calls = %q, want %q", calls, want)
	}
}
