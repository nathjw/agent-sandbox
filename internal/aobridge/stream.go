// Package aobridge connects one Android TLS stream to one verified daemon
// socket. No request can choose a target or reuse another client's session.
package aobridge

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"time"
)

const (
	GuestAddress   = "127.0.0.1:13882"
	ready          = "AO/1\n"
	maxConnections = 32
)

// Serve bounds both sides independently. Losing the listener closes all
// active streams, including an idle event subscription.
func Serve(ctx context.Context, ln net.Listener, handle func(context.Context, net.Conn)) error {
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(ctx, func() { ln.Close() })
	var wg sync.WaitGroup
	defer func() {
		cancel()
		stop()
		wg.Wait()
	}()
	slots := make(chan struct{}, maxConnections)
	for {
		c, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return errors.New("forwarding listener stopped")
		}
		select {
		case slots <- struct{}{}:
			wg.Go(func() {
				defer func() { <-slots }()
				defer c.Close()
				closeOnCancel := context.AfterFunc(ctx, func() { c.Close() })
				defer closeOnCancel()
				handle(ctx, c)
			})
		default:
			c.Close()
		}
	}
}

// Open waits for the host's credential-free probes before sending any
// request bytes. A stale or missing tunnel cannot answer readiness.
func Open(ctx context.Context, addr string) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	c, err := (&net.Dialer{}).DialContext(ctx, "tcp4", addr)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	deadline, _ := ctx.Deadline()
	var data [len(ready)]byte
	if c.SetReadDeadline(deadline) == nil {
		if _, err := io.ReadFull(c, data[:]); err == nil && string(data[:]) == ready && c.SetReadDeadline(time.Time{}) == nil {
			return c, nil
		}
	}
	c.Close()
	return nil, errors.New("AO bridge unavailable")
}

// Forward preserves HTTP/1.1 keep-alive, streaming and uploads. Close both
// ends as soon as either disappears. AO streams can outlive one request.
func Forward(ctx context.Context, a, b net.Conn) {
	stop := context.AfterFunc(ctx, func() { b.Close() })
	defer stop()
	done := make(chan struct{}, 2)
	pump := func(dst, src net.Conn) {
		io.Copy(dst, src)
		done <- struct{}{}
	}
	go pump(a, b)
	go pump(b, a)
	<-done
	a.Close()
	b.Close()
	<-done
}
