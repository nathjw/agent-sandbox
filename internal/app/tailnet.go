package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"asb/internal/agents"
	"asb/internal/aobridge"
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

// Both providers attach an existing workspace disk by path. A disk left
// behind by delete --forget has no trustworthy AO or node association.
func checkPublisherDisk(env *Env, id string, st *state.State) error {
	path := env.WorkspaceVHDX(id)
	if st != nil && (st.WorkspaceDisk == nil || filepath.Clean(st.WorkspaceDisk.Path) != path) {
		return fmt.Errorf("publisher %s requires its recorded workspace disk path, check ASB_DISK_ROOT", id)
	}
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		// A failed first provision may not have created its disk yet.
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect publisher workspace disk: %w", err)
	}
	if st == nil {
		return fmt.Errorf("unbound workspace disk at %s, choose a fresh publisher hostname or restore its original ASB state", path)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("publisher workspace disk must be a regular file at %s", path)
	}
	return nil
}

// TailnetPlan carries the saved AO identity into the host's initial probe.
type TailnetPlan struct {
	Target harnesses.Tailnet
	Create bool
}

func (r *RunFlow) PlanTailnet(ctx context.Context, m *harnesses.Manifest, auth string) (TailnetPlan, error) {
	t := *m.Tailnet
	store := state.NewStore(r.Env.SandboxDir(t.SandboxID()))
	if !store.Exists() {
		if err := checkPublisherDisk(r.Env, t.SandboxID(), nil); err != nil {
			return TailnetPlan{}, err
		}
		if err := tailnet.CheckInput(auth); err != nil {
			return TailnetPlan{}, err
		}
		return TailnetPlan{Target: t, Create: true}, nil
	}
	st, err := store.Load()
	if err != nil {
		return TailnetPlan{}, err
	}
	if t.HostID == "" && st.Config.Tailnet != nil {
		t.HostID = st.Config.Tailnet.HostID
	}
	if err := checkTailnetIdentity(st, m, t.HostID); err != nil {
		return TailnetPlan{}, err
	}
	if err := checkPublisherDisk(r.Env, st.ID, st); err != nil {
		return TailnetPlan{}, err
	}
	if st.VMS.Sandbox.Name == "" || st.VMS.Gateway.Name == "" {
		return TailnetPlan{}, errors.New("publisher VM names are missing")
	}
	sb, err := r.Hyperv.VMExists(ctx, st.VMS.Sandbox.Name)
	if err != nil {
		return TailnetPlan{}, err
	}
	gw, err := r.Hyperv.VMExists(ctx, st.VMS.Gateway.Name)
	if err != nil {
		return TailnetPlan{}, err
	}
	if sb != gw {
		return TailnetPlan{}, errors.New("publisher VM pair is incomplete, inspect it before recreating")
	}
	if sb {
		if err := checkPublisherReady(st); err != nil {
			return TailnetPlan{}, err
		}
	} else if st.Status != state.StatusReady && st.Status != state.StatusProvisioning && st.Status != state.StatusProvisioningFailed {
		return TailnetPlan{}, fmt.Errorf("cannot recreate publisher %s with status %q", st.ID, st.Status)
	}
	return TailnetPlan{Target: t, Create: !sb}, nil
}

// CheckTailnetBinding rejects a reused VM, an unexpected host identity or
// other workloads before a credential or an AO stream enters the guest.
func CheckTailnetBinding(st *state.State, m *harnesses.Manifest, hostID string) error {
	if err := checkTailnetIdentity(st, m, hostID); err != nil {
		return err
	}
	return checkPublisherReady(st)
}

func checkPublisherReady(st *state.State) error {
	if st.Status != state.StatusReady {
		return fmt.Errorf("publisher %s is %s, remove both VMs with asb delete %s before retrying", st.ID, st.Status, st.ID)
	}
	_, err := guest.PublisherKey(st.VMS.PublisherHostKey)
	return err
}

func checkTailnetIdentity(st *state.State, m *harnesses.Manifest, hostID string) error {
	b := st.Config.Tailnet
	if b == nil || m.Tailnet == nil || !aobridge.ValidID(hostID) || b.Harness != m.Name || b.Hostname != m.Tailnet.Hostname || b.HostID != hostID ||
		st.ID != m.Tailnet.SandboxID() || st.Config.ProfileName != m.Tailnet.Profile {
		return fmt.Errorf("sandbox %q is reserved for its original harness, hostname, profile and AO identity", st.ID)
	}
	if st.VMS == nil || st.Config.Nested || len(st.Workspaces) != 1 || len(st.HostServices)+len(st.DirectRules)+len(st.WebSocketGrants) != 0 {
		return fmt.Errorf("tailnet requires a dedicated publisher pair for %s", st.ID)
	}
	ws := st.Workspaces[0]
	if ws.Name != "default" || ws.HostPath != nil || ws.Agent != "tailnet" {
		return errors.New("tailnet requires an isolated workspace with only the tailnet agent")
	}
	for name := range ws.Agents {
		if name != "tailnet" {
			return errors.New("another agent uses this publisher")
		}
	}
	for name := range st.Harnesses {
		if name != m.Name {
			return errors.New("another harness uses this publisher")
		}
	}
	return nil
}

// An interrupted publisher always retries from this CLI's embedded bytes.
// The pending receipt never selects an archive or skips the usual boot gates.
func checkPublisherUpgrade(st *state.State, m *harnesses.Manifest, digest string) error {
	if digest == "" {
		return errors.New("missing embedded publisher digest")
	}
	if pending, ok := st.HarnessPending[m.Name]; ok {
		if pending.SHA256 != digest || pending.Current != m.Bundle.Root+"/releases/fork-"+digest || pending.Release != nil {
			return fmt.Errorf("interrupted publisher upgrade, retry asb harness %s with the CLI that started the upgrade", m.Name)
		}
	}
	return nil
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
	digest, err := tailnet.BundleDigest(GuestArch())
	if err != nil {
		return nil, err
	}
	opts := LoadOptions{BundlePath: bundle, tailnetHostID: hostID, tailnetAuth: authFile, tailnetDigest: digest}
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
