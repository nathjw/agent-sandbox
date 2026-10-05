package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"asb/internal/app"
	"asb/internal/cli"
	"asb/internal/config"
	"asb/internal/gateway"
	"asb/internal/guest"
	"asb/internal/hyperv"
	"asb/internal/state"
	"asb/internal/vmfactory"
)

// ---- vm build (§03: elevated, idempotent by hash) ----

func verbBuild(env *app.Env, args []string) int {
	c := env.Console
	if err := app.GuardPlatform(); err != nil {
		c.WriteError("%v", err)
		return cli.ExitPlatform
	}
	if !app.Elevated() {
		c.WriteError("asb vm build requires Hyper-V administration privileges: run elevated OR join the Hyper-V Administrators group (re-login after).")
		return cli.ExitNotElevated
	}
	_, flags, _ := splitFlags(args)
	svc := env.NewHyperVService()
	factory := newFactory(env, svc)
	opts := vmfactory.BuildOptions{Force: hasFlag(flagSetOf(args), "force")}
	if keys := flagOrEmpty(flags, "images"); keys != "" {
		opts.Images = strings.Split(keys, ",")
	}
	// template build needs the live guest channel for ssh-wait/cloud-init
	deps := &app.TemplateGuestDeps{Env: env}
	hashes, err := factory.BuildWithGuests(ctxOf(), opts, deps)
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

func flagSetOf(args []string) map[string]bool {
	_, _, fs := splitFlags(args)
	return fs
}

// ---- vm list (§15) ----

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

func verbList(env *app.Env, args []string) int {
	c := env.Console
	_, _, _ = splitFlags(args)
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
	if hasFlag(flagSetOf(args), "json") {
		raw, _ := json.MarshalIndent(map[string]any{"sandboxes": entries}, "", "  ")
		fmt.Fprintln(c.Out, string(raw))
		return cli.ExitOK
	}
	if len(entries) == 0 {
		c.WriteLine("no sandboxes (create one with 'asb vm new --profile default --agent claude')")
		return cli.ExitOK
	}
	fmt.Fprintf(c.Out, "%-20s %-18s %-22s %-16s %s\n", "ID", "STATUS", "VMS", "IPS", "PROFILE")
	for _, e := range entries {
		fmt.Fprintf(c.Out, "%-20s %-18s %-22s %-16s %s\n",
			e.ID, e.Status, e.VMs["sandbox"]+"/"+e.VMs["gateway"], e.IPs["sandbox"], e.Profile)
	}
	return cli.ExitOK
}

// ---- vm start / vm stop (§11) ----

func verbStartStop(env *app.Env, verb string, args []string) int {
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
	_, _, flagSet := splitFlags(args)
	if verb == "stop" {
		if hasFlag(flagSet, "all") {
			return stopAll(env, flow)
		}
		id, err := resolveExistingID(env, args)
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
		if _, err := flow.StopAll(ctxOf(), st); err != nil {
			c.WriteError("%v", err)
			return cli.ExitFailure
		}
		c.Success("stopped '%s'", id)
		return cli.ExitOK
	}
	id, err := resolveExistingID(env, args)
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	if _, err := flow.Start(ctxOf(), id); err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	c.Success("started '%s'", id)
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
		// the stop (the §11 failure fallback).
		skipped, err := flow.StopAll(ctxOf(), st)
		if err != nil {
			c.WriteWarning("stop '%s' failed: %v", id, err)
			failed++
			continue
		}
		if skipped {
			c.WriteLine("skipped '%s' (already stopped)", id)
			continue
		}
		c.WriteLine("stopped '%s'", id)
	}
	if failed > 0 {
		return cli.ExitFailure
	}
	return cli.ExitOK
}

// resolveExistingID resolves <id> (cwd default) and checks state exists.
func resolveExistingID(env *app.Env, args []string) (string, error) {
	pos, _, _ := splitFlags(idArgsOnly(args))
	id := ""
	if len(pos) > 0 {
		id = pos[0]
	}
	id, err := cli.ResolveID(id)
	if err != nil {
		return "", err
	}
	if !state.NewStore(env.SandboxDir(id)).Exists() {
		return id, fmt.Errorf("no state for sandbox '%s'", id)
	}
	return id, nil
}

// idArgsOnly strips everything from the first `--` onward: post-`--` args are
// forwarded agent/exec arguments (§11/§15), never the sandbox id. Without
// this, `asb vm run -- -c` (the banner's own advertised form) read `-c` as
// the id (F-21).
func idArgsOnly(args []string) []string {
	for i, a := range args {
		if a == "--" {
			return args[:i:i]
		}
	}
	return args
}

// ---- vm delete (§15; elevated; preserves state by default) ----

