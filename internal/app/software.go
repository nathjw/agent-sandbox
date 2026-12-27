package app

import (
	"context"
	"crypto/sha256"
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
	Adopt          bool
}

func (s SoftwareSelection) bulk() bool { return s.Agent == "" && s.Harness == "" }

type softwareTarget struct {
	Names []string
	Spec  *software.Spec
	Err   error
}

// softwareTargets reads definitions only. Config seeds, workspace homes and
// install stamps are independent of the version of the shared executable.
func softwareTargets(root string, st *state.State, sel SoftwareSelection) ([]softwareTarget, error) {
	if err := checkAgentWorkspace(st); err != nil {
		if sel.bulk() {
			return nil, nil
		}
		return nil, err
	}
	globals := map[string]string{}
	if sel.Harness == orchestrator {
		return nil, fmt.Errorf("manage daemon updates in Orchestrator under Remote hosts")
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
	add := func(label string, spec *software.Spec, err error) {
		key := label
		if spec != nil {
			key = spec.Executable
		}
		t := targets[key]
		if t == nil {
			t = &softwareTarget{Spec: spec, Err: err}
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
			add(label, nil, err)
			continue
		}
		if m.GlobalConfigHarness != "" {
			services[m.GlobalConfigHarness] = true
		}
		add(label, m.Software, nil)
	}
	for _, h := range slices.Sorted(maps.Keys(services)) {
		if h == orchestrator {
			continue
		}
		label := "harness " + h
		m, err := harnesses.LoadForUpdate(root, h)
		if err != nil {
			add(label, nil, err)
		} else {
			add(label, m.Software, nil)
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
	Native    bool   `json:"native,omitempty"`
	Checksum  string `json:"checksum,omitempty"`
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
	if p.Native {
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

// SoftwarePlanID binds approval to the exact sandbox and actionable changes.
// A subsequent probe can proceed only while the reviewed tools, installation
// identities and target definitions still match.
func SoftwarePlanID(id string, plans []SoftwarePlan) string {
	hash := sha256.New()
	encoder := json.NewEncoder(hash)
	_ = encoder.Encode(id)
	for _, p := range plans {
		if p.Ready() {
			_ = encoder.Encode([]any{p.vm, p.selection, p.target.Names, p.target.Spec, p.toolStatus, p.Source, p.Pin, p.Restart})
		}
	}
	return fmt.Sprintf("%x", hash.Sum(nil))
}
