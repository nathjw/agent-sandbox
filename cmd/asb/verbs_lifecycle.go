// Verbs: build, list, start, stop, delete, status, resize, workspace.
package main

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"asb/internal/app"
	"asb/internal/cli"
	"asb/internal/contract"
	"asb/internal/distro"
	"asb/internal/gateway"
	"asb/internal/state"
	"asb/internal/virt"
	"asb/internal/vmfactory"

	"charm.land/lipgloss/v2"
	"github.com/spf13/cobra"
)

// ---- asb build (elevated, idempotent by hash) ----

func verbBuild(cmd *cobra.Command, args []string) int {
	return handleBuildCommand(contract.BuildCommand{
		Distro: flagString(cmd, "distro"),
		Images: flagString(cmd, "images"),
		Force:  flagBoolOf(cmd, "force"),
		Nested: flagBoolOf(cmd, "nested"),
	})
}

func handleBuildCommand(req contract.BuildCommand) int {
	c := env.Console
	if err := app.GuardPlatform(); err != nil {
		c.WriteError("%v", err)
		return cli.ExitPlatform
	}
	if !app.Elevated() {
		c.WriteError("asb build requires VM-runtime administration privileges: run elevated OR join the VM runtime's admin group (windows: Hyper-V Administrators; linux: libvirt — re-login after).")
		return cli.ExitNotElevated
	}
	force, images, distroID := req.Force, req.Images, req.Distro
	svc := env.VMRuntime()
	factory := newFactory(env, svc)
	nested := req.Nested
	opts := vmfactory.BuildOptions{Force: force, Nested: nested}
	switch {
	case images != "":
		opts.Images = splitComma(images)
	case distroID != "":
		// one distro's sandbox template plus the shared gateway template
		d, err := distro.Get(distroID)
		if err != nil {
			c.WriteError("%v", err)
			return cli.ExitUsage
		}
		opts.Images = []string{vmfactory.SandboxImageKey(d.ID), state.ImageKeyGateway}
	}
	// no --images/--distro: Build defaults to every supported distro's sandbox
	// template plus the gateway
	// template build needs the live guest channel for ssh-wait/cloud-init
	deps := &app.TemplateGuestDeps{Env: env}
	hashes, err := runTemplateTask(env, func() (map[string]string, error) {
		return factory.BuildWithGuests(ctxOf(), opts, deps)
	})
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	for _, key := range vmfactory.KnownImageKeys() {
		if h, ok := hashes[key]; ok {
			c.Success("%s template: %s", key, h[:16])
		}
	}
	return cli.ExitOK
}

func splitComma(s string) []string {
	var out []string
	cur := ""
	for _, r := range s {
		if r == ',' {
			out = append(out, cur)
			cur = ""
			continue
		}
		cur += string(r)
	}
	out = append(out, cur)
	return out
}

// ---- asb list ----

type listEntry = contract.ListEntry

type listWorkspace = contract.ListWorkspace

func verbList(cmd *cobra.Command, args []string) int {
	return handleListRequest(contract.ListRequest{}, flagBoolOf(cmd, "json"))
}