func verbDelete(env *app.Env, args []string) int {
	c := env.Console
	if err := app.GuardPlatform(); err != nil {
		c.WriteError("%v", err)
		return cli.ExitPlatform
	}
	if !app.Elevated() {
		c.WriteError("asb vm delete requires Hyper-V administration privileges: run elevated OR join the Hyper-V Administrators group (re-login after).")
		return cli.ExitNotElevated
	}
	_, _, flagSet := splitFlags(args)
	force := hasFlag(flagSet, "force")
	forget := hasFlag(flagSet, "forget")
	deleteDisk := hasFlag(flagSet, "delete-disk")
	id, err := resolveExistingID(env, args)
	if err != nil && !force {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	if err := app.DeleteSandbox(ctxOf(), env, id, app.DeleteOptions{Force: force, Forget: forget, DeleteDisk: deleteDisk}); err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	switch {
	case forget:
		c.Success("deleted '%s' (state, CA and sandbox secrets forgotten)", id)
	case deleteDisk:
		c.Success("deleted '%s' (state, CA preserved; workspace disk deleted)", id)
	default:
		c.Success("deleted '%s' (state, CA and workspace disk preserved — 'asb vm new %s' rebuilds the VM pair)", id, id)
	}
	return cli.ExitOK
}

// ---- vm status (§15: read-only health) ----

func verbStatus(env *app.Env, args []string) int {
	c := env.Console
	id, err := resolveExistingID(env, args)
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	st, err := state.NewStore(env.SandboxDir(id)).Load()
	if err != nil {
		c.WriteError("%v", err)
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
			Guest:     &app.GuestAdapter{VMName: st.VMS.Gateway.Name, Key: loadKey(env), ResolveIP: env.ResolveVMIP()},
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
			c.WriteLine("  [%s] %s", mark, check.Name)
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

func loadKey(env *app.Env) []byte {
	paths, err := guest.EnsureHostKey(env.StateRoot)
	if err != nil {
		return nil
	}
	raw, _ := guest.LoadHostPrivateKey(paths)
	return raw
}

// ---- vm resize (§15: stopped-only; grow-only; persist) ----

func verbResize(env *app.Env, args []string) int {
	c := env.Console
	if err := app.GuardPlatform(); err != nil {
		c.WriteError("%v", err)
		return cli.ExitPlatform
	}
	if !app.Elevated() {
		c.WriteError("asb vm resize requires Hyper-V administration privileges: run elevated OR join the Hyper-V Administrators group (re-login after).")
		return cli.ExitNotElevated
	}
	_, flags, _ := splitFlags(args)
	cpus := parseI64(flagOrEmpty(flags, "cpus"))
	mem := flagOrEmpty(flags, "memory")
	disk := flagOrEmpty(flags, "disk")
	wsd := flagOrEmpty(flags, "workspace-disk")
	if cpus == 0 && mem == "" && disk == "" && wsd == "" {
		// no flags → print current sizing (§15)
		id, err := resolveExistingID(env, args)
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
	if err := app.ResizeSandbox(ctxOf(), env, args, cpus, mem, disk, wsd); err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	c.Success("resize applied")
	return cli.ExitOK
}

// ---- vm workspace (§15) ----

func verbWorkspace(env *app.Env, args []string) int {
	c := env.Console
	if len(args) == 0 {
		c.WriteError("usage: asb vm workspace new|delete|list …")
		return cli.ExitUsage
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "list":
		return workspaceList(env, rest)
	case "new":
		return workspaceNew(env, rest)
	case "delete":
		return workspaceDelete(env, rest)
	default:
		c.WriteError("unknown workspace subverb %q", sub)
		return cli.ExitUsage
	}
}

func workspaceList(env *app.Env, args []string) int {
	c := env.Console
	id, err := resolveExistingID(env, args)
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
	fmt.Fprintf(c.Out, "%-16s %-8s %s\n", "NAME", "AGENT", "HOST PATH")
	for _, w := range st.Workspaces {
		host := "-"
		if w.HostPath != nil {
			host = *w.HostPath
		}
		fmt.Fprintf(c.Out, "%-16s %-8s %s\n", w.Name, w.Agent, host)
	}
	return cli.ExitOK
}

func workspaceNew(env *app.Env, args []string) int {
	c := env.Console
	pos, flags, _ := splitFlags(args)
	name := flagOrEmpty(flags, "w")
	agent := flagOrEmpty(flags, "agent")
	if name == "" || agent == "" {
		c.WriteError("usage: asb vm workspace new <id> -w <name> --agent <name>")
		return cli.ExitUsage
	}
	if err := cli.ValidateWorkspaceName(name); err != nil {
		c.WriteError("%v", err)
		return cli.ExitUsage
	}
	id := ""
	if len(pos) > 0 {
		id = pos[0]
	}
	id, err := cli.ResolveID(id)
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitUsage
	}
	if err := app.WorkspaceNew(ctxOf(), env, id, name, agent, hostPathOf()); err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	c.Success("workspace '%s' created (agent: %s)", name, agent)
	return cli.ExitOK
}

func workspaceDelete(env *app.Env, args []string) int {
	c := env.Console
	_, flags, flagSet := splitFlags(args)
	name := flagOrEmpty(flags, "w")
	if name == "" {
		c.WriteError("usage: asb vm workspace delete <id> -w <name> [--force]")
		return cli.ExitUsage
	}
	if name == "default" {
		c.WriteError("workspace 'default' cannot be deleted (the sandbox's anchor; 'asb vm delete' removes everything)")
		return cli.ExitFailure
	}
	if !hasFlag(flagSet, "force") {
		c.WriteError("refusing to delete workspace '%s' without --force", name)
		return cli.ExitUsage
	}
	id, err := resolveExistingID(env, args)
	if err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	if err := app.WorkspaceDelete(ctxOf(), env, id, name); err != nil {
		c.WriteError("%v", err)
		return cli.ExitFailure
	}
	c.Success("workspace '%s' deleted", name)
	return cli.ExitOK
}

var _ = config.Load
var _ = time.Second
var _ = filepath.Join
var _ = os.Getenv
