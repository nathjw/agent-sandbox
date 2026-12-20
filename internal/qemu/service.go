// Package qemu runs ARM64 Linux guests under Apple's Hypervisor framework.
// Definitions survive a host reboot. Only a live QMP monitor proves a VM is up.
package qemu

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"asb/internal/qcow2"
	"asb/internal/virt"
)

type Service struct {
	qcow2.Store
	root       string
	runtimeDir string
}

type machine struct {
	virt.VMSpec
	Port int
}

func New(root string) *Service {
	s := &Service{root: filepath.Join(root, "qemu")}
	s.runtimeDir = s.root
	if len(s.root) > 67 || strings.Contains(s.root, ",") {
		// Darwin limits Unix socket addresses to 103 bytes. Keep definitions in
		// the requested root and only move transient sockets to a short path.
		if home, err := os.UserHomeDir(); err == nil {
			key := sha256.Sum256([]byte(s.root))
			s.runtimeDir = filepath.Join(home, ".asb", "run", fmt.Sprintf("%x", key[:8]))
		}
	}
	s.Store.Run = func(ctx context.Context, args ...string) (string, error) {
		out, err := exec.CommandContext(ctx, "qemu-img", args...).CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("qemu-img %s: %w: %s", args[0], err, out)
		}
		return string(out), nil
	}
	return s
}

func (*Service) ID() string                                        { return "qemu" }
func (*Service) GuestAgentPackage() string                         { return "" }
func (*Service) DNSDomain() string                                 { return "" }
func (*Service) MgmtNetworkName() string                           { return "asb-mgmt" }
func (*Service) PrivateNetworkName(id string) string               { return "asb-priv-" + id }
func (*Service) NestedVirtSupported(context.Context) (bool, error) { return false, nil }

func firmware() (string, error) {
	exe, err := exec.LookPath("qemu-system-aarch64")
	if err != nil {
		return "", fmt.Errorf("install QEMU with brew install qemu: %w", err)
	}
	exe, err = filepath.EvalSymlinks(exe)
	if err != nil {
		return "", err
	}
	path := filepath.Join(filepath.Dir(exe), "../share/qemu/edk2-aarch64-code.fd")
	_, err = os.Stat(path)
	return path, err
}

func (s *Service) Probe(ctx context.Context) error {
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" {
		return errors.New("QEMU requires a native Apple Silicon macOS build")
	}
	if _, err := firmware(); err != nil {
		return err
	}
	if _, err := exec.LookPath("qemu-img"); err != nil {
		return err
	}
	out, err := exec.CommandContext(ctx, "sysctl", "-n", "kern.hv_support").Output()
	if err != nil || strings.TrimSpace(string(out)) != "1" {
		return errors.New("hardware virtualization is unavailable (kern.hv_support)")
	}
	return s.prepareDirs()
}

// Keep socket names short even when the state root is deeply nested.
func (s *Service) socket(name, kind string) string {
	sum := sha256.Sum256([]byte(name))
	dir := s.runtimeDir
	if kind == "json" || kind == "policy" || kind == "log" {
		dir = s.root
	}
	return filepath.Join(dir, fmt.Sprintf("%x.%s", sum[:10], kind))
}

func (s *Service) definition(name string) string { return s.socket(name, "json") }
func writeJSON(path string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".write-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if closeErr := f.Close(); err != nil {
		return err
	} else if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}

func readJSON(path string, v any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, v)
}

func (s *Service) load(name string) (machine, error) {
	var m machine
	err := readJSON(s.definition(name), &m)
	if err == nil && m.Name != name {
		err = fmt.Errorf("mismatched VM definition for %q", name)
	}
	return m, err
}

