// Verb: asb show (the full per-sandbox record in one view).
//
// `status` answers "is it healthy right now" (live readiness dials); `show`
// answers "what IS this sandbox" — the persisted record plus the derived
// network/sizing facts. Static + cheap, so it stays gate-free: on a host with
// no VM runtime the VM rows degrade to Unknown exactly like `asb list`.
package main

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"asb/internal/app"
	"asb/internal/cli"
	"asb/internal/network"
	"asb/internal/secrets"
	"asb/internal/state"
	"asb/internal/virt"

	"github.com/spf13/cobra"
)

// showView is the JSON shape AND the single source the text renderer reads:
// one struct, so `--json` cannot drift from the human output.
type showView struct {
	ID            string              `json:"id"`
	Status        string              `json:"status"`
	CreatedAt     time.Time           `json:"createdAt"`
	UpdatedAt     time.Time           `json:"updatedAt"`
	Profile       string              `json:"profile"`
	Agent         string              `json:"agent"`
	Nested        bool                `json:"nested"`
	Network       showNetwork         `json:"network"`
	VMs           showVMs             `json:"vms"`
	Sizing        state.Sizing        `json:"sizing"`
	WorkspaceDisk *showWorkspaceDisk  `json:"workspaceDisk,omitempty"`
	CAFingerprint string              `json:"caFingerprint"`
	Secrets       []string            `json:"secrets"`
	Workspaces    []listWorkspace     `json:"workspaces"`
	HostServices  []state.HostService `json:"hostServices"`
	Harnesses     []string            `json:"harnesses"`
}

// showNetwork is the private-network wiring: the subnet is derived from the
// persisted CIDR octet, so it is the record's own view of the network.
type showNetwork struct {
	Subnet string `json:"subnet"`
	Switch string `json:"switch"`
	Egress string `json:"egress"`
}

type showVMs struct {
	Sandbox showVM `json:"sandbox"`
	Gateway showVM `json:"gateway"`
}

// showVM is one VM row: the name + dial address from the record, the power
// state from the live snapshot (Unknown when nothing resolves).
type showVM struct {
	Name  string `json:"name"`
	IP    string `json:"ip"`
	State string `json:"state"`
}

type showWorkspaceDisk struct {
	Path      string `json:"path"`
	SizeBytes int64  `json:"sizeBytes"`
}

func verbShow(cmd *cobra.Command, args []string) int {
	c := env.Console
	id, err := resolveExistingID(env, idOf(args))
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
	view := buildShowView(id, st)
	if asJSON, _ := cmd.Flags().GetBool("json"); asJSON {
		fmt.Fprintln(c.Out, jsonOut(view))
		return cli.ExitOK
	}
	fmt.Fprint(c.Out, renderShow(view))
	// drift advisories (read-only, never fatal) — same set `status` reports
	for _, w := range app.DriftAdvisories(ctxOf(), env, st) {
		c.WriteWarning("%s", w)
	}
	return cli.ExitOK
}

// buildShowView assembles the view from the record + one VM snapshot (ONE
// provider spawn covers both VM states and both mgmt IPs).
func buildShowView(id string, st *state.State) showView {
	v := showView{
		ID:            id,
		Status:        st.Status,
		CreatedAt:     st.CreatedAt,
		UpdatedAt:     st.UpdatedAt,
		Profile:       st.Config.ProfileName,
		Nested:        st.Config.Nested,
		Sizing:        st.Config.Sizing,
		CAFingerprint: st.Security.CAFingerprint,
		Secrets:       effectiveSecretLabels(id),
		Workspaces:    make([]listWorkspace, 0, len(st.Workspaces)),
		HostServices:  st.HostServices,
		Harnesses:     make([]string, 0, len(st.Harnesses)),
	}
	if v.HostServices == nil {
		v.HostServices = []state.HostService{}
	}
	if st.WorkspaceDisk != nil {
		v.WorkspaceDisk = &showWorkspaceDisk{
			Path:      st.WorkspaceDisk.Path,
			SizeBytes: st.WorkspaceDisk.SizeBytes,
		}
	}
	for _, w := range st.Workspaces {
		v.Workspaces = append(v.Workspaces, listWorkspace{
			Name: w.Name, HostPath: w.HostPath, Agent: w.Agent, Agents: sortedAgentSet(&w),
		})
	}
	// the default workspace's agent is the sandbox-level "what runs here"
	v.Agent = ""
	if ws := st.DefaultWorkspace(); ws != nil {
		v.Agent = ws.Agent
	}
	for name := range st.Harnesses {
		v.Harnesses = append(v.Harnesses, name)
	}
	sort.Strings(v.Harnesses)

	if st.VMS != nil {
		v.Network = showNetwork{
			Subnet: network.SubnetFor(st.VMS.CIDROctet),
			Switch: st.VMS.VSwitch,
			Egress: network.EgressIP(st.VMS.CIDROctet),
		}
		snap := app.NewVMSnapshot(ctxOf(), env.VMRuntime(), st.VMS.Sandbox.Name, st.VMS.Gateway.Name)
		v.VMs.Sandbox = showVMRow(snap, st.VMS.Sandbox)
		v.VMs.Gateway = showVMRow(snap, st.VMS.Gateway)
	} else {
		// ProvisioningFailed before the VMs materialised: the record still
		// exists, so render the rows empty rather than omitting them.
		v.Network = showNetwork{Subnet: "-", Switch: "-", Egress: "-"}
		v.VMs.Sandbox = showVM{Name: "-", IP: "-", State: string(virt.StateUnknown)}
		v.VMs.Gateway = showVM{Name: "-", IP: "-", State: string(virt.StateUnknown)}
	}
	return v
}

