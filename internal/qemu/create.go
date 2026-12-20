package qemu

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"asb/internal/virt"
)

// macFor also lets the host pin both peer identities before either VM boots.
func macFor(name, network string) string {
	h := sha256.Sum256([]byte(name + "\x00" + network))
	return fmt.Sprintf("52:54:%02x:%02x:%02x:%02x", h[0], h[1], h[2], h[3])
}

func (s *Service) CreateVM(ctx context.Context, spec virt.VMSpec) error {
	if spec.NestedVirt {
		return errors.New("nested virtualization is unavailable with QEMU on macOS")
	}
	if spec.Name == "" || spec.CPUs < 1 || spec.MemoryBytes <= 0 || spec.MemoryBytes%(1<<20) != 0 {
		return errors.New("expected a VM name, positive CPUs and whole MiB of memory")
	}
	if err := s.prepareDirs(); err != nil {
		return err
	}
	if spec.SeedISO != "" {
		spec.NICs = []virt.NICSpec{{Network: s.MgmtNetworkName()}}
	}
	if len(spec.NICs) < 1 || len(spec.NICs) > 3 || spec.NICs[0].Network != s.MgmtNetworkName() {
		return errors.New("invalid VM network layout")
	}
	for i, n := range spec.NICs {
		if n.MAC == "" {
			spec.NICs[i].MAC = macFor(spec.Name, n.Network)
		}
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	m := machine{VMSpec: spec, Port: listener.Addr().(*net.TCPAddr).Port}
	listener.Close()
	path := s.definition(m.Name)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return fmt.Errorf("reserve VM %s: %w", m.Name, err)
	}
	f.Close()
	if err := writeJSON(path, m); err != nil {
		os.Remove(path)
		return err
	}
	complete := false
	defer func() {
		if !complete {
			os.Remove(path)
		}
	}()
	info, err := s.DiskInfo(ctx, spec.SourceDisk)
	if err != nil {
		return err
	}
	parent, ok := info[spec.SourceDisk]
	if !ok || spec.SourceDiskSize < parent.VirtualSize {
		return fmt.Errorf("missing parent or clone smaller than %s", spec.SourceDisk)
	}
	if err := s.createDisk(ctx, spec.DiskPath, spec.SourceDiskSize, "-F", "qcow2", "-b", spec.SourceDisk); err != nil {
		return err
	}
	if m.WorkspacePath != "" {
		if err := s.EnsureWorkspaceDisk(ctx, m.Name, m.WorkspacePath, m.WorkspaceBytes); err != nil {
			os.Remove(m.DiskPath)
			return err
		}
	}
	if err := s.StartVM(ctx, m.Name); err != nil {
		if stopErr := s.stop(context.Background(), m.Name, 0); stopErr != nil {
			complete = true
			return errors.Join(err, stopErr)
		}
		os.Remove(m.DiskPath)
		return err
	}
	complete = true
	return nil
}

func (s *Service) createDisk(ctx context.Context, path string, size int64, opts ...string) error {
	// qemu-img create overwrites files, including a retained workspace.
	f, err := os.OpenFile(path, os.O_EXCL|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	f.Close()
	args := append([]string{"create", "-f", "qcow2"}, opts...)
	if _, err := s.Run(ctx, append(args, path, strconv.FormatInt(size, 10))...); err != nil {
		os.Remove(path)
		return err
	}
	return nil
}

func (s *Service) EnsureWorkspaceDisk(ctx context.Context, name, path string, size int64) error {
	m, err := s.load(name)
	if err != nil {
		return err
	}
	if m.WorkspacePath != path {
		return errors.New("workspace must be declared when creating the VM")
	}
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return s.createDisk(ctx, path, size)
	} else {
		return err
	}
}

func (s *Service) ApplySizing(ctx context.Context, name string, cpus, memory int64, disk string, size int64) error {
	m, err := s.load(name)
	if err != nil {
		return err
	}
	state, err := s.GetVMState(ctx, name)
	if err != nil {
		return err
	}
	if state != virt.StateStopped || memory <= 0 || memory%(1<<20) != 0 || cpus < 1 {
		return errors.New("sizing requires a stopped VM, positive CPUs and whole MiB of memory")
	}
	if err := s.ResizeDisk(ctx, disk, size); err != nil {
		return err
	}
	m.CPUs, m.MemoryBytes = cpus, memory
	return writeJSON(s.definition(name), m)
}

// QEMU key/value options escape a literal comma by doubling it.
func escape(path string) string { return strings.ReplaceAll(path, ",", ",,") }

func (s *Service) args(m machine, bios, egressIP string) []string {
	args := []string{
		"-machine", "virt", "-accel", "hvf", "-cpu", "host",
		"-smp", fmt.Sprint(m.CPUs), "-m", fmt.Sprint(m.MemoryBytes >> 20),
		"-nodefaults", "-display", "none", "-bios", bios,
		"-serial", "file:" + escape(s.socket(m.Name, "log")),
		"-qmp", "unix:" + escape(s.socket(m.Name, "qmp")) + ",server=on,wait=off",
		"-daemonize", "-drive", "if=virtio,format=qcow2,file=" + escape(m.DiskPath),
	}
	if m.WorkspacePath != "" {
		args = append(args, "-drive", "if=virtio,format=qcow2,file="+escape(m.WorkspacePath))
	}
	mgmt := "user,id=mgmt,ipv6=off,hostfwd=tcp:127.0.0.1:" + strconv.Itoa(m.Port) + "-:22"
	if m.SeedISO != "" {
		args = append(args, "-drive", "if=virtio,format=raw,readonly=on,file="+escape(m.SeedISO))
	} else {
		mgmt += ",restrict=on"
	}
	args = append(args, "-netdev", mgmt, "-device", "virtio-net-pci,netdev=mgmt,mac="+m.NICs[0].MAC)
	if len(m.NICs) > 1 {
		args = append(args, s.networkArgs(m, egressIP)...)
	}
	return args
}

func (s *Service) StartVM(ctx context.Context, name string) error {
	m, err := s.load(name)
	if err != nil {
		return err
	}
	st, err := s.GetVMState(ctx, name)
	if err != nil {
		return err
	}
	if st == virt.StateRunning {
		return nil
	}
	if st != virt.StateStopped {
		return fmt.Errorf("cannot start %s in state %s", name, st)
	}
	bios, err := firmware()
	if err != nil {
		return err
	}
	budget := m.StartTimeout
	if budget <= 0 {
		budget = 300 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	if err := s.prepareDirs(); err != nil {
		return err
	}
	var egressIP string
	if len(m.NICs) == 3 {
		spec, err := s.policy(m.NICs[1].Network)
		if err != nil {
			return err
		}
		if spec.GatewayVM != m.Name || spec.EgressNetwork != m.NICs[2].Network {
			return errors.New("gateway does not match saved network policy")
		}
		egressIP = spec.GatewayEgressIP
	}
	cmd := exec.CommandContext(ctx, "qemu-system-aarch64", s.args(m, bios, egressIP)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("start %s: %w: %s", name, err, out)
	}
	if len(m.NICs) == 3 {
		if err := s.startNetwork(ctx, m.NICs[1].Network); err != nil {
			_ = s.stop(context.Background(), name, 0)
			return err
		}
	}
	for {
		st, err = s.GetVMState(ctx, name)
		if err == nil && st == virt.StateRunning {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("start %s: %w", name, ctx.Err())
		case <-time.After(150 * time.Millisecond):
		}
	}
}
