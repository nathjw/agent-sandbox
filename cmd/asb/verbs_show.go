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
	"asb/internal/config"
	"asb/internal/gateway"
	"asb/internal/network"
	"asb/internal/secrets"
	"asb/internal/state"
	"asb/internal/virt"

	"charm.land/lipgloss/v2"
	"github.com/spf13/cobra"
)

// showView is the JSON shape AND the single source the text renderer reads:
// one struct, so `--json` cannot drift from the human output.
type showView struct {
	TemplatesChanged      bool `json:"templatesChanged,omitempty"`
	TemplateUpdatePending bool `json:"templateUpdatePending,omitempty"`
	SecretsUnavailable    bool `json:"secretsUnavailable,omitempty"`

	ID              string                 `json:"id"`
	Status          string                 `json:"status"`
	CreatedAt       time.Time              `json:"createdAt"`
	UpdatedAt       time.Time              `json:"updatedAt"`
	Profile         string                 `json:"profile"`
	Distro          string                 `json:"distro"`
	Agent           string                 `json:"agent"`
	Nested          bool                   `json:"nested"`
	AllowedHosts    showAllowedHosts       `json:"allowedHosts"`
	Network         showNetwork            `json:"network"`
	VMs             showVMs                `json:"vms"`
	Sizing          state.Sizing           `json:"sizing"`
	WorkspaceDisk   *showWorkspaceDisk     `json:"workspaceDisk,omitempty"`
	CAFingerprint   string                 `json:"caFingerprint"`
	Secrets         []string               `json:"secrets"`
	Workspaces      []listWorkspace        `json:"workspaces"`
	HostServices    []state.HostService    `json:"hostServices"`
	DirectRules     []state.DirectRule     `json:"directRules"`
	WebSocketGrants []state.WebSocketGrant `json:"webSocketGrants"`
	Harnesses       []string               `json:"harnesses"`
}

// A null list is unknown, distinct from a known empty policy. Never infer
// the deployed list from a profile that may have changed since the last run.
type showAllowedHosts struct {
	Applied []string `json:"applied"`
	Profile []string `json:"profile"`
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
	// The state load is instant; the VM snapshot is the slow part (one
	// provider spawn, ~3 s on Hyper-V pwsh, longer on a cold libvirt). The
	// spinner is quiet: `asb show` writes its payload to stdout, so the
	// progress line must not interleave with it on a pipe.
	var st *state.State
	var view showView
	err = c.TaskQuiet(fmt.Sprintf("Reading sandbox '%s'", id), func(t *cli.TaskHandle) error {
		t.Line("loading state record")
		var err error
		st, err = state.NewStore(env.SandboxDir(id)).Load()
		if err != nil {
			return err
		}
		t.Line("querying VM runtime")
		view = buildShowView(id, st)
		t.Line("collecting secrets + workspaces")
		return nil
	})
	if err != nil {
		// Exists() passed but the file is unreadable (corrupt, no .bak) —
		// surface the "no state" contract, not a nil-deref panic
		c.WriteError("no state for sandbox '%s': %v", id, err)
		return cli.ExitFailure
	}
	if asJSON, _ := cmd.Flags().GetBool("json"); asJSON {
		fmt.Fprintln(c.Out, jsonOut(view))
		return cli.ExitOK
	}
	fmt.Fprint(c.Out, renderShow(view, c.NoColor || !cli.IsTTY(c.Out)))
	// drift advisories (read-only, never fatal) — same set `status` reports
	for _, w := range app.DriftAdvisories(ctxOf(), env, st) {
		c.WriteWarning("%s", w)
	}
	return cli.ExitOK
}

