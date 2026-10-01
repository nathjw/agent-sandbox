package guest

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// HostKeyPaths is the CLI-managed key pair (§constants: ~/.asb/ssh/id_ed25519,
// ed25519 ONLY for the template token; pre-existing ~/.ssh keys may be used
// for connections but NEVER for the template token).
type HostKeyPaths struct {
	PrivateKey string
	PublicKey  string
}

// EnsureHostKey loads or generates the CLI-managed ed25519 key at
// <stateRoot>/ssh/id_ed25519[.pub] (in-process generation — no ssh-keygen
// dependency; OpenSSH-compatible authorized_keys format).
func EnsureHostKey(stateRoot string) (HostKeyPaths, error) {
	dir := filepath.Join(stateRoot, "ssh")
	privPath := filepath.Join(dir, "id_ed25519")
	pubPath := privPath + ".pub"
	if _, err := os.Stat(privPath); err == nil {
		if _, err := os.Stat(pubPath); err == nil {
			return HostKeyPaths{privPath, pubPath}, nil
		}
		// regenerate pubkey from the private key
		privBytes, err := os.ReadFile(privPath)
		if err != nil {
			return HostKeyPaths{}, err
		}
		pub, err := derivePubOpenSSH(privBytes)
		if err != nil {
			return HostKeyPaths{}, err
		}
		comment := "asb " + hostnameLabel()
		if err := os.WriteFile(pubPath, []byte(pub+" "+comment+"\n"), 0o644); err != nil {
			return HostKeyPaths{}, err
		}
		return HostKeyPaths{privPath, pubPath}, nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return HostKeyPaths{}, err
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return HostKeyPaths{}, err
	}
	// private key: OpenSSH format is complex; PKCS#8 PEM is accepted by
	// x/crypto/ssh (ParsePrivateKey) and by ssh.exe (PEM PRIVATE KEY).
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return HostKeyPaths{}, err
	}
	privPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	if err := os.WriteFile(privPath, privPEM, 0o600); err != nil {
		return HostKeyPaths{}, err
	}
	pubOpenSSH, err := openSSHPubkey(pub)
	if err != nil {
		return HostKeyPaths{}, err
	}
	comment := "asb " + hostnameLabel()
	if err := os.WriteFile(pubPath, []byte(pubOpenSSH+" "+comment+"\n"), 0o644); err != nil {
		return HostKeyPaths{}, err
	}
	return HostKeyPaths{privPath, pubPath}, nil
}

// openSSHPubkey marshals an ed25519 public key into authorized_keys wire form.
func openSSHPubkey(pub ed25519.PublicKey) (string, error) {
	// string "ssh-ed25519" + blob: len-prefixed algorithm + len-prefixed key
	blob := append(sshString([]byte("ssh-ed25519")), sshString(pub)...)
	return "ssh-ed25519 " + base64.StdEncoding.EncodeToString(blob), nil
}

func sshString(b []byte) []byte {
	out := make([]byte, 4+len(b))
	out[0] = byte(len(b) >> 24)
	out[1] = byte(len(b) >> 16)
	out[2] = byte(len(b) >> 8)
	out[3] = byte(len(b))
	copy(out[4:], b)
	return out
}

// derivePubOpenSSH regenerates the .pub body from a PEM private key.
func derivePubOpenSSH(privPEM []byte) (string, error) {
	block, _ := pem.Decode(privPEM)
	if block == nil {
		return "", fmt.Errorf("private key is not PEM")
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return "", err
	}
	ed, ok := k.(ed25519.PrivateKey)
	if !ok {
		return "", fmt.Errorf("private key is not ed25519")
	}
	return openSSHPubkey(ed.Public().(ed25519.PublicKey))
}

func hostnameLabel() string {
	h, err := os.Hostname()
	if err != nil || h == "" {
		return runtime.GOOS
	}
	return strings.ToLower(h)
}

// LoadHostPrivateKey reads the private key bytes for SSH auth.
func LoadHostPrivateKey(paths HostKeyPaths) ([]byte, error) {
	return os.ReadFile(paths.PrivateKey)
}

// ReadHostPublicKey returns the .pub body (one line, no comment) for the
// template substitution token (§06).
func ReadHostPublicKey(paths HostKeyPaths) (string, error) {
	raw, err := os.ReadFile(paths.PublicKey)
	if err != nil {
		return "", err
	}
	line := strings.TrimSpace(string(raw))
	// "ssh-ed25519 <b64> <comment>" → key-type + b64 (the authorized_keys body)
	parts := strings.SplitN(line, " ", 3)
	if len(parts) < 2 {
		return "", fmt.Errorf("malformed public key file %s", paths.PublicKey)
	}
	return parts[0] + " " + parts[1], nil
}