func handleListRequest(req contract.ListRequest, asJSON bool) int {
	c := env.Console

	ids, err := env.ListSandboxIDs()
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	builds, _ := state.NewBuildInfoStore(env.StateRoot).Load()
	entries := make([]listEntry, 0, len(ids))
	svc := env.VMRuntime()
	// ONE batched snapshot covers every VM of every sandbox (per-VM
	// GetVMState calls would spawn one pwsh each - 2N spawns ≈ 6s/N;
	// SnapshotVMs takes N names in one pwsh spawn).
	var allVMs []string
	perSandbox := map[string]map[string]string{}
	loaded := map[string]*state.State{}
	for _, id := range ids {
		st, err := state.NewStore(env.SandboxDir(id)).Load()
		if err != nil {
			continue
		}
		loaded[id] = st
		if st.VMS != nil {
			perSandbox[id] = map[string]string{"sandbox": st.VMS.Sandbox.Name, "gateway": st.VMS.Gateway.Name}
			allVMs = append(allVMs, st.VMS.Sandbox.Name, st.VMS.Gateway.Name)
		}
	}
	snap := app.NewVMSnapshot(ctxOf(), svc, allVMs...)
	states := map[string]virt.VMState{}
	for _, name := range allVMs {
		s, _ := snap.State(ctxOf(), name)
		states[name] = s
	}
	for _, id := range ids {
		st := loaded[id]
		if st == nil {
			continue
		}
		e := listEntry{
			TemplatesChanged:      app.TemplatesChanged(st, builds),
			TemplateUpdatePending: st.VMS != nil && st.VMS.TemplateUpdatePending,

			ID: id, Status: st.Status, Network: "nat", Profile: st.Config.ProfileName, Distro: st.Config.Distro, Sizing: st.Config.Sizing,
			VMs: map[string]string{"sandbox": "Unknown", "gateway": "Unknown"},
			IPs: map[string]string{},
		}
		if names, ok := perSandbox[id]; ok {
			e.IPs["sandbox"] = st.VMS.Sandbox.IP
			e.IPs["gateway"] = st.VMS.Gateway.IP
			for label, name := range names {
				if s := states[name]; s != "" {
					e.VMs[label] = string(s)
				}
			}
		}
		for _, w := range st.Workspaces {
			e.Workspaces = append(e.Workspaces, listWorkspace{Name: w.Name, HostPath: w.HostPath, Agent: w.Agent, Agents: sortedAgentSet(&w)})
		}
		for _, s := range st.HostServices {
			e.HostServices = append(e.HostServices, s)
		}
		if st.DirectRules != nil {
			e.DirectRules = st.DirectRules
		} else {
			e.DirectRules = []state.DirectRule{}
		}
		entries = append(entries, e)
	}
	if asJSON {
		respond(contract.ListResponse{Sandboxes: entries})
		return cli.ExitOK
	}
	if len(entries) == 0 {
		c.WriteLine("no sandboxes (create one with 'asb new --profile <profile> --agent <agent>')")
		return cli.ExitOK
	}
	plain := c.NoColor || !cli.IsTTY(c.Out)
	headers := []string{"ID", "STATUS", "VMS", "IPS", "PROFILE"}
	widths := []int{20, 18, 22, 16}
	rows := make([][]string, 0, len(entries))
	for _, e := range entries {
		rows = append(rows, []string{
			e.ID, e.Status, e.VMs["sandbox"] + "/" + e.VMs["gateway"], e.IPs["sandbox"], e.Profile,
		})
	}
	fmt.Fprint(c.Out, cli.RenderTable(headers, rows, widths, plain))
	return cli.ExitOK
}

// ---- asb start / asb stop ----

func verbStart(cmd *cobra.Command, args []string) int {
	return handleStartCommand(contract.StartCommand{ID: idOf(args)})
}

