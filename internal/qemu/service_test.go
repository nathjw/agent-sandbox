package qemu

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"asb/internal/virt"
)

func TestBootNetworks(t *testing.T) {
	s := New(t.TempDir())
	m := machine{VMSpec: virt.VMSpec{
		Name: "build", DiskPath: "a,b.qcow2", SeedISO: "seed.iso",
		NICs: []virt.NICSpec{{Network: "asb-mgmt"}},
	}, Port: 23456}
	args := func(ip string) string { return strings.Join(s.args(m, "uefi", ip), " ") }
	if got := args(""); strings.Contains(got, "restrict=on") || !strings.Contains(got, "file=a,,b.qcow2") || !strings.Contains(got, "readonly=on,file=seed.iso") {
		t.Fatal(got)
	}
	m.Name, m.SeedISO, m.WorkspacePath = "sandbox", "", "workspace.qcow2"
	m.NICs = append(m.NICs, virt.NICSpec{Network: "priv"})
	got := args("")
	if strings.Count(got, "-netdev user,") != 1 || !strings.Contains(got, "hostfwd=tcp:127.0.0.1:23456-:22,restrict=on") ||
		!strings.Contains(got, "file=workspace.qcow2") || !strings.Contains(got, "stream,id=sandbox") || strings.Contains(got, "hubport") {
		t.Fatal(got)
	}
	m.NICs = append(m.NICs, virt.NICSpec{Network: "asb-egress"})
	for _, ip := range []string{"192.168.64.2", "192.168.64.3", "192.168.64.4", "192.168.64.254"} {
		got := args(ip)
		if !strings.Contains(got, "host=192.168.64.1,dns=") || strings.Contains(got, "dns="+ip+" ") ||
			!strings.Contains(got, "stream,id=wan") || !strings.Contains(got, "stream,id=uplink") ||
			strings.Contains(got, "-device virtio-net-pci,netdev=nat,") {
			t.Fatal(got)
		}
	}
}

func TestRetainedWorkspace(t *testing.T) {
	dir := t.TempDir()
	s := New(dir)
	if err := os.Mkdir(s.root, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "workspace")
	m := machine{VMSpec: virt.VMSpec{Name: "sb", WorkspacePath: path}, Port: 2222}
	if err := writeJSON(s.definition(m.Name), m); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("saved"), 0600); err != nil {
		t.Fatal(err)
	}
	s.Run = func(context.Context, ...string) (string, error) {
		t.Fatal("unexpected write to an existing disk")
		return "", nil
	}
	if err := s.EnsureWorkspaceDisk(t.Context(), "sb", path, 1<<30); err != nil {
		t.Fatal(err)
	}
	if err := s.createDisk(t.Context(), path, 1<<30); !os.IsExist(err) {
		t.Fatalf("overwrite attempt: %v", err)
	}
	if port, err := New(dir).SSHPort("sb"); err != nil || port != 2222 {
		t.Fatalf("reopened definition: port %d, err %v", port, err)
	}
}

func TestMonitorInterleavedEvents(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires short Unix socket paths")
	}
	dir, err := os.MkdirTemp("/tmp", "asb-qmp-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	s := New(dir)
	if err := s.prepareDirs(); err != nil {
		t.Fatal(err)
	}
	m := machine{VMSpec: virt.VMSpec{Name: "gw"}}
	if err := writeJSON(s.definition("gw"), m); err != nil {
		t.Fatal(err)
	}
	if st, err := s.GetVMState(t.Context(), "gw"); err != nil || st != virt.StateStopped {
		t.Fatalf("offline state %s, err %v", st, err)
	}
	l, err := net.Listen("unix", s.socket("gw", "qmp"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		c, err := l.Accept()
		if err != nil {
			t.Error(err)
			return
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(3 * time.Second))
		dec := json.NewDecoder(c)
		c.Write([]byte(`{"QMP":{}}`))
		for _, want := range []string{"qmp_capabilities", "query-status"} {
			var req struct{ Execute string }
			if err := dec.Decode(&req); err != nil || req.Execute != want {
				t.Errorf("expected %s, got %v, err %v", want, req, err)
				return
			}
			if want == "qmp_capabilities" {
				c.Write([]byte(`{"return":{}}`))
			} else {
				c.Write([]byte(`{"event":"RESUME"} {"return":{"status":"running"}}`))
			}
		}
	}()
	st, err := s.GetVMState(t.Context(), "gw")
	<-done
	if err != nil || st != virt.StateRunning {
		t.Fatalf("live state %s, err %v", st, err)
	}
}
