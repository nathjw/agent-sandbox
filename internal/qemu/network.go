package qemu

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"time"

	"asb/internal/virt"
)

var _ virt.Provider = (*Service)(nil)

// Each stream terminates on the host. The isolated hub contains only
// slirp and the filtered uplink. No guest NIC connects directly to it.
func (s *Service) networkArgs(m machine, egressIP string) []string {
	link := m.NICs[1].Network
	stream := func(id string) string {
		return "stream,id=" + id + ",server=on,addr.type=unix,addr.path=" + escape(s.socket(link, id))
	}
	nic := func(id, mac string) string { return "virtio-net-pci,netdev=" + id + ",mac=" + mac }
	if len(m.NICs) == 2 {
		return []string{"-netdev", stream("sandbox"), "-device", nic("sandbox", m.NICs[1].MAC)}
	}
	// slirp owns .3 for DNS by default. That address is also assigned to
	// the second pair. Keep the NAT's internal resolver off the VM's IP.
	dns := "192.168.64.3"
	if egressIP == dns {
		dns = "192.168.64.4"
	}
	return []string{
		"-netdev", stream("gateway"), "-device", nic("gateway", m.NICs[1].MAC),
		"-netdev", stream("wan"), "-device", nic("wan", m.NICs[2].MAC),
		"-netdev", "user,id=nat,ipv6=off,net=192.168.64.0/24,host=192.168.64.1,dns=" + dns,
		"-netdev", "hubport,id=natport,hubid=0,netdev=nat",
		"-netdev", stream("uplink"), "-netdev", "hubport,id=up,hubid=0,netdev=uplink",
	}
}

func (s *Service) EnsureNetwork(_ context.Context, plan virt.NetworkPlan) error {
	if plan.InitialPolicy == nil || plan.InitialPolicy.PrivateNetwork != plan.PrivateNetwork {
		return errors.New("missing initial pair policy")
	}
	spec := *plan.InitialPolicy
	spec.HostServicePorts = nil
	spec.DirectRules = nil
	if _, err := newFilter(spec); err != nil {
		return err
	}
	if err := s.prepareDirs(); err != nil {
		return err
	}
	return writeJSON(s.socket(plan.PrivateNetwork, "policy"), spec)
}

func (s *Service) policy(link string) (virt.EgressSpec, error) {
	var spec virt.EgressSpec
	if err := readJSON(s.socket(link, "policy"), &spec); err != nil {
		return spec, err
	}
	if spec.PrivateNetwork != link {
		return spec, fmt.Errorf("unexpected network %q", spec.PrivateNetwork)
	}
	_, err := newFilter(spec)
	return spec, err
}

func (s *Service) EnsureNetworksActive(ctx context.Context, plan virt.NetworkPlan) error {
	spec, err := s.policy(plan.PrivateNetwork)
	if err != nil {
		return err
	}
	st, err := s.GetVMState(ctx, spec.GatewayVM)
	if err != nil {
		return err
	}
	if st == virt.StateRunning && s.reload(plan.PrivateNetwork) != nil {
		return s.startNetwork(ctx, plan.PrivateNetwork)
	}
	return nil
}

