package main

import (
	"bytes"
	"context"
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
	vms := &state.VMS{Sandbox: state.VMRef{Name: "sb"}, Gateway: state.VMRef{Name: "gw"}}
	provider := resourceProvider{facts: map[string]virt.VMInfo{
		"sb": {State: virt.StateStopped, Found: true},
		"gw": {State: virt.StateRunning, Found: true, IPChecked: true},
	}}
	sb, gw := samplePair(t.Context(), provider, vms, nil)
	if sb.Error != "" || sb.State != "Stopped" || sb.Usage != nil {
		t.Fatalf("stopped: %+v", sb)
	}
	if gw.Error != "Management address unavailable" || gw.Usage != nil {
		t.Fatalf("missing address: %+v", gw)
	}
}

type resourceProvider struct {
	virt.Provider
	address string
	facts   map[string]virt.VMInfo
}

func (p resourceProvider) SnapshotVMs(ctx context.Context, names []string) (map[string]virt.VMInfo, error) {
	if p.facts == nil {
		return nil, fmt.Errorf("invalid gateway monitor reply")
	}
	return p.facts, nil
}

func (p resourceProvider) GetVMState(ctx context.Context, name string) (virt.VMState, error) {
	if _, ok := ctx.Deadline(); !ok || name != "sb" || p.facts != nil {
		return virt.StateUnknown, fmt.Errorf("cannot query %s", name)
	}
	return virt.StateRunning, nil
}

func (p resourceProvider) GetVMIP(ctx context.Context, name string) (string, error) {
	if _, ok := ctx.Deadline(); !ok || name != "sb" || p.facts != nil {
		return "", fmt.Errorf("cannot resolve %s", name)
	}
	return p.address, nil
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
	vms := &state.VMS{Sandbox: state.VMRef{Name: "sb"}, Gateway: state.VMRef{Name: "gw"}}
	provider := resourceProvider{address: listener.Addr().String()}
	t.Run("failed pair lookup", func(t *testing.T) {
		sb, gw := samplePair(t.Context(), provider, vms, key)
		if sb.Usage == nil || sb.Usage.CPUPercent != 33.5 || sb.State != "Running" || gw.Usage != nil || gw.Error != "VM state unavailable" {
			t.Fatalf("sandbox: %+v, gateway: %+v", sb, gw)
		}
	})
	t.Run("successful pair lookup", func(t *testing.T) {
		vm := virt.VMInfo{State: virt.StateRunning, Found: true, IP: provider.address}
		provider.facts = map[string]virt.VMInfo{"sb": vm, "gw": vm}
		sb, gw := samplePair(t.Context(), provider, vms, key)
		if sb.Usage == nil || sb.Usage.Workspace == nil || sb.Usage.Workspace.Available != 105 || sb.Usage.CPUPercent != 33.5 {
			t.Fatalf("sandbox: %+v", sb)
		}
		if gw.Usage != nil || gw.Error != "Could not read usage over SSH" {
			t.Fatalf("oversized sample: %+v", gw)
		}
	})
	for _, raw := range []string{"{}", strings.Replace(data, "33.5", "101", 1), strings.Replace(data, "105", "-1", 1)} {
		if parseUsage([]byte(raw)) != nil {
			t.Errorf("accepted %s", raw)
		}
	}
}
