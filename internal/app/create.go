package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"asb/internal/config"
	"asb/internal/create"
	"asb/internal/gateway"
	"asb/internal/guest"
	"asb/internal/network"
	"asb/internal/state"
	"asb/internal/virt"
	"asb/internal/vmfactory"
)

// CreateOrchestrator runs the concrete vm new pipeline (§10).
type CreateOrchestrator struct {
	Env      *Env
	Hyperv   virt.Provider
	Factory  *vmfactory.Builder
	GuestKey []byte
	Pubkey   string
	Console  *consoleAdapter

	// concrete dep values (wired in the constructor):
	hyperv         virt.Provider
	factory        *vmfactory.Builder
	multi          *multiGuest
	guestDepsVal   create.GuestDeps
	gatewayDepsVal create.GatewayDeps
	sandboxDepsVal create.SandboxDeps
	gwAdapter      *GatewayAdapter // stamped per-run (names/CA)
	sbAdapter      *SandboxAdapter // stamped per-run
	caPEM          string          // combined cert+key for the gateway
	syncDepsVal    create.SyncDeps
	agentDepsVal   create.AgentDeps
	adoptingOctet  int // -1 = fresh; >=0 = adoption keeps its octet
}

// consoleAdapter maps the console to create.ConsoleDeps.
type consoleAdapter struct{ c ConsoleI }

func (a consoleAdapter) Step(id, desc string)       { a.c.Step(id, desc) }
func (a consoleAdapter) Info(f string, args ...any) { a.c.Info(f, args...) }
func (a consoleAdapter) Warn(f string, args ...any) { a.c.Warn(f, args...) }

// toServiceRefs converts config host services to the create refs.
func toServiceRefs(in []config.HostService) []create.HostServiceRef {
	out := make([]create.HostServiceRef, 0, len(in))
	for _, s := range in {
		out = append(out, create.HostServiceRef{Name: s.Name, Port: s.Port})
	}
	return out
}

// privateNetworkNameFor renders the per-sandbox private-network name for the
// resolved provider ID (linux-kvm plan §3 topology table): libvirt isolated
// networks are asb-priv-<id> (also the prefix roleForNetwork buckets as the
// priv NIC role); the Hyper-V Internal vSwitch stays asb-net-<id>. An empty
// or unknown provider ID keeps the historical asb-net-<id> (the gate-free
// failing-provider paths never reach clone/network steps).
func privateNetworkNameFor(providerID, id string) string {
	if providerID == providerLibvirt {
		return "asb-priv-" + id
	}
	return "asb-net-" + id
}

// providerIDOf nil-safely resolves the provider identifier.
func providerIDOf(p virt.Provider) string {
	if p == nil {
		return ""
	}
	return p.ID()
}

// CreateInput is the CLI-resolved input for vm new.
type CreateInput struct {
	ID                string
	Profile           *config.Profile
	Agent             string
	CPUsFlag          int64
	MemoryFlag        string
	DiskFlag          string
	WorkspaceDiskFlag string
	HostPath          *string
	GitIdentity       create.GitIdentity
}

