package main

import (
	"bytes"
	"errors"
	"io"
	"os"

	"golang.org/x/crypto/ssh"
)

// This one-time command runs before installing the harness. Create fresh
// directories and refuse to replace a retained identity or pending input.
const stageKey = `set -eu
umask 077
mkdir -p /data/.config/asb-ao
mkdir /data/.config/asb-ao/node
mkdir /dev/shm/asb-ao
cat > /dev/shm/asb-ao/input.auth
`

func bootstrap(path string) ([]byte, error) {
	bad := errors.New("expected a private Tailscale auth key file")
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm()&0077 != 0 || fi.Size() > 4096 {
		return nil, bad
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, bad
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !os.SameFile(info, fi) || info.Mode().Perm()&0077 != 0 {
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

func stage(client *ssh.Client, path string) error {
	b, err := bootstrap(path)
	if err != nil {
		return err
	}
	defer clear(b)
	s, err := client.NewSession()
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
