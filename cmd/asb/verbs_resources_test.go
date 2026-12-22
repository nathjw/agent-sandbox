package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"asb/internal/contract"
	"asb/internal/guest"
	"asb/internal/state"
	"asb/internal/virt"

	"github.com/gliderlabs/ssh"
)

func TestResourceStorage(t *testing.T) {
	e := testEnv(t)
	e.DiskRoot = t.TempDir()
	withEnv(t, e)
	st := showState("demo")
	st.VMS = nil
	st.WorkspaceDisk.Path = filepath.Join(e.DiskRoot, "custom.vhdx")
	path := filepath.Join(e.SandboxDiskDir(st.ID), "sandbox.vhdx")
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("test"), 0600); err != nil {
		t.Fatal(err)
	}
	// Sparse images can have the same logical length as the configured limit.
	if runtime.GOOS != "windows" {
		if err := os.Truncate(path, 64<<20); err != nil {
			t.Fatal(err)
		}
		if n := allocatedBytes(path); n == nil || *n >= 64<<20 {
			t.Fatal("expected a sparse host file")
		}
	}
	if err := os.WriteFile(st.WorkspaceDisk.Path, bytes.Repeat([]byte{1}, 65536), 0600); err != nil {
		t.Fatal(err)
	}
	if err := state.NewStore(e.SandboxDir(st.ID)).Save(st); err != nil {
		t.Fatal(err)
	}
	view := buildShowView(st.ID, st)
	if a := view.Allocated; a == nil || a.System == nil || *a.System >= st.Config.Sizing.DiskBytes || a.Workspace == nil || *a.Workspace == 0 || a.Gateway != nil {
		t.Fatalf("unexpected allocation: %+v", a)
	}
	var output bytes.Buffer
	e.Console.Out = &output
	if code := handleResourcesRequest(contract.ResourcesRequest{ID: st.ID}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	var r contract.ResourcesResponse
	if err := json.Unmarshal(output.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	if r.ID != st.ID || r.Host == nil || r.Host.Total <= 0 || r.Host.Available > r.Host.Total ||
		r.Allocated.Workspace == nil || *r.Allocated.Workspace != *view.Allocated.Workspace ||
		r.Sandbox.Usage != nil || r.Gateway.Usage != nil {
		t.Fatalf("unexpected usage: %s", output.String())
	}
}

func TestResourceProbe(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux guest probe")
	}
	if _, err := os.Stat("/usr/bin/python3"); err != nil {
		t.Skip("python3 unavailable")
	}
	raw, err := exec.Command("/usr/bin/python3", "-I", "-S", "-c", resourceScript, "gateway").CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, raw)
	}
	u := parseUsage(raw)
	if u == nil || u.Workspace != nil || u.Memory.Total != u.Memory.Used+u.Memory.Available || u.System.Used+u.System.Available > u.System.Total {
		t.Fatalf("invalid guest sample: %s", raw)
	}
}

func TestResourcesOnlyDialRunningVMs(t *testing.T) {
	vm := virt.VMInfo{State: virt.StateStopped, Found: true}
	if r := sampleVM(t.Context(), nil, vm, nil, "sandbox"); r.Error != "" || r.State != "Stopped" || r.Usage != nil {
		t.Fatalf("stopped: %+v", r)
	}
	vm.State = virt.StateRunning
	vm.IPChecked = true
	if r := sampleVM(t.Context(), nil, vm, nil, "sandbox"); r.Error != "Management address unavailable" || r.Usage != nil {
		t.Fatalf("missing address: %+v", r)
	}
}

func TestResourcesOverSSH(t *testing.T) {
	paths, err := guest.EnsureHostKey(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	key, err := guest.LoadHostPrivateKey(paths)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	const data = `{"cpuPercent":33.5,"cpus":4,"load":0.5,"uptimeSeconds":120,"memory":{"total":100,"used":10,"available":90},"system":{"total":100,"used":50,"available":45},"workspace":{"total":120,"used":15,"available":105}}`
	server := ssh.Server{Handler: func(s ssh.Session) {
		if s.User() != "agent" || !strings.Contains(s.RawCommand(), "/usr/bin/python3 -I -S -c") {
			s.Exit(1)
			return
		}
		if strings.HasSuffix(s.RawCommand(), " sandbox") {
			fmt.Fprint(s, data)
		} else {
			fmt.Fprint(s, strings.Repeat(" ", 9000)+data)
		}
	}}
	go server.Serve(listener)
	defer server.Close()
	vm := virt.VMInfo{State: virt.StateRunning, Found: true, IP: listener.Addr().String()}
	if r := sampleVM(t.Context(), nil, vm, key, "sandbox"); r.Usage == nil || r.Usage.Workspace == nil || r.Usage.Workspace.Available != 105 || r.Usage.CPUPercent != 33.5 {
		t.Fatalf("sandbox: %+v", r)
	}
	if r := sampleVM(t.Context(), nil, vm, key, "gateway"); r.Usage != nil || r.Error == "" {
		t.Fatalf("oversized sample: %+v", r)
	}
	for _, raw := range []string{"{}", strings.Replace(data, "33.5", "101", 1), strings.Replace(data, "105", "-1", 1)} {
		if parseUsage([]byte(raw)) != nil {
			t.Errorf("accepted %s", raw)
		}
	}
}
