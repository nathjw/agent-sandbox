package app

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"asb/internal/agents"
	"asb/internal/config"
	"asb/internal/create"
	"asb/internal/gateway"
	"asb/internal/guest"
	"asb/internal/hyperv"
	"asb/internal/network"
	"asb/internal/secrets"
	"asb/internal/smbmount"
	"asb/internal/state"
	"asb/internal/vmfactory"
)

// ---- delete (§15: teardown → preserve state → prune ssh block) ----

// DeleteOptions carries the delete flags.
type DeleteOptions struct {
	Force      bool
	Forget     bool
	DeleteDisk bool
}

// DeleteSandbox implements §15 vm delete: teardown-sandbox.ps1 (both VMs +
// private vSwitch) + CLI-side clone VHDX deletion (template-parent guard);
// PRESERVE state.json/CA/secrets/workspace VHDX by default; --forget deletes
// state.json + CA + sandbox secrets; prune the ssh config block.
func DeleteSandbox(ctx context.Context, env *Env, id string, opts DeleteOptions) error {
	store := state.NewStore(env.SandboxDir(id))
	var st *state.State
	if store.Exists() {
		s, err := store.Load()
		if err == nil {
			st = s
		}
	}
	svc := NewService(env)
	if st != nil && st.VMS != nil {
		if err := svc.TeardownSandbox(ctx, st.VMS.Sandbox.Name, st.VMS.Gateway.Name, st.VMS.VSwitch, 120); err != nil && !opts.Force {
			return fmt.Errorf("teardown: %w", err)
		}
		// clone VHDXs (template-parent guarded)
		f := &vmfactory.Builder{StateRoot: env.StateRoot, Hyperv: svc}
		for _, vhdx := range []string{"sandbox.vhdx", "gateway.vhdx"} {
			p := filepath.Join(env.SandboxDir(id), vhdx)
			if err := f.DeleteCloneVhdx(ctx, p); err != nil && !opts.Force {
				return fmt.Errorf("delete %s: %w", vhdx, err)
			}
		}
		// template sweep (§vm-factory): this sandbox may have been the LAST
		// referencer of a superseded template pair — if so it is removable
		// now. Best-effort: never fails the delete.
		vmfactory.SweepAfterDelete(ctx, f)
		// prune the ssh config block (§09)
		_ = guest.PruneSSHBlock(SSHConfigPath(), "asb-"+st.VMS.Sandbox.Name)
	} else if opts.Force {
		// §15 teardown step 1: --force cleans ORPHAN clones by suffix-scan
		// when state is missing (F-23: the old path skipped teardown AND VHDX
		// deletion entirely → orphaned clone VHDXs unreachable by any verb).
		// VMs by name-prefix (asb-sbx-<id>-* / asb-gw-<id>-*); every *.vhdx in
		// the sandbox dir goes through DeleteCloneVhdx's template-parent
		// guard (a non-clone disk refuses loudly).
		if err := teardownOrphanVMs(ctx, svc, id); err != nil && !opts.Force {
			return err
		}
		f := &vmfactory.Builder{StateRoot: env.StateRoot, Hyperv: svc}
		entries, _ := os.ReadDir(env.SandboxDir(id))
		for _, e := range entries {
			if !strings.EqualFold(filepath.Ext(e.Name()), ".vhdx") {
				continue
			}
			p := filepath.Join(env.SandboxDir(id), e.Name())
			if err := f.DeleteCloneVhdx(ctx, p); err != nil && !opts.Force {
				return fmt.Errorf("orphan %s: %w", e.Name(), err)
			}
		}
		// template sweep (§vm-factory): same rule as the state-present path —
		// the orphan clones just deleted may release a superseded template.
		vmfactory.SweepAfterDelete(ctx, f)
	}
	if opts.Forget {
		// delete state.json + CA + sandbox secrets (§15). RemoveAll failures
		// must not be silent (audit fix: `asb delete --forget` could report
		// success while files remained on disk).
		for _, dir := range []string{env.SandboxDir(id), env.CADir(id), filepath.Join(env.StateRoot, "secrets", id)} {
			if err := os.RemoveAll(dir); err != nil && !os.IsNotExist(err) {
				Logf("delete --forget: RemoveAll %s failed: %v", dir, err)
				env.Console.WriteWarning("could not fully remove '%s': %v (files may remain)", dir, err)
			}
		}
		return nil
	}
	// default: PRESERVE state (+ workspace VHDX unless --delete-disk)
	if opts.DeleteDisk && st != nil {
		// refuses if attached to a live VM; orphan check by name (§15)
		if st.VMS != nil {
			if ok, _ := svc.VMExists(ctx, st.VMS.Sandbox.Name); ok {
				return fmt.Errorf("workspace disk is attached to a live VM; stop the sandbox first")
			}
		}
		if st.WorkspaceDisk != nil {
			if err := os.Remove(st.WorkspaceDisk.Path); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
	}
	return nil
}

func SSHConfigPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".ssh", "config")
}

