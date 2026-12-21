package guest

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	gossh "golang.org/x/crypto/ssh"
)

// HostKeyPaths is the CLI-managed key pair (~/.asb/ssh/id_ed25519,
// ed25519 ONLY for the template token; pre-existing ~/.ssh keys may be used
// for connections but NEVER for the template token).
type HostKeyPaths struct {
	PrivateKey string
	PublicKey  string
}

// EnsureHostKey loads or generates the CLI-managed ed25519 key at
// <stateRoot>/ssh/id_ed25519[.pub] (in-process generation — no ssh-keygen
// dependency; OpenSSH-compatible authorized_keys format). The private key is
// stored in the OpenSSH format (x/crypto/ssh.MarshalPrivateKey) so ssh.exe can
// load it directly; a legacy PKCS#8 PEM file is re-marshalled in place with
// the SAME key material (authorized_keys on the VMs keeps working, no
// template rebuild).
func EnsureHostKey(stateRoot string) (HostKeyPaths, error) {
	dir := filepath.Join(stateRoot, "ssh")
	privPath := filepath.Join(dir, "id_ed25519")
	pubPath := privPath + ".pub"
	if _, err := os.Stat(privPath); err == nil {
		if err := ProtectHostKey(privPath); err != nil {
			return HostKeyPaths{}, err
		}
		if err := migrateToOpenSSHFormat(privPath); err != nil {
			return HostKeyPaths{}, err
		}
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
	// private key: OpenSSH format (what ssh-keygen writes; ssh.exe AND
	// x/crypto/ssh both parse it).
	block, err := gossh.MarshalPrivateKey(priv, "asb "+hostnameLabel())
	if err != nil {
		return HostKeyPaths{}, err
	}
	file, err := os.OpenFile(privPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return HostKeyPaths{}, err
	}
	if err := writePrivateKey(file, pemEncode(block)); err != nil {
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

// migrateToOpenSSHFormat rewrites a legacy PKCS#8 PEM private key file into
// the OpenSSH format in place (same key material; idempotent — an OpenSSH
// format file is left untouched). The CLI reads it via ParseRawPrivateKey,
// which accepts both shapes, but ssh.exe only accepts the OpenSSH one.
func migrateToOpenSSHFormat(privPath string) error {
	raw, err := os.ReadFile(privPath)
	if err != nil {
		return err
	}
	if isOpenSSHPEM(raw) {
		return nil // already migrated
	}
	key, err := gossh.ParseRawPrivateKey(raw)
	if err != nil {
		return fmt.Errorf("private key %s unparseable: %w", privPath, err)
	}
	ed, ok := key.(ed25519.PrivateKey)
	if !ok {
		return fmt.Errorf("private key %s is not ed25519", privPath)
	}
	block, err := gossh.MarshalPrivateKey(ed, "asb "+hostnameLabel())
	if err != nil {
		return err
	}
	// atomic rewrite: the host private key is the ONLY copy —
	// a truncate-then-write crash mid-write would destroy it and make every
	// existing VM pair unreachable. tmp (0600) + rename instead.
	tmp, err := os.CreateTemp(filepath.Dir(privPath), ".private-key-*")
	if err != nil {
		return err
	}
	if err := writePrivateKey(tmp, pemEncode(block)); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), privPath); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	return nil
}

// Restrict newly created files before writing any key material, including
// the temporary file used to migrate an existing key.
func writePrivateKey(file *os.File, data []byte) error {
	err := ProtectHostKey(file.Name())
	if err == nil {
		_, err = file.Write(data)
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(file.Name())
	}
	return err
}

// writeFileAtomic rewrites path crash-safely: write to path+".asb-tmp" then
// os.Rename over the target, so a mid-write failure never truncates the
// original. Existing permissions are preserved; perm applies to new files.
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	if fi, err := os.Stat(path); err == nil {
		perm = fi.Mode().Perm()
	}
	tmp := path + ".asb-tmp"
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// isOpenSSHPEM reports whether the PEM payload declares the OpenSSH
// "openssh-key-v1" private-key magic.
func isOpenSSHPEM(raw []byte) bool {
	return strings.Contains(string(raw), "OPENSSH PRIVATE KEY")
}

// pemEncode renders a MarshalPrivateKey PEM block with a trailing newline.
func pemEncode(block *pem.Block) []byte {
	var buf bytes.Buffer
	if err := pem.Encode(&buf, block); err != nil {
		return nil
	}
	return buf.Bytes()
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

// derivePubOpenSSH regenerates the .pub body from a PEM private key
// (PKCS#8 or OpenSSH format; ParseRawPrivateKey returns a value for PKCS#8
// and a *ed25519.PrivateKey pointer for the OpenSSH container).
func derivePubOpenSSH(privPEM []byte) (string, error) {
	k, err := gossh.ParseRawPrivateKey(privPEM)
	if err != nil {
		return "", err
	}
	ed, ok := k.(ed25519.PrivateKey)
	if !ok {
		p, ok2 := k.(*ed25519.PrivateKey)
		if !ok2 {
			return "", fmt.Errorf("private key is not ed25519")
		}
		ed = *p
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
// template substitution token.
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