// showVMRow resolves one VM's live row: state from the snapshot, the mgmt IP
// live-first (a reboot can move it) with the record's value as the fallback.
func showVMRow(snap *app.VMSnapshot, ref state.VMRef) showVM {
	row := showVM{Name: ref.Name, IP: ref.IP, State: string(virt.StateUnknown)}
	if ref.Name == "" {
		row.Name, row.IP = "-", "-"
		return row
	}
	if s, err := snap.State(ctxOf(), ref.Name); err == nil && s != "" {
		row.State = string(s)
	}
	if ip, err := snap.IP(ctxOf(), ref.Name); err == nil && ip != "" {
		row.IP = ip
	}
	if row.IP == "" {
		row.IP = "-"
	}
	return row
}

// effectiveSecretLabels lists the secrets that apply to this sandbox as
// "name (scope)" — the same global-overlaid-by-sandbox merge `asb secret
// list` shows, deduped and sorted. Names only; values never leave the store.
func effectiveSecretLabels(id string) []string {
	store := secrets.NewStore(env.StateRoot)
	global, _ := store.List(secrets.GlobalScope)
	local, _ := store.List(id)
	bindings, sources := secrets.MergeBindingsSource(local, global)
	seen := map[string]bool{}
	out := make([]string, 0, len(bindings))
	for _, b := range bindings {
		label := b.LogicalName + " (" + sources[secrets.BindingKey(b)] + ")"
		if seen[label] {
			continue
		}
		seen[label] = true
		out = append(out, label)
	}
	sort.Strings(out)
	return out
}

// renderShow lays the view out as indented key/value blocks: identity,
// network + VMs, sizing, security, then the collections.
func renderShow(v showView) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Sandbox '%s'  (%s)\n\n", v.ID, v.Status)
	kv := func(k, val string) { fmt.Fprintf(&b, "  %-14s %s\n", k, val) }

	kv("profile", v.Profile)
	kv("agent", orDash(v.Agent))
	kv("created", showTime(v.CreatedAt))
	kv("updated", showTime(v.UpdatedAt))
	kv("nested", yesNo(v.Nested))

	b.WriteString("\n")
	kv("network", fmt.Sprintf("%s on %s, egress %s", v.Network.Subnet, v.Network.Switch, v.Network.Egress))
	kv("sandbox vm", showVMRowText(v.VMs.Sandbox))
	kv("gateway vm", showVMRowText(v.VMs.Gateway))

	b.WriteString("\n")
	kv("sizing", fmt.Sprintf("cpus=%d memory=%s disk=%s workspace-disk=%s",
		v.Sizing.CPUs, sizeText(v.Sizing.MemoryBytes), sizeText(v.Sizing.DiskBytes), sizeText(v.Sizing.WorkspaceDiskBytes)))
	if v.WorkspaceDisk != nil {
		kv("workspace disk", fmt.Sprintf("%s (%s)", v.WorkspaceDisk.Path, sizeText(v.WorkspaceDisk.SizeBytes)))
	}

	b.WriteString("\n")
	kv("ca", orDash(v.CAFingerprint))
	kv("secrets", joinOrNone(v.Secrets))

	if len(v.Workspaces) > 0 {
		b.WriteString("\n  workspaces\n")
		for _, w := range v.Workspaces {
			host := "-"
			if w.HostPath != nil {
				host = *w.HostPath
			}
			fmt.Fprintf(&b, "    %-10s %-22s %s\n", w.Name, agentsCell(w), host)
		}
	}
	if len(v.HostServices) > 0 {
		b.WriteString("\n  host services\n")
		for _, s := range v.HostServices {
			fmt.Fprintf(&b, "    %-10s port %d\n", s.Name, s.Port)
		}
	}
	if len(v.Harnesses) > 0 {
		b.WriteString("\n  harnesses\n")
		for _, h := range v.Harnesses {
			fmt.Fprintf(&b, "    %s\n", h)
		}
	}
	fmt.Fprintf(&b, "\n  state file     %s\n", state.NewStore(env.SandboxDir(v.ID)).Path())
	return b.String()
}

// agentsCell renders the view's agent set the same way `workspace list`
// does: the default plus a sorted "(also: …)" tail when it carries more.
func agentsCell(w listWorkspace) string {
	extra := make([]string, 0, len(w.Agents))
	for _, name := range w.Agents {
		if name != w.Agent {
			extra = append(extra, name)
		}
	}
	if len(extra) == 0 {
		return w.Agent
	}
	return w.Agent + " (also: " + strings.Join(extra, ", ") + ")"
}

// showVMRowText renders "<name>  <ip>  <state>".
func showVMRowText(v showVM) string {
	return fmt.Sprintf("%-24s %-12s %s", v.Name, v.IP, v.State)
}

func showTime(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.Local().Format("2006-01-02 15:04:05 MST")
}

// sizeText renders a byte count in the ParseSize grammar: the largest binary
// unit that divides evenly (so the value round-trips into `asb resize`),
// else the raw byte count.
func sizeText(n int64) string {
	if n <= 0 {
		return "0"
	}
	for _, u := range []struct {
		mult   int64
		suffix string
	}{{1 << 40, "T"}, {1 << 30, "G"}, {1 << 20, "M"}, {1 << 10, "K"}} {
		if n >= u.mult && n%u.mult == 0 {
			return strconv.FormatInt(n/u.mult, 10) + u.suffix
		}
	}
	return strconv.FormatInt(n, 10)
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func joinOrNone(items []string) string {
	if len(items) == 0 {
		return "none"
	}
	return strings.Join(items, ", ")
}
