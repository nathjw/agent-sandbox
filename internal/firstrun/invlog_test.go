package firstrun

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInvLogWritesAndCloses(t *testing.T) {
	root := t.TempDir()
	l := OpenInvLog(root, "vm-run")
	if l == nil {
		t.Fatal("nil log")
	}
	l.Line("powershell_argv=%s", "hyperv/create-vm.ps1 x 2")
	l.Close(0)
	l.Close(1) // idempotent
	name := l.f.Name()
	raw, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	if !strings.Contains(s, "verb=vm-run") || !strings.Contains(s, "powershell_argv=") || !strings.Contains(s, "exit=0 duration=") {
		t.Errorf("log body incomplete:\n%s", s)
	}
	// exit=1 NOT written (first Close wins)
	if strings.Contains(s, "exit=1") {
		t.Errorf("double close overwrote exit:\n%s", s)
	}
	// naming: <stamp>-<verb>.log
	if !strings.Contains(filepath.Base(name), "-vm-run.log") {
		t.Errorf("name = %s", name)
	}
}

func TestInvLogNilSafe(t *testing.T) {
	var l *InvLog
	l.Line("x") // no panic
	l.Close(0)  // no panic
}

func TestSanitizeVerb(t *testing.T) {
	if got := sanitizeVerb("vm/run:x"); got != "vm_run_x" {
		t.Errorf("sanitizeVerb = %q", got)
	}
	if sanitizeVerb("") != "asb" {
		t.Errorf("empty verb: %q", sanitizeVerb(""))
	}
}
