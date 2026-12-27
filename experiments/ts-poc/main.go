// Command publisher serves a loopback health check and an opt-in tsnet marker.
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
	"os"
	"os/signal"
	"regexp"
	"sync/atomic"
	"syscall"
	"time"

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
}

func parse(args []string) (config, error) {
	var c config
	f := flag.NewFlagSet("serve", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	f.StringVar(&c.health, "health", "127.0.0.1:13881", "loopback IP and port")
	f.StringVar(&c.mode, "mode", "local", "local or marker")
	f.StringVar(&c.hostname, "hostname", "", "unique lab node name")
	f.StringVar(&c.keyFile, "key-file", "", "one-use auth key file")
	if len(args) == 0 || args[0] != "serve" || f.Parse(args[1:]) != nil || f.NArg() != 0 {
		return c, errors.New("usage: publisher version | serve [--health IP:port] [--mode marker --hostname NAME --key-file PATH]")
	}
	addr, err := netip.ParseAddrPort(c.health)
	if err != nil || !addr.Addr().IsLoopback() || addr.Port() == 0 {
		return c, errors.New("health requires a numeric loopback address and port")
	}
	switch c.mode {
	case "local":
		if c.hostname != "" || c.keyFile != "" {
			return c, errors.New("local mode does not accept enrolment options")
		}
	case "marker":
		if !regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`).MatchString(c.hostname) || c.keyFile == "" {
			return c, errors.New("marker mode requires a DNS label and a key file")
		}
	default:
		return c, errors.New("unknown mode")
	}
	return c, nil
}

type service struct {
	marker string
	ready  atomic.Bool
}

func (s *service) handler(local bool, observe func(*http.Request)) http.Handler {
	mux := http.NewServeMux()
	if local {
		mux.HandleFunc("GET /livez", func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, "live\n")
		})
		mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
			if !s.ready.Load() {
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
				return
			}
			io.WriteString(w, "ready\n")
		})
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
		Handler: h, ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second,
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
	s := &service{marker: rand.Text()}
	if cfg.mode == "marker" {
		done := make(chan struct{})
		defer func() { cancel(); <-done }()
		go func() {
			defer close(done)
			if err := s.enrol(ctx, cfg); err != nil && ctx.Err() == nil {
				// Keep liveness available for diagnosis. Only an explicit restart
				// with a fresh credential can perform another enrolment.
				log.Print(err)
			}
		}()
	}
	return serve(ctx, ln, s.handler(true, nil))
}
