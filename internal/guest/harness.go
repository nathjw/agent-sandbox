package guest

import (
	"context"
	"fmt"
	"io"
	"net"
	"time"
)

// ServeHarness owns a single desktop connection. Keeping the loopback listener
// and SSH transport in the CLI means no ssh subprocess survives a disconnect.
// Only announce readiness after a real connection to the guest service succeeds.
func (c *Client) ServeHarness(ctx context.Context, hostPort, guestPort int, ready func(net.Addr) error) error {
	defer c.Close()
	listener, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", hostPort))
	if err != nil {
		return err
	}
	defer listener.Close()
	stop := context.AfterFunc(ctx, func() { listener.Close(); c.Close() })
	defer stop()
	go func() { _ = c.conn.Wait(); listener.Close() }()
	dial := func() (net.Conn, error) {
		attempt, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		return c.conn.DialContext(attempt, "tcp", fmt.Sprintf("127.0.0.1:%d", guestPort))
	}
	probe, err := dial()
	if err != nil {
		return fmt.Errorf("connect to guest harness: %w", err)
	}
	probe.Close()
	if err := ready(listener.Addr()); err != nil {
		return err
	}
	for {
		local, err := listener.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("harness connection closed: %w", err)
		}
		go func() {
			defer local.Close()
			remote, err := dial()
			if err != nil {
				return
			}
			defer remote.Close()
			go func() {
				_, _ = io.Copy(remote, local)
				if writer, ok := remote.(interface{ CloseWrite() error }); ok {
					_ = writer.CloseWrite()
				}
			}()
			_, _ = io.Copy(local, remote)
		}()
	}
}