// PreFlight implements §10 preflight: guards 7/8/9 + adoption decision.
// Returns (adoptedState, freshSuffix, sizing, error).
func (o *CreateOrchestrator) PreFlight(ctx context.Context, in *CreateInput) (*state.State, string, vmfactory.Sizing, error) {
	st, err := o.loadState(in.ID)
	if err != nil {
		return nil, "", vmfactory.Sizing{}, err
	}
	suffix := vmfactory.NewSuffix()
	if st == nil {
		sizing, err := vmfactory.ResolveSizing(in.CPUsFlag, in.MemoryFlag, in.DiskFlag, nil)
		return nil, suffix, sizing, err
	}
	// state exists: refuse when LIVE VMs (§10 preflight 8); adopt otherwise (9)
	live := false
	if st.VMS != nil {
		for _, ref := range []state.VMRef{st.VMS.Sandbox, st.VMS.Gateway} {
			if ok, err := o.Hyperv.VMExists(ctx, ref.Name); err == nil && ok {
				live = true
				break
			}
		}
	}
	if live {
		return nil, "", vmfactory.Sizing{}, fmt.Errorf(
			"sandbox '%s' exists — run 'asb delete %s' first", in.ID, in.ID)
	}
	// ADOPT: preserve config/workspaces/workspaceDisk/security; replace vms
	// (§10 preflight 9: the octet/IPs RIDE ALONG — stamp the adopted octet so
	// allocateOctet returns it; the stamp used to live only in newState
	// (post-allocation), making the adopt branch unreachable and adoption
	// silently renumbering the pair when another sandbox had taken the
	// lowest-free octet in between — F-9).
	if st.VMS != nil && st.VMS.CIDROctet > 0 {
		o.adoptingOctet = st.VMS.CIDROctet
	}
	sizing, err := vmfactory.ResolveSizing(in.CPUsFlag, in.MemoryFlag, in.DiskFlag, &vmfactory.Sizing{
		CPUs:               st.Config.Sizing.CPUs,
		MemoryBytes:        st.Config.Sizing.MemoryBytes,
		DiskBytes:          st.Config.Sizing.DiskBytes,
		WorkspaceDiskBytes: st.Config.Sizing.WorkspaceDiskBytes,
	})
	if err != nil {
		return nil, "", vmfactory.Sizing{}, err
	}
	return st, suffix, sizing, nil
}

func (o *CreateOrchestrator) loadState(id string) (*state.State, error) {
	store := state.NewStore(o.Env.SandboxDir(id))
	if !store.Exists() {
		return nil, nil
	}
	return store.Load()
}

