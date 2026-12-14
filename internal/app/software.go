package app

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"reflect"
	"slices"
	"strings"
	"time"

	"asb/internal/agents"
	"asb/internal/config"
	"asb/internal/guest"
	"asb/internal/harnesses"
	"asb/internal/software"
	"asb/internal/state"
	"golang.org/x/mod/semver"
)

//go:embed tool_update.py
var toolUpdateScript string

type SoftwareSelection struct {
	Agent, Harness string
	Adopt, Stable  bool
}

func (s SoftwareSelection) bulk() bool { return s.Agent == "" && s.Harness == "" }

type softwareTarget struct {
	Names  []string
	Spec   *software.Spec
	Daemon *harnesses.Manifest
	Err    error
}

// softwareTargets reads definitions only. Config seeds, workspace homes and
// install stamps are independent of the version of the shared executable.
func softwareTargets(root string, st *state.State, sel SoftwareSelection) ([]softwareTarget, error) {
	globals := map[string]string{}
	if sel.Harness == orchestrator {
		m, err := harnesses.LoadForUpdate(root, orchestrator)
		t := softwareTarget{Names: []string{"harness " + orchestrator}, Err: err}
		if err == nil && m.Release != nil {
			t.Daemon = m
		}
		return []softwareTarget{t}, nil
	}
	if st.Config.ProfileName != "" {
		p, err := config.Load(root, st.Config.ProfileName)
		if err != nil {
			return nil, err
		}
		globals = p.GlobalAgents
	}
	names := map[string]string{} // agent directory → expected global CLI, if any
	services := map[string]bool{}
	for _, ws := range st.Workspaces {
		if ws.Agent != "" {
			names[EffectiveAgent(&ws, "")] = ""
		}
		for _, a := range sortedAgentNames(ws.Agents) {
			names[a] = ""
		}
	}
	for _, cli := range slices.Sorted(maps.Keys(globals)) {
		a := globals[cli]
		if names[a] != "" || globalAgentDestinations[cli] == "" {
			return nil, fmt.Errorf("invalid globalAgents mapping %q → %q", cli, a)
		}
		names[a] = cli
	}
	for h := range st.Harnesses {
		services[h] = true
	}
	for h := range st.HarnessBundles {
		services[h] = true
	}
	for h := range st.HarnessPending {
		services[h] = true
	}
	selected := ""
	if a := sel.Agent; a != "" {
		if globals[a] != "" {
			a = globals[a]
		}
		selected = "agent " + a
		if _, ok := names[a]; !ok {
			names[a] = ""
		}
	}
	if sel.Harness != "" {
		services[sel.Harness] = true
		selected = "harness " + sel.Harness
	}
	targets := map[string]*softwareTarget{}
	add := func(label string, spec *software.Spec, daemon *harnesses.Manifest, err error) {
		key := label
		if spec != nil {
			key = spec.Executable
		}
		t := targets[key]
		if t == nil {
			t = &softwareTarget{Spec: spec, Daemon: daemon, Err: err}
			targets[key] = t
		} else {
			// A hold on any alias protects the shared executable.
			left, right := *t.Spec, *spec
			t.Spec.Pinned = left.Pinned || right.Pinned
			left.Pinned, right.Pinned = false, false
			left.Tested, right.Tested = "", ""
			if left != right {
				t.Err = fmt.Errorf("conflicting software policies for %s", key)
			}
		}
		t.Names = append(t.Names, label)
	}
	for _, a := range slices.Sorted(maps.Keys(names)) {
		label := "agent " + a
		cli := names[a]
		var m *agents.Manifest
		var err error
		if cli != "" {
			m, err = loadGlobalAgent(root, cli, a)
		} else {
			m, _, err = agents.Load(root, a)
		}
		if err != nil {
			add(label, nil, nil, err)
			continue
		}
		if m.GlobalConfigHarness != "" {
			services[m.GlobalConfigHarness] = true
		}
		add(label, m.Software, nil, nil)
	}
	for _, h := range slices.Sorted(maps.Keys(services)) {
		label := "harness " + h
		m, err := harnesses.LoadForUpdate(root, h)
		switch {
		case err != nil:
			add(label, nil, nil, err)
		case h == orchestrator && m.Release != nil:
			add(label, nil, m, nil)
		default:
			add(label, m.Software, nil, nil)
		}
	}
	var list []softwareTarget
	for _, key := range slices.Sorted(maps.Keys(targets)) {
		t := targets[key]
		if selected == "" || slices.Contains(t.Names, selected) {
			list = append(list, *t)
		}
	}
	return list, nil
}