func handleStartCommand(req contract.StartCommand) int {
	c := env.Console
	if err := app.GuardPlatform(); err != nil {
		c.WriteError("%v", err)
		return cli.ExitPlatform
	}
	if err := env.EnsureHostKeyWired(); err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	flow := &app.RunFlow{Env: env, Hyperv: env.VMRuntime(), Console: env.Console}
	id, err := resolveExistingID(env, req.ID)
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	// task TUI on a tty (spinner + the flow's [step-id] lines as live
	// status); the same plain step lines when piped.
	err = c.Task(fmt.Sprintf("Starting sandbox '%s'", id), func(t *cli.TaskHandle) error {
		st, err := flow.Start(ctxOf(), id)
		if err != nil {
			return err
		}
		return app.ActivateOAuthSandbox(ctxOf(), env, st)
	})
	if err != nil {
		if elev, ok := err.(*app.ElevationRequired); ok {
			c.WriteError("%s", elev.Remediation)
			return cli.ExitNotElevated
		}
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	// tty: the ✓ task frame IS the summary; pipes keep the plain line.
	if !cli.IsTTY(c.Out) {
		c.Success("started '%s'", id)
	}
	return cli.ExitOK
}

func verbStop(cmd *cobra.Command, args []string) int {
	c := env.Console
	if err := app.GuardPlatform(); err != nil {
		c.WriteError("%v", err)
		return cli.ExitPlatform
	}
	if err := env.EnsureHostKeyWired(); err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	flow := &app.RunFlow{Env: env, Hyperv: env.VMRuntime(), Console: c}
	if flagBoolOf(cmd, "all") {
		return handleStopAllCommand(contract.StopAllCommand{}, flow)
	}
	return handleStopCommand(contract.StopCommand{ID: idOf(args)}, flow)
}

func handleStopCommand(req contract.StopCommand, flow *app.RunFlow) int {
	c := env.Console
	id, err := resolveExistingID(env, req.ID)
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	st, err := flow.LoadState(id)
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	// stop sandbox FIRST (workload quiesces before egress disappears)
	// task TUI on a tty (spinner); plain when piped.
	err = c.Task(fmt.Sprintf("Stopping sandbox '%s'", id), func(t *cli.TaskHandle) error {
		_, err := flow.StopAll(ctxOf(), st)
		return err
	})
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	// tty: the ✓ task frame IS the summary; pipes keep the plain line.
	if !cli.IsTTY(c.Out) {
		c.Success("stopped '%s'", id)
	}
	return cli.ExitOK
}

func handleStopAllCommand(req contract.StopAllCommand, flow *app.RunFlow) int {
	c := env.Console
	ids, err := env.ListSandboxIDs()
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	failed := 0
	for _, id := range ids {
		st, err := flow.LoadState(id)
		if err != nil {
			failed++
			continue
		}
		// --all: skip sandboxes whose BOTH VMs are confirmed stopped
		// (resolve-once semantics); a state probe failure still attempts
		// the stop (the failure fallback). One task per sandbox: the label
		// names the id, the task result line lands inside the task view.
		skipped := false
		err = c.Task(fmt.Sprintf("Stopping '%s'", id), func(t *cli.TaskHandle) error {
			var err error
			skipped, err = flow.StopAll(ctxOf(), st)
			return err
		})
		if err != nil {
			c.WriteWarning("stop '%s' failed: %v", id, err)
			failed++
			continue
		}
		if skipped {
			c.WriteLine("skipped '%s' (already stopped)", id)
			continue
		}
		if !cli.IsTTY(c.Out) {
			c.WriteLine("stopped '%s'", id)
		}
	}
	if failed > 0 {
		return cli.ExitFailure
	}
	return cli.ExitOK
}

// Sentinel error kinds for resolveExistingID (the delete --force gate):
// an INVALID id (traversal/reserved/charset — cli.ResolveID
// rejected it) is NEVER tolerable, because the id does not name a sandbox and
// every path derived from it ("" or outside the state root) would target the
// whole sandboxes/ca/secrets trees; a VALID id with NO state is the
// orphan-cleanup case --force exists for.
var (
	errInvalidSandboxID = errors.New("sandbox id rejected")
	errNoSandboxState   = errors.New("no state for sandbox")
)

// resolveExistingID resolves the <id> (cwd default) and checks state exists.
// The returned error always wraps one of the sentinels above, so verbDelete
// can distinguish "refuse even with --force" from "orphan cleanup allowed".
func resolveExistingID(env *app.Env, explicit string) (string, error) {
	id, err := cli.ResolveID(explicit)
	if err != nil {
		return "", fmt.Errorf("%w: %w", errInvalidSandboxID, err)
	}
	if !state.NewStore(env.SandboxDir(id)).Exists() {
		return id, fmt.Errorf("%w '%s'", errNoSandboxState, id)
	}
	return id, nil
}

// deleteBlocked reports whether a resolveExistingID error must fail the
// delete: --force tolerates ONLY the valid-id-but-no-state case
// (orphan cleanup for a real id); an invalid id hard-fails even with
// --force — app.DeleteSandbox path-math from an unvalidated id would wipe
// the shared state root.
func deleteBlocked(err error, force bool) bool {
	return err != nil && !(force && errors.Is(err, errNoSandboxState))
}

// idOf extracts the optional <id> positional ("" → cwd basename default).
func idOf(args []string) string {
	if len(args) > 0 {
		return args[0]
	}
	return ""
}

// ---- asb delete (elevated; preserves state by default) ----

func verbDelete(cmd *cobra.Command, args []string) int {
	return handleDeleteCommand(contract.DeleteCommand{
		Sandbox: contract.Sandbox{ID: idOf(args)}, Force: flagBoolOf(cmd, "force"), Forget: flagBoolOf(cmd, "forget"), DeleteDisk: flagBoolOf(cmd, "delete-disk")})
}

func handleDeleteCommand(req contract.DeleteCommand) int {
	c := env.Console
	if err := app.GuardPlatform(); err != nil {
		c.WriteError("%v", err)
		return cli.ExitPlatform
	}
	if !app.Elevated() {
		c.WriteError("asb delete requires VM-runtime administration privileges: run elevated OR join the VM runtime's admin group (windows: Hyper-V Administrators; linux: libvirt — re-login after).")
		return cli.ExitNotElevated
	}
	force, forget, deleteDisk := req.Force, req.Forget, req.DeleteDisk
	id, err := resolveExistingID(env, req.ID)
	// --force tolerates ONLY the valid-id-no-state case (orphan
	// cleanup); an INVALID id (traversal, reserved, charset) hard-fails even
	// with --force — proceeding would hand DeleteSandbox an id that resolves
	// to the state root itself (`delete .. --force --forget` would wipe
	// every sandbox's state + VHDXs, all CAs, every DPAPI secret).
	if deleteBlocked(err, force) {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	delErr := c.Task(fmt.Sprintf("Deleting sandbox '%s'", id), func(t *cli.TaskHandle) error {
		return app.DeleteSandbox(ctxOf(), env, id, app.DeleteOptions{Force: force, Forget: forget, DeleteDisk: deleteDisk})
	})
	if delErr != nil {
		c.WriteError("%v", delErr)
		return cli.ExitFailure
	}
	// tty: the ✓ task frame IS the summary; pipes keep the plain line.
	if !cli.IsTTY(c.Out) {
		switch {
		case forget:
			c.Success("deleted '%s' (state, CA and sandbox secrets forgotten)", id)
		case deleteDisk:
			c.Success("deleted '%s' (state, CA preserved; workspace disk deleted)", id)
		default:
			c.Success("deleted '%s' (state, CA and workspace disk preserved — 'asb new %s' rebuilds the VM pair)", id, id)
		}
	}
	return cli.ExitOK
}

// ---- asb status (read-only health) ----

func verbStatus(cmd *cobra.Command, args []string) int {
	return handleStatusRequest(contract.StatusRequest{ID: idOf(args)})
}

func handleStatusRequest(req contract.StatusRequest) int {
	c := env.Console
	id, err := resolveExistingID(env, req.ID)
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	st, err := state.NewStore(env.SandboxDir(id)).Load()
	if err != nil {
		// Exists() passed but the file is unreadable (corrupt, no .bak) —
		// surface the "no state" contract, not a nil-deref panic
		c.WriteError("no state for sandbox '%s': %v", id, err)
		return cli.ExitFailure
	}
	response := contract.StatusResponse{VMs: []contract.VMStatus{}, Checks: []contract.Check{}, Warnings: []string{}}
	warn := func(format string, args ...any) {
		response.Warnings = append(response.Warnings, fmt.Sprintf(format, args...))
		if !jsonMode() {
			c.WriteWarning(format, args...)
		}
	}
	svc := env.VMRuntime()
	if st.VMS != nil {
		// ONE snapshot spawn covers both VM states AND both IPs (three
		// separate probes would spawn 3 pwsh queries for facts one
		// SnapshotVMs call carries).
		snap := app.NewVMSnapshot(ctxOf(), svc, st.VMS.Sandbox.Name, st.VMS.Gateway.Name)
		for _, ref := range []struct{ label, name string }{
			{"sandbox", st.VMS.Sandbox.Name}, {"gateway", st.VMS.Gateway.Name},
		} {
			s, err := snap.State(ctxOf(), ref.name)
			vm := contract.VMStatus{Role: ref.label, Name: ref.name, State: stateOrUnknown(s, err)}
			response.VMs = append(response.VMs, vm)
			if !jsonMode() {
				c.WriteLine("%-8s %s %s", vm.Role, vm.Name, vm.State)
			}
		}
		// the SEVEN gateway readiness checks WITHOUT short-circuit — via the
		// COMBINED readiness script (one dial instead of seven separate 15 s
		// dials; per-check verdicts parse back out, detail on failure).
		ga := &app.GatewayAdapter{
			Guest:     &app.GuestAdapter{VMName: st.VMS.Gateway.Name, Key: loadKey(env), ResolveIP: snap.ResolveIP()},
			GatewayIP: st.VMS.Gateway.IP,
		}
		if !jsonMode() {
			c.WriteLine("gateway readiness:")
		}
		exit, stdout, _, err := ga.RunReadinessScript(ctxOf(), st.VMS.Gateway.IP)
		verdicts := parseReadinessLines(stdout, gateway.ReadinessChecklist(st.VMS.Gateway.IP))
		response.Checks = verdicts
		if !jsonMode() {
			for _, v := range verdicts {
				mark := "FAIL"
				if v.Pass {
					mark = "ok"
				}
				line := fmt.Sprintf("  %s %s", statusMark(mark), v.Name)
				if !v.Pass && v.Detail != "" {
					line += " (" + v.Detail + ")"
				}
				c.WriteLine("%s", line)
			}
		}
		if err != nil || exit != 0 {
			warn("readiness probe failed: exit %d err=%v (results above may be incomplete)", exit, err)
		}
		// disk health rides the SAME gateway dial family
		if ok, warning := ga.DiskHealth(ctxOf()); !ok {
			warn("%s", warning)
		}
	}
	// drift advisories (read-only, never fatal)
	for _, w := range app.DriftAdvisories(ctxOf(), env, st) {
		warn("%s", w)
	}
	if jsonMode() {
		respond(response)
	}
	return cli.ExitOK
}

func stateOrUnknown(s virt.VMState, err error) string {
	if err != nil {
		return "Unknown"
	}
	return string(s)
}

// statusMark renders the "[ok]"/"[FAIL]" readiness mark (text preserved for
// pipes/e2e); green/red on a color tty.
// parseReadinessLines maps combined-script CHECK lines onto the checklist
// order (status verb display): per-check pass/fail + the failure detail tail.
func parseReadinessLines(out string, checks []gateway.ReadinessCheck) []readinessVerdictView {
	detail := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(strings.TrimSpace(line))
		if len(f) >= 4 && f[0] == "CHECK" && f[2] != "pass" {
			detail[f[1]] = strings.Join(f[3:], " ")
		}
	}
	views := make([]readinessVerdictView, 0, len(checks))
	seen := map[string]bool{}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(strings.TrimSpace(line))
		if len(f) >= 3 && f[0] == "CHECK" && !seen[f[1]] {
			seen[f[1]] = true
			views = append(views, readinessVerdictView{Name: f[1], Pass: f[2] == "pass", Detail: detail[f[1]]})
		}
	}
	// a check that never reported (exec died mid-script) shows as FAIL
	for _, ch := range checks {
		if !seen[ch.Name] {
			views = append(views, readinessVerdictView{Name: ch.Name, Pass: false, Detail: "no verdict (probe failed)"})
		}
	}
	return views
}

