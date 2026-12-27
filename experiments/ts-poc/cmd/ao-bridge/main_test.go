package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/crypto/ssh"
)

func TestPinnedSSH(t *testing.T) {
	dir := t.TempDir()
	key, pin := filepath.Join(dir, "key"), filepath.Join(dir, "host.pub")
	gen := func() (ssh.PublicKey, *pem.Block) {
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		host, err := ssh.NewPublicKey(pub)
		if err != nil {
			t.Fatal(err)
		}
		k, err := ssh.MarshalPrivateKey(priv, "fixture")
		if err != nil {
			t.Fatal(err)
		}
		return host, k
	}
	host, _ := gen()
	client, k := gen()
	if err := os.WriteFile(key, pem.EncodeToMemory(k), 0600); err != nil {
		t.Fatal(err)
	}
	b := ssh.MarshalAuthorizedKey(host)
	if err := os.WriteFile(pin, b, 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := credentials(key, pin)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.User != "agent" || cfg.HostKeyCallback("", nil, host) != nil || cfg.HostKeyCallback("", nil, client) == nil {
		t.Fatal("SSH pin or user mismatch")
	}
	if err := os.WriteFile(pin, append(b, b...), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := credentials(key, pin); err == nil {
		t.Fatal("accepted multiple host keys")
	}
}

func TestPrivateBootstrap(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "input")
	for _, key := range []string{"", "tskey-auth-", "tskey-auth-example\nextra", "test", "tskey-auth-example\n"} {
		if err := os.WriteFile(path, []byte(key), 0600); err != nil {
			t.Fatal(err)
		}
		got, err := bootstrap(path)
		if key == "tskey-auth-example\n" {
			if err != nil || string(got) != key {
				t.Fatal("private key rejected")
			}
		} else if err == nil {
			t.Fatal("accepted invalid key")
		}
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := bootstrap(path); err == nil {
		t.Fatal("accepted public input")
	}
}
