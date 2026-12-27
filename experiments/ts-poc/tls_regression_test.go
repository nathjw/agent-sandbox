package main

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"tailscale.com/tailcfg"
)

type testCertificates struct {
	name          string
	cert, key     []byte
	t             *testing.T
	calls         atomic.Int32
	valid, outage atomic.Bool
}

const approved = "approved.example.ts.net"

func (c *testCertificates) CertPair(ctx context.Context, name string) ([]byte, []byte, error) {
	c.calls.Add(1)
	if name != c.name {
		c.t.Errorf("unexpected certificate request for %q", name)
	}
	if _, ok := ctx.Deadline(); !ok {
		c.t.Error("unbounded certificate request")
	}
	if c.outage.Load() {
		return nil, nil, errors.New("ACME unavailable")
	}
	c.valid.Store(true)
	return c.cert, append([]byte(nil), c.key...), nil
}

func (c *testCertificates) CertStatus(_ context.Context, name string) (*tailcfg.C2NTLSCertInfo, error) {
	if name != c.name {
		c.t.Error("unexpected certificate status name")
	}
	return &tailcfg.C2NTLSCertInfo{Valid: c.valid.Load(), Expired: !c.valid.Load()}, nil
}

func TestManagedSNIStopsBeforeCertificateProvider(t *testing.T) {
	for _, tc := range []struct {
		name string
		want int32
	}{
		{"renamed.example.ts.net", 0}, {"approved", 0}, {"", 0}, {"APPROVED.EXAMPLE.TS.NET", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issuer := &testCertificates{t: t, name: approved}
			issuer.outage.Store(true)
			raw, err := net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			ln := managedCertificate{approved, issuer}.listener(raw)
			s := &service{}
			s.ready.Store(true)
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- s.serveAO(ctx, ln, approved) }()
			d := tls.Dialer{Config: &tls.Config{ServerName: tc.name}}
			c, err := d.DialContext(ctx, "tcp", ln.Addr().String())
			if err == nil {
				c.Close()
				t.Error("unexpected handshake success")
			}
			cancel()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if got := issuer.calls.Load(); got != tc.want {
				t.Fatalf("certificate requests=%d, want %d", got, tc.want)
			}
		})
	}
}

func TestManagedExpiryRecoveryWhileUnready(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		issuer := &testCertificates{t: t, name: approved}
		m := managedCertificate{approved, issuer}
		go m.maintain(ctx)
		synctest.Wait()
		if !m.ready(ctx) || issuer.calls.Load() != 1 {
			t.Fatal("initial order missing")
		}
		issuer.valid.Store(false)
		issuer.outage.Store(true)
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		if m.ready(ctx) || issuer.calls.Load() != 2 {
			t.Fatal("expiry during outage must fail readiness and try renewal")
		}
		issuer.outage.Store(false)
		time.Sleep(4 * time.Minute)
		synctest.Wait()
		if m.ready(ctx) || issuer.calls.Load() != 2 {
			t.Fatal("retry before cooldown")
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		if !m.ready(ctx) || issuer.calls.Load() != 3 {
			t.Fatal("no recovery without a new connection or restart")
		}
	})
}