// readinessVerdictView is one status-verb readiness row.
type readinessVerdictView = contract.Check

func statusMark(mark string) string {
	s := "[" + mark + "]"
	if env.Console.NoColor || !cli.IsTTY(env.Console.Out) {
		return s
	}
	col := lipgloss.Color("196")
	if mark == "ok" {
		col = lipgloss.Color("46")
	}
	return lipgloss.NewStyle().Foreground(col).Bold(true).Render(s)
}

// ---- asb resize (stopped-only; grow-only; persist) ----

func verbResize(cmd *cobra.Command, args []string) int {
	return handleResizeCommand(contract.ResizeCommand{Sandbox: contract.Sandbox{ID: idOf(args)}, Resources: resources(cmd)})
}

func handleResizeCommand(req contract.ResizeCommand) int {
	c := env.Console
	if err := app.GuardPlatform(); err != nil {
		c.WriteError("%v", err)
		return cli.ExitPlatform
	}
	if !app.Elevated() {
		c.WriteError("asb resize requires VM-runtime administration privileges: run elevated OR join the VM runtime's admin group (windows: Hyper-V Administrators; linux: libvirt — re-login after).")
		return cli.ExitNotElevated
	}
	cpus, mem, disk, wsd := req.CPUs, req.Memory, req.Disk, req.WorkspaceDisk
	if cpus == 0 && mem == "" && disk == "" && wsd == "" {
		// no flags → print current sizing
		id, err := resolveExistingID(env, req.ID)
		if err != nil {
			c.WriteError("%v", err)
			return cli.ExitFailure
		}
		st, err := state.NewStore(env.SandboxDir(id)).Load()
		if err != nil {
			// Exists() passed but the file is unreadable (corrupt, no .bak) —
			// surface the "no state" contract, not a nil-deref panic
			c.WriteError("no state for sandbox '%s': %v", id, err)
			return cli.ExitFailure
		}
		if jsonMode() {
			respond(st.Config.Sizing)
			return cli.ExitOK
		}
		fmt.Fprintf(c.Out, "cpus=%d memory=%d disk=%d workspace-disk=%d\n",
			st.Config.Sizing.CPUs, st.Config.Sizing.MemoryBytes, st.Config.Sizing.DiskBytes, st.Config.Sizing.WorkspaceDiskBytes)
		return cli.ExitOK
	}
	id, err := resolveExistingID(env, req.ID)
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	err = c.Task(fmt.Sprintf("Resizing sandbox '%s' (apply + in-guest disk grow)", id), func(t *cli.TaskHandle) error {
		return app.ResizeSandbox(ctxOf(), env, id, cpus, mem, disk, wsd)
	})
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	c.Success("resize applied")
	return cli.ExitOK
}