// buildShowView assembles the view from the record + one VM snapshot (ONE
// provider spawn covers both VM states and both mgmt IPs).
func buildShowView(id string, st *state.State) showView {
	builds, _ := state.NewBuildInfoStore(env.StateRoot).Load()
	v := showView{
		TemplatesChanged:      app.TemplatesChanged(st, builds),
		TemplateUpdatePending: st.VMS != nil && st.VMS.TemplateUpdatePending,

		ID:              id,
		Status:          st.Status,
		CreatedAt:       st.CreatedAt,
		UpdatedAt:       st.UpdatedAt,
		Profile:         st.Config.ProfileName,
		Distro:          st.Config.Distro,
		Nested:          st.Config.Nested,
		Sizing:          st.Config.Sizing,
		CAFingerprint:   st.Security.CAFingerprint,
		Secrets:         effectiveSecretLabels(id),
		Workspaces:      make([]listWorkspace, 0, len(st.Workspaces)),
		HostServices:    st.HostServices,
		DirectRules:     st.DirectRules,
		WebSocketGrants: st.WebSocketGrants,
		Harnesses:       make([]string, 0, len(st.Harnesses)),
	}
	if v.Secrets == nil {
		v.SecretsUnavailable = true
		v.Secrets = []string{}
	}
	if st.Refresh.AllowlistHash != "" {
		v.AllowedHosts.Applied = st.Refresh.AllowedHosts
	}
	// A missing or invalid local profile must not block inspection.
	if profile, err := config.Load(env.StateRoot, v.Profile); err == nil {
		v.AllowedHosts.Profile, _ = config.EffectiveAllowlist(profile, gateway.HostServicesHostname)
	}
	if v.HostServices == nil {
		v.HostServices = []state.HostService{}
	}
	if v.DirectRules == nil {
		v.DirectRules = []state.DirectRule{}
	}
	// always present in JSON (matching directRules), omitted from the text
	// renderers when empty so an unused feature leaves output byte-stable
	if v.WebSocketGrants == nil {
		v.WebSocketGrants = []state.WebSocketGrant{}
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
// list` shows, deduped and sorted. A nil slice means the metadata is unavailable.
func effectiveSecretLabels(id string) []string {
	bindings, sources, err := secrets.NewStore(env.StateRoot).EffectiveBindings(id)
	if err != nil {
		return nil
	}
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

// showStyles is the styled palette. Plain output never touches it, so the
// piped/e2e layout stays byte-stable.
type showStyles struct {
	title   lipgloss.Style
	accent  lipgloss.Style
	dim     lipgloss.Style
	value   lipgloss.Style
	ok      lipgloss.Style
	warn    lipgloss.Style
	bad     lipgloss.Style
	section lipgloss.Style
}

func newShowStyles() showStyles {
	return showStyles{
		title:   lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#FFFFFF")).Background(lipgloss.Color("#2D7DD2")).Padding(0, 2),
		accent:  lipgloss.NewStyle().Foreground(lipgloss.Color("39")),
		dim:     lipgloss.NewStyle().Foreground(lipgloss.Color("245")),
		value:   lipgloss.NewStyle().Foreground(lipgloss.Color("252")),
		ok:      lipgloss.NewStyle().Foreground(lipgloss.Color("46")),
		warn:    lipgloss.NewStyle().Foreground(lipgloss.Color("214")),
		bad:     lipgloss.NewStyle().Foreground(lipgloss.Color("196")),
		section: lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("39")),
	}
}

// stateStyle colors a VM power state: green Running, amber Unknown (the
// "could not ask the runtime" case), dim Stopped/Saved/Paused (a quiesced
// sandbox is normal, not a failure), red only an unrecognized state.
func (s showStyles) stateStyle(st string) lipgloss.Style {
	switch st {
	case string(virt.StateRunning):
		return s.ok
	case string(virt.StateUnknown):
		return s.warn
	case string(virt.StateStopped), string(virt.StateSaved), string(virt.StatePaused):
		return s.dim
	default:
		return s.bad
	}
}

// statusStyle colors the sandbox record status: Ready is green, a failed
// provisioning is red, anything in flight is amber.
func (s showStyles) statusStyle(st string) lipgloss.Style {
	switch st {
	case state.StatusReady:
		return s.ok
	case state.StatusProvisioningFailed:
		return s.bad
	default:
		return s.warn
	}
}

// renderShow lays the view out as sectioned blocks: a title strip, then
// identity / network (+ a VM table) / storage / security / workspaces /
// gateway services. plain=true reproduces the flat key/value layout (no
// colors, no rules) so pipes and the e2e harness keep a stable shape.
func renderShow(v showView, plain bool) string {
	if plain {
		return renderShowPlain(v)
	}
	s := newShowStyles()
	var b strings.Builder

	b.WriteString("\n  " + s.title.Render("asb — sandbox '"+v.ID+"'") + "  " + s.statusStyle(v.Status).Render("● "+v.Status) + "\n")

	section := func(name string) {
		b.WriteString("\n  " + s.section.Render(name) + "\n")
		b.WriteString("  " + s.dim.Render(strings.Repeat("─", 54)) + "\n")
	}
	kv := func(k, val string) {
		b.WriteString("  " + s.accent.Width(12).Render(k) + " " + s.value.Render(val) + "\n")
	}

	section("IDENTITY")
	kv("profile", orDash(v.Profile))
	kv("distro", orDash(v.Distro))
	kv("agent", orDash(v.Agent))
	kv("created", showTime(v.CreatedAt))
	kv("updated", showTime(v.UpdatedAt))
	kv("nested", yesNo(v.Nested))

	section("NETWORK")
	kv("subnet", v.Network.Subnet)
	kv("switch", v.Network.Switch)
	kv("egress", v.Network.Egress)
	b.WriteString("\n")
	b.WriteString("  " + s.dim.Render(fmt.Sprintf("  %-9s %-24s %-15s %s", "ROLE", "VM", "ADDRESS", "STATE")) + "\n")
	for _, row := range []struct {
		role string
		vm   showVM
	}{
		{"sandbox", v.VMs.Sandbox}, {"gateway", v.VMs.Gateway},
	} {
		b.WriteString("  " + fmt.Sprintf("  %-9s %-24s %-15s %s",
			row.role, row.vm.Name, row.vm.IP, s.stateStyle(row.vm.State).Render(row.vm.State)) + "\n")
	}

	section("STORAGE")
	kv("sizing", fmt.Sprintf("%d cpus  ·  %s memory  ·  %s disk", v.Sizing.CPUs,
		sizeText(v.Sizing.MemoryBytes), sizeText(v.Sizing.DiskBytes)))
	if v.WorkspaceDisk != nil {
		kv("workspace", fmt.Sprintf("%s  ·  %s", sizeText(v.WorkspaceDisk.SizeBytes), v.WorkspaceDisk.Path))
	}

	section("SECURITY")
	kv("ca", orDash(v.CAFingerprint))
	kv("secrets", v.secretLabels())
	kv("direct egress", directEgressCell(v.DirectRules))
	if len(v.WebSocketGrants) > 0 {
		kv("webSocket", webSocketCell(v.WebSocketGrants))
	}

	if len(v.Workspaces) > 0 {
		section("WORKSPACES")
		b.WriteString("  " + s.dim.Render(fmt.Sprintf("  %-10s %-24s %s", "NAME", "AGENT", "HOST PATH")) + "\n")
		for _, w := range v.Workspaces {
			host := "-"
			if w.HostPath != nil {
				host = *w.HostPath
			}
			b.WriteString("  " + fmt.Sprintf("  %-10s %-24s %s", w.Name, agentsCell(w), host) + "\n")
		}
	}
	if len(v.HostServices) > 0 || len(v.Harnesses) > 0 {
		section("GATEWAY SERVICES")
		for _, hs := range v.HostServices {
			b.WriteString("  " + fmt.Sprintf("  %-10s port %d", hs.Name, hs.Port) + "\n")
		}
		if len(v.Harnesses) > 0 {
			b.WriteString("  " + s.dim.Render("  harnesses  ") + s.value.Render(strings.Join(v.Harnesses, ", ")) + "\n")
		}
	}
	b.WriteString("\n  " + s.dim.Render("state file   "+state.NewStore(env.SandboxDir(v.ID)).Path()) + "\n")
	return b.String()
}

// renderShowPlain is the flat layout: one key/value column, collections as
// indented lists, no color or rules. This is what pipes and the e2e harness
// see — it must stay byte-stable.
func renderShowPlain(v showView) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Sandbox '%s'  (%s)\n\n", v.ID, v.Status)
	kv := func(k, val string) { fmt.Fprintf(&b, "  %-14s %s\n", k, val) }

	kv("profile", orDash(v.Profile))
	kv("distro", orDash(v.Distro))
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
	kv("secrets", v.secretLabels())
	kv("direct egress", directEgressCell(v.DirectRules))
	if len(v.WebSocketGrants) > 0 {
		kv("webSocket", webSocketCell(v.WebSocketGrants))
	}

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
		for _, hs := range v.HostServices {
			fmt.Fprintf(&b, "    %-10s port %d\n", hs.Name, hs.Port)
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

// webSocketCell renders the opt-in wss grants: host:port path (subprotocols).
// The grant set is omitted from the renderers when empty (the default posture),
// so existing sandboxes' output stays byte-stable.
func webSocketCell(grants []state.WebSocketGrant) string {
	parts := make([]string, 0, len(grants))
	for _, g := range grants {
		s := fmt.Sprintf("%s:%d %s", g.Host, g.Port, g.PathPrefix)
		if len(g.Subprotocols) > 0 {
			s += " (" + strings.Join(g.Subprotocols, ",") + ")"
		}
		parts = append(parts, s)
	}
	sort.Strings(parts)
	return strings.Join(parts, ", ")
}

// directEgressCell renders the direct-egress pairs (the non-proxy surface):
// one ip:port per pair, or a "none (proxy only)" marker when the profile
// declares no direct targets. Grouped per IP so a target with several ports
// reads as one entry.
func directEgressCell(rules []state.DirectRule) string {
	if len(rules) == 0 {
		return "none (proxy only)"
	}
	byIP := map[string][]string{}
	ips := make([]string, 0, len(rules))
	for _, r := range rules {
		if _, seen := byIP[r.IP]; !seen {
			ips = append(ips, r.IP)
		}
		byIP[r.IP] = append(byIP[r.IP], strconv.Itoa(r.Port))
	}
	sort.Strings(ips)
	parts := make([]string, 0, len(ips))
	for _, ip := range ips {
		parts = append(parts, ip+":"+strings.Join(byIP[ip], ","))
	}
	return strings.Join(parts, "  ")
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

func (v showView) secretLabels() string {
	if v.SecretsUnavailable {
		return "unavailable"
	}
	return joinOrNone(v.Secrets)
}

func joinOrNone(items []string) string {
	if len(items) == 0 {
		return "none"
	}
	return strings.Join(items, ", ")
}
