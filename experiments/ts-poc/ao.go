package main

import (
	"context"
	"crypto/tls"
	"net"
	"strings"
	"time"

	"github.com/nathjw/agent-sandbox/internal/aobridge"
)

func (s *service) bridgeReady(ctx context.Context) bool {
	conn, err := aobridge.Open(ctx, s.ao)
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

// The publisher terminates managed HTTPS. The native client keeps its
// identity check, authentication challenge and request on this connection.
func (s *service) serveAO(ctx context.Context, ln net.Listener, name string) error {
	return aobridge.Serve(ctx, ln, func(ctx context.Context, client net.Conn) {
		c, ok := client.(*tls.Conn)
		if !ok || !s.ready.Load() {
			return
		}
		handshake, cancel := context.WithTimeout(ctx, 10*time.Second)
		err := c.HandshakeContext(handshake)
		cancel()
		if err != nil || !s.ready.Load() || !strings.EqualFold(c.ConnectionState().ServerName, name) {
			return
		}
		tunnel, err := aobridge.Open(ctx, s.ao)
		if err != nil {
			return
		}
		aobridge.Forward(ctx, c, tunnel)
	})
}