// ---- resize (§15/§03: Stopped-only; grow-only; persist) ----

// ResizeSandbox applies cpu/memory/disk/workspace-disk changes. The id is
// resolved by the verb (cobra positional + cwd default) before this call.
func ResizeSandbox(ctx context.Context, env *Env, id string, cpus int64, mem, disk, wsd string) error {
	store := state.NewStore(env.SandboxDir(id))
	st, err := store.Load()
	if err != nil {
		return err
	}
	if st.VMS == nil {
		return fmt.Errorf("sandbox '%s' has no VM record", id)
	}
	svc := NewService(env)
	// VM must be Stopped (§15)
	for _, ref := range []state.VMRef{st.VMS.Sandbox, st.VMS.Gateway} {
		s, err := svc.GetVMState(ctx, ref.Name)
		if err != nil {
			return err
		}
		if s == hyperv.VMRunning || s == hyperv.VMPaused || s == hyperv.VMSaved {
			return fmt.Errorf("VM must be stopped to resize ('asb stop %s' first)", id)
		}
	}
	// resolve new sizing (grow-only vs persisted, §03)
	newSizing, err := vmfactory.ResolveSizing(cpus, mem, disk, &vmfactory.Sizing{
		CPUs:               st.Config.Sizing.CPUs,
		MemoryBytes:        st.Config.Sizing.MemoryBytes,
		DiskBytes:          st.Config.Sizing.DiskBytes,
		WorkspaceDiskBytes: st.Config.Sizing.WorkspaceDiskBytes,
	})
	if err != nil {
		return err
	}
	if newSizing.MemoryBytes < st.Config.Sizing.MemoryBytes || newSizing.DiskBytes < st.Config.Sizing.DiskBytes {
		return fmt.Errorf("resize is grow-only (current memory=%d disk=%d; requested memory=%d disk=%d)",
			st.Config.Sizing.MemoryBytes, st.Config.Sizing.DiskBytes, newSizing.MemoryBytes, newSizing.DiskBytes)
	}
	// --workspace-disk is independent of the VM sizing grammar (§15): parse
	// it separately and enforce grow-only against the persisted value.
	if wsd != "" {
		wsNew, perr := vmfactory.ParseSize(wsd)
		if perr != nil {
			return fmt.Errorf("--workspace-disk: %w", perr)
		}
		if wsNew < st.Config.Sizing.WorkspaceDiskBytes {
			return fmt.Errorf("workspace disk resize is grow-only (current=%d, requested=%d)",
				st.Config.Sizing.WorkspaceDiskBytes, wsNew)
		}
		newSizing.WorkspaceDiskBytes = wsNew
	}
	if newSizing.WorkspaceDiskBytes < st.Config.Sizing.WorkspaceDiskBytes {
		return fmt.Errorf("workspace disk resize is grow-only (current=%d)", st.Config.Sizing.WorkspaceDiskBytes)
	}
	// apply: Set-VMProcessor/Set-VMMemory/Resize-VHD (§03 sizing)
	sbxVhdx := filepath.Join(env.SandboxDir(id), "sandbox.vhdx")
	if err := svc.ApplySizing(ctx, st.VMS.Sandbox.Name, newSizing.CPUs, newSizing.MemoryBytes, sbxVhdx, newSizing.DiskBytes); err != nil {
		return err
	}
	// workspace disk (Resize-VHD; guest ext4 expands on next boot via prep)
	if wsd != "" || newSizing.WorkspaceDiskBytes != st.Config.Sizing.WorkspaceDiskBytes {
		diskPath := env.WorkspaceVHDX(id)
		if st.WorkspaceDisk != nil && st.WorkspaceDisk.Path != "" {
			diskPath = st.WorkspaceDisk.Path
		}
		if err := svc.ResizeVHD(ctx, diskPath, newSizing.WorkspaceDiskBytes); err != nil {
			return err
		}
		if st.WorkspaceDisk != nil {
			st.WorkspaceDisk.SizeBytes = newSizing.WorkspaceDiskBytes
		}
	}
	// guest-side grow (§15): a VHDX resize only re-maxes the disk host-side —
	// the guest partition+filesystem must grow too. Previously this rode the
	// vm-run cold-start path (removed 2026-10-09: not a hot-path step);
	// instead the resize verb ITSELF completes the operation: start both VMs
	// (the sandbox SSH channel needs the gateway's dnsmasq), run the
	// idempotent prepare-disks pass in-guest (growpart+resize2fs no-ops when
	// already full-size; covers BOTH the root disk after --disk and the data
	// disk after --workspace-disk), then stop again — the verb's stopped-only
	// contract holds after it returns. A grow failure warns but does not fail
	// the resize (the host-side VHDX is already applied; the next successful
	// grow converges).
	resizedAny := wsd != "" || newSizing.DiskBytes != st.Config.Sizing.DiskBytes
	// persist the APPLIED values (§03)
	st.Config.Sizing.CPUs = newSizing.CPUs
	st.Config.Sizing.MemoryBytes = newSizing.MemoryBytes
	st.Config.Sizing.DiskBytes = newSizing.DiskBytes
	st.Config.Sizing.WorkspaceDiskBytes = newSizing.WorkspaceDiskBytes
	if err := store.Save(st); err != nil {
		return err
	}
	if !resizedAny {
		return nil
	}
	if err := growGuestDisks(ctx, env, st); err != nil {
		// host VHDX already applied - the guest ext4 grow failed; surface it
		// (audit fix: this used to be Logf-only, the user never warned that
		// /data did not grow until the next successful grow)
		env.Console.WriteWarning("host VHDX resized but the in-guest filesystem grow failed (converges on the next successful resize/grow): %v", err)
	}
	return nil
}

