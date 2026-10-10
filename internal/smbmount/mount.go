package smbmount

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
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
	// SandboxIP is the KVP-reported mgmt IPv4 (fallback UNC host).
	SandboxIP string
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

// Mount runs the §16 flow: ensure per-sandbox password → staged
// /root/.asb-smbpasswd → smbpasswd -s -a agent → enable --now smbd →
// WNetUseConnectionW. Returns the mapped drive letter + which UNC form
// won (name vs IP - surfaced to the user, §16 mount UX).
func (f *MountFlow) Mount(ctx context.Context) (string, string, error) {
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
	// host side (§16 mount UX): try the user-facing .mshome.net name first;
	// a transient name-resolution/netpath failure (53/67 - the Default
	// Switch DNS is flaky at cold-VPN moments) retries once, then falls
	// back to the KVP IP before giving up.
	nameUNC := fmt.Sprintf(`\\%s.mshome.net\data`, f.VMName)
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
	var lastErr error
	for _, cand := range candidates {
		// one transient-failure retry per candidate (67/53 blips resolve
		// within a second; the user should not have to re-run)
		for attempt := 0; attempt < 2; attempt++ {
			f.statusf("connecting %s (SMB)", displayUNC(cand.unc))
			used, err := Map(cand.unc, f.DriveLetter, "agent", pw)
			if err == nil {
				return used, cand.kind, nil
			}
			lastErr = err
			if !isTransientSMBError(err) || attempt == 1 {
				break
			}
			f.statusf("retrying %s (transient SMB failure)", displayUNC(cand.unc))
			select {
			case <-ctx.Done():
				return "", "", ctx.Err()
			case <-time.After(time.Second):
			}
		}
	}
	return "", "", lastErr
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

// Unmount stops smbd (leave disabled; state remains, §16) and disconnects
// the drive when one is given.
func (f *MountFlow) Unmount(ctx context.Context, drive string) error {
	f.statusf("stopping smbd in the sandbox")
	body := "sudo systemctl stop smbd"
	if _, _, _, err := f.Guest.ExecRoot(ctx, body, 30*time.Second); err != nil {
		return err
	}
	if drive != "" {
		f.statusf("disconnecting %s", drive)
		return Unmap(drive)
	}
	return nil
}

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
