package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/url"
	"os"

	"asb/internal/app"
	"asb/internal/contract"
	"asb/internal/guest"
)

// The supervisor owns stdin. EOF indicates both an explicit disconnect and an
// unexpected desktop exit, including during a long installation.
func harnessContext(parent context.Context, input io.Reader) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(parent)
	go func() { _, _ = io.Copy(io.Discard, input); cancel() }()
	return ctx, cancel
}

func desktopHarness(ctx context.Context, res app.LoadResult, target, keyPath string, out io.Writer) error {
	endpoint, err := url.Parse(res.URL)
	if err != nil || (endpoint.Scheme != "http" && endpoint.Scheme != "https") || endpoint.User != nil || endpoint.Host == "" {
		return errors.New("invalid harness service address")
	}
	key, err := os.ReadFile(keyPath)
	if err != nil {
		return err
	}
	host, port := guest.SSHHostPort(target)
	client, err := guest.Dial(ctx, host, port, "agent", key)
	if err != nil {
		return err
	}
	return client.ServeHarness(ctx, res.HostPort, res.GuestPort, func(addr net.Addr) error {
		// Route only to our actual listener. The guest supplies the path and token.
		endpoint.Host = addr.String()
		return json.NewEncoder(out).Encode(contract.HarnessResponse{
			URL:        endpoint.String(),
			Credential: res.Credential,
			GuestPort:  res.GuestPort,
		})
	})
}