// growGuestDisks completes a resize: start both VMs, run the idempotent
// prepare-disks pass on the sandbox, stop again. The gateway must be up for
// the sandbox's SSH channel (privnet DNS/gateway route). Grow-only, so this
// also covers the root disk when --disk changed.
func growGuestDisks(ctx context.Context, env *Env, st *state.State) error {
	svc := env.NewHyperVService()
	if err := svc.StartVM(ctx, st.VMS.Gateway.Name); err != nil {
		return fmt.Errorf("start gateway: %w", err)
	}
	if err := svc.StartVM(ctx, st.VMS.Sandbox.Name); err != nil {
		return fmt.Errorf("start sandbox: %w", err)
	}
	sb := &SandboxAdapter{Guest: &GuestAdapter{VMName: st.VMS.Sandbox.Name, Key: loadGuestKey(env), ResolveIP: env.ResolveVMIP()}}
	if err := sb.Guest.WaitSSH(ctx, st.VMS.Sandbox.Name, 180*time.Second); err != nil {
		return fmt.Errorf("ssh wait: %w", err)
	}
	prepErr := sb.PrepDisks(ctx)
	// stop in BOTH cases: the resize contract leaves the sandbox stopped
	// even when the in-guest grow failed (a half-applied resize must not
	// leave VMs running the operator thinks are still stopped).
	if err := svc.StopVM(ctx, st.VMS.Sandbox.Name); err != nil {
		if prepErr == nil {
			prepErr = fmt.Errorf("stop sandbox: %w", err)
		}
	}
	if err := svc.StopVM(ctx, st.VMS.Gateway.Name); err != nil && prepErr == nil {
		prepErr = fmt.Errorf("stop gateway: %w", err)
	}
	return prepErr
}