type toolStatus struct {
	Installed string `json:"installed"`
	Available string `json:"available"`
	Identity  string `json:"identity"`
	Busy      string `json:"busy"`
	Action    string `json:"action"`
	Error     string `json:"error"`
}

type toolRequest struct {
	Spec     *software.Spec `json:"spec"`
	Bulk     bool           `json:"bulk"`
	Adopt    bool           `json:"adopt"`
	Expected *toolStatus    `json:"expected,omitempty"`
}

type SoftwarePlan struct {
	target    softwareTarget
	selection SoftwareSelection
	vm        string
	offer     *HarnessUpdatePlan
	toolStatus
	Source, Pin, Restart string
	Err                  error
}

func (p SoftwarePlan) String() string {
	show := func(v string) string {
		if v == "" {
			return "unknown"
		}
		return v
	}
	return fmt.Sprintf("%s: installed=%s available=%s source=%s pin=%s busy=%s restart=%s — %s",
		p.Name(), show(p.Installed), show(p.Available), show(p.Source), p.Pin, show(p.Busy), p.Restart, p.Action)
}

func (p SoftwarePlan) Ready() bool {
	return p.Err == nil && (p.Action == "install" || p.Action == "update" || p.Action == "adopt")
}

func (r *RunFlow) PlanSoftware(ctx context.Context, id string, sel SoftwareSelection) ([]SoftwarePlan, error) {
	st, err := r.loadState(id)
	if err != nil {
		return nil, err
	}
	targets, err := softwareTargets(r.Env.StateRoot, st, sel)
	if err != nil {
		return nil, err
	}
	var plans []SoftwarePlan
	for _, t := range targets {
		p := SoftwarePlan{target: t, selection: sel, Pin: "none", Restart: "none", Err: t.Err}
		if st.VMS != nil {
			p.vm = st.VMS.Sandbox.Name
		}
		switch {
		case t.Err != nil:
			p.Action = "invalid definition"
		case t.Daemon != nil:
			p.planDaemon(ctx, st)
		case t.Spec == nil:
			p.Action = "unsupported (no software adapter)"
			if !sel.bulk() {
				p.Err = fmt.Errorf("%s", p.Action)
			}
		default:
			s := t.Spec
			p.Source = "npm:" + s.Package + "@" + s.Desired
			if s.Tested != "" {
				p.Source += " (tested " + s.Tested + ")"
			}
			if s.Pinned {
				p.Pin = "installed"
			}
			p.planTool(r.runTool(ctx, st, toolRequest{s, sel.bulk(), sel.Adopt, nil}))
		}
		if p.Err != nil {
			p.Action = "failed: " + p.Err.Error()
		}
		plans = append(plans, p)
	}
	return plans, nil
}

func (p *SoftwarePlan) planTool(status toolStatus, err error) {
	p.toolStatus, p.Err = status, err
	if strings.HasPrefix(p.Action, "unsupported native") {
		p.Source = "Claude native installer"
	}
	if p.Err != nil {
		// The guest may still carry a provisional action when a probe fails.
		return
	}
	if p.Ready() && p.Available != "" && semver.Compare("v"+p.Installed, "v"+p.Available) > 0 {
		p.Err = fmt.Errorf("refusing downgrade from %s", p.Installed)
	}
	if !p.selection.bulk() && (strings.HasPrefix(p.Action, "unmanaged") || strings.HasPrefix(p.Action, "unsupported")) {
		p.Err = fmt.Errorf("%s", p.Action)
	}
	if strings.HasPrefix(p.Action, "deferred") {
		p.Restart = "pending (stop active processes first)"
	}
	if p.Ready() {
		p.Restart = "next launch"
	}
}

