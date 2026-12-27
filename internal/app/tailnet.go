package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"asb/internal/agents"
	"asb/internal/config"
	"asb/internal/guest"
	"asb/internal/harnesses"
	"asb/internal/state"
	"asb/internal/tailnet"
)

// ValidateTailnet rejects service overrides, workspace seeds and profiles
// that cannot support managed HTTPS before provisioning or contacting AO.
func ValidateTailnet(root string, m *harnesses.Manifest) error {
	p, err := config.Load(root, m.Tailnet.Profile)
	if err != nil {
		return err
	}
	if err := validatePublisherProfile(p); err != nil {
		return err
	}
	agent, dir, err := agents.Load(root, "tailnet")
	if err != nil {
		return err
	}
	if agent.Install != "" || agent.Software != nil || agent.GlobalConfigHarness != "" || agent.CLIName != "" || agent.Run != "/usr/bin/true" || agent.Health != "/usr/bin/true" {
		return errors.New("tailnet requires the inert tailnet agent")
	}
	for _, path := range []string{filepath.Join(dir, "config"), harnesses.ConfigDir(root, m.Name)} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			return fmt.Errorf("tailnet does not accept config seeds at %s", path)
		}
	}
	return nil
}

func validatePublisherProfile(p *config.Profile) error {
	if p.Distro.ID != "ubuntu" || len(p.TailscaleRelays) == 0 {
		return errors.New("tailnet requires a dedicated Ubuntu profile with tailscaleRelays")
	}
	entries, err := config.EffectiveAllowlist(p, "")
	if err != nil {
		return err
	}
	if !slices.Contains(entries, "acme-v02.api.letsencrypt.org:443") {
		return errors.New("tailnet requires acme-v02.api.letsencrypt.org:443 for managed HTTPS")
	}
	return nil
}

// CheckTailnetBinding rejects a reused VM, an unexpected host identity or
// other workloads before a credential or an AO stream enters the guest.
func CheckTailnetBinding(st *state.State, m *harnesses.Manifest, hostID string) error {
	b := st.Config.Tailnet
	if b == nil || m.Tailnet == nil || b.Harness != m.Name || b.Hostname != m.Tailnet.Hostname || b.HostID != hostID ||
		st.ID != m.Tailnet.SandboxID() || st.Config.ProfileName != m.Tailnet.Profile {
		return fmt.Errorf("sandbox %q is reserved for its original harness, hostname, profile and AO identity", st.ID)
	}
	if st.Status != state.StatusReady || st.VMS == nil || st.Config.Nested || len(st.Workspaces) != 1 || len(st.HostServices)+len(st.DirectRules)+len(st.WebSocketGrants) != 0 {
		return fmt.Errorf("tailnet requires a ready, dedicated publisher pair for %s", st.ID)
	}
	ws := st.Workspaces[0]
	if ws.Name != "default" || ws.HostPath != nil || ws.Agent != "tailnet" || len(ws.Agents) > 1 {
		return errors.New("tailnet requires an isolated workspace with only the tailnet agent")
	}
	for name := range st.Harnesses {
		if name != m.Name {
			return errors.New("another harness uses this publisher")
		}
	}
	_, err := guest.PublisherKey(st.VMS.PublisherHostKey)
	return err
}

// LoadTailnet brings up the pair and installs the embedded bundle using
// the same manifest snapshot that selected the verified secondary.
func (r *RunFlow) LoadTailnet(ctx context.Context, m *harnesses.Manifest, hostID, authFile, bundle string) (*guest.Client, error) {
	id := m.Tailnet.SandboxID()
	unlock, err := r.lockHarness(ctx, id)
	if err != nil {
		return nil, err
	}
	defer unlock()
	opts := LoadOptions{BundlePath: bundle, tailnetHostID: hostID, tailnetAuth: authFile}
	if _, err := r.loadHarnessLocked(ctx, id, m, opts); err != nil {
		return nil, err
	}
	st, err := r.loadState(id)
	if err != nil {
		return nil, err
	}
	if err := CheckTailnetBinding(st, m, hostID); err != nil {
		return nil, err
	}
	sb := &GuestAdapter{VMName: st.VMS.Sandbox.Name, Key: r.guestKey(), ResolveIP: r.resolveVMIP, PublisherHostKey: st.VMS.PublisherHostKey}
	return sb.connect(ctx)
}

func prepareTailnet(ctx context.Context, sb *GuestAdapter, authFile string, installed bool) error {
	c, err := sb.connect(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	return tailnet.Prepare(ctx, c, authFile, installed)
}