// RunHostNATFix runs the host egress-stack repair (§15 `asb host natfix`):
// re-assert the static vNIC IP after host churn, remove colliding NetNats,
// re-bind the NAT prefix. Elevated (NetNat/Set-NetIPAddress need it). Same
// implementation the create pipeline's network step calls. Moved off the
// vm-run hot path (2026-10-09): a host-churn repair is an explicit verb.
func RunHostNATFix(ctx context.Context, env *Env) error {
	svc := env.NewHyperVService()
	return svc.ReconcileHostNAT(ctx, "asb-egress", "192.168.64.1", "192.168.64.0/24", "asb-egress-nat")
}

// ---- workspace new / delete (§12 provision procedure) ----

// WorkspaceNew provisions a workspace (mkdir + agent-home + implicit repo +
// config seed; install+health deferred to the first vm run) and records it.
func WorkspaceNew(ctx context.Context, env *Env, id, name, agent string, hostPath *string) error {
	store := state.NewStore(env.SandboxDir(id))
	st, err := store.Load()
	if err != nil {
		return err
	}
	if st.WorkspaceByName(name) != nil {
		return fmt.Errorf("workspace '%s' already exists", name)
	}
	if _, _, err := agents.Load(env.StateRoot, agent); err != nil {
		return err
	}
	if st.Status != state.StatusReady {
		return fmt.Errorf("sandbox '%s' is %s — workspace provisioning needs a Ready sandbox", id, st.Status)
	}
	inVmPath := "/data/workspace/" + name
	sb := &GuestAdapter{VMName: st.VMS.Sandbox.Name, Key: loadGuestKey(env), ResolveIP: env.ResolveVMIP()}
	// mkdir workspace + agent-home (agent-home lives OUTSIDE the repo tree
	// now: /data/.config/workspace/<name>/agent-home, §01/§13)
	agentHome := state.AgentHomeForWorkspacePath(inVmPath)
	if _, _, _, err := sb.execRoot(ctx, guest.RootBashScriptInvocation("ws-mkdir",
		fmt.Sprintf("sudo mkdir -p %s %s && sudo chown -R agent:agent %s %s",
			guest.POSIXSingleQuote(inVmPath), guest.POSIXSingleQuote(agentHome),
			guest.POSIXSingleQuote(inVmPath), guest.POSIXSingleQuote(agentHome))), 120*time.Second); err != nil {
		return fmt.Errorf("workspace mkdir: %w", err)
	}
	// implicit repo source: cwd git repo → bundle-push into inVmPath (§12)
	if syncDeps := NewSyncDeps(env, st); syncDeps != nil {
		if err := syncDeps.ProvisionWorkspaceRepo(ctx, inVmPath, hostPath); err != nil {
			return err
		}
	}
	// agent config seed into agent-home/
	if err := appSeedAgentConfig(env, agent, agentHome, sb); err != nil {
		return err
	}
	// stamp the seed hash (warm-run re-push gate, §11)
	_, cfgHash, err := agentConfigFiles(env, agent)
	if err != nil {
		return err
	}
	// record (§12 tuple; agentConfigHash gates the warm re-push)
	now := time.Now().UTC().Truncate(time.Second)
	st.Workspaces = append(st.Workspaces, state.Workspace{
		Name: name, InVmPath: inVmPath, HostPath: hostPath, Agent: agent,
		CreatedAt: now, AgentConfigHash: cfgHash,
	})
	return store.Save(st)
}