// ---- asb workspace ----

// sortedAgentSet returns the workspace's provisioned agent names sorted
// (the `asb list --json` agents array; a nil map sorts to empty).
func sortedAgentSet(w *state.Workspace) []string {
	return slices.Sorted(maps.Keys(w.Agents))
}

// agentSetCell renders the workspace list AGENT column: the default agent,
// plus the rest of the provisioned set when the workspace carries more
// than one ("claude (also: codex, opencode)").
func agentSetCell(w *state.Workspace) string {
	extra := make([]string, 0, len(w.Agents))
	for _, name := range sortedAgentSet(w) {
		if name != w.Agent {
			extra = append(extra, name)
		}
	}
	if len(extra) == 0 {
		return w.Agent
	}
	return w.Agent + " (also: " + strings.Join(extra, ", ") + ")"
}

func verbWorkspaceList(cmd *cobra.Command, args []string) int {
	return handleWorkspaceListRequest(contract.WorkspaceListRequest{ID: idOf(args)})
}

func handleWorkspaceListRequest(req contract.WorkspaceListRequest) int {
	c := env.Console
	id, err := resolveExistingID(env, req.ID)
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	st, err := state.NewStore(env.SandboxDir(id)).Load()
	if err != nil {
		// Exists() passed but the file is unreadable (corrupt, no .bak) —
		// surface the "no state" contract, not a nil-deref panic
		c.WriteError("no state for sandbox '%s': %v", id, err)
		return cli.ExitFailure
	}
	if jsonMode() {
		view := contract.WorkspaceListResponse{Workspaces: []contract.ListWorkspace{}}
		for _, w := range st.Workspaces {
			view.Workspaces = append(view.Workspaces, contract.ListWorkspace{
				Name:     w.Name,
				HostPath: w.HostPath,
				Agent:    w.Agent,
				Agents:   sortedAgentSet(&w),
			})
		}
		respond(view)
		return cli.ExitOK
	}
	plain := c.NoColor || !cli.IsTTY(c.Out)
	rows := make([][]string, 0, len(st.Workspaces))
	for _, w := range st.Workspaces {
		host := "-"
		if w.HostPath != nil {
			host = *w.HostPath
		}
		rows = append(rows, []string{w.Name, agentSetCell(&w), host})
	}
	fmt.Fprint(c.Out, cli.RenderTable([]string{"NAME", "AGENT", "HOST PATH"}, rows, []int{16, 12}, plain))
	return cli.ExitOK
}

