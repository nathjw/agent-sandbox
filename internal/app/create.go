package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"asb/internal/config"
	"asb/internal/create"
	"asb/internal/distro"
	"asb/internal/gateway"
	"asb/internal/guest"
	"asb/internal/network"
	"asb/internal/state"
	"asb/internal/virt"
	"asb/internal/vmfactory"
)

// CreateOrchestrator runs the concrete vm new pipeline.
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

// toDirectTargetRefs maps the profile's validated direct targets to the
// create pipeline's shape.
func toDirectTargetRefs(in []config.DirectTarget) []create.DirectTargetRef {
	out := make([]create.DirectTargetRef, 0, len(in))
	for _, t := range in {
		out = append(out, create.DirectTargetRef{IP: t.IP, Ports: append([]int(nil), t.Ports...)})
	}
	return out
}

// toWebSocketGrantRefs maps the profile's validated wss grants to the create
// pipeline's shape (the pipeline stays free of the config import).
func toWebSocketGrantRefs(in []config.WebSocketGrant) []create.WebSocketGrantRef {
	out := make([]create.WebSocketGrantRef, 0, len(in))
	for _, g := range in {
		out = append(out, create.WebSocketGrantRef{
			Host:         g.Host,
			Port:         g.Port,
			PathPrefix:   g.PathPrefix,
			Subprotocols: append([]string(nil), g.Subprotocols...),
		})
	}
	return out
}

// CreateInput is the CLI-resolved input for vm new.
type CreateInput struct {
	Tailnet *state.TailnetBinding
	// Only TemplateUpdateInput authorizes replacing this specific VM pair.
	replace           *state.State
	ID                string
	Profile           *config.Profile
	Agent             string
	CPUsFlag          int64
	MemoryFlag        string
	DiskFlag          string
	WorkspaceDiskFlag string
	HostPath          *string
	GitIdentity       create.GitIdentity
	// DiagCapture arms the guest diagnostic collector for this sandbox
	// (--diag-capture, default true): captures land on the persistent
	// workspace disk (/data/logs/diag) and survive delete/recreate.
	DiagCapture bool
	// Nested arms nested virtualization for this sandbox (--nested): the
	// guest gets hardware virtualization extensions plus NIC MAC spoofing, so
	// it can run its own hypervisor and host sandboxes of its own.
	//
	// Persisted in config (Config.Nested) so a recreate keeps the capability:
	// a recreated sandbox that silently lost nested virt would fail at the
	// guest's first `asb new`, which is exactly the confusing failure this
	// feature exists to make explicit.
	Nested bool
}

