package main

import (
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"testing"

	"tailscale.com/ipn"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/ipn/store/mem"
	"tailscale.com/tailcfg"
	"tailscale.com/types/key"
)

func TestManagedConfig(t *testing.T) {
	base := []string{"serve", "--mode", "marker", "--hostname", "lab", "--key-file", "/run/input"}
	for _, extra := range [][]string{
		{"--state-dir", "/data/state"}, {"--https"}, {"--https", "--state-dir", "relative"},
		{"--https", "--state-dir", "/run"}, {"--https", "--state-dir", "/data/state", "--address-file", "/run/address"},
	} {
		if _, err := parse(append(base, extra...)); err == nil {
			t.Errorf("accepted %v", extra)
		}
	}
	cfg, err := parse(append(base, "--https", "--state-dir", "/data/state"))
	if err != nil || !cfg.https || cfg.stateDir != "/data/state" {
		t.Fatal("managed HTTPS configuration rejected")
	}
}

func TestApprovedName(t *testing.T) {
	const name = "lab.example.ts.net"
	st := &ipnstate.Status{Self: &ipnstate.PeerStatus{DNSName: name + "."},
		CurrentTailnet: &ipnstate.TailnetStatus{MagicDNSEnabled: true}, CertDomains: []string{name}}
	if got, err := approvedName(st, "lab"); err != nil || got != name {
		t.Fatal("approved name rejected")
	}
	for _, in := range []string{"lab-1.example.ts.net", "lab.example.com", "*.example.ts.net", "lab.sub.example.ts.net", ""} {
		st.Self.DNSName = in
		st.CertDomains = []string{in}
		if _, err := approvedName(st, "lab"); err == nil {
			t.Fatal("unapproved name accepted")
		}
	}
	st.Self.DNSName = name
	st.CertDomains = nil
	if _, err := approvedName(st, "lab"); err == nil {
		t.Fatal("accepted disabled HTTPS")
	}
	st.CurrentTailnet.MagicDNSEnabled = false
	st.CertDomains = []string{name}
	if _, err := approvedName(st, "lab"); err == nil {
		t.Fatal("accepted disabled MagicDNS")
	}
}

func TestRetainedInput(t *testing.T) {
	for _, k := range []string{"TS_AUTHKEY", "TS_AUTH_KEY", "TS_CLIENT_SECRET", "TS_CLIENT_ID", "TS_ID_TOKEN", "TS_AUDIENCE", "TS_DEBUG_ACME_DIRECTORY_URL"} {
		t.Setenv(k, "")
	}
	dir, input := t.TempDir(), filepath.Join(t.TempDir(), "input")
	state := filepath.Join(dir, "tailscaled.state")
	write := func(path, value string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	reject := func() {
		t.Helper()
		if _, err := retainedInput(dir, input); err == nil {
			t.Fatal("unexpected bootstrap")
		}
	}
	reject()
	const fake = "tskey-auth-test-only"
	write(input, fake)
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	reject()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if k, err := retainedInput(dir, input); k != fake || err != nil {
		t.Fatal("first bootstrap failed")
	}
	for _, invalid := range []string{"", "corrupt", "{}", `{"_machinekey":"YmFk"}`} {
		write(state, invalid)
		reject()
	}
	var store mem.Store
	machine := key.NewMachine()
	raw, err := machine.MarshalText()
	if err != nil || store.WriteState(ipn.MachineKeyStateKey, raw) != nil {
		t.Fatal("cannot generate test state")
	}
	data, err := store.ExportToJSON()
	if err != nil {
		t.Fatal(err)
	}
	write(state, string(data))
	if k, err := retainedInput(dir, input); k != "" || err != nil {
		t.Fatal("retained state requires a new key")
	}
	t.Setenv("TS_AUTHKEY", fake)
	reject()
	t.Setenv("TS_AUTHKEY", "")
	write(input, fake)
	reject()
	if err := recordEndpoint(dir, netip.MustParseAddr("192.0.2.1"), "lab.example.ts.net"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, "endpoint"))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("private endpoint permissions")
	}
	if err := os.Remove(state); err != nil {
		t.Fatal(err)
	}
	reject()
}

func TestCertificateFailure(t *testing.T) {
	valid := &tailcfg.C2NTLSCertInfo{Valid: true}
	if !usableCertificate(valid, nil) || usableCertificate(valid, errors.New("status unavailable")) {
		t.Fatal("unexpected certificate readiness")
	}
	for _, status := range []*tailcfg.C2NTLSCertInfo{
		nil, {}, {Expired: true}, {Missing: true}, {Valid: true, Error: "renewal failed"},
	} {
		if usableCertificate(status, nil) {
			t.Fatal("unavailable certificate leaves listener ready")
		}
	}
}
