// Verbs: build, list, start, stop, delete, status, resize, workspace (§03,
// §11, §15).
package main

import (
	"encoding/json"
	"fmt"

	"asb/internal/app"
	"asb/internal/cli"
	"asb/internal/gateway"
	"asb/internal/hyperv"
	"asb/internal/state"
	"asb/internal/vmfactory"

	"charm.land/lipgloss/v2"
	"github.com/spf13/cobra"
)

// ---- asb build (§03: elevated, idempotent by hash) ----

func verbBuild(cmd *cobra.Command, args []string) int {
	c := env.Console
	if err := app.GuardPlatform(); err != nil {
		c.WriteError("%v", err)
		return cli.ExitPlatform
	}
	if !app.Elevated() {
		c.WriteError("asb build requires Hyper-V administration privileges: run elevated OR join the Hyper-V Administrators group (re-login after).")
		return cli.ExitNotElevated
	}
	f := cmd.Flags()
	force, _ := f.GetBool("force")
	images, _ := f.GetString("images")
	svc := env.NewHyperVService()
	factory := newFactory(env, svc)
	opts := vmfactory.BuildOptions{Force: force}
	if images != "" {
		opts.Images = splitComma(images)
	}
	// template build needs the live guest channel for ssh-wait/cloud-init
	deps := &app.TemplateGuestDeps{Env: env}
	hashes, err := runTemplateTask(env, func() (map[string]string, error) {
		return factory.BuildWithGuests(ctxOf(), opts, deps)
	})
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	for _, key := range []string{"sandbox", "gateway"} {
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

// ---- asb list (§15) ----

type listEntry struct {
	ID           string            `json:"id"`
	Status       string            `json:"status"`
	VMs          map[string]string `json:"vms"`
	IPs          map[string]string `json:"ips"`
	Profile      string            `json:"profile"`
	Network      string            `json:"network"`
	Workspaces   []listWorkspace   `json:"workspaces"`
	HostServices []map[string]any  `json:"hostServices"`
	Sizing       state.Sizing      `json:"sizing"`
}

type listWorkspace struct {
	Name     string  `json:"name"`
	HostPath *string `json:"hostPath"`
	Agent    string  `json:"agent"`
}

func verbList(cmd *cobra.Command, args []string) int {
	c := env.Console
	asJSON, _ := cmd.Flags().GetBool("json")
	ids, err := env.ListSandboxIDs()
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	entries := make([]listEntry, 0, len(ids))
	svc := env.NewHyperVService()
	for _, id := range ids {
		st, err := state.NewStore(env.SandboxDir(id)).Load()
		if err != nil {
			continue
		}
		e := listEntry{
			ID: id, Status: st.Status, Network: "nat", Profile: st.Config.ProfileName, Sizing: st.Config.Sizing,
			VMs: map[string]string{"sandbox": "Unknown", "gateway": "Unknown"},
			IPs: map[string]string{},
		}
		if st.VMS != nil {
			e.IPs["sandbox"] = st.VMS.Sandbox.IP
			e.IPs["gateway"] = st.VMS.Gateway.IP
			for label, name := range map[string]string{"sandbox": st.VMS.Sandbox.Name, "gateway": st.VMS.Gateway.Name} {
				if s, err := svc.GetVMState(ctxOf(), name); err == nil {
					e.VMs[label] = string(s)
				}
			}
		}
		for _, w := range st.Workspaces {
			e.Workspaces = append(e.Workspaces, listWorkspace{Name: w.Name, HostPath: w.HostPath, Agent: w.Agent})
		}
		for _, s := range st.HostServices {
			e.HostServices = append(e.HostServices, map[string]any{"name": s.Name, "port": s.Port})
		}
		entries = append(entries, e)
	}
	if asJSON {
		raw, _ := json.MarshalIndent(map[string]any{"sandboxes": entries}, "", "  ")
		fmt.Fprintln(c.Out, string(raw))
		return cli.ExitOK
	}
	if len(entries) == 0 {
		c.WriteLine("no sandboxes (create one with 'asb new --profile default --agent claude')")
		return cli.ExitOK
	}
	plain := c.NoColor || !cli.IsTTY(c.Out)
	headers := []string{"ID", "STATUS", "VMS", "IPS", "PROFILE"}
	widths := []int{20, 18, 22, 16}
	rows := make([][]string, 0, len(entries))
	for _, e := range entries {
		rows = append(rows, []string{
			e.ID, e.Status, e.VMs["sandbox"]+"/"+e.VMs["gateway"], e.IPs["sandbox"], e.Profile,
		})
	}
	fmt.Fprint(c.Out, cli.RenderTable(headers, rows, widths, plain))
	return cli.ExitOK
}

// ---- asb start / asb stop (§11) ----

func verbStart(cmd *cobra.Command, args []string) int {
	c := env.Console
	if err := app.GuardPlatform(); err != nil {
		c.WriteError("%v", err)
		return cli.ExitPlatform
	}
	if err := env.EnsureHostKeyWired(); err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	flow := &app.RunFlow{Env: env, Hyperv: env.NewHyperVService(), Console: env.Console}
	id, err := resolveExistingID(env, idOf(args))
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	// task TUI on a tty (spinner + the flow's [step-id] lines as live
	// status); the same plain step lines when piped (§11 output unchanged).
	err = c.Task(fmt.Sprintf("Starting sandbox '%s'", id), func(t *cli.TaskHandle) error {
		_, err := flow.Start(ctxOf(), id)
		return err
	})
	if err != nil {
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
	flow := &app.RunFlow{Env: env, Hyperv: env.NewHyperVService(), Console: env.Console}
	if all, _ := cmd.Flags().GetBool("all"); all {
		return stopAll(env, flow)
	}
	id, err := resolveExistingID(env, idOf(args))
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	st, err := flow.LoadState(id)
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	// stop sandbox FIRST (workload quiesces before egress disappears, §11)
	// task TUI on a tty (spinner); plain when piped (§11 output unchanged).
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

func stopAll(env *app.Env, flow *app.RunFlow) int {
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
		// §11 --all: skip sandboxes whose BOTH VMs are confirmed stopped
		// (resolve-once semantics, F-13); a state probe failure still attempts
		// the stop (the §11 failure fallback). One task per sandbox: the label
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

// resolveExistingID resolves the <id> (cwd default) and checks state exists.
func resolveExistingID(env *app.Env, explicit string) (string, error) {
	id, err := cli.ResolveID(explicit)
	if err != nil {
		return "", err
	}
	if !state.NewStore(env.SandboxDir(id)).Exists() {
		return id, fmt.Errorf("no state for sandbox '%s'", id)
	}
	return id, nil
}

// idOf extracts the optional <id> positional ("" → cwd basename default).
func idOf(args []string) string {
	if len(args) > 0 {
		return args[0]
	}
	return ""
}

// ---- asb delete (§15; elevated; preserves state by default) ----

func verbDelete(cmd *cobra.Command, args []string) int {
	c := env.Console
	if err := app.GuardPlatform(); err != nil {
		c.WriteError("%v", err)
		return cli.ExitPlatform
	}
	if !app.Elevated() {
		c.WriteError("asb delete requires Hyper-V administration privileges: run elevated OR join the Hyper-V Administrators group (re-login after).")
		return cli.ExitNotElevated
	}
	f := cmd.Flags()
	force, _ := f.GetBool("force")
	forget, _ := f.GetBool("forget")
	deleteDisk, _ := f.GetBool("delete-disk")
	id, err := resolveExistingID(env, idOf(args))
	if err != nil && !force {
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

// ---- asb status (§15: read-only health) ----

func verbStatus(cmd *cobra.Command, args []string) int {
	c := env.Console
	id, err := resolveExistingID(env, idOf(args))
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	st, err := state.NewStore(env.SandboxDir(id)).Load()
	if err != nil {
		// Exists() passed but the file is unreadable (corrupt, no .bak) —
		// surface the §15 "no state" contract, not a nil-deref panic (F-24)
		c.WriteError("no state for sandbox '%s': %v", id, err)
		return cli.ExitFailure
	}
	svc := env.NewHyperVService()
	if st.VMS != nil {
		for label, name := range map[string]string{"sandbox": st.VMS.Sandbox.Name, "gateway": st.VMS.Gateway.Name} {
			s, err := svc.GetVMState(ctxOf(), name)
			c.WriteLine("%-8s %s %s", label, name, stateOrUnknown(s, err))
		}
		// four gateway readiness checks WITHOUT short-circuit (§15)
		ga := &app.GatewayAdapter{
			Guest:     &app.GuestAdapter{VMName: st.VMS.Gateway.Name, Key: loadKey(env), ResolveIP: env.ResolveVMIPSnapshot(st.VMS.Gateway.Name)},
			GatewayIP: st.VMS.Gateway.IP,
		}
		c.WriteLine("gateway readiness:")
		for _, check := range gateway.ReadinessChecklist(st.VMS.Gateway.IP) {
			exit, stdout, _, err := ga.RunCheck(ctxOf(), check)
			pass := err == nil && check.Pass(exit, stdout)
			mark := "FAIL"
			if pass {
				mark = "ok"
			}
			c.WriteLine("  %s %s", statusMark(mark), check.Name)
		}
		if ok, warn := ga.DiskHealth(ctxOf()); !ok {
			c.WriteWarning("%s", warn)
		}
	}
	// sandbox disk rows + drift advisories (read-only, never fatal)
	for _, w := range app.DriftAdvisories(ctxOf(), env, st) {
		c.WriteWarning("%s", w)
	}
	return cli.ExitOK
}

func stateOrUnknown(s hyperv.VMState, err error) string {
	if err != nil {
		return "Unknown"
	}
	return string(s)
}

// statusMark renders the "[ok]"/"[FAIL]" readiness mark (text preserved for
// pipes/e2e); green/red on a color tty.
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

// ---- asb resize (§15: stopped-only; grow-only; persist) ----

func verbResize(cmd *cobra.Command, args []string) int {
	c := env.Console
	if err := app.GuardPlatform(); err != nil {
		c.WriteError("%v", err)
		return cli.ExitPlatform
	}
	if !app.Elevated() {
		c.WriteError("asb resize requires Hyper-V administration privileges: run elevated OR join the Hyper-V Administrators group (re-login after).")
		return cli.ExitNotElevated
	}
	f := cmd.Flags()
	cpus, _ := f.GetInt64("cpus")
	mem, _ := f.GetString("memory")
	disk, _ := f.GetString("disk")
	wsd, _ := f.GetString("workspace-disk")
	if cpus == 0 && mem == "" && disk == "" && wsd == "" {
		// no flags → print current sizing (§15)
		id, err := resolveExistingID(env, idOf(args))
		if err != nil {
			c.WriteError("%v", err)
			return cli.ExitFailure
		}
		st, err := state.NewStore(env.SandboxDir(id)).Load()
		if err != nil {
			// Exists() passed but the file is unreadable (corrupt, no .bak) —
			// surface the §15 "no state" contract, not a nil-deref panic (F-24)
			c.WriteError("no state for sandbox '%s': %v", id, err)
			return cli.ExitFailure
		}
		fmt.Fprintf(c.Out, "cpus=%d memory=%d disk=%d workspace-disk=%d\n",
			st.Config.Sizing.CPUs, st.Config.Sizing.MemoryBytes, st.Config.Sizing.DiskBytes, st.Config.Sizing.WorkspaceDiskBytes)
		return cli.ExitOK
	}
	id, err := resolveExistingID(env, idOf(args))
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

// ---- asb workspace (§15) ----

func verbWorkspaceList(cmd *cobra.Command, args []string) int {
	c := env.Console
	id, err := resolveExistingID(env, idOf(args))
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	st, err := state.NewStore(env.SandboxDir(id)).Load()
	if err != nil {
		// Exists() passed but the file is unreadable (corrupt, no .bak) —
		// surface the §15 "no state" contract, not a nil-deref panic (F-24)
		c.WriteError("no state for sandbox '%s': %v", id, err)
		return cli.ExitFailure
	}
	plain := c.NoColor || !cli.IsTTY(c.Out)
	rows := make([][]string, 0, len(st.Workspaces))
	for _, w := range st.Workspaces {
		host := "-"
		if w.HostPath != nil {
			host = *w.HostPath
		}
		rows = append(rows, []string{w.Name, w.Agent, host})
	}
	fmt.Fprint(c.Out, cli.RenderTable([]string{"NAME", "AGENT", "HOST PATH"}, rows, []int{16, 8}, plain))
	return cli.ExitOK
}

func verbWorkspaceNew(cmd *cobra.Command, args []string) int {
	c := env.Console
	f := cmd.Flags()
	// -w/--workspace + --agent are cobra-required (usage error + help before
	// RunE); only the semantic checks remain here.
	name, _ := f.GetString("workspace")
	agent, _ := f.GetString("agent")
	if err := cli.ValidateWorkspaceName(name); err != nil {
		c.WriteError("%v", err)
		return cli.ExitUsage
	}
	id, err := cli.ResolveID(idOf(args))
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitUsage
	}
	err = c.Task(fmt.Sprintf("Provisioning workspace '%s' (bundle push + agent-home seed)", name), func(t *cli.TaskHandle) error {
		return app.WorkspaceNew(ctxOf(), env, id, name, agent, hostPathOf())
	})
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	c.Success("workspace '%s' created (agent: %s)", name, agent)
	return cli.ExitOK
}

func verbWorkspaceDelete(cmd *cobra.Command, args []string) int {
	c := env.Console
	f := cmd.Flags()
	// -w/--workspace is cobra-required (usage error + help before RunE).
	name, _ := f.GetString("workspace")
	if name == "default" {
		c.WriteError("workspace 'default' cannot be deleted (the sandbox's anchor; 'asb delete' removes everything)")
		return cli.ExitFailure
	}
	force, _ := f.GetBool("force")
	if !force {
		c.WriteError("refusing to delete workspace '%s' without --force", name)
		return cli.ExitUsage
	}
	id, err := resolveExistingID(env, idOf(args))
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