// PreFlight implements the create preflight: guards 7/8/9 + adoption decision.
// Returns (adoptedState, freshSuffix, sizing, error).
func (o *CreateOrchestrator) PreFlight(ctx context.Context, in *CreateInput) (*state.State, string, vmfactory.Sizing, error) {
	st, err := o.loadState(in.ID)
	if err != nil {
		return nil, "", vmfactory.Sizing{}, err
	}
	suffix := vmfactory.NewSuffix()
	if in.replace != nil && !reflect.DeepEqual(st, in.replace) {
		return nil, "", vmfactory.Sizing{}, fmt.Errorf("sandbox changed while preparing the update; refresh and retry")
	}
	if st != nil && !reflect.DeepEqual(st.Config.Tailnet, in.Tailnet) {
		return nil, "", vmfactory.Sizing{}, fmt.Errorf("existing sandbox has a different tailnet binding")
	}
	if in.Tailnet != nil {
		if err := checkPublisherDisk(o.Env, in.ID, st); err != nil {
			return nil, "", vmfactory.Sizing{}, err
		}
	}
	path := o.Env.WorkspaceVHDX(in.ID)
	bound := st != nil && st.WorkspaceDisk != nil && filepath.Clean(st.WorkspaceDisk.Path) == path
	if err := checkDiskRole(path, in.Tailnet != nil, bound); err != nil {
		return nil, "", vmfactory.Sizing{}, err
	}
	if st == nil {
		sizing, err := vmfactory.ResolveSizing(in.CPUsFlag, in.MemoryFlag, in.DiskFlag, nil)
		if err != nil {
			return nil, "", vmfactory.Sizing{}, err
		}
		// A distro whose base image is larger than the shared baseline raises
		// the floor: a clone cannot be smaller than its parent, so --disk below
		// it would fail at clone time with a grow-only refusal.
		if d, derr := distro.Get(in.Profile.Distro.ID); derr == nil && d.MinDiskBytes > sizing.DiskBytes {
			return nil, "", vmfactory.Sizing{}, fmt.Errorf(
				"%s needs a sandbox disk of at least %dG (--disk %dG): its base image is that large and disks are grow-only",
				d.Name, d.MinDiskBytes>>30, d.MinDiskBytes>>30)
		}
		return nil, suffix, sizing, nil
	}
	// Only a template update can replace a live pair.
	live := false
	if in.replace == nil && st.VMS != nil {
		for _, ref := range []state.VMRef{st.VMS.Sandbox, st.VMS.Gateway} {
			ok, err := o.Hyperv.VMExists(ctx, ref.Name)
			if err != nil && in.Tailnet != nil {
				return nil, "", vmfactory.Sizing{}, fmt.Errorf("confirm publisher VM %s is absent: %w", ref.Name, err)
			}
			if err == nil && ok {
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
	// (preflight 9: the octet/IPs RIDE ALONG — stamp the adopted octet so
	// allocateOctet returns it; stamping only after allocation would silently
	// renumber the pair when another sandbox had taken the
	// lowest-free octet in between).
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

// validateDirectEgressPlacement refuses the combinations that cannot work.
// A nested sandbox's only path out is its gateway, which chains to the outer
// proxy (never_direct); a direct TCP flow would cross the OUTER sandbox's
// private NIC, which admits only the outer gateway's proxy and DNS ports — the
// packets die two layers up with no in-guest diagnostic, so this fails at
// create instead of blackholing at run time.
func validateDirectEgressPlacement(nested bool, profile *config.Profile) error {
	if profile == nil || len(profile.DirectAllow) == 0 || !nested {
		return nil
	}
	return fmt.Errorf("profile %q declares directAllow, which a nested sandbox cannot reach: an inner sandbox's only egress is its gateway's proxy chain, and the outer sandbox's private NIC admits nothing else. Use the proxy path (networkAllow) inside nested sandboxes, or create this sandbox on the host", profile.Name)
}

// Run executes the whole create flow (preflight + pipeline + tail).
func (o *CreateOrchestrator) Run(ctx context.Context, in *CreateInput) (*state.State, error) {
	if in.Tailnet == nil {
		if err := EnsureOAuthLogin(ctx, o.Env); err != nil {
			return nil, err
		}
	} else if err := validatePublisherProfile(in.Profile); err != nil {
		return nil, err
	}
	if err := validateDirectEgressPlacement(in.Nested, in.Profile); err != nil {
		return nil, err
	}
	adopted, suffix, sizing, err := o.PreFlight(ctx, in)
	if err != nil {
		return nil, err
	}
	// names (preflight 3). PrivateSw renders through the resolved
	// provider itself (virt.Provider.PrivateNetworkName — the
	// per-backend vocabulary lives on the backends; app holds none). Every
	// consumer (NICs[1], EnsureNetwork plan, GetNicMAC, the state record,
	// teardown) flows from this one construction.
	names := create.VMNames{
		SandboxVM: "asb-sbx-" + in.ID + "-" + suffix,
		GatewayVM: "asb-gw-" + in.ID + "-" + suffix,
		PrivateSw: o.Hyperv.PrivateNetworkName(in.ID),
		EgressSw:  "asb-egress",
	}
	// octet allocation (step network; scan existing states)
	octet, err := o.allocateOctet(in.ID)
	if err != nil {
		return nil, err
	}
	// host IP (egress static; 192.168.64.1)
	hostIP := "192.168.64.1"
	// CA (step ca; generated up-front so the early checkpoint carries it)
	var ca *gateway.CA
	if in.replace != nil {
		cert, key, readErr := readCAMaterial(o.Env.CADir(in.ID))
		if readErr != nil {
			return nil, readErr
		}
		ca, err = gateway.ParseCA(cert, key)
	} else {
		ca, err = gateway.GenerateCA(in.ID)
	}
	if err != nil {
		return nil, fmt.Errorf("prepare CA: %w", err)
	}
	// console password (reuse on adopt; applied post-pipeline)
	consolePassword := o.consolePassword(adopted)
	// persist the CA material to ~/.asb/ca/<id>/ (create step `ca`,
	// user-only ACL dir) — adoption reuses the on-disk material
	if err := o.persistCA(in.ID, ca, adopted); err != nil {
		return nil, err
	}
	// state record (grouped schema)
	st := o.newState(in, adopted, names, octet, sizing, ca, consolePassword)
	store := state.NewStore(o.Env.SandboxDir(in.ID))

	// effective allowlist + secret sources
	entries, err := config.EffectiveAllowlist(in.Profile, gateway.HostServicesHostname)
	if err != nil {
		return nil, err
	}
	secretSrc, _, err := o.mergedSecrets(in, st, network.SandboxIP(octet))
	if err != nil {
		return nil, err
	}

	// Pin the paths and stamps to the same local build snapshot for both clones.
	builds, err := vmfactory.LoadBuildInfo(o.Env.StateRoot)
	if err != nil {
		return nil, err
	}
	sbKey := vmfactory.SandboxImageKey(in.Profile.Distro.ID)
	cx := c2(o, names, octet, sizing, in)
	cx.sandboxTemplate, err = o.Factory.TemplatePathFor(builds, sbKey)
	if err != nil {
		return nil, err
	}
	cx.gatewayTemplate, err = o.Factory.TemplatePathFor(builds, state.ImageKeyGateway)
	if err != nil {
		return nil, err
	}
	sb, gw := builds.Get(sbKey), builds.Get(state.ImageKeyGateway)
	// Keep retries available through provisioning and the post-create steps.
	st.VMS.TemplateUpdatePending = in.replace != nil
	st.VMS.Sandbox.Template = sb.TemplateVmName
	st.VMS.Sandbox.BaseImageHash = sb.BaseImageHash
	st.VMS.Gateway.Template = gw.TemplateVmName
	st.Config.DisableDiagCapture = !in.DiagCapture
	if in.replace == nil {
		st.Config.Distro = in.Profile.Distro.ID
	}
	c := &create.Context{
		Store:   &stateStoreAdapter{store: store, live: st},
		Hyperv:  &createHyperv{o: o, cx: cx},
		Guest:   o.guestDeps(names),
		Gateway: o.gatewayDeps(names, ca),
		Sandbox: o.sandboxDeps(names, ca),
		Sync:    NewCreateSyncDeps(o.Env, st),
		Agents:  o.agentDeps(in),
		Console: o.consoleDeps(),
		State:   &create.StateRecord{ID: in.ID, Status: state.StatusProvisioning},
		Input: create.Input{
			PreserveWorkspace: in.replace != nil,
			ID:                in.ID,
			Profile: &create.ProfileManifest{
				Name:                 in.Profile.Name,
				InjectGitCredentials: in.Profile.InjectGitCredentials,
				GlobalAgents:         in.Profile.GlobalAgents,
				HostServices:         toServiceRefs(in.Profile.HostServices),
				DirectAllow:          toDirectTargetRefs(in.Profile.DirectAllow),
				Distro:               create.DistroRef{ID: in.Profile.Distro.ID, Name: in.Profile.Distro.Name},
			},
			Agent:             in.Agent,
			CPUsFlag:          in.CPUsFlag,
			MemoryFlag:        in.MemoryFlag,
			DiskFlag:          in.DiskFlag,
			WorkspaceDiskFlag: in.WorkspaceDiskFlag,
			HostPath:          in.HostPath,
			DiagCapture:       in.DiagCapture,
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
		TemplateHashes:  map[string]string{state.ImageKeySandbox: sb.ContentHash, state.ImageKeyGateway: gw.ContentHash},
		TemplateVhdxSbx: cx.sandboxTemplate,
		TemplateVhdxGw:  cx.gatewayTemplate,
		GitIdentity:     in.GitIdentity,
	}
	c.SetAllowlist(entries)
	c.SetWebSocketGrants(toWebSocketGrantRefs(in.Profile.WebSocketAllow))
	c.TailscaleRelays = in.Profile.TailscaleRelays
	c.SetSecrets(secretSrc)

	// Nested egress: when this host is ITSELF a sandbox, its own egress is a
	// proxy, so the gateway we create here must chain to it (otherwise the
	// inner sandbox boots with no working internet). On a normal host the
	// detection is empty and behaviour is unchanged.
	var nestedParentHost string
	if ne := detectNestedEgress(); ne.Enabled() {
		nestedParentHost = ne.ParentHost
		var caPEM []byte
		if ne.UpstreamCAPath != "" {
			if b, err := os.ReadFile(ne.UpstreamCAPath); err == nil {
				caPEM = b
			} else if o.Console != nil {
				o.Console.Warn("nested egress: upstream CA %s unreadable (%v) — inner gateway will not trust the outer proxy's minted certs", ne.UpstreamCAPath, err)
			}
		}
		c.SetNestedEgress(ne.ParentHost, ne.ParentPort, caPEM, ne.DNSUpstreams)
		if o.Console != nil {
			o.Console.Info("nested egress: chaining through %s:%d (dns upstream: %s)", ne.ParentHost, ne.ParentPort, strings.Join(ne.DNSUpstreams, ", "))
		}
	}

	// bind guest adapters to the fresh names + stamp the run-scoped adapters
	o.multi.SetVMNames(names.SandboxVM, names.GatewayVM)
	o.multi.sbx.ResolveIP = o.resolveVMIP
	o.multi.gw.ResolveIP = o.resolveVMIP
	o.caPEM = ca.CertPEM + "\n" + ca.KeyPEM
	enabled := sandboxOAuthProviders(o.Env.StateRoot, st)
	o.gwAdapter = &GatewayAdapter{
		CurrentSecretInclude: enabled.activationInclude(o.Env, st, in.Profile.InjectGitCredentials),
		HostStateRoot:        o.Env.StateRoot,
		Guest:                &GuestAdapter{VMName: names.GatewayVM, Key: o.GuestKey, ResolveIP: o.resolveVMIP},
		GatewayIP:            network.GatewayIP(octet),
		SandboxIP:            network.SandboxIP(octet),
		// Nested egress: the readiness probe must know the chain, because the
		// upstream-egress check differs by topology (no direct path exists).
		ParentProxyHost: nestedParentHost,
	}
	o.sbAdapter = &SandboxAdapter{
		Guest:     &GuestAdapter{VMName: names.SandboxVM, Key: o.GuestKey, ResolveIP: o.resolveVMIP},
		GatewayIP: network.GatewayIP(octet),
		CertPEM:   ca.CertPEM,
		StateRoot: o.Env.StateRoot,
	}
	// templates step pre-work: vm build-if-changed happened in the CLI verb
	// (elevated); the pipeline asserts freshness.
	if in.replace != nil {
		if err := o.replacePair(ctx, in, cx); err != nil {
			return nil, err
		}
	}
	pipeline := create.NewPipeline()
	pipeline.Console = o.Console
	if err := pipeline.Run(ctx, c); err != nil {
		// catch-all → best-effort ProvisioningFailed write. The save
		// failure surfaces at --debug (a lost ProvisioningFailed
		// stamp would make a failed create look Ready in a later state read).
		st.Status = state.StatusProvisioningFailed
		if err := store.Save(st); err != nil {
			Logf("provisioning-failed state write failed (status may read stale): %v", err)
		}
		return nil, err
	}
	// Post-pipeline: the console password is applied to BOTH VMs
	// (staged /root/.asb-chpasswd → chpasswd, sshd key-only drop-in). Best-
	// effort: a failed application warns but does not fail the create.
	o.applyConsolePassword(ctx, st)
	// stamp the warm-refresh allowlist gate (the create push IS the first
	// push, so the first `asb run` must not re-push identical bodies). Both
	// rendered includes derive from the same entry set — one hash gates the
	// lockstep pair. Re-render here (the renderers are deterministic).
	//
	// The pipeline's final save already happened, so this stamp must be
	// persisted explicitly: an unsaved stamp is discarded by the reload below
	// and every first warm run would re-push identical bodies.
	stamped := false
	if httpBody, rerr := gateway.RenderHTTPPolicy(entries, in.Profile.WebSocketAllow, in.Profile.TailscaleRelays); rerr == nil {
		if dnsBody, derr := gateway.RenderDNSAllowlist(entries); derr == nil {
			st.Refresh.AllowlistHash = state.AllowlistHash(enabled.decorate(st.VMS.Sandbox.IP, httpBody), dnsBody)
			st.Refresh.AllowedHosts = entries
			stamped = true
		}
	}
	if stamped {
		if err := store.Save(st); err != nil {
			Logf("allowlist hash stamp write failed (first warm run will re-push): %v", err)
		}
	}
	if adopted != nil && len(enabled) == 0 && st.Config.Tailnet == nil {
		// A deleted pair leaves the workspace disk behind. The previous
		// gateway registration cannot describe this replacement VM.
		if err := registerOAuthSandbox(o.Env, st, oauthProviders{"codex": false}); err != nil {
			return nil, err
		}
		if err := applySandboxOAuth(ctx, st, o.sbAdapter.Guest, logoutSandboxPlan(st, enabled)); err != nil {
			return nil, err
		}
		if err := registerOAuthSandbox(o.Env, st, enabled); err != nil {
			return nil, err
		}
	}
	if len(enabled) > 0 {
		if err := configureSandboxOAuth(ctx, o.Env, st, o.sbAdapter.Guest); err != nil {
			return nil, err
		}
		if err := store.Save(st); err != nil {
			return nil, err
		}
		if err := registerOAuthSandbox(o.Env, st, enabled); err != nil {
			return nil, err
		}
		if err := EnsureOAuthWorker(ctx, o.Env); err != nil {
			return nil, err
		}
	}
	if st.VMS.TemplateUpdatePending {
		st.VMS.TemplateUpdatePending = false
		if err := store.Save(st); err != nil {
			return nil, err
		}
	}
	return o.loadState(in.ID)
}

// applyConsolePassword stages the 0600 chpasswd file on each VM and applies
// it + the sshd key-only drop-in (post-pipeline; never argv — the staged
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

// resolveVMIP resolves the management IPv4 via the provider (KVP).
func (o *CreateOrchestrator) resolveVMIP(vm string) (string, error) {
	if o.hyperv == nil {
		return "", fmt.Errorf("vm runtime not wired")
	}
	return virt.ResolveSSH(context.Background(), o.hyperv, vm)
}

// persistCA writes asb-ca.crt + asb-ca.key (unencrypted PKCS#1) under
// ~/.asb/ca/<id>/. On adoption the EXISTING material wins — the
// recreate path keeps the same CA (state.security survives).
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
