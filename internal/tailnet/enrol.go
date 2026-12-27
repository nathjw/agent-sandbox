package tailnet

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"time"

	"asb/internal/guest"
)

// The first boot may resume a staged input. Losing a node directory
// after installation must never silently register a replacement device.
const stateCheck = `set -eu
d=/data/.asb-ao/node
k=/dev/shm/asb-ao/input.auth
for path in /data/.asb-ao "$d" "$d/tailscaled.state" /dev/shm/asb-ao "$k"; do
    test ! -L "$path"
done
if test -f "$d/tailscaled.state"; then
    test -s "$d/tailscaled.state" && test ! -e "$k" || exit 1
    echo retained
elif test -s "$k" && test -d "$d"; then
    echo pending
elif test ! -e "$d" && test ! -e "$k"; then
    echo new
else
    exit 1
fi`

const stageKey = `set -eu
umask 077
mkdir -p /data/.asb-ao /dev/shm/asb-ao
tmp=$(mktemp /dev/shm/asb-ao/.input.XXXXXXXX)
trap 'rm -f "$tmp"' EXIT
cat > "$tmp"
test -s "$tmp"
mkdir /data/.asb-ao/node
ln "$tmp" /dev/shm/asb-ao/input.auth
`

func private(info os.FileInfo) bool {
	return info.Mode().IsRegular() && (runtime.GOOS == "windows" || info.Mode().Perm()&0077 == 0)
}

func bootstrap(path string) ([]byte, error) {
	bad := errors.New("expected a private Tailscale auth key file")
	fi, err := os.Lstat(path)
	if err != nil || !private(fi) || fi.Size() > 4096 || guest.ProtectHostKey(path) != nil {
		return nil, bad
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, bad
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !os.SameFile(info, fi) || !private(info) {
		return nil, bad
	}
	b, err := io.ReadAll(io.LimitReader(f, 4097))
	key := bytes.TrimSpace(b)
	if err != nil || len(b) > 4096 || !bytes.HasPrefix(key, []byte("tskey-auth-")) || len(key) <= len("tskey-auth-") || bytes.ContainsAny(key, " \t\r\n") {
		clear(b)
		return nil, bad
	}
	return b, nil
}

// CheckInput validates the bootstrap before allocating a fresh VM pair.
func CheckInput(path string) error {
	b, err := bootstrap(path)
	clear(b)
	if err != nil {
		return fmt.Errorf("%w at %s", err, path)
	}
	return nil
}

func Prepare(ctx context.Context, client *guest.Client, path string, installed bool) error {
	timeout, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	stop := context.AfterFunc(timeout, func() { client.Close() })
	defer stop()
	status, err := client.RunCaptured(timeout, guest.PlainAgentArgs(stateCheck), 10*time.Second)
	if err != nil || status.ExitCode != 0 {
		return errors.New("cannot verify publisher node state, check the retained identity and pending input")
	}
	switch status.Stdout {
	case "retained\n":
		return nil
	case "pending\n":
		if !installed {
			return nil
		}
	case "new\n":
		if !installed {
			return stage(client, path)
		}
	}
	return errors.New("publisher node state is missing or conflicts with a previous installation")
}

func stage(client *guest.Client, path string) error {
	b, err := bootstrap(path)
	if err != nil {
		return err
	}
	defer clear(b)
	s, err := client.SSH().NewSession()
	if err != nil {
		return errors.New("sandbox SSH session failed")
	}
	defer s.Close()
	s.Stdin = bytes.NewReader(b)
	if err := s.Run(stageKey); err != nil {
		return errors.New("bootstrap staging failed, check for existing state and input on the sandbox")
	}
	return nil
}