func verbWorkspaceNew(cmd *cobra.Command, args []string) int {
	return handleAddWorkspaceCommand(contract.AddWorkspaceCommand{
		Workspace: workspace(cmd, idOf(args)),
		Agent:     flagString(cmd, "agent"),
		Directory: hostPathOf(),
	})
}

func handleAddWorkspaceCommand(req contract.AddWorkspaceCommand) int {
	c := env.Console

	// -w/--workspace + --agent are cobra-required (usage error + help before
	// RunE); only the semantic checks remain here.
	name := req.Workspace.Workspace
	agent := req.Agent
	if err := cli.ValidateWorkspaceName(name); err != nil {
		c.WriteError("%v", err)
		return cli.ExitUsage
	}
	id, err := cli.ResolveID(req.ID)
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitUsage
	}
	err = c.Task(fmt.Sprintf("Provisioning workspace '%s' (bundle push + agent-home seed)", name), func(t *cli.TaskHandle) error {
		return app.WorkspaceNew(ctxOf(), env, id, name, agent, req.Directory)
	})
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	c.Success("workspace '%s' created (agent: %s)", name, agent)
	return cli.ExitOK
}

// verbWorkspaceSetAgent: -w defaults to "default"; --agent is
// cobra-required. The app call is a pure state op (dial-free) — the agent's
// seed + install converge on the next run.
func verbWorkspaceSetAgent(cmd *cobra.Command, args []string) int {
	return handleSetAgentCommand(contract.SetAgentCommand{Workspace: workspace(cmd, idOf(args)), Agent: flagString(cmd, "agent")})
}

