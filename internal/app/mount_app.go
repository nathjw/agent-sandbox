// SMB mount/unmount app-wiring (§16): password store adapter + guest exec
// adapter + the flow entry points. Split from verbs.go.
package app

import (
	"asb/internal/guest"
	"asb/internal/secrets"
	"asb/internal/smbmount"
	"asb/internal/state"
	"context"
	"fmt"
	"time"
)

// mountSandbox runs the §16 SMB flow: per-sandbox __smb password → staged
// smbpasswd → smbd enable → WNetUseConnectionW (drive appears).
func mountSandbox(ctx context.Context, env *Env, st *state.State, drive string) error {
	if st.VMS == nil {
		return fmt.Errorf("sandbox '%s' has no VM record", st.ID)
	}
	// The UNC must target the MGMT NIC (the host-facing path); the privnet
	// IP in state is guest-side only (§04). ONE snapshot serves the IP
	// resolution AND every SSH dial in this invocation (F: the flow used to
	// spawn 3 Get-VMNetworkAdapter queries - one at the flow entry + one per
	// GuestAdapter dial retry).
	snap := ensureSnapshot(env, st, nil)
	mgmtIP, ipErr := snap.IP(ctx, st.VMS.Sandbox.Name)
	if ipErr != nil {
		// degraded: the name-based UNC still works when DNS resolves; keep
		// going but record why the IP fallback is unavailable (§debug)
		Logf("mount mgmt-ip unavailable for %s (no IP fallback): %v", st.VMS.Sandbox.Name, ipErr)
	}
	resolver := snap.ResolveIP()
	flow := &smbmount.MountFlow{
		Guest:       &mountGuest{g: &GuestAdapter{VMName: st.VMS.Sandbox.Name, Key: loadGuestKey(env), ResolveIP: resolver}},
		VMName:      st.VMS.Sandbox.Name,
		SandboxIP:   mgmtIP,
		DNSSuffix:   dnsSuffix(),
		Store:       &smbStore{env: env, scope: st.ID},
		DriveLetter: drive,
		Status:      env.ConsoleStatus(),
	}
	used, kind, err := flow.Mount(ctx)
	if err != nil {
		return err
	}
	env.Console.Info("mapped %s → %s (share: %s via %s, user: agent)", st.VMS.Sandbox.Name, used, st.VMS.Sandbox.Name+dnsSuffix()+"/data", kind)
	return nil
}

// unmountSandbox stops smbd + disconnects the drive (§16). The letter
// resolution rides the invocation snapshot (one spawn, shared with the
// smbd-stop dial); the mapped-letter discovery is MPR-side (no spawn).
func unmountSandbox(ctx context.Context, env *Env, st *state.State, drive string) error {
	if st.VMS == nil {
		return fmt.Errorf("sandbox '%s' has no VM record", st.ID)
	}
	snap := ensureSnapshot(env, st, nil)
	mgmtIP, _ := snap.IP(ctx, st.VMS.Sandbox.Name)
	flow := &smbmount.MountFlow{
		Guest:     &mountGuest{g: &GuestAdapter{VMName: st.VMS.Sandbox.Name, Key: loadGuestKey(env), ResolveIP: snap.ResolveIP()}},
		VMName:    st.VMS.Sandbox.Name,
		SandboxIP: mgmtIP,
		DNSSuffix: dnsSuffix(),
		Status:    env.ConsoleStatus(),
	}
	if err := flow.Unmount(ctx, drive); err != nil {
		return err
	}
	if drive == "" {
		env.Console.Info("unmounted '%s' (smbd stopped; every mapping for this sandbox disconnected)", st.ID)
	} else {
		env.Console.Info("unmapped %s (smbd stopped)", drive)
	}
	return nil
}

// mountGuest adapts GuestAdapter to smbmount.GuestExec.
type mountGuest struct{ g *GuestAdapter }

func (m *mountGuest) ExecRoot(ctx context.Context, body string, t time.Duration) (int, string, string, error) {
	return m.g.execRoot(ctx, guest.RootBashScriptInvocation("smb-mount", body), t)
}
func (m *mountGuest) PushText(ctx context.Context, content []byte, finalPath, mode, owner string) error {
	return m.g.pushText(ctx, content, finalPath, mode, owner)
}

// smbStore adapts the secrets store to smbmount.SecretStore (__smb logical).
type smbStore struct {
	env   *Env
	scope string
}

func (s *smbStore) GetSMB(string) (string, bool) {
	store := secrets.NewStore(s.env.StateRoot)
	sec, err := store.Get(s.scope, "__smb")
	if err != nil || sec == nil {
		return "", false
	}
	return sec.Reveal(), true
}

func (s *smbStore) SetSMB(_, pw string) error {
	store := secrets.NewStore(s.env.StateRoot)
	return store.Set(s.scope, "__smb", secrets.NewSecret(pw), nil)
}
