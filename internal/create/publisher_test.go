package create

import (
	"context"
	"crypto/ed25519"
	"errors"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

type keyGuest struct {
	GuestDeps
	calls int
	err   error
	exit  int
}

func (g *keyGuest) SandboxExec(ctx context.Context, argv []string, timeout time.Duration) (ExecResult, error) {
	g.calls++
	if len(argv) != 5 || argv[3] != publisherHostKey || timeout <= 0 {
		return ExecResult{}, errors.New("unexpected publisher SSH command")
	}
	pub, _, _ := ed25519.GenerateKey(nil)
	key, _ := ssh.NewPublicKey(pub)
	return ExecResult{ExitCode: g.exit, Stdout: string(ssh.MarshalAuthorizedKey(key))}, g.err
}

func TestPublisherKeyBootstrap(t *testing.T) {
	for _, tc := range []struct {
		name             string
		publisher, adopt bool
		exit             int
		err              error
	}{
		{"ordinary", false, false, 0, nil},
		{"new", true, false, 0, nil},
		{"recreate", true, true, 0, nil},
		{"reload failure", true, false, 1, nil},
		{"transport failure", true, true, 0, errors.New("offline")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := newTestContext(&fakeDeps{})
			c.Input.Profile = &ProfileManifest{}
			c.Input.PreserveWorkspace = tc.adopt
			g := &keyGuest{err: tc.err, exit: tc.exit}
			c.Guest = g
			want := 0
			if tc.publisher {
				c.TailscaleRelays = []string{"derp1a.tailscale.com"}
				want = 1
			}
			err := stepBootstrap(t.Context(), c)
			if (c.State.PublisherHostKey != "") != (tc.publisher && tc.exit == 0 && tc.err == nil) {
				t.Fatal("unexpected publisher pin")
			}
			if (err != nil) != (tc.exit != 0 || tc.err != nil) || g.calls != want {
				t.Fatalf("key activations=%d, err=%v", g.calls, err)
			}
		})
	}
}