// WorkspaceDelete removes <inVmPath> incl. agent-home + the state record
// (workspace VHDX untouched; §15).
func WorkspaceDelete(ctx context.Context, env *Env, id, name string) error {
	store := state.NewStore(env.SandboxDir(id))
	st, err := store.Load()
	if err != nil {
		return err
	}
	ws := st.WorkspaceByName(name)
	if ws == nil {
		return fmt.Errorf("workspace '%s' does not exist", name)
	}
	if name == "default" {
		return fmt.Errorf("workspace 'default' cannot be deleted (the sandbox's anchor)")
	}
	sb := &GuestAdapter{VMName: st.VMS.Sandbox.Name, Key: loadGuestKey(env), ResolveIP: env.ResolveVMIP()}
	// agent-home lives OUTSIDE the repo tree (§01): remove BOTH the repo
	// dir and the agent-home config dir (a plain rm of InVmPath no longer
	// covers the config side).
	agentHome := ws.AgentHomePath()
	if _, _, _, err := sb.execRoot(ctx, guest.RootBashScriptInvocation("ws-rm",
		fmt.Sprintf("sudo rm -rf %s %s",
			guest.POSIXSingleQuote(ws.InVmPath), guest.POSIXSingleQuote(agentHome))), 60*time.Second); err != nil {
		return fmt.Errorf("workspace removal: %w", err)
	}
	// drop the record
	var kept []state.Workspace
	for _, w := range st.Workspaces {
		if w.Name != name {
			kept = append(kept, w)
		}
	}
	st.Workspaces = kept
	return store.Save(st)
}

// appSeedAgentConfig seeds the agent config/ into the workspace agent home.
func appSeedAgentConfig(env *Env, agent, agentHome string, sb *GuestAdapter) error {
	files, _, err := agentConfigFiles(env, agent)
	if err != nil {
		return err
	}
	for name, raw := range files {
		if err := sb.pushText(context.Background(), raw, agentHome+"/"+name, "0644", "agent:agent"); err != nil {
			return err
		}
	}
	// ensure the agent-home dir exists even with an empty config; when the
	// agent's run shape references {agentHome}/settings.json (the seeded claude
	// manifest), materialize a minimal settings.json so the launch works.
	if _, _, _, err := sb.execRoot(context.Background(), guest.RootBashScriptInvocation("agent-home",
		fmt.Sprintf("sudo mkdir -p %s && sudo chown agent:agent %s",
			guest.POSIXSingleQuote(agentHome), guest.POSIXSingleQuote(agentHome))), 120*time.Second); err != nil {
		return err
	}
	if _, ok := files["settings.json"]; !ok {
		m := manifestRunShapeRefersSettings(agent)
		if strings.Contains(m, "settings.json") {
			minimal := "{\n  \"includeCoAuthoredBy\": false\n}\n"
			if err := sb.pushText(context.Background(), []byte(minimal), agentHome+"/settings.json", "0644", "agent:agent"); err != nil {
				return err
			}
		}
	}
	return nil
}

// agentConfigFiles collects the host-side agent config seed (§13):
// <stateRoot>/agents/<agent>/config/* (top-level files only). The second
// return is the canonical hash (state.AgentConfigHash; "" = empty seed).
func agentConfigFiles(env *Env, agent string) (map[string][]byte, string, error) {
	_, dir, err := agents.Load(env.StateRoot, agent)
	if err != nil {
		return nil, "", err
	}
	files := map[string][]byte{}
	if err := collectConfigFiles(filepath.Join(dir, "config"), "", files); err != nil {
		return nil, "", err
	}
	return files, state.AgentConfigHash(files), nil
}

// collectConfigFiles walks a seed sub-tree into files (relative "/"-paths as
// keys; nested dirs preserved). The one-level walk keeps a flat layout the
// launch shapes already target (agent-home/<name>); deeper nesting rides for
// plugin trees (e.g. opencode plugins/<name>.tsx).
func collectConfigFiles(root, prefix string, files map[string][]byte) error {
	entries, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) && prefix == "" {
			return nil // empty config/ is legal (§23)
		}
		return err
	}
	for _, e := range entries {
		rel := e.Name()
		if prefix != "" {
			rel = prefix + "/" + e.Name()
		}
		if e.IsDir() {
			if err := collectConfigFiles(filepath.Join(root, e.Name()), rel, files); err != nil {
				return err
			}
			continue
		}
		raw, err := os.ReadFile(filepath.Join(root, e.Name()))
		if err != nil {
			return err
		}
		files[rel] = raw
	}
	return nil
}

// ---- interactive launch via ssh.exe (§11 Claude launch) ----

