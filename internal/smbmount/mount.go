package smbmount

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"
)

// MountFlow carries what the host side needs to mount one sandbox's data
// share (§16).
type MountFlow struct {
	// Guest executes the smbpasswd + smbd enable (wired by the caller).
	Guest GuestExec
	// VMName is the sandbox VM name (UNC host).
	VMName string
	// SandboxIP is the provider-reported mgmt IPv4 (fallback UNC host).
	SandboxIP string
	// DNSSuffix is the management DNS suffix the VM name resolves under
	// (C7 — passed in by app from the provider; this package does not
	// import virt). Composed as `\\<VMName><DNSSuffix>\data`.
	DNSSuffix string
	// Store is the credential store surface (__smb logical, §16).
	Store SecretStore
	// DriveLetter picker ("" = highest free D..Z; §16 free-drive-letter.ps1).
	DriveLetter string
	// Status receives per-sub-step progress lines (spinner surface; nil-safe).
	Status func(format string, args ...any)
}

// GuestExec is the guest channel surface (root bash exec).
type GuestExec interface {
	ExecRoot(ctx context.Context, body string, timeout time.Duration) (exit int, stdout, stderr string, err error)
	PushText(ctx context.Context, content []byte, finalPath, mode, owner string) error
}

// SecretStore persists the per-sandbox SMB password under logical `__smb`
// (§16: credential-store loss → next mount regenerates).
type SecretStore interface {
	GetSMB(scope string) (string, bool)
	SetSMB(scope, password string) error
}

func (f *MountFlow) statusf(format string, args ...any) {
	if f.Status != nil {
		f.Status(format, args...)
	}
}

// nameUNC composes the name-form UNC for this sandbox: the VM name under the
// management DNS suffix passed in by app (C7 — the provider owns the
// suffix; this package never hardcodes it).
func (f *MountFlow) nameUNC() string {
	return fmt.Sprintf(`\\%s%s\data`, f.VMName, f.DNSSuffix)
}