// Run executes the whole create flow (preflight + pipeline + tail, §10).
func (o *CreateOrchestrator) Run(ctx context.Context, in *CreateInput) (*state.State, error) {
	adopted, suffix, sizing, err := o.PreFlight(ctx, in)
	if err != nil {
		return nil, err
	}
	// names (§10 preflight 3). PrivateSw is PROVIDER-AWARE (linux-kvm plan §3
	// topology): Hyper-V Internal vSwitches keep asb-net-<id>, libvirt
	// isolated networks are asb-priv-<id> — the prefix libvirt's
	// roleForNetwork buckets as the private NIC role (GetNicMAC / netplan
	// push). EVERY consumer (NICs[1], EnsureNetwork plan, GetNicMAC, the
	// state record, teardown) flows from this one construction.
	names := create.VMNames{
		SandboxVM: "asb-sbx-" + in.ID + "-" + suffix,
		GatewayVM: "asb-gw-" + in.ID + "-" + suffix,
		PrivateSw: privateNetworkNameFor(providerIDOf(o.Hyperv), in.ID),
		EgressSw:  "asb-egress",
	}
	// octet allocation (§10 step network; scan existing states)
	octet, err := o.allocateOctet(in.ID)
	if err != nil {
		return nil, err
	}
	// host IP (egress static; §constants 192.168.64.1)
	hostIP := "192.168.64.1"
	// CA (§10 step ca; generated up-front so the early checkpoint carries it)
	ca, err := gateway.GenerateCA(in.ID)
	if err != nil {
		return nil, fmt.Errorf("generate CA: %w", err)
	}
	// console password (reuse on adopt; §10 post-pipeline)
	consolePassword := o.consolePassword(adopted)
	// persist the CA material to ~/.asb/ca/<id>/ (§gateway: create step `ca`,
	// user-only ACL dir) — adoption reuses the on-disk material
	if err := o.persistCA(in.ID, ca, adopted); err != nil {
		return nil, err
	}
	// state record (grouped schema, §host-layout)
	st := o.newState(in, adopted, names, octet, sizing, ca, consolePassword)
	store := state.NewStore(o.Env.SandboxDir(in.ID))

	// effective allowlist + secret sources (§13/§14)
	entries, err := config.EffectiveAllowlist(in.Profile, gateway.HostServicesHostname)
	if err != nil {
		return nil, err
	}
	secretSrc, secretsHash, err := o.mergedSecrets(in, st, network.SandboxIP(octet))
	if err != nil {
		return nil, err
	}

	c := &create.Context{
		Store:   &stateStoreAdapter{store: store, live: st},
		Hyperv:  &createHyperv{o: o, cx: c2(o, names, octet, sizing, in)},
		Guest:   o.guestDeps(names),
		Gateway: o.gatewayDeps(names, ca),
		Sandbox: o.sandboxDeps(names, ca),
		Sync:    NewCreateSyncDeps(o.Env, st),
		Agents:  o.agentDeps(in),
		Console: o.consoleDeps(),
		State:   &create.StateRecord{ID: in.ID, Status: state.StatusProvisioning},
		Input: create.Input{
			ID: in.ID,
			Profile: &create.ProfileManifest{
				Name:                 in.Profile.Name,
				InjectGitCredentials: in.Profile.InjectGitCredentials,
				HostServices:         toServiceRefs(in.Profile.HostServices),
			},
			Agent:             in.Agent,
			CPUsFlag:          in.CPUsFlag,
			MemoryFlag:        in.MemoryFlag,
			DiskFlag:          in.DiskFlag,
			WorkspaceDiskFlag: in.WorkspaceDiskFlag,
			HostPath:          in.HostPath,
		},
		VMNames:   names,
		Octet:     octet,
		GatewayIP: network.GatewayIP(octet),
		SandboxIP: network.SandboxIP(octet),
		HostIP:    hostIP,
		CAMaterial: create.CaMaterial{
			CertPEM: ca.CertPEM, KeyPEM: ca.KeyPEM,
			Fingerprint: ca.Fingerprint(), MaterialHash: ca.MaterialHash(),
		},
		HostServices:    toServiceRefs(in.Profile.HostServices),
		TemplateHashes:  o.Factory.TemplateHashes(),
		TemplateVhdxSbx: o.Factory.TemplateVhdx(state.ImageKeySandbox),
		TemplateVhdxGw:  o.Factory.TemplateVhdx(state.ImageKeyGateway),
		GitIdentity:     in.GitIdentity,
	}
	c.SetAllowlist(entries)
	c.SetSecrets(secretSrc)

	// bind guest adapters to the fresh names + stamp the run-scoped adapters
	o.multi.SetVMNames(names.SandboxVM, names.GatewayVM)
	o.multi.sbx.ResolveIP = o.resolveVMIP
	o.multi.gw.ResolveIP = o.resolveVMIP
	o.caPEM = ca.CertPEM + "\n" + ca.KeyPEM
	o.gwAdapter = &GatewayAdapter{
		Guest:     &GuestAdapter{VMName: names.GatewayVM, Key: o.GuestKey, ResolveIP: o.resolveVMIP},
		GatewayIP: network.GatewayIP(octet),
		SandboxIP: network.SandboxIP(octet),
	}
	o.sbAdapter = &SandboxAdapter{
		Guest:     &GuestAdapter{VMName: names.SandboxVM, Key: o.GuestKey, ResolveIP: o.resolveVMIP},
		GatewayIP: network.GatewayIP(octet),
		CertPEM:   ca.CertPEM,
	}
	// templates step pre-work: vm build-if-changed happened in the CLI verb
	// (elevated); the pipeline asserts freshness.
	pipeline := create.NewPipeline()
	pipeline.Console = o.Console
	if err := pipeline.Run(ctx, c); err != nil {
		// catch-all → best-effort ProvisioningFailed write (§10). The save
		// failure surfaces at --debug (audit fix: a lost ProvisioningFailed
		// stamp made a failed create look Ready in a later state read).
		st.Status = state.StatusProvisioningFailed
		if err := store.Save(st); err != nil {
			Logf("provisioning-failed state write failed (status may read stale): %v", err)
		}
		return nil, err
	}
	// Post-pipeline (§10): the console password is applied to BOTH VMs
	// (staged /root/.asb-chpasswd → chpasswd, sshd key-only drop-in). Best-
	// effort: a failed application warns but does not fail the create.
	o.applyConsolePassword(ctx, st)
	// stamp the §11 warm-refresh allowlist gate (the create push IS the first
	// push, so the first `asb run` must not re-push identical bodies). Both
	// rendered includes derive from the same entry set — one hash gates the
	// lockstep pair. Re-render here (deterministic renderers, §gateway tests).
	if httpBody, rerr := gateway.RenderAllowlist(entries); rerr == nil {
		if dnsBody, derr := gateway.RenderDNSAllowlist(entries); derr == nil {
			st.Refresh.AllowlistHash = state.AllowlistHash(httpBody, dnsBody)
		}
	}
	_ = secretsHash
	return o.loadState(in.ID)
}

