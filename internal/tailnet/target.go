package tailnet

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"time"

	"asb/internal/aobridge"
	"asb/internal/harnesses"
)

// WithTarget keeps an optional OpenSSH tunnel alive for exactly one invocation.
// An existing tunnel is a local port. An alias uses a fresh loopback port
// and the operator's SSH configuration and known_hosts.
func WithTarget(ctx context.Context, t harnesses.Tailnet, serve func(context.Context, int, string) error) error {
	if t.SSH == "" {
		return verified(ctx, t.Port, t.HostID, serve)
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	if err := ln.Close(); err != nil {
		return err
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	cmd := exec.CommandContext(ctx, "ssh", tunnelArgs(t, port)...)
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start SSH tunnel: %w", err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = cmd.Wait()
		cancel(errors.New("SSH tunnel closed, check the alias, known_hosts and non-interactive authentication"))
	}()
	defer func() {
		cancel(nil)
		<-done
	}()
	startup, cancelStartup := context.WithTimeout(ctx, 25*time.Second)
	defer cancelStartup()
	for {
		c, id, err := aobridge.Secondary(startup, port, t.HostID)
		if err == nil {
			c.Close()
			cancelStartup()
			err = serve(ctx, port, id)
			if ctx.Err() != nil {
				return context.Cause(ctx)
			}
			return err
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-startup.Done():
			return fmt.Errorf("verify remote AO secondary: %w", err)
		case <-time.After(350 * time.Millisecond):
		}
	}
}

func verified(ctx context.Context, port int, id string, serve func(context.Context, int, string) error) error {
	c, actual, err := aobridge.Secondary(ctx, port, id)
	if err != nil {
		return fmt.Errorf("%w on 127.0.0.1:%d, check ao remote-host status", err, port)
	}
	c.Close()
	return serve(ctx, port, actual)
}

func tunnelArgs(t harnesses.Tailnet, port int) []string {
	return []string{
		"-NT", "-S", "none", "-o", "BatchMode=yes", "-o", "ExitOnForwardFailure=yes",
		"-o", "StrictHostKeyChecking=yes", "-o", "ForwardAgent=no", "-o", "ForkAfterAuthentication=no",
		"-o", "ServerAliveInterval=30", "-o", "ServerAliveCountMax=3",
		"-L", fmt.Sprintf("127.0.0.1:%d:127.0.0.1:%d", port, t.Port), "--", t.SSH,
	}
}