// Mount runs the §16 flow: ensure per-sandbox password → staged
// /root/.asb-smbpasswd → smbpasswd -s -a agent → enable --now smbd →
// WNetUseConnectionW. Returns the mapped drive letter + which UNC form
// won (name vs IP - surfaced to the user, §16 mount UX).
func (f *MountFlow) Mount(ctx context.Context) (string, string, error) {
	// Idempotency gate FIRST (§16): an alive mapping short-circuits BEFORE
	// any guest work (no SSH dials, no smbpasswd round-trip). Stale mappings
	// get reconnected in place below.
	nameUNC0 := f.nameUNC()
	ipUNC0 := ""
	if f.SandboxIP != "" {
		ipUNC0 = fmt.Sprintf(`\\%s\data`, f.SandboxIP)
	}
	for _, gate := range []struct {
		unc, kind string
	}{{nameUNC0, "name"}, {ipUNC0, "ip"}} {
		if gate.unc == "" {
			continue
		}
		if existing := ResolveDriveByRemoteFunc(gate.unc); existing != "" {
			if MappedOKFunc(existing) {
				f.statusf("already mounted on %s (nothing to do)", existing)
				return existing, gate.kind, nil
			}
			f.statusf("reconnecting stale mapping on %s", existing)
			_ = UnmapFor(gate.unc, existing)
		}
	}
	f.statusf("preparing guest credentials (smbpasswd)")
	// per-sandbox password: 24 chars from the §16 charset, crypto-random;
	// regenerate when the store lacks one (smbpasswd -a updates the entry)
	// Password discipline (§16): ALWAYS (re)apply smbpasswd - `smbpasswd -a`
	// updates the guest entry, making host-store and guest agree every mount.
	// Generate a fresh password only when the store lacks a well-formed one.
	pw, ok := f.Store.GetSMB("__smb")
	if !ok || len(pw) != 24 {
		pw = NewSMBPassword()
		if err := f.Store.SetSMB("__smb", pw); err != nil {
			return "", "", fmt.Errorf("store __smb: %w", err)
		}
	}
	// staged file (0600) → smbpasswd reads stdin; never argv (§16).
	// smbpasswd -s reads TWO lines (new password + confirmation).
	if err := f.Guest.PushText(ctx, []byte(pw+"\n"+pw+"\n"), "/root/.asb-smbpasswd", "0600", "root:root"); err != nil {
		return "", "", fmt.Errorf("stage smbpasswd file: %w", err)
	}
	f.statusf("enabling smbd in the sandbox")
	body := "sudo smbpasswd -s -a agent < /root/.asb-smbpasswd && shred -u /root/.asb-smbpasswd && " +
		"(systemctl list-unit-files smbd.service --no-legend --no-pager | grep -q smbd) && " +
		"sudo systemctl enable --now smbd"
	exit, _, stderr, err := f.Guest.ExecRoot(ctx, body, 60*time.Second)
	if err != nil {
		return "", "", err
	}
	if exit != 0 {
		return "", "", fmt.Errorf("smbd enable exit %d: %s", exit, stderr)
	}
	// host side (§16 mount UX): idempotency gate FIRST - already mapped and
	// alive → report the existing letter, zero guest/host work. Then try the
	// user-facing provider-DNS name; a transient name-resolution/netpath
	// failure (53/67 - the Default Switch DNS is flaky at cold-VPN moments)
	// retries with escalating backoff, then falls back to the reported IP.
	// A name that cannot resolve at all (e.g. NRPT rule absent on this host)
	// is SKIPPED after the first verdict rather than burned twice.
	nameUNC := f.nameUNC()
	ipUNC := ""
	if f.SandboxIP != "" {
		ipUNC = fmt.Sprintf(`\\%s\data`, f.SandboxIP)
	}

	// candidate list: name first (the user-facing path), IP as fallback
	candidates := []struct {
		unc  string
		kind string
	}{{nameUNC, "name"}}
	if ipUNC != "" {
		candidates = append(candidates, struct {
			unc  string
			kind string
		}{ipUNC, "ip"})
	}
	// escalating retry budget: transient SMB blips (SMB client reconnect,
	// Default-Switch DNS settling) resolve within seconds; 4 attempts per
	// candidate × ~2s/4s/6s waits ≈ up to ~24s before the IP fallback.
	// escalating schedule; retryWaits is a var so tests can collapse the
	// sleeps (§22: timing is production policy, tested for COUNT not duration).
	waits := retryWaits
	var lastErr error
	for _, cand := range candidates {
		for attempt := 0; attempt <= len(waits); attempt++ {
			// resolvability gate: a name-UNC whose host does not resolve
			// fails 67/53 instantly and deterministically - probing it twice
			// is pure waste (audit: 2 name attempts + sleeps burned on a
			// host with no provider DNS). One gate probe, skip on verdict.
			if cand.kind == "name" && !nameResolvableFunc(f.VMName + f.DNSSuffix) {
				f.statusf("skipping %s (host name does not resolve on this machine)", displayUNC(cand.unc))
				break
			}
			f.statusf("connecting %s (SMB)", displayUNC(cand.unc))
			used, err := mapFunc(cand.unc, f.DriveLetter, "agent", pw)
			if err == nil {
				return used, cand.kind, nil
			}
			lastErr = err
			if !isTransientSMBError(err) || attempt == len(waits) {
				break
			}
			f.statusf("retrying %s (transient SMB failure)", displayUNC(cand.unc))
			select {
			case <-ctx.Done():
				return "", "", ctx.Err()
			case <-time.After(waits[attempt]):
			}
		}
	}
	return "", "", lastErr
}

// nameResolvable probes whether the host name resolves (DNS/NRPT gate for
// the name-based UNC). Cheap single lookup; false on any resolution error.
func nameResolvable(host string) bool {
	addrs, err := net.LookupHost(host)
	return err == nil && len(addrs) > 0
}