func handleSetAgentCommand(req contract.SetAgentCommand) int {
	c := env.Console

	name := req.Workspace.Workspace
	if name == "" {
		name = "default"
	}
	agent := req.Agent
	if err := cli.ValidateWorkspaceName(name); err != nil {
		c.WriteError("%v", err)
		return cli.ExitUsage
	}
	id, err := resolveExistingID(env, req.ID)
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	if err := app.WorkspaceSetAgent(ctxOf(), env, id, name, agent); err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	c.Success("workspace '%s' default agent set to '%s' (seed + install converge on the next run)", name, agent)
	return cli.ExitOK
}

func verbWorkspaceDelete(cmd *cobra.Command, args []string) int {
	return handleRemoveWorkspaceCommand(contract.RemoveWorkspaceCommand{
		Sandbox: contract.Sandbox{ID: idOf(args)}, Workspace: flagString(cmd, "workspace")}, flagBoolOf(cmd, "force"))
}

func handleRemoveWorkspaceCommand(req contract.RemoveWorkspaceCommand, force bool) int {
	c := env.Console

	// -w/--workspace is cobra-required (usage error + help before RunE).
	name := req.Workspace
	if name == "default" {
		c.WriteError("workspace 'default' cannot be deleted (the sandbox's anchor; 'asb delete' removes everything)")
		return cli.ExitFailure
	}

	if !force {
		c.WriteError("refusing to delete workspace '%s' without --force", name)
		return cli.ExitUsage
	}
	id, err := resolveExistingID(env, req.ID)
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	err = c.Task(fmt.Sprintf("Deleting workspace '%s'", name), func(t *cli.TaskHandle) error {
		return app.WorkspaceDelete(ctxOf(), env, id, name)
	})
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	c.Success("workspace '%s' deleted", name)
	return cli.ExitOK
}