// LaunchAgentTTY launches the workspace's recorded agent through ssh.exe
// (login shell env is deliberate; exit code propagated). snap (nullable)
// routes the dial-target IP through the invocation snapshot — a nil snap
// builds a one-VM snapshot (one spawn) instead of the legacy per-call query.
func LaunchAgentTTY(env *Env, st *state.State, ws *state.Workspace, args []string, snap *VMSnapshot) int {
	manifest, _, err := agents.Load(env.StateRoot, ws.Agent)
	if err != nil {
		// F(audit): a silent return 1 left `asb run` failing with zero output;
		// the error is the diagnosis (unknown agent / bad manifest) - print it.
		fmt.Fprintf(os.Stderr, "error: agent '%s' launch prep: %v\n", ws.Agent, err)
		return 1
	}
	agentHome := ws.AgentHomePath()
	runShape := manifest.RenderRun(agentHome, ws.InVmPath, args, guest.POSIXSingleQuote)
	// CLAUDE_USER_DIR points the agent's own env-reference convention
	// (${CLAUDE_USER_DIR:-$HOME/.claude}) at the agent-home so config
	// files riding the seed (status-line.py etc.) resolve by relative
	// reference; -i bash login shell would otherwise leave it unset.
	inner := fmt.Sprintf("export CLAUDE_USER_DIR=%s && cd %s && %s",
		guest.POSIXSingleQuote(agentHome), guest.POSIXSingleQuote(ws.InVmPath), runShape)
	ssh := findSSHExe()
	keyPath := filepath.Join(env.StateRoot, "ssh", "id_ed25519")
	// seedless clones keep the template hostname - the .mshome.net DNS name
	// is unreliable for the transport (§04); dial the KVP-reported IP.
	target, err := VMSSHTargetWith(ensureSnapshot(env, st, snap), env, st.VMS.Sandbox.Name, st.VMS.Sandbox.IP)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	cmd := exec.Command(ssh, append([]string{"-t", "-i", keyPath}, append(SSHInteractiveOpts(), "agent@"+target,
		"bash", "-lc", guest.POSIXSingleQuote(inner))...)...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	err = cmd.Run()
	// leave a blank line after the agent session so the next shell prompt
	// starts clean (the agent may leave the cursor mid-line).
	fmt.Fprintln(os.Stdout)
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode()
		}
		return 1
	}
	return 0
}

// SSHInteractiveOpts is the ssh.exe option set for TTY hand-offs (run/shell/
// gateway shell). Single source of truth so the spawn sites stay in
// lockstep. LogLevel=ERROR suppresses ssh's WARNING-level chatter ("Warning:
// Permanently added … to the list of known hosts") — that warning fires on
// EVERY interactive verb because the CLI dials bare IPs with a CLI-managed
// key and a NUL known-hosts file; real errors (connection refused, auth
// failure) are ERROR level and still print.
func SSHInteractiveOpts() []string {
	return []string{
		"-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=NUL",
		"-o", "LogLevel=ERROR",
		"-o", "ServerAliveInterval=30", "-o", "ServerAliveCountMax=6",
	}
}