// The NAT hub is private to the gateway process and has no host routes to repair.
func (*Service) ReconcileHostNetwork(context.Context, virt.NetworkPlan) error { return nil }
func (s *Service) removeNetwork(link string) error {
	for _, kind := range []string{"policy", "sandbox", "gateway", "wan", "uplink", "control", "workerlog"} {
		if err := os.Remove(s.socket(link, kind)); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

func (s *Service) ApplyEgressPolicy(ctx context.Context, spec virt.EgressSpec) error {
	if _, err := newFilter(spec); err != nil {
		return err
	}
	link := spec.PrivateNetwork
	old, err := s.policy(link)
	if err != nil {
		return err
	}
	if old.SandboxVM != spec.SandboxVM || old.GatewayVM != spec.GatewayVM || old.GatewayPrivIP != spec.GatewayPrivIP || old.EgressNetwork != spec.EgressNetwork {
		return errors.New("policy does not match the running pair")
	}
	if err := writeJSON(s.socket(link, "policy"), spec); err != nil {
		return err
	}
	st, err := s.GetVMState(ctx, spec.GatewayVM)
	if err != nil {
		return err
	}
	if st == virt.StateStopped {
		return nil
	}
	if err := s.reload(link); err != nil {
		// Never leave a previous grant active after a failed revocation.
		return errors.Join(err, s.stop(context.Background(), spec.GatewayVM, 0))
	}
	return nil
}

func (s *Service) reload(link string) error {
	c, err := net.DialTimeout("unix", s.socket(link, "control"), time.Second)
	if err != nil {
		return err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(3 * time.Second))
	var ack [1]byte
	if _, err := io.ReadFull(c, ack[:]); err != nil {
		return err
	}
	if ack[0] != 1 {
		return errors.New("network worker rejected policy")
	}
	return nil
}

// The CLI re-execs itself as a per-pair worker. Its lifetime is tied to
// the gateway's WAN socket, independently of interactive CLI invocations.
func (s *Service) startNetwork(ctx context.Context, link string) error {
	if _, err := s.policy(link); err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	path := s.socket(link, "workerlog")
	log, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	defer log.Close()
	cmd := exec.Command(exe, "__qemu-network", filepath.Dir(s.root), link)
	cmd.Stderr = log
	detach(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			_ = cmd.Process.Kill()
			return ctx.Err()
		case <-timer.C:
			_ = cmd.Process.Kill()
			return fmt.Errorf("network worker timeout (see %s)", path)
		case err := <-done:
			return fmt.Errorf("network worker exited (%v, see %s)", err, path)
		case <-time.After(100 * time.Millisecond):
			if s.reload(link) == nil {
				return nil
			}
		}
	}
}

// Relay owns no host network interfaces or elevated privileges. A worker
// failure disconnects the private and egress paths, leaving only management.
func (s *Service) Relay(link string) error {
	var current atomic.Pointer[filter]
	var applied virt.EgressSpec
	load := func() error {
		spec, err := s.policy(link)
		if err != nil {
			return err
		}
		// A routine health check must not drop established connections.
		if reflect.DeepEqual(spec, applied) {
			return nil
		}
		f, err := newFilter(spec)
		if err != nil {
			return err
		}
		current.Store(f)
		applied = spec
		return nil
	}
	if err := load(); err != nil {
		return err
	}
	dial := func(id string) (net.Conn, error) { return net.DialTimeout("unix", s.socket(link, id), 2*time.Second) }
	wan, err := dial("wan")
	if err != nil {
		return err
	}
	defer wan.Close()
	uplink, err := dial("uplink")
	if err != nil {
		return err
	}
	defer uplink.Close()
	path := s.socket(link, "control")
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	listener, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	defer listener.Close()
	// The sandbox can start after the gateway or reboot independently.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		for {
			sb, err := dial("sandbox")
			if err == nil {
				gw, err := dial("gateway")
				if err == nil {
					stop := context.AfterFunc(ctx, func() { sb.Close() })
					bridge(&current, sb, gw, fromSandbox, toSandbox)
					stop()
				}
				sb.Close()
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(200 * time.Millisecond):
			}
		}
	}()
	done := make(chan error, 1)
	go func() { done <- bridge(&current, wan, uplink, toNAT, fromNAT); listener.Close() }()
	for {
		c, err := listener.Accept()
		if err != nil {
			return <-done
		}
		if err := load(); err != nil {
			c.Close()
			return err
		}
		_, _ = c.Write([]byte{1})
		c.Close()
	}
}

func bridge(f *atomic.Pointer[filter], a, b net.Conn, out, in direction) error {
	defer a.Close()
	defer b.Close()
	done := make(chan error, 2)
	go func() { done <- forward(f, a, b, out) }()
	go func() { done <- forward(f, b, a, in) }()
	return <-done
}

// QEMU stream framing is a big-endian 32-bit length followed by Ethernet.
// Bound the frame before reading it, even when the guest is malicious.
func forward(f *atomic.Pointer[filter], src io.Reader, dst io.Writer, d direction) error {
	var frame [65540]byte
	for {
		if _, err := io.ReadFull(src, frame[:4]); err != nil {
			return err
		}
		n := binary.BigEndian.Uint32(frame[:4])
		if n == 0 || n > 65536 {
			return fmt.Errorf("invalid frame length %d", n)
		}
		if _, err := io.ReadFull(src, frame[4:4+n]); err != nil {
			return err
		}
		if f.Load().allow(d, frame[4:4+n]) {
			if _, err := dst.Write(frame[:4+n]); err != nil {
				return err
			}
		}
	}
}
