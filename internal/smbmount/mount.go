package smbmount

import (
	"context"
	"crypto/rand"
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

// Mount runs the §16 flow: ensure per-sandbox password → staged
// /root/.asb-smbpasswd → smbpasswd -s -a agent → enable --now smbd →
// WNetUseConnectionW.
func (f *MountFlow) Mount(ctx context.Context) (string, error) {
	// per-sandbox password: 24 chars from the §16 charset, crypto-random;
	// regenerate when the store lacks one (smbpasswd -a updates the entry)
	// Password discipline (§16): ALWAYS (re)apply smbpasswd — `smbpasswd -a`
	// updates the guest entry, making host-store and guest agree every mount.
	// Generate a fresh password only when the store lacks a well-formed one.
	pw, ok := f.Store.GetSMB("__smb")
	if !ok || len(pw) != 24 {
		pw = NewSMBPassword()
		if err := f.Store.SetSMB("__smb", pw); err != nil {
			return "", fmt.Errorf("store __smb: %w", err)
		}
	}
	// staged file (0600) → smbpasswd reads stdin; never argv (§16).
	// smbpasswd -s reads TWO lines (new password + confirmation).
	if err := f.Guest.PushText(ctx, []byte(pw+"\n"+pw+"\n"), "/root/.asb-smbpasswd", "0600", "root:root"); err != nil {
		return "", fmt.Errorf("stage smbpasswd file: %w", err)
	}
	body := "sudo smbpasswd -s -a agent < /root/.asb-smbpasswd && shred -u /root/.asb-smbpasswd && " +
		"(systemctl list-unit-files smbd.service --no-legend --no-pager | grep -q smbd) && " +
		"sudo systemctl enable --now smbd"
	exit, _, stderr, err := f.Guest.ExecRoot(ctx, body, 60*time.Second)
	if err != nil {
		return "", err
	}
	if exit != 0 {
		return "", fmt.Errorf("smbd enable exit %d: %s", exit, stderr)
	}
	// host side: UNC against the .mshome.net name (the user-facing path);
	// fall back to the IP when the name does not resolve
	unc := fmt.Sprintf(`\\%s.mshome.net\data`, f.VMName)
	drive := f.DriveLetter
	used, err := Map(unc, drive, "agent", pw)
	if err != nil {
		// name-based UNC failed → retry against the IP (§04 DNS caveat)
		if f.SandboxIP != "" {
			unc2 := fmt.Sprintf(`\\%s\data`, f.SandboxIP)
			used, err = Map(unc2, drive, "agent", pw)
			if err != nil {
				return "", err
			}
			return used, nil
		}
		return "", err
	}
	return used, nil
}

// Unmount stops smbd (leave disabled; state remains, §16) and disconnects
// the drive when one is given.
func (f *MountFlow) Unmount(ctx context.Context, drive string) error {
	body := "sudo systemctl stop smbd"
	if _, _, _, err := f.Guest.ExecRoot(ctx, body, 30*time.Second); err != nil {
		return err
	}
	if drive != "" {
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

// NormalizeDrive normalizes "x" / "x:" / "x:\\" to "X:".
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
