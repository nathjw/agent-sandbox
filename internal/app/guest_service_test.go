package app

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"asb/internal/harnesses"
	"asb/internal/state"
)

func TestGuestServiceInstallError(t *testing.T) {
	err := guestServiceError("open ao-host.service", 2, "unsupported guest\n", nil)
	if err.Error() != "open ao-host.service (exit 2): unsupported guest" {
		t.Fatal(err)
	}
}

func TestGuestServiceOwnsStableInstallAndRecreation(t *testing.T) {
	legacy := state.HarnessBundle{Current: "/old/release", Release: &state.HarnessRelease{Tag: "v1.2.3"}, UpdateMode: "asb"}
	for _, old := range []state.HarnessBundle{{}, legacy} {
		if !useGuestService(old, LoadOptions{ForceInstall: true}) {
			t.Fatal("host receipt selected for stable launch")
		}
		for _, opts := range []LoadOptions{{BundlePath: "local"}, {Rollback: true}, {resume: true}} {
			if useGuestService(old, opts) {
				t.Fatal("local deployment treated as stable")
			}
		}
	}
	if useGuestService(state.HarnessBundle{Current: "/local"}, LoadOptions{}) {
		t.Fatal("local pin replaced")
	}
	if runtime.GOOS == "windows" {
		t.Skip("guest shell")
	}
	home := t.TempDir()
	m := &harnesses.Manifest{Home: home, Install: "echo bootstrap"}
	if err := os.WriteFile(filepath.Join(home, "python3"), []byte("#!/bin/sh\necho \"$@\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", home+":"+os.Getenv("PATH"))
	run := func() string {
		out, err := exec.Command("bash", "-c", guestServiceStart(m)).CombinedOutput()
		if err != nil {
			t.Fatal(err, string(out))
		}
		return strings.TrimSpace(string(out))
	}
	if got := run(); got != "bootstrap" {
		t.Fatal(got)
	}
	if err := os.WriteFile(homeService(m), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if got := run(); got != "-I "+home+"/current/resources/install/install-daemon.py --restore-sandbox" {
		t.Fatal(got)
	}
}

func TestGuestServiceRetiresJournalOnlyOutsideSwitch(t *testing.T) {
	r := RunFlow{Env: &Env{StateRoot: t.TempDir()}}
	path := filepath.Join(r.Env.SandboxDir("dev"), "orchestrator-updates.json")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{`{"Transaction":"pending"}`, `{`, `{"Registered":false}`} {
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		err := r.retireDaemonSchedule(t.Context(), "dev")
		_, stat := os.Stat(path)
		if (err == nil) != (raw == `{"Registered":false}`) || (err == nil) != os.IsNotExist(stat) {
			t.Fatal(raw, err, stat)
		}
	}
}

func TestGuestManagedDaemonIsExcludedFromSoftwareUpdates(t *testing.T) {
	st := &state.State{Harnesses: map[string]string{orchestrator: "vm"}}
	targets, err := softwareTargets(t.TempDir(), st, SoftwareSelection{})
	if err != nil || len(targets) != 0 {
		t.Fatal(targets, err)
	}
	if _, err := softwareTargets(t.TempDir(), st, SoftwareSelection{Harness: orchestrator}); err == nil {
		t.Fatal("unexpected host update")
	}
}
