package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"asb/internal/agents"
	"asb/internal/config"
	"asb/internal/create"
	"asb/internal/gateway"
	"asb/internal/guest"
	"asb/internal/network"
	"asb/internal/state"
	"asb/internal/virt"
	"asb/internal/vmfactory"
)

// ---- delete (teardown → preserve state → prune ssh block) ----

// DeleteOptions carries the delete flags.
type DeleteOptions struct {
	Force      bool
	Forget     bool
	DeleteDisk bool
	expected   *state.State // template update refuses to tear down a changed pair
}

// DeleteSandbox implements vm delete: teardown-sandbox.ps1 (both VMs +
// private vSwitch) + CLI-side clone VHDX deletion (template-parent guard);
// PRESERVE state.json/CA/secrets/workspace VHDX by default; --forget deletes
// state.json + CA + sandbox secrets — and honors --delete-disk with the same
// live-attached refusal + removal as the default path (the workspace disk
// must not survive an explicit --delete-disk just because --forget was also
// set); prune the ssh config block.
func DeleteSandbox(ctx context.Context, env *Env, id string, opts DeleteOptions) error {
	// Defensive last-line guard: an empty id makes EVERY path
	// below resolve to the state root itself — SandboxDir/CADir/secrets/<id>
	// collapse to the shared sandboxes/, ca/ and secrets/ trees, and the
	// --forget RemoveAlls would wipe every sandbox's state + VHDXs, all CAs
	// and every DPAPI secret. The verb layer gates invalid ids via
	// deleteBlocked; this guard holds even if a future caller forgets.
	if id == "" {
		return fmt.Errorf("delete: empty sandbox id (refusing to touch the state root)")
	}
	releaseMounts, mountErr := detachWorkspaceMounts(ctx, env, id, "")
	if mountErr != nil {
		return mountErr
	}
	defer releaseMounts()
	store := state.NewStore(env.SandboxDir(id))
	var st *state.State
	if store.Exists() {
		// Release the deployment lock before removing the directory on
		// Windows. Retire any scheduled task from a previous build.
		if err := (&RunFlow{Env: env}).removeDaemonSchedule(ctx, id); err != nil {
			return err
		}
		s, err := store.Load()
		if err == nil {
			st = s
		}
	}
	if opts.expected != nil && !reflect.DeepEqual(st, opts.expected) {
		return fmt.Errorf("sandbox changed before update; refresh and retry")
	}
	svc := env.VMRuntime()
	if st != nil && st.VMS != nil {
		if err := svc.TeardownSandbox(ctx, st.VMS.Sandbox.Name, st.VMS.Gateway.Name, st.VMS.VSwitch, 120); err != nil && !opts.Force {
			return fmt.Errorf("teardown: %w", err)
		}
		// clone VHDXs (template-parent guarded). The builder carries the
		// disk root so the parent guard reads the pool's .templates on Linux.
		f := &vmfactory.Builder{StateRoot: env.StateRoot, DiskRoot: env.DiskRoot, Hyperv: svc}
		for _, vhdx := range []string{"sandbox.vhdx", "gateway.vhdx"} {
			p := filepath.Join(env.SandboxDiskDir(id), vhdx)
			if err := f.DeleteCloneVhdx(ctx, p); err != nil && !opts.Force {
				return fmt.Errorf("delete %s: %w", vhdx, err)
			}
		}
		// template sweep: this sandbox may have been the LAST
		// referencer of a superseded template pair — if so it is removable
		// now. Best-effort: never fails the delete.
		vmfactory.SweepAfterDelete(ctx, f)
		// prune the ssh config block
		_ = guest.PruneSSHBlock(SSHConfigPath(), "asb-"+st.VMS.Sandbox.Name)
	} else if opts.Force {
		// teardown step 1: --force cleans ORPHAN clones by suffix-scan
		// when state is missing (without it, orphaned clone VHDXs would be
		// unreachable by any verb).
		// VMs by name-prefix (asb-sbx-<id>-* / asb-gw-<id>-*); every *.vhdx in
		// the sandbox dir goes through DeleteCloneVhdx's template-parent
		// guard (a non-clone disk refuses loudly).
		if err := teardownOrphanVMs(ctx, svc, id); err != nil && !opts.Force {
			return err
		}
		f := &vmfactory.Builder{StateRoot: env.StateRoot, DiskRoot: env.DiskRoot, Hyperv: svc}
		entries, _ := os.ReadDir(env.SandboxDiskDir(id))
		for _, e := range entries {
			if !strings.EqualFold(filepath.Ext(e.Name()), ".vhdx") {
				continue
			}
			p := filepath.Join(env.SandboxDiskDir(id), e.Name())
			if err := f.DeleteCloneVhdx(ctx, p); err != nil && !opts.Force {
				return fmt.Errorf("orphan %s: %w", e.Name(), err)
			}
		}
		// template sweep: same rule as the state-present path —
		// the orphan clones just deleted may release a superseded template.
		vmfactory.SweepAfterDelete(ctx, f)
	}
	if opts.Forget {
		// --delete-disk is honored here too: it used to be skipped (this
		// branch returned before the delete-disk block below), so an explicit
		// --delete-disk silently left the workspace disk behind. Same
		// semantics as the default path, and BOTH steps run BEFORE the state
		// removals: a live-attached refusal or a disk-remove failure must
		// leave the sandbox fully intact — validating after the RemoveAlls
		// would half-forget the sandbox (state gone, disk still attached).
		// The check sits after the teardown block for the same reason the
		// default path's does: pre-teardown the VM is always live, so an
		// earlier check would refuse every normal delete. The workspace disk
		// never rides SandboxDir on any layout (it lives in
		// DiskRoot/workspaces/<id>.vhdx on both platforms — only the CLONE
		// disks ride sandboxes/<id>, sharing the dir with state.json on
		// Windows where DiskRoot == StateRoot), so the RemoveAlls below can
		// never preempt this check.
		if opts.DeleteDisk {
			if st != nil && st.VMS != nil {
				// refuses if attached to a live VM; orphan check by name —
				// identical to the default path (after a --force-swallowed
				// teardown failure the VM may still exist). Fails the WHOLE
				// verb: nothing is forgotten while the disk is attached.
				if ok, _ := svc.VMExists(ctx, st.VMS.Sandbox.Name); ok {
					return fmt.Errorf("workspace disk is attached to a live VM; stop the sandbox first")
				}
			}
			// st == nil is the ordinary --forget-orphan case: there is no
			// recorded path, but the disk has exactly one possible location
			// per resolved env — DiskRoot/workspaces/<id>.vhdx, the path
			// create writes and records (WorkspaceVHDX under the resolved
			// DiskRoot: explicit ASB_DISK_ROOT, else the platform default).
			// The derived path matches whenever delete resolves the disk
			// root the same way create did; a changed ASB_DISK_ROOT in
			// between is unrecoverable for an orphan (nothing recorded) and
			// degrades to the IsNotExist-tolerant no-op. With state present
			// the RECORDED path is authoritative, as on the default path.
			wsPath := env.WorkspaceVHDX(id)
			if st != nil && st.WorkspaceDisk != nil {
				wsPath = st.WorkspaceDisk.Path
			}
			if err := removeWorkspaceDisk(wsPath); err != nil {
				return err
			}
		} else if st != nil && st.WorkspaceDisk != nil && needsDiskRole(st.WorkspaceDisk.Path) {
			// Backfill a retained disk before discarding its only binding.
			path := st.WorkspaceDisk.Path
			if _, err := os.Lstat(path); err == nil {
				if err := reserveDiskRole(path, st.Config.Tailnet != nil); err != nil {
					return fmt.Errorf("retain workspace disk reservation: %w", err)
				}
			} else if !os.IsNotExist(err) {
				return err
			}
		}
		// delete state.json + CA + sandbox secrets. RemoveAll failures
		// must not be silent (the operator must learn when files remain on disk).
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
		// refuses if attached to a live VM; orphan check by name
		if st.VMS != nil {
			if ok, _ := svc.VMExists(ctx, st.VMS.Sandbox.Name); ok {
				return fmt.Errorf("workspace disk is attached to a live VM; stop the sandbox first")
			}
		}
		if st.WorkspaceDisk != nil {
			if err := removeWorkspaceDisk(st.WorkspaceDisk.Path); err != nil {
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

// ---- resize (Stopped-only; disks grow-only, cpus/memory free; persist) ----

// resizeGrowOnly is the resize contract decision, extracted as a pure
// function (matrix-testable without a live Hyper-V): DISKS — the root disk
// and the workspace disk — are grow-only (Resize-VHD cannot shrink), while
// cpus and memory may move up OR DOWN. ResolveSizing separately floors --disk at the 15G
// template baseline, so a disk shrink is refused there before this check.
// Takes plain byte counts (state.Sizing and vmfactory.Sizing do not alias).
func resizeGrowOnly(curDisk, newDisk, curWsDisk, newWsDisk int64) error {
	if newDisk < curDisk {
		return fmt.Errorf("disk resize is grow-only (current=%d, requested=%d) — disks cannot shrink; recreate the sandbox with a smaller baseline instead",
			curDisk, newDisk)
	}
	if newWsDisk < curWsDisk {
		return fmt.Errorf("workspace disk resize is grow-only (current=%d, requested=%d)",
			curWsDisk, newWsDisk)
	}
	return nil
}

// ResizeSandbox applies cpu/memory/disk/workspace-disk changes. The id is
// resolved by the verb (cobra positional + cwd default) before this call.
// Contract: disks are grow-only (root via
// resizeGrowOnly, workspace via the same rule); cpus and memory may move up
// or down; the VM must be Stopped.
func ResizeSandbox(ctx context.Context, env *Env, id string, cpus int64, mem, disk, wsd string) error {
	store := state.NewStore(env.SandboxDir(id))
	st, err := store.Load()
	if err != nil {
		return err
	}
	if st.VMS == nil {
		return fmt.Errorf("sandbox '%s' has no VM record", id)
	}
	svc := env.VMRuntime()
	// VM must be Stopped
	for _, ref := range []state.VMRef{st.VMS.Sandbox, st.VMS.Gateway} {
		s, err := svc.GetVMState(ctx, ref.Name)
		if err != nil {
			return err
		}
		if s == virt.StateRunning || s == virt.StatePaused || s == virt.StateSaved {
			return fmt.Errorf("VM must be stopped to resize ('asb stop %s' first)", id)
		}
	}
	// resolve new sizing (absent flags → persisted values; explicit
	// flags override; ResolveSizing keeps the 15G template disk floor)
	newSizing, err := vmfactory.ResolveSizing(cpus, mem, disk, &vmfactory.Sizing{
		CPUs:               st.Config.Sizing.CPUs,
		MemoryBytes:        st.Config.Sizing.MemoryBytes,
		DiskBytes:          st.Config.Sizing.DiskBytes,
		WorkspaceDiskBytes: st.Config.Sizing.WorkspaceDiskBytes,
	})
	if err != nil {
		return err
	}
	// Contract: disks grow-only; cpus/memory free —
	// memory/cpus shrink is ADMISSIBLE (Set-VMMemory/Set-VMProcessor
	// accept lower values), only the disks are gated.
	if err := resizeGrowOnly(st.Config.Sizing.DiskBytes, newSizing.DiskBytes,
		st.Config.Sizing.WorkspaceDiskBytes, newSizing.WorkspaceDiskBytes); err != nil {
		return err
	}
	// --workspace-disk is independent of the VM sizing grammar: parse
	// it separately and enforce the same grow-only rule against the
	// persisted value (also covers the flag-less defensive case: a resolved
	// sizing must never shrink the workspace disk behind the caller's back).
	if wsd != "" {
		wsNew, perr := vmfactory.ParseSize(wsd)
		if perr != nil {
			return fmt.Errorf("--workspace-disk: %w", perr)
		}
		if err := resizeGrowOnly(st.Config.Sizing.DiskBytes, newSizing.DiskBytes,
			st.Config.Sizing.WorkspaceDiskBytes, wsNew); err != nil {
			return fmt.Errorf("--workspace-disk: %w", err)
		}
		newSizing.WorkspaceDiskBytes = wsNew
	}
	// Disk growth boots both VMs even when retrying the same size. Check
	// saved grants before any irreversible host-side resize.
	resizedAny := disk != "" || wsd != "" || newSizing.DiskBytes != st.Config.Sizing.DiskBytes
	if resizedAny {
		flow := &RunFlow{Env: env, Hyperv: svc}
		if err := flow.checkStartPolicy(ctx, st, nil); err != nil {
			return err
		}
	}
	// apply: Set-VMProcessor/Set-VMMemory/Resize-VHD
	sbxVhdx := filepath.Join(env.SandboxDiskDir(id), "sandbox.vhdx")
	if err := svc.ApplySizing(ctx, st.VMS.Sandbox.Name, newSizing.CPUs, newSizing.MemoryBytes, sbxVhdx, newSizing.DiskBytes); err != nil {
		return err
	}
	// workspace disk (Resize-VHD; guest ext4 expands on next boot via prep)
	if wsd != "" || newSizing.WorkspaceDiskBytes != st.Config.Sizing.WorkspaceDiskBytes {
		diskPath := env.WorkspaceVHDX(id)
		if st.WorkspaceDisk != nil && st.WorkspaceDisk.Path != "" {
			diskPath = st.WorkspaceDisk.Path
		}
		if err := svc.ResizeDisk(ctx, diskPath, newSizing.WorkspaceDiskBytes); err != nil {
			return err
		}
		if st.WorkspaceDisk != nil {
			st.WorkspaceDisk.SizeBytes = newSizing.WorkspaceDiskBytes
		}
	}
	// guest-side grow: a VHDX resize only re-maxes the disk host-side —
	// the guest partition+filesystem must grow too. The resize verb ITSELF
	// completes the operation: start both VMs
	// (the sandbox SSH channel needs the gateway's dnsmasq), run the
	// idempotent prepare-disks pass in-guest (growpart+resize2fs no-ops when
	// already full-size; covers BOTH the root disk after --disk and the data
	// disk after --workspace-disk), then stop again — the verb's stopped-only
	// contract holds after it returns. A guest grow failure returns an error;
	// repeating the same command retries growth after the host resize.
	// persist the APPLIED values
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
		return fmt.Errorf("host disk resized but guest filesystem growth failed; retry the same resize command: %w", err)
	}
	return nil
}

// growGuestDisks completes a resize: activate the networks, start both VMs,
// run the idempotent prepare-disks pass on the sandbox, stop again. The
// gateway must be up for the sandbox's SSH channel (privnet DNS/gateway
// route). Grow-only, so this also covers the root disk when --disk changed.
func growGuestDisks(ctx context.Context, env *Env, st *state.State) (growErr error) {
	svc := env.VMRuntime()
	// The networks must be live before either VM starts (the private
	// network is not autostarted — a resize after a host reboot would
	// otherwise fail the launch on a dead bridge).
	if err := svc.EnsureNetworksActive(ctx, networkPlanForState(st)); err != nil {
		return fmt.Errorf("activate networks: %w", err)
	}
	if err := svc.StartVM(ctx, st.VMS.Gateway.Name); err != nil {
		return fmt.Errorf("start gateway: %w", err)
	}
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		defer cancel()
		for _, vm := range []string{st.VMS.Sandbox.Name, st.VMS.Gateway.Name} {
			if err := svc.StopVM(cleanupCtx, vm); err != nil {
				growErr = errors.Join(growErr, fmt.Errorf("stop %s: %w", vm, err))
			}
		}
	}()
	if err := svc.StartVM(ctx, st.VMS.Sandbox.Name); err != nil {
		return fmt.Errorf("start sandbox: %w", err)
	}
	sb := &SandboxAdapter{Guest: &GuestAdapter{VMName: st.VMS.Sandbox.Name, Key: loadGuestKey(env), ResolveIP: env.ResolveVMIP()}, StateRoot: env.StateRoot}
	if err := sb.Guest.WaitSSH(ctx, st.VMS.Sandbox.Name, 180*time.Second); err != nil {
		return fmt.Errorf("ssh wait: %w", err)
	}
	return sb.PrepDisks(ctx)
}

// RunHostNATFix runs the host egress-stack repair (`asb host natfix`):
// re-assert the static vNIC IP after host churn, remove colliding NetNats,
// re-bind the NAT prefix. Elevated (NetNat/Set-NetIPAddress need it). Same
// implementation the create pipeline's network step calls. A host-churn
// repair belongs in an explicit verb, not on the vm-run hot path.
func RunHostNATFix(ctx context.Context, env *Env) error {
	svc := env.VMRuntime()
	return svc.ReconcileHostNetwork(ctx, virt.NetworkPlan{
		EgressNetwork: "asb-egress",
		HostIP:        "192.168.64.1",
		EgressCIDR:    "192.168.64.0/24",
	})
}

// ---- templates guest deps (vm build needs the live channel) ----

// TemplateGuestDeps implements vmfactory.GuestDeps for template builds.
type TemplateGuestDeps struct{ Env *Env }

// adapter stamps the mgmt-IP resolver: on libvirt the DNS name is NOT a
// dial target (no management DNS suffix) so template-build ssh-waits
// MUST resolve the provider-reported address; on Hyper-V the resolver
// degrades to the DNS-name fallback whenever KVP has not yet
// reported (pre-KVP generic image).
func (t *TemplateGuestDeps) adapter(vmName string) *GuestAdapter {
	g := &GuestAdapter{VMName: vmName, Key: loadGuestKey(t.Env), ResolveIP: t.Env.ResolveVMIP(),
		TemplateLogDir: filepath.Join(t.Env.StateRoot, "logs")}
	if !t.Env.Debug && t.Env.Console != nil {
		g.TemplateProgress = func(line string) {
			Logf("build: %s", line)
			t.Env.Console.Info("%s", line)
		}
	}
	return g
}

func (t *TemplateGuestDeps) WaitSSH(ctx context.Context, vmName string, timeout time.Duration) error {
	err := t.adapter(vmName).WaitSSH(ctx, vmName, timeout)
	if err == nil {
		return nil
	}
	// Enrich the timeout with the PROVIDER's view: "running but no management
	// IP" (the guest never leased — or leased from something else) is a
	// different failure from "never booted", and the plain dial error cannot
	// tell them apart (an IP-only backend falls back to a DNS name that never
	// resolves, which reads as a resolver problem).
	svc := t.Env.VMRuntime()
	state := "unknown"
	if s, serr := svc.GetVMState(ctx, vmName); serr == nil {
		state = string(s)
	} else {
		state = "error: " + serr.Error()
	}
	ip, iperr := svc.GetVMIP(ctx, vmName)
	detail := fmt.Sprintf("guest state=%s management-ip=%q", state, ip)
	if iperr != nil {
		detail += " resolve-error=" + iperr.Error()
	}
	if ip == "" && state == string(virt.StateRunning) {
		detail += " — the guest is up but has no address on the management network; check the network's DHCP leases (linux: 'virsh -c qemu:///system net-dhcp-leases asb-mgmt')"
	}
	return fmt.Errorf("%w (%s)", err, detail)
}
func (t *TemplateGuestDeps) WaitCloudInit(ctx context.Context, vmName string, timeout time.Duration) (bool, bool, string, error) {
	return t.adapter(vmName).WaitCloudInit(ctx, vmName, timeout)
}
func (t *TemplateGuestDeps) FinalizeTemplate(ctx context.Context, vmName string, guestAgentPackage string) error {
	return t.adapter(vmName).FinalizeTemplate(ctx, vmName, guestAgentPackage)
}

// ---- misc wiring helpers ----

// ElevationRequired maps to exit 5 (unelevated path).
type ElevationRequired struct{ Remediation string }

func (e *ElevationRequired) Error() string { return e.Remediation }

// NewSyncDeps wires the sync coordinator.
func NewSyncDeps(env *Env, st *state.State) create.SyncDeps {
	return newSyncDeps(env, st)
}

// ColorAccessLine colours a squid access line: green on the allowlisted
// statuses (200/201/204/206/301/302/304, or NONE_NONE/200); red + BLOCKED on
// TCP_DENIED (any status) or a NONE_NONE/4xx|5xx line; other lines pass
// through uncoloured.
// Matching is anchored on the asbnohdr field layout (`%code/%<Hs` is field 3,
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

// FindSSH locates the in-box ssh.exe (ssh.exe-subprocess transports).
func FindSSH() string { return findSSHExe() }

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
// id when the state record is gone (--force orphan cleanup): name-prefix
// scan, stop (turnoff) + remove, best-effort. Rides the provider's
// ListVMs + DestroyVM (one ListVMs per name family + one DestroyVM per hit);
// the delete path is not hot.
func teardownOrphanVMs(ctx context.Context, svc virt.Provider, id string) error {
	for _, prefix := range []string{"asb-sbx-" + id + "-", "asb-gw-" + id + "-"} {
		names, err := svc.ListVMs(ctx, prefix)
		if err != nil {
			return err
		}
		for _, name := range names {
			if err := svc.DestroyVM(ctx, name); err != nil {
				return err
			}
		}
	}
	return nil
}
