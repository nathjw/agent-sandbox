package main

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"tailscale.com/ipn"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/ipn/store/mem"
	"tailscale.com/tailcfg"
	"tailscale.com/tsnet"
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

// Prime the same local cache used by tsnet.ListenTLS. A slow ACME order
// must not consume a mobile client's first TLS handshake timeout.
func primeCertificate(ctx context.Context, node *tsnet.Server, name string) error {
	lc, err := node.LocalClient()
	if err != nil {
		return errors.New("local certificate client unavailable")
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	_, key, err := lc.CertPair(ctx, name)
	clear(key)
	if err != nil {
		return errors.New("managed certificate unavailable, check ACME egress, DNS and issuance limits")
	}
	return nil
}

func certificateReady(ctx context.Context, node *tsnet.Server, name string) bool {
	lc, err := node.LocalClient()
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	status, err := lc.CertStatus(ctx, name)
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
