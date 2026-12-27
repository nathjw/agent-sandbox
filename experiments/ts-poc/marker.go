package main

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"tailscale.com/feature/buildfeatures"
	"tailscale.com/ipn"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/ipn/store/mem"
	"tailscale.com/tsnet"
	"tailscale.com/types/logger"
)

// consumeKey unlinks the protected input before any network activity.
// No caller prints the input, its path or errors from the Tailscale library.
func consumeKey(path string) (string, error) {
	bad := errors.New("a private one-use auth key file is required")
	info, err := os.Lstat(path)
	if err != nil || !filepath.IsAbs(path) || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return "", bad
	}
	f, err := os.Open(path)
	if err != nil {
		return "", bad
	}
	defer f.Close()
	if actual, err := f.Stat(); err != nil || !os.SameFile(info, actual) || actual.Mode().Perm()&0077 != 0 {
		return "", bad
	}
	b, err := io.ReadAll(io.LimitReader(f, 4097))
	defer clear(b)
	key := strings.TrimSpace(string(b))
	if err != nil || len(b) > 4096 || !strings.HasPrefix(key, "tskey-auth-") ||
		len(key) == len("tskey-auth-") || strings.ContainsAny(key, " \t\r\n") || os.Remove(path) != nil {
		return "", bad
	}
	return key, nil
}

func (s *service) enrol(ctx context.Context, cfg config) error {
	if buildfeatures.HasLogTail || buildfeatures.HasNetLog || buildfeatures.HasUDPTransport ||
		buildfeatures.HasPortMapper || !buildfeatures.HasUseProxy || cfg.https && !buildfeatures.HasACME {
		return errors.New("tailnet access requires the lab build tags")
	}
	req, _ := http.NewRequest(http.MethodGet, ipn.DefaultControlURL, nil)
	if proxy, err := http.ProxyFromEnvironment(req); err != nil || proxy == nil || proxy.Scheme != "http" || proxy.User != nil {
		return errors.New("the gateway proxy is required")
	}
	node := &tsnet.Server{
		Hostname: cfg.hostname, ControlURL: ipn.DefaultControlURL,
		Logf: logger.Discard, UserLogf: logger.Discard,
	}
	if cfg.https {
		key, err := retainedInput(cfg.stateDir, cfg.keyFile)
		if err != nil {
			return err
		}
		node.Dir, node.AuthKey = cfg.stateDir, key
		return s.publish(ctx, node)
	}
	if cfg.addressFile != "" && (filepath.Dir(cfg.keyFile) != filepath.Dir(cfg.addressFile) ||
		filepath.Clean(cfg.addressFile) == filepath.Clean(cfg.keyFile)) {
		return errors.New("address output must be separate from and beside the key file")
	}
	key, err := consumeKey(cfg.keyFile)
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "ts-poc-")
	if err != nil {
		return errors.New("private state directory unavailable")
	}
	defer os.RemoveAll(dir)
	node.Dir, node.AuthKey = dir, key
	node.Ephemeral, node.Store = true, new(mem.Store)
	return s.publish(ctx, node)
}

func writeAddress(path string, addr netip.Addr) error {
	bad := errors.New("private address output unavailable")
	parent, err := os.Lstat(filepath.Dir(path))
	if err != nil || !parent.IsDir() || parent.Mode().Perm()&0077 != 0 || !filepath.IsAbs(path) || !addr.Is4() {
		return bad
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return bad
	}
	_, err = io.WriteString(f, addr.String()+"\n")
	if f.Close() != nil || err != nil {
		os.Remove(path)
		return bad
	}
	return nil
}

func (s *service) publish(ctx context.Context, node *tsnet.Server) error {
	defer node.Close()
	// tsnet retries control and relay connections internally. Limit the
	// entire initial join, including any pending operator approval.
	start, cancel := context.WithTimeout(ctx, 90*time.Second)
	st, err := node.Up(start)
	cancel()
	if err != nil {
		return errors.New("tailnet startup failed, check proxy, control upgrades and node approval")
	}
	var ln net.Listener
	var name string
	var certificate managedCertificate
	if s.stateDir != "" {
		name, err = approvedName(st, node.Hostname)
		if err != nil {
			return err
		}
		client, err := node.LocalClient()
		if err != nil {
			return errors.New("local certificate client unavailable")
		}
		certificate = managedCertificate{name: name, client: client}
		raw, err := node.Listen("tcp", ":443")
		if err != nil {
			return errors.New("tailnet listener unavailable")
		}
		ln = certificate.listener(raw)
	} else {
		ln, err = node.Listen("tcp", ":8443")
	}
	if err != nil {
		return errors.New("tailnet listener unavailable")
	}
	if name != "" {
		ip, _ := node.TailscaleIPs()
		if err := recordEndpoint(s.stateDir, ip, name); err != nil {
			ln.Close()
			return err
		}
		defer os.Remove(filepath.Join(s.stateDir, "endpoint"))
	}
	if s.addressFile != "" {
		ip, _ := node.TailscaleIPs()
		if err := writeAddress(s.addressFile, ip); err != nil {
			ln.Close()
			return err
		}
		defer os.Remove(s.addressFile)
	}
	ctx, stop := context.WithCancel(ctx)
	var workers sync.WaitGroup
	if name != "" {
		workers.Go(func() { certificate.maintain(ctx) })
	}
	workers.Go(func() {
		defer s.ready.Store(false)
		tick := time.NewTicker(2 * time.Second)
		defer tick.Stop()
		for {
			s.ready.Store(relayReady(ctx, node) && (name == "" || certificate.ready(ctx)))
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	})
	defer func() { stop(); workers.Wait() }()
	if s.ao != "" {
		return s.serveAO(ctx, ln, name)
	}
	return serve(ctx, ln, s.handler(false, func(r *http.Request) {
		kind := "marker"
		if s.backend != nil {
			kind = "fixture"
		}
		log.Printf("%s peer transport=%s", kind, markerTransport(r, node))
	}))
}

// Sample only the requesting peer. Never log the status, remote address,
// headers or marker. A configured home relay by itself proves no traffic.
func markerTransport(r *http.Request, node *tsnet.Server) string {
	addr, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return "unknown"
	}
	lc, err := node.LocalClient()
	if err != nil {
		return "unknown"
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Second)
	defer cancel()
	st, err := lc.Status(ctx)
	if err != nil {
		return "unknown"
	}
	return peerTransport(st, addr.Addr().Unmap())
}

func peerTransport(st *ipnstate.Status, addr netip.Addr) string {
	for _, p := range st.Peer {
		if !slices.Contains(p.TailscaleIPs, addr) || p.RxBytes == 0 {
			continue
		}
		switch {
		case p.CurAddr != "":
			return "direct"
		case p.PeerRelay != "":
			return "peer-relay"
		case p.Relay != "":
			return "derp"
		}
	}
	return "unknown"
}

// A running node can still be waiting for its first home relay connection.
// Recent frames are a local readiness signal. Only an external request can
// verify the peer's grants and the full path.
func relayReady(ctx context.Context, node *tsnet.Server) bool {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	lc, err := node.LocalClient()
	if err != nil {
		return false
	}
	st, err := lc.StatusWithoutPeers(ctx)
	if err != nil || st.BackendState != "Running" || len(st.TailscaleIPs) == 0 {
		return false
	}
	sys := node.Sys()
	report := sys.MagicSock.Get().GetLastNetcheckReport(ctx)
	if report == nil || report.PreferredDERP == 0 {
		return false
	}
	last := sys.HealthTracker.Get().GetDERPRegionReceivedTime(report.PreferredDERP)
	return time.Since(last) < 90*time.Second
}