func findSSHExe() string {
	for _, p := range []string{"ssh", `C:\Windows\System32\OpenSSH\ssh.exe`} {
		if p == "ssh" {
			if _, err := exec.LookPath("ssh"); err == nil {
				return "ssh"
			}
			continue
		}
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return "ssh"
}

// ---- templates guest deps (vm build needs the live channel) ----

// TemplateGuestDeps implements vmfactory.GuestDeps for template builds.
type TemplateGuestDeps struct{ Env *Env }

func (t *TemplateGuestDeps) WaitSSH(ctx context.Context, vmName string, timeout time.Duration) error {
	g := &GuestAdapter{VMName: vmName, Key: loadGuestKey(t.Env)}
	return g.WaitSSH(ctx, vmName, timeout)
}
func (t *TemplateGuestDeps) WaitCloudInit(ctx context.Context, vmName string, timeout time.Duration) (bool, bool, string, error) {
	g := &GuestAdapter{VMName: vmName, Key: loadGuestKey(t.Env)}
	return g.WaitCloudInit(ctx, vmName, timeout)
}
func (t *TemplateGuestDeps) FinalizeTemplate(ctx context.Context, vmName string) error {
	g := &GuestAdapter{VMName: vmName, Key: loadGuestKey(t.Env)}
	return g.FinalizeTemplate(ctx, vmName)
}

// ---- misc wiring helpers ----

// ElevationRequired maps to exit 5 (§11 step 2.5 unelevated path).
type ElevationRequired struct{ Remediation string }

func (e *ElevationRequired) Error() string { return e.Remediation }

// NewSyncDeps wires the sync coordinator (nil-safe until internal/sync lands).
func NewSyncDeps(env *Env, st *state.State) create.SyncDeps {
	return newSyncDeps(env, st)
}

// ColorAccessLine colours a squid access line (§15 verdict colouring: 2xx/3xx
// green; TCP_DENIED/403 or failing NONE_NONE red + BLOCKED; other red).
// ColorAccessLine colours a squid access line (§15 verdict colouring: 2xx/3xx
// green; TCP_DENIED/403 or failing NONE_NONE red + BLOCKED; other red).
// Matching is anchored on the asbnohdr field layout (`%code/%<Hs` is field 4,
// space-delimited) — substring matches on " 30" could hit durations or
// object sizes.
func ColorAccessLine(line string, color bool) string {
	if !color {
		return line
	}
	fields := strings.Fields(line)
	code := ""
	if len(fields) >= 3 {
		code = fields[2] // %Ss/%03>Hs (3rd column: ts, %>a, code, …)
	}
	// status = the part after the verdict slash; verdict = before it
	status, verdict := "", ""
	if i := strings.IndexByte(code, '/'); i >= 0 {
		verdict, status = code[:i], code[i+1:]
	}
	denied := verdict == "TCP_DENIED" ||
		strings.HasPrefix(code, "NONE_NONE/4") || strings.HasPrefix(code, "NONE_NONE/5")
	ok := status == "200" || status == "201" || status == "204" || status == "206" ||
		status == "301" || status == "302" || status == "304" ||
		strings.HasPrefix(code, "NONE_NONE/200")
	switch {
	case denied:
		return "\x1b[31m" + line + " [BLOCKED]\x1b[0m"
	case ok:
		return "\x1b[32m" + line + "\x1b[0m"
	default:
		return line
	}
}

// gwAllowlistDefaultHosts is referenced by the allowlist union path.
var _ = gateway.HostServicesHostname
var _ = network.AllocateOctet
var _ = config.Load

// FindSSH locates the in-box ssh.exe (§09 ssh.exe-subprocess transports).
func FindSSH() string { return findSSHExe() }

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
		Store:       &smbStore{env: env, scope: st.ID},
		DriveLetter: drive,
		Status:      env.ConsoleStatus(),
	}
	used, kind, err := flow.Mount(ctx)
	if err != nil {
		return err
	}
	env.Console.Info("mapped %s → %s (share: %s via %s, user: agent)", st.VMS.Sandbox.Name, used, st.VMS.Sandbox.Name+".mshome.net/data", kind)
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

// manifestRunShapeRefersSettings reports whether the agent's run shape
// references a settings.json in the agent home (drives the minimal-seed).
func manifestRunShapeRefersSettings(agent string) string {
	m, _, err := agents.Load(globalEnvStateRoot, agent)
	if err != nil {
		return ""
	}
	return m.Run
}

// teardownOrphanVMs force-removes any VM pair left behind for this sandbox
// id when the state record is gone (§15 --force orphan cleanup): name-prefix
// scan, stop (turnoff) + remove, best-effort.
func teardownOrphanVMs(ctx context.Context, svc *hyperv.Service, id string) error {
	script := fmt.Sprintf(
		"Get-VM -Name 'asb-sbx-%s-*','asb-gw-%s-*' -ErrorAction SilentlyContinue | ForEach-Object { Stop-VM -Name $_.Name -TurnOff -Force -ErrorAction SilentlyContinue; Remove-VM -Name $_.Name -Force -ErrorAction SilentlyContinue }",
		psSingleQuoteArg(id), psSingleQuoteArg(id))
	_, err := svc.Runner().Run(ctx, script)
	return err
}

// psSingleQuoteArg makes an id literal safe inside a PowerShell single-quoted
// string (' doubled).
func psSingleQuoteArg(s string) string {
	return strings.ReplaceAll(s, "'", "''")
}