// applyConsolePassword stages the 0600 chpasswd file on each VM and applies
// it + the sshd key-only drop-in (§10 post-pipeline; never argv — the staged
// file is the contract; an echo-in-command broke the chain silently).
func (o *CreateOrchestrator) applyConsolePassword(ctx context.Context, st *state.State) {
	if st.VMS == nil || st.Config.ConsolePassword == "" {
		return
	}
	const dropIn = "99-asb-no-password-auth.conf"
	chpasswd := fmt.Sprintf("agent:%s\nroot:%s\n",
		st.Config.ConsolePassword, st.Config.ConsolePassword)
	apply := fmt.Sprintf(
		"chpasswd < /root/.asb-chpasswd && shred -u /root/.asb-chpasswd && "+
			"printf '%s\\n' 'PasswordAuthentication no' > /etc/ssh/sshd_config.d/%s && systemctl restart ssh",
		"%s", dropIn)
	for _, ref := range []state.VMRef{st.VMS.Sandbox, st.VMS.Gateway} {
		g := &GuestAdapter{VMName: ref.Name, Key: o.GuestKey, ResolveIP: o.resolveVMIP}
		if err := g.pushText(ctx, []byte(chpasswd), "/root/.asb-chpasswd", "0600", "root:root"); err != nil {
			o.warnf("console password staging on %s: %v", ref.Name, err)
			continue
		}
		if exit, _, stderr, err := g.execRoot(ctx, guest.RootBashScriptInvocation("console-password", apply), 120*time.Second); err != nil || exit != 0 {
			o.warnf("console password on %s: exit %d (%v) %s", ref.Name, exit, err, stderr)
		}
	}
}

func (o *CreateOrchestrator) warnf(format string, args ...any) {
	if o.Console != nil {
		o.Console.Warn(format, args...)
	}
}

// resolveVMIP resolves the management IPv4 via the provider (§04 KVP).
func (o *CreateOrchestrator) resolveVMIP(vm string) (string, error) {
	if o.hyperv == nil {
		return "", fmt.Errorf("vm runtime not wired")
	}
	return o.hyperv.GetVMIP(context.Background(), vm)
}

// persistCA writes asb-ca.crt + asb-ca.key (unencrypted PKCS#1) under
// ~/.asb/ca/<id>/ (§gateway). On adoption the EXISTING material wins — the
// recreate path keeps the same CA (state.security survives, §02).
func (o *CreateOrchestrator) persistCA(id string, ca *gateway.CA, adopted *state.State) error {
	dir := o.Env.CADir(id)
	crtPath := filepath.Join(dir, "asb-ca.crt")
	keyPath := filepath.Join(dir, "asb-ca.key")
	if adopted != nil {
		if _, err := os.ReadFile(crtPath); err == nil {
			return nil // reuse existing material
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(crtPath, []byte(ca.CertPEM), 0o600); err != nil {
		return err
	}
	return os.WriteFile(keyPath, []byte(ca.KeyPEM), 0o600)
}