func (s *Service) VMExists(_ context.Context, name string) (bool, error) {
	_, err := s.load(name)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func (s *Service) ListVMs(_ context.Context, prefix string) ([]string, error) {
	entries, err := os.ReadDir(s.root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		var m machine
		if err := readJSON(filepath.Join(s.root, e.Name()), &m); err != nil {
			return nil, err
		}
		if strings.HasPrefix(m.Name, prefix) {
			names = append(names, m.Name)
		}
	}
	return names, nil
}

func (s *Service) SnapshotVMs(ctx context.Context, names []string) (map[string]virt.VMInfo, error) {
	out := make(map[string]virt.VMInfo, len(names))
	for _, name := range names {
		info := virt.VMInfo{Name: name, IPChecked: true}
		st, err := s.GetVMState(ctx, name)
		if err == nil {
			info.Found = true
			info.State = st
			if st == virt.StateRunning {
				info.IP = "127.0.0.1"
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		out[name] = info
	}
	return out, nil
}

func (s *Service) SSHPort(name string) (int, error) { m, err := s.load(name); return m.Port, err }
func (s *Service) GetVMIP(ctx context.Context, name string) (string, error) {
	st, err := s.GetVMState(ctx, name)
	if st == virt.StateRunning {
		return "127.0.0.1", nil
	}
	return "", err
}

func (s *Service) GetNicMAC(_ context.Context, name, network string) (string, error) {
	m, err := s.load(name)
	if err != nil {
		return "", err
	}
	for _, n := range m.NICs {
		if n.Network == network {
			return n.MAC, nil
		}
	}
	return "", fmt.Errorf("%s has no adapter on %s", name, network)
}

var errOffline = errors.New("monitor offline")

// monitor uses a fresh bounded QMP session. QEMU can interleave unsolicited
// events with replies, including SHUTDOWN before the quit reply.
func (s *Service) monitor(ctx context.Context, name, command string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	c, err := (&net.Dialer{}).DialContext(ctx, "unix", s.socket(name, "qmp"))
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED) {
		return "", errOffline
	}
	if err != nil {
		return "", err
	}
	defer c.Close()
	deadline, _ := ctx.Deadline()
	c.SetDeadline(deadline)
	dec, enc := json.NewDecoder(c), json.NewEncoder(c)
	var greeting struct{ QMP json.RawMessage }
	if err := dec.Decode(&greeting); err != nil {
		return "", err
	}
	if len(greeting.QMP) == 0 {
		return "", errors.New("invalid QMP greeting")
	}
	var status string
	for _, cmd := range []string{"qmp_capabilities", command} {
		if err := enc.Encode(map[string]string{"execute": cmd}); err != nil {
			return "", err
		}
		for {
			var msg struct {
				Event  string
				Error  *struct{ Desc string }
				Return *struct{ Status string }
			}
			if err := dec.Decode(&msg); err != nil {
				return "", err
			}
			if msg.Event != "" {
				continue
			}
			if msg.Error != nil {
				return "", fmt.Errorf("QMP %s: %s", cmd, msg.Error.Desc)
			}
			if msg.Return == nil {
				return "", errors.New("invalid QMP reply")
			}
			status = msg.Return.Status
			break
		}
	}
	return status, nil
}

func (s *Service) GetVMState(ctx context.Context, name string) (virt.VMState, error) {
	if _, err := s.load(name); err != nil {
		return virt.StateUnknown, err
	}
	status, err := s.monitor(ctx, name, "query-status")
	if errors.Is(err, errOffline) {
		return virt.StateStopped, nil
	}
	if err != nil {
		return virt.StateUnknown, err
	}
	switch status {
	case "running":
		return virt.StateRunning, nil
	case "paused":
		return virt.StatePaused, nil
	}
	return virt.StateUnknown, nil
}

func (s *Service) stop(ctx context.Context, name string, grace time.Duration) error {
	for _, step := range []struct {
		command string
		wait    time.Duration
	}{{"system_powerdown", grace}, {"quit", 10 * time.Second}} {
		if step.wait <= 0 {
			continue
		}
		_, err := s.monitor(ctx, name, step.command)
		if errors.Is(err, errOffline) {
			return nil
		}
		end := time.Now().Add(step.wait)
		for time.Now().Before(end) {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(200 * time.Millisecond):
			}
			if _, probe := s.monitor(ctx, name, "query-status"); errors.Is(probe, errOffline) {
				return nil
			}
			if err != nil {
				break
			}
		}
	}
	return fmt.Errorf("VM %s did not stop", name)
}

func (s *Service) StopVM(ctx context.Context, name string) error {
	return s.stop(ctx, name, 110*time.Second)
}

func (s *Service) DestroyVM(ctx context.Context, name string) error {
	if err := s.stop(ctx, name, 0); err != nil {
		return err
	}
	for _, kind := range []string{"qmp", "log", "json"} {
		if err := os.Remove(s.socket(name, kind)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func (s *Service) TeardownSandbox(ctx context.Context, sb, gw, network string, grace int) error {
	for _, name := range []string{sb, gw} {
		if err := s.stop(ctx, name, time.Duration(grace)*time.Second); err != nil {
			return err
		}
		if err := s.DestroyVM(ctx, name); err != nil {
			return err
		}
	}
	return s.removeNetwork(network)
}

func (s *Service) prepareDirs() error {
	for _, dir := range []string{s.root, s.runtimeDir} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return err
		}
		fi, err := os.Lstat(dir)
		if err != nil {
			return err
		}
		if !fi.IsDir() || fi.Mode().Perm()&0077 != 0 {
			return fmt.Errorf("QEMU requires a private directory (chmod 700 %s)", dir)
		}
	}
	return nil
}
