package tailnet

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"

	"asb/internal/aobridge"
	"asb/internal/guest"
	"golang.org/x/crypto/ssh"
)

const readEndpoint = `status=$(curl --noproxy '*' --max-time 10 -so /dev/null -w '%{http_code}' http://127.0.0.1:13881/readyz) || exit 1
case "$status" in
  200) sed -n '2p' /data/.asb-ao/node/endpoint ;;
  500) exit 2 ;;
  *) exit 1 ;;
esac`

var dnsName = regexp.MustCompile(`^[a-z0-9-]+\.[a-z0-9-]+\.ts\.net$`)

func endpoint(label, raw string) (string, error) {
	name := strings.TrimSuffix(raw, "\n")
	if !dnsName.MatchString(name) || !strings.HasPrefix(name, label+".") {
		return "", errors.New("unexpected Tailscale machine name")
	}
	return "https://" + name, nil
}

// Run owns the reverse listener and every active stream. The guest readiness
// check itself traverses this listener and verifies a fresh AO connection.
func Run(ctx context.Context, c *guest.Client, port int, id, label string, ready func(string)) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	client := c.SSH()
	defer client.Close()
	stop := context.AfterFunc(ctx, func() { client.Close() })
	defer stop()
	deadline := time.AfterFunc(15*time.Second, func() { client.Close() })
	ln, err := client.Listen("tcp", aobridge.GuestAddress)
	deadline.Stop()
	if err != nil {
		return errors.New("sandbox loopback reverse forward unavailable")
	}
	go keepAlive(ctx, client)
	done := make(chan struct{})
	var serveErr error
	go func() {
		defer close(done)
		serveErr = aobridge.Serve(ctx, ln, aobridge.Handler(port, id))
	}()
	defer func() {
		cancel()
		client.Close()
		<-done
	}()
	startup := time.NewTimer(3 * time.Minute)
	defer startup.Stop()
	for {
		result, err := c.RunCaptured(ctx, guest.PlainAgentArgs(readEndpoint), 15*time.Second)
		if err != nil {
			return errors.New("publisher SSH connection lost during startup")
		}
		if result.ExitCode == 2 {
			return errors.New("publisher startup failed, check retained state, node approval, proxy, MagicDNS and approved HTTPS name in the guest service journal")
		}
		if result.ExitCode == 0 {
			url, err := endpoint(label, result.Stdout)
			if err != nil {
				return err
			}
			ready(url)
			break
		}
		select {
		case <-ctx.Done():
			return nil
		case <-startup.C:
			return errors.New("publisher is still unready after three minutes, check node approval, MagicDNS, HTTPS, relay grants and AO")
		case <-time.After(2 * time.Second):
		}
	}
	select {
	case <-ctx.Done():
		return nil
	case <-done:
		return serveErr
	}
}

// Keep the management connection active through the VM firewall. A missing
// reply breaks the session so the foreground command can exit.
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
