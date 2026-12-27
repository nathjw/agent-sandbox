package main

import (
	"context"
	"crypto/tls"
	"errors"
	"log"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"tailscale.com/client/local"
	"tailscale.com/ipn"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/ipn/store/mem"
	"tailscale.com/tailcfg"
	"tailscale.com/types/key"
)

// Reuse only the private state of this instance. A restart cannot silently
// turn missing, corrupt or revoked state into a freshly enrolled device.
func retainedInput(dir, path string) (string, error) {
	bad := errors.New("invalid private node state or conflicting enrolment input")
	for _, key := range []string{"TS_AUTHKEY", "TS_AUTH_KEY", "TS_CLIENT_ID", "TS_CLIENT_SECRET",
		"TS_ID_TOKEN", "TS_AUDIENCE", "TS_DEBUG_ACME_DIRECTORY_URL"} {
		if os.Getenv(key) != "" {
			return "", bad
		}
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		return "", bad
	}
	state := filepath.Join(dir, "tailscaled.state")
	file, err := os.Lstat(state)
	if errors.Is(err, os.ErrNotExist) {
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != 0 {
			return "", bad
		}
		return consumeKey(path)
	}
	if err != nil || !file.Mode().IsRegular() || file.Mode().Perm()&0077 != 0 || file.Size() == 0 {
		return "", bad
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		return "", bad
	}
	// An empty store would otherwise let tsnet create a new machine key.
	data, err := os.ReadFile(state)
	defer clear(data)
	var store mem.Store
	if err != nil || store.LoadFromJSON(data) != nil {
		return "", bad
	}
	raw, err := store.ReadState(ipn.MachineKeyStateKey)
	defer clear(raw)
	var machine key.MachinePrivate
	if err != nil || machine.UnmarshalText(raw) != nil || machine.IsZero() {
		return "", bad
	}
	return "", nil
}

var machineDNS = regexp.MustCompile(`^[a-z0-9-]+\.[a-z0-9-]+\.ts\.net$`)

// Certificate issuance publishes a name. Do not order for a renamed device,
// an unrelated domain or a wildcard supplied by a client.
func approvedName(st *ipnstate.Status, hostname string) (string, error) {
	if st == nil || st.CurrentTailnet == nil || !st.CurrentTailnet.MagicDNSEnabled || st.Self == nil {
		return "", errors.New("managed HTTPS requires MagicDNS")
	}
	name := strings.TrimSuffix(st.Self.DNSName, ".")
	if !machineDNS.MatchString(name) || !strings.HasPrefix(name, hostname+".") || !slices.Contains(st.CertDomains, name) {
		return "", errors.New("managed HTTPS requires the requested machine name and HTTPS enabled")
	}
	return name, nil
}

type certificateClient interface {
	CertPair(context.Context, string) ([]byte, []byte, error)
	CertStatus(context.Context, string) (*tailcfg.C2NTLSCertInfo, error)
}

type managedCertificate struct {
	name   string
	client certificateClient
}

// Never pass client-controlled SNI to ACME. Even a failed handshake
// can publish a renamed node in Certificate Transparency.
func (m managedCertificate) listener(ln net.Listener) net.Listener {
	return tls.NewListener(ln, &tls.Config{GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
		if m.name == "" || !strings.EqualFold(hello.ServerName, m.name) {
			return nil, errors.New("unapproved server name")
		}
		cert, key, err := m.client.CertPair(hello.Context(), m.name)
		defer clear(key)
		if err != nil {
			return nil, errors.New("managed certificate unavailable")
		}
		pair, err := tls.X509KeyPair(cert, key)
		if err != nil {
			return nil, errors.New("invalid managed certificate")
		}
		return &pair, nil
	}})
}

// CertStatus only reads the cache. Request the approved pair at startup
// and periodically even when the listener is idle or unready. CertPair
// reuses a valid cached certificate and schedules renewal when due.
func (m managedCertificate) maintain(ctx context.Context) {
	for ctx.Err() == nil {
		attempt, cancel := context.WithTimeout(ctx, 2*time.Minute)
		_, key, err := m.client.CertPair(attempt, m.name)
		clear(key)
		cancel()
		delay := 5 * time.Minute
		if err != nil && ctx.Err() == nil {
			if retry, ok := local.RateLimitRetryAfter(err); ok {
				delay = max(delay, retry)
			}
			log.Print("managed certificate unavailable, retrying after cooldown")
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

func (m managedCertificate) ready(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	status, err := m.client.CertStatus(ctx, m.name)
	return usableCertificate(status, err)
}

func usableCertificate(status *tailcfg.C2NTLSCertInfo, err error) bool {
	return err == nil && status != nil && status.Valid && !status.Missing && !status.Expired && status.Error == ""
}

func recordEndpoint(dir string, ip netip.Addr, name string) error {
	bad := errors.New("private HTTPS endpoint output unavailable")
	if !ip.Is4() || !machineDNS.MatchString(name) {
		return bad
	}
	f, err := os.CreateTemp(dir, ".endpoint-*")
	if err != nil {
		return bad
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(ip.String() + "\n" + name + "\n")
	if f.Close() != nil || err != nil || os.Rename(f.Name(), filepath.Join(dir, "endpoint")) != nil {
		return bad
	}
	return nil
}
