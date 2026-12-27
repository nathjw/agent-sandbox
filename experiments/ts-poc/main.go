// Command publisher serves loopback health and opt-in tailnet services.
package main

import (
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/nathjw/agent-sandbox/internal/aobridge"

	"tailscale.com/feature/buildfeatures"
)

var revision = "dev"

func main() {
	if len(os.Args) == 2 && os.Args[1] == "version" {
		fmt.Printf("ts-poc %s proxy=%t udp=%t portmapper=%t logtail=%t netlog=%t\n", revision,
			buildfeatures.HasUseProxy, buildfeatures.HasUDPTransport, buildfeatures.HasPortMapper,
			buildfeatures.HasLogTail, buildfeatures.HasNetLog)
		return
	}
	cfg, err := parse(os.Args[1:])
	if err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, cfg); err != nil {
		log.Fatal(err)
	}
}

type config struct {
	health, mode, hostname, keyFile string
	addressFile                     string
	target                          url.URL
	https                           bool
	stateDir                        string
}

func parse(args []string) (config, error) {
	var c config
	var upstream string
	f := flag.NewFlagSet("serve", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	f.StringVar(&c.health, "health", "127.0.0.1:13881", "loopback IP and port")
	f.StringVar(&c.mode, "mode", "local", "local, marker, backend or ao")
	f.StringVar(&c.hostname, "hostname", "", "unique lab node name")
	f.StringVar(&c.keyFile, "key-file", "", "one-use auth key file")
	f.StringVar(&c.addressFile, "address-file", "", "optional private output for the node IPv4 address")
	f.StringVar(&upstream, "backend", "", "fixed lab HTTP or HTTPS origin")
	f.BoolVar(&c.https, "https", false, "serve only managed HTTPS on tailnet TCP 443")
	f.StringVar(&c.stateDir, "state-dir", "", "private retained tsnet directory for HTTPS")
	if len(args) == 0 || args[0] != "serve" || f.Parse(args[1:]) != nil || f.NArg() != 0 {
		return c, errors.New("usage: publisher version | serve [--health IP:port] [--mode marker|backend|ao --hostname NAME --key-file PATH [--address-file PATH | --https --state-dir DIR] [--backend ORIGIN]]")
	}
	addr, err := netip.ParseAddrPort(c.health)
	if err != nil || !addr.Addr().IsLoopback() || addr.Port() == 0 {
		return c, errors.New("health requires a numeric loopback address and port")
	}
	if c.mode != "backend" && upstream != "" {
		return c, errors.New("only backend mode accepts an origin")
	}
	if c.https {
		if c.mode == "local" || !filepath.IsAbs(c.stateDir) || filepath.Clean(c.stateDir) != c.stateDir ||
			c.addressFile != "" || !filepath.IsAbs(c.keyFile) || filepath.Dir(c.keyFile) == c.stateDir {
			return c, errors.New("managed HTTPS requires a private absolute state directory and separate bootstrap input")
		}
	} else if c.stateDir != "" {
		return c, errors.New("only managed HTTPS uses retained state")
	}
	switch c.mode {
	case "local":
		if c.hostname != "" || c.keyFile != "" || c.addressFile != "" {
			return c, errors.New("local mode does not accept enrolment options")
		}
	case "marker", "backend", "ao":
		if c.mode == "ao" && (!c.https || addr.Port() == 13882) {
			return c, errors.New("AO requires managed HTTPS and a separate health port")
		}
		if !regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`).MatchString(c.hostname) || c.keyFile == "" {
			return c, errors.New("tailnet access requires a DNS label and a key file")
		}
		if c.mode == "backend" {
			c.target, err = backendTarget(upstream)
			if err != nil {
				return c, err
			}
		}
	default:
		return c, errors.New("unknown mode")
	}
	return c, nil
}

type service struct {
	marker      string
	ready       atomic.Bool
	failed      atomic.Bool
	backend     *backend
	ao          string
	addressFile string
	stateDir    string
}

func (s *service) handler(local bool, observe func(*http.Request)) http.Handler {
	mux := http.NewServeMux()
	if local {
		mux.HandleFunc("GET /livez", func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, "live\n")
		})
		mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
			if s.ao != "" && s.failed.Load() {
				http.Error(w, "publisher startup failed", http.StatusInternalServerError)
				return
			}
			if !s.ready.Load() || s.backend != nil && !s.backend.ready(r.Context()) || s.ao != "" && !s.bridgeReady(r.Context()) {
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
				return
			}
			io.WriteString(w, "ready\n")
		})
	}
	if s.ao != "" {
		return mux
	}
	if s.backend != nil {
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			if !s.ready.Load() {
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
				return
			}
			s.backend.ServeHTTP(w, r)
			if !local && observe != nil {
				observe(r)
			}
		})
		return mux
	}
	mux.HandleFunc("GET /marker", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if !s.ready.Load() {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		if _, err := fmt.Fprintln(w, s.marker); err == nil && !local && r.Method == http.MethodGet && observe != nil {
			observe(r)
		}
	})
	return mux
}

func serve(ctx context.Context, ln net.Listener, h http.Handler) error {
	server := &http.Server{
		Handler: h, ReadTimeout: 5 * time.Second, WriteTimeout: 18 * time.Second,
		IdleTimeout: 15 * time.Second, MaxHeaderBytes: 8192, ErrorLog: log.New(io.Discard, "", 0),
	}
	done := make(chan error, 1)
	go func() { done <- server.Serve(ln) }()
	select {
	case <-ctx.Done():
		deadline, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(deadline); err != nil {
			return server.Close()
		}
		return nil
	case <-done:
		return errors.New("HTTP listener stopped")
	}
}

func run(ctx context.Context, cfg config) error {
	ln, err := net.Listen("tcp", cfg.health)
	if err != nil {
		return errors.New("health listener unavailable")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s := &service{marker: rand.Text(), addressFile: cfg.addressFile, stateDir: cfg.stateDir}
	if cfg.mode == "backend" {
		s.backend = newBackend(cfg.target)
		defer s.backend.transport.CloseIdleConnections()
	}
	if cfg.mode == "ao" {
		s.ao = aobridge.GuestAddress
	}
	if cfg.mode != "local" {
		done := make(chan struct{})
		defer func() { cancel(); <-done }()
		go func() {
			defer close(done)
			if err := s.enrol(ctx, cfg); err != nil && ctx.Err() == nil {
				// Keep liveness available for diagnosis. Only an explicit restart
				// with a fresh credential can perform another enrolment.
				s.failed.Store(true)
				log.Print(err)
			}
		}()
	}
	return serve(ctx, ln, s.handler(true, nil))
}