// displayUNC masks the UNC for status lines (keep it short: host+share).
func displayUNC(unc string) string {
	return strings.TrimPrefix(strings.TrimPrefix(unc, `\\`), `\`)
}

// isTransientSMBError reports whether an MPR failure is worth one retry
// (netpath/name blips) versus a definitive auth/param verdict (1326/86/85).
func isTransientSMBError(err error) bool {
	var mprErr *MPRError
	if errors.As(err, &mprErr) {
		return mprErr.Code == errBadNetName || mprErr.Code == 53 || mprErr.Code == 67 || mprErr.Code == 121 || mprErr.Code == 1231
	}
	return false
}

// Unmount stops smbd (leave disabled; state remains, §16), then disconnects
// every mapping this sandbox owns. drive (nullable) is an explicit letter;
// when empty, BOTH UNC forms (name + IP) are enumerated via MPR - the last
// mount may have connected through either (audit/UX: the Get-SmbMapping
// name-keyed lookup missed IP-formed mappings entirely, and forced cancels
// are verified per §16 so no ghosted Explorer entries survive).
func (f *MountFlow) Unmount(ctx context.Context, drive string) error {
	f.statusf("stopping smbd in the sandbox")
	body := "sudo systemctl stop smbd"
	if _, _, _, err := f.Guest.ExecRoot(ctx, body, 30*time.Second); err != nil {
		return err
	}
	nameUNC := f.nameUNC()
	ipUNC := ""
	if f.SandboxIP != "" {
		ipUNC = fmt.Sprintf(`\\%s\data`, f.SandboxIP)
	}
	var lastErr error
	disconnect := func(drive, remote string) {
		if drive == "" && remote == "" {
			return
		}
		f.statusf("disconnecting %s", driveLabel(drive, remote))
		if err := UnmapFor(remote, drive); err != nil {
			lastErr = err
		}
	}
	if drive != "" {
		// explicit letter: cancel it plus its remote (whichever form it is)
		remote := nameUNC
		if r, err := driveRemote(drive); err == nil && r != "" {
			remote = r
		}
		disconnect(drive, remote)
		return lastErr
	}
	// no explicit letter: sweep both UNC forms' letters + the deviceless
	// connection records themselves. The cancel of one record can briefly
	// wedge the enumeration of another (observed live: a Disconnected letter
	// survives the first pass and clears on the second), so re-sweep until
	// both forms are gone (bounded).
	for round := 0; round < 3; round++ {
		remaining := false
		for _, remote := range []string{nameUNC, ipUNC} {
			if remote == "" {
				continue
			}
			if d := ResolveDriveByRemoteFunc(remote); d != "" {
				remaining = true
				disconnect(d, remote)
			} else {
				// deviceless connection record (mapped without a letter)
				disconnect("", remote)
			}
		}
		if !remaining {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	return lastErr
}

// driveLabel renders a status label for a disconnect step.
func driveLabel(drive, remote string) string {
	if drive != "" {
		return drive
	}
	return displayUNC(remote)
}

// retryWaits is the escalating transient-failure backoff (§16): production
// value; tests replace it to collapse sleeps.
var retryWaits = []time.Duration{2 * time.Second, 4 * time.Second, 6 * time.Second}

// Test seams (production values set in mpr_windows.go): the MPR calls and
// the DNS probe are host-Win32-bound; package-level indirection lets tests
// script their behavior without a live host SMB stack (§22 tier-2a).
var (
	mapFunc                  = Map
	ResolveDriveByRemoteFunc = ResolveDriveByRemote
	MappedOKFunc             = MappedOK
	nameResolvableFunc       = nameResolvable
)

// smbPasswordCharset is the §16 alphabet.
const smbPasswordCharset = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_=+."

// NewSMBPassword generates the 24-char crypto-random SMB password.
func NewSMBPassword() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	out := make([]byte, 24)
	for i, v := range b {
		out[i] = smbPasswordCharset[int(v)%len(smbPasswordCharset)]
	}
	return string(out)
}

// HighestFreeDrive scans Z→D for a free letter (§16; the PowerShell picker
// shape, inlined to avoid a process spawn per mount).
func HighestFreeDrive(taken func(letter string) bool) string {
	for c := byte('Z'); c >= 'D'; c-- {
		l := string(rune(c)) + ":"
		if !taken(l) {
			return l
		}
	}
	return ""
}

// NormalizeDrive normalizes "x" / "x:" / "x:\" to "X:".
func NormalizeDrive(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	s = strings.ToUpper(strings.TrimRight(s, `\/`))
	if !strings.HasSuffix(s, ":") {
		s += ":"
	}
	return s
}
