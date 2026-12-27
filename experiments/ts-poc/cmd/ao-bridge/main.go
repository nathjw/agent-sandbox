// Command ao-bridge exposes one verified AO secondary to a dedicated ASB
// guest through a host-initiated reverse SSH forward.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"syscall"
	"time"

	"asb/experiments/ts-poc/internal/aobridge"
	"golang.org/x/crypto/ssh"
)

func main() {
	var port int
	var probe bool
	var id, guest, key, pin, enrol string
	flag.IntVar(&port, "port", 0, "authenticated secondary port on host 127.0.0.1 (local or ssh -L)")
	flag.BoolVar(&probe, "probe", false, "print the verified host ID and exit without opening a tunnel")
	flag.StringVar(&id, "host-id", "", "exact AO host ID")
	flag.StringVar(&guest, "guest", "", "sandbox management IP:port")
	flag.StringVar(&key, "key", "", "ASB private SSH identity file")
	flag.StringVar(&pin, "host-key", "", "pinned sandbox ssh_host_ed25519_key.pub file")
	flag.StringVar(&enrol, "enrol-file", "", "stage a protected bootstrap key in guest tmpfs and exit")
	flag.Parse()
	if flag.NArg() != 0 || (enrol == "" && (port < 1 || port > 65535)) ||
		(enrol != "" && (port != 0 || id != "" || probe)) || (probe && (id != "" || guest != "" || key != "" || pin != "")) {
		flag.Usage()
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if probe {
		c, hostID, err := aobridge.Secondary(ctx, port, "")
		if err != nil {
			log.Fatal(err)
		}
		c.Close()
		fmt.Println(hostID)
		return
	}
	addr, err := netip.ParseAddrPort(guest)
	if err != nil || addr.Port() == 0 || !(addr.Addr().IsPrivate() || addr.Addr().IsLoopback()) || (enrol == "" && !aobridge.ValidID(id)) || key == "" || pin == "" {
		flag.Usage()
		os.Exit(2)
	}
	cfg, err := credentials(key, pin)
	if err != nil {
		log.Fatal(err)
	}
	if err := run(ctx, addr.String(), cfg, port, id, enrol); err != nil {
		log.Fatal(err)
	}
}

func credentials(key, pin string) (*ssh.ClientConfig, error) {
	invalid := errors.New("expected a private ASB identity file and one pinned Ed25519 sandbox host key")
	info, err := os.Lstat(key)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return nil, invalid
	}
	b, err := os.ReadFile(key)
	if err != nil {
		return nil, invalid
	}
	defer clear(b)
	signer, err := ssh.ParsePrivateKey(b)
	if err != nil || signer.PublicKey().Type() != ssh.KeyAlgoED25519 {
		return nil, invalid
	}
	pub, err := os.ReadFile(pin)
	if err != nil {
		return nil, invalid
	}
	host, _, opts, rest, err := ssh.ParseAuthorizedKey(pub)
	if err != nil || host.Type() != ssh.KeyAlgoED25519 || len(opts) > 0 || len(bytes.TrimSpace(rest)) != 0 {
		return nil, invalid
	}
	return &ssh.ClientConfig{
		User:              "agent",
		Auth:              []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback:   ssh.FixedHostKey(host),
		HostKeyAlgorithms: []string{ssh.KeyAlgoED25519},
	}, nil
}

func run(ctx context.Context, guest string, cfg *ssh.ClientConfig, port int, id, enrol string) error {
	if enrol == "" {
		// Check the pin once before opening the listener and again on each
		// connection. A later daemon restart does not require a new tunnel.
		c, _, err := aobridge.Secondary(ctx, port, id)
		if err != nil {
			return err
		}
		c.Close()
	}
	raw, err := (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "tcp", guest)
	if err != nil {
		return errors.New("sandbox SSH unavailable")
	}
	defer raw.Close()
	stop := context.AfterFunc(ctx, func() { raw.Close() })
	defer stop()
	if err := raw.SetDeadline(time.Now().Add(15 * time.Second)); err != nil {
		return err
	}
	conn, chans, reqs, err := ssh.NewClientConn(raw, guest, cfg)
	if err != nil {
		return errors.New("sandbox SSH handshake failed, check the management address and pinned keys")
	}
	client := ssh.NewClient(conn, chans, reqs)
	defer client.Close()
	if enrol != "" {
		return stage(client, enrol)
	}
	listener, err := client.Listen("tcp", aobridge.GuestAddress)
	if err != nil {
		return errors.New("sandbox loopback reverse forward unavailable")
	}
	if err := raw.SetDeadline(time.Time{}); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go keepAlive(ctx, client)
	log.Print("forwarding verified AO secondary to sandbox loopback")
	err = aobridge.Serve(ctx, listener, aobridge.Handler(port, id))
	if ctx.Err() != nil {
		return nil
	}
	return err
}

// Keep the management connection active through the VM firewall. A missing
// reply breaks the session so the service supervisor can reconnect.
func keepAlive(ctx context.Context, client *ssh.Client) {
	tick := time.NewTicker(25 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			timeout := time.AfterFunc(10*time.Second, func() { client.Close() })
			_, _, err := client.SendRequest("keepalive@openssh.com", true, nil)
			timeout.Stop()
			if err != nil {
				client.Close()
				return
			}
		}
	}
}