func (p *SoftwarePlan) planDaemon(ctx context.Context, st *state.State) {
	m := p.target.Daemon
	b := st.HarnessBundles[m.Name]
	p.Source = "github:" + m.Release.Repository
	p.Installed = "absent"
	if b.Release != nil {
		p.Installed = b.Release.Tag
	} else if b.Current != "" {
		p.Installed = "local"
		p.Pin = "local bundle"
	}
	if m.Release.Policy == "exact" {
		p.Pin = m.Release.Tag
	}
	if b.UpdateMode == "pinned" && p.Pin == "none" {
		p.Pin = "installed bundle"
	}
	if _, pending := st.HarnessPending[m.Name]; !pending && p.selection.bulk() {
		if p.Pin != "none" {
			p.Action = "pinned (use --harness orchestrator --stable)"
			return
		}
		if _, err := daemonBinding(st.ID, st, m); err != nil {
			p.Action = "unmanaged or unbound (verify harness first)"
			return
		}
	}
	plan, err := planHarnessUpdate(ctx, st, m, HarnessUpdateOptions{Stable: p.selection.Stable})
	p.Err = err
	p.offer = &plan
	p.Action = plan.Action
	if plan.Offer != nil {
		p.Available = plan.Offer.Release.Tag
	}
	if err == nil && p.Action != "current" && plan.Offer != nil {
		p.Busy = "unknown (checked at idle claim)"
		p.Restart = "daemon after idle claim"
	}
}

func (r *RunFlow) runTool(ctx context.Context, st *state.State, req toolRequest) (toolStatus, error) {
	var status toolStatus
	key := r.guestKey()
	if st.VMS == nil || net.ParseIP(st.VMS.Gateway.IP) == nil || len(key) == 0 {
		return status, fmt.Errorf("sandbox VM, gateway IP or managed SSH key unavailable")
	}
	if r.Snap == nil {
		r.Snap = snapshotFor(ctx, r.Env, st)
	}
	vm := st.VMS.Sandbox.Name
	if running, err := r.Snap.Running(ctx, vm); err != nil || !running {
		return status, fmt.Errorf("cannot confirm running sandbox; run asb start %s first", st.ID)
	}
	sb := &GuestAdapter{VMName: vm, Key: key, ResolveIP: r.resolveVMIP}
	data, err := json.Marshal(req)
	if err != nil {
		return status, err
	}
	argv := guest.ProxyAwareAgentCommand(st.VMS.Gateway.IP, daemonCommand(toolUpdateScript, string(data)))
	code, out, _, err := execQuiet(ctx, sb, argv, 12*time.Minute)
	if err != nil {
		return status, err
	}
	if code != 0 || json.Unmarshal([]byte(out), &status) != nil || status.Action == "" && status.Error == "" {
		return status, fmt.Errorf("software inspection failed (exit %d)", code)
	}
	if status.Error != "" {
		return status, fmt.Errorf("%s", status.Error)
	}
	return status, nil
}

// ApplySoftware binds activation to the displayed sandbox, manifest and offer.
// The guest rechecks the active link, package version and activity at switch.
func (r *RunFlow) ApplySoftware(ctx context.Context, id string, p SoftwarePlan) (string, error) {
	if !p.Ready() {
		return "", fmt.Errorf("no actionable plan")
	}
	if p.offer != nil {
		plan, err := r.UpdateHarness(ctx, id, orchestrator, HarnessUpdateOptions{confirmed: &p})
		return plan.Action, err
	}
	unlock, err := r.lockHarness(ctx, id)
	if err != nil {
		return "", err
	}
	defer unlock()
	st, err := r.loadState(id)
	if err != nil {
		return "", err
	}
	targets, err := softwareTargets(r.Env.StateRoot, st, p.selection)
	if err != nil {
		return "", err
	}
	if st.VMS == nil || st.VMS.Sandbox.Name != p.vm || !slices.ContainsFunc(targets, func(t softwareTarget) bool { return reflect.DeepEqual(t, p.target) }) {
		return "", fmt.Errorf("installation or selection changed, check again")
	}
	status, err := r.runTool(ctx, st, toolRequest{p.target.Spec, p.selection.bulk(), p.selection.Adopt, &p.toolStatus})
	if err == nil && (strings.HasPrefix(status.Action, "unmanaged") || strings.HasPrefix(status.Action, "unsupported")) {
		return "", fmt.Errorf("installation changed: %s", status.Action)
	}
	return status.Action, err
}

func (p SoftwarePlan) Name() string { return strings.Join(p.target.Names, ", ") }
