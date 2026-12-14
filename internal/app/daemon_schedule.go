package app

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"asb/internal/harnesses"
	"asb/internal/state"
	"asb/internal/updateschedule"
)

const orchestrator = "orchestrator"
const daemonUnit = "asb-harness-orchestrator.service"

// This journal records consent inputs and outstanding maintenance only.
// HarnessBundles and HarnessPending remain the sole deployment receipts.
type daemonJournal struct {
	Disabled, Registered      bool
	Binding                   string
	Offer                     *state.HarnessRelease
	Checked, RetryAfter       time.Time
	Transaction               string
	Claimed, RestartAttempted bool
	DeferredTransaction       string
	DeferredUntil             time.Time
	PublishedAt               int64
	Status                    string
	file                      string
}

func (r *RunFlow) readJournal(id string) (*daemonJournal, error) {
	j := &daemonJournal{file: filepath.Join(r.Env.SandboxDir(id), "orchestrator-updates.json")}
	raw, err := os.ReadFile(j.file)
	if os.IsNotExist(err) {
		return j, nil
	}
	if err != nil {
		return nil, err
	}
	return j, json.Unmarshal(raw, j)
}

func (j *daemonJournal) save() error {
	data, err := json.Marshal(j)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(j.file), ".updates-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), j.file)
}

func desiredDaemonMode(m *harnesses.Manifest, b state.HarnessBundle) string {
	if b.Release == nil || m.HostSchedule && m.Release.Policy != "stable" {
		return "pinned"
	}
	return m.Env["AO_DAEMON_UPDATE_MODE"]
}

func managedDaemon(m *harnesses.Manifest, b state.HarnessBundle) bool {
	return m.Name == orchestrator && m.HostSchedule && m.Release != nil && b.UpdateMode == "asb" && desiredDaemonMode(m, b) == "asb"
}

func daemonBinding(id string, st *state.State, m *harnesses.Manifest) (string, error) {
	b := st.HarnessBundles[orchestrator]
	if st.ID != id || st.VMS == nil || st.VMS.Sandbox.Name == "" || st.Harnesses[orchestrator] != st.VMS.Sandbox.Name ||
		!managedDaemon(m, b) || b.HostID == "" || b.Release.Repository != m.Release.Repository || b.Release.Target != m.Release.Target ||
		b.Current != m.Bundle.Root+"/releases/fork-"+b.SHA256 || b.SHA256 != b.Release.SHA256 || len(b.ExecutableSHA256) != 64 {
		return "", fmt.Errorf("no matching managed daemon receipt; verify the installation with asb harness orchestrator %s", id)
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(id+"\x00"+st.VMS.Sandbox.Name+"\x00"+b.HostID+"\x00"+m.Env["AO_DATA_DIR"]+"\x00"+m.Bundle.Root+"\x00"+m.Release.Repository))), nil
}

func (r *RunFlow) manageTask(ctx context.Context, id, action string, j *daemonJournal) (string, error) {
	task, err := updateschedule.New(r.Env.StateRoot, id, j.Binding)
	if err != nil {
		return "", err
	}
	if action == "status" {
		info, err := task.Manage(ctx, action)
		last := "never"
		if !j.Checked.IsZero() {
			last = j.Checked.Local().Format(time.RFC3339)
			if time.Since(j.Checked) > 8*time.Hour || j.Checked.After(time.Now()) {
				last += " (stale)"
			}
		}
		return fmt.Sprintf("%s\nLast successful check: %s\n%s", info, last, j.Status), err
	}
	if j.Transaction != "" && action != "register" {
		return "", fmt.Errorf("finish outstanding daemon recovery before removing scheduling")
	}
	// Persist disable before asking the OS, so even a stale trigger fails closed.
	if action == "disable" || action == "remove" {
		j.Disabled = true
	}
	if action == "register" {
		j.Disabled = false
		j.Registered = true
	}
	if err := j.save(); err != nil {
		return "", err
	}
	info, err := task.Manage(ctx, action)
	if err != nil {
		j.Status = "Scheduler unavailable. Run asb update " + id + " --schedule register."
		return "", errors.Join(err, j.save())
	}
	if action == "remove" {
		j.Registered = false
	}
	j.Status = "Scheduler: " + action
	return info, j.save()
}

func (r *RunFlow) syncSchedule(ctx context.Context, st *state.State, m *harnesses.Manifest) error {
	if m.Name != orchestrator {
		return nil
	}
	j, err := r.readJournal(st.ID)
	if err != nil {
		return err
	}
	if !managedDaemon(m, st.HarnessBundles[m.Name]) {
		return r.cleanupTask(ctx, st.ID, j)
	}
	if j.Disabled {
		return nil
	}
	binding, err := daemonBinding(st.ID, st, m)
	if err != nil {
		return err
	}
	if err := j.bind(binding); err != nil {
		return err
	}
	_, err = r.manageTask(ctx, st.ID, "register", j)
	return err
}

func (j *daemonJournal) bind(binding string) error {
	if j.Binding != binding {
		if j.Transaction != "" {
			return fmt.Errorf("installation changed during daemon maintenance")
		}
		*j = daemonJournal{file: j.file, Binding: binding, Disabled: j.Disabled, Registered: j.Registered}
	}
	return nil
}

// DaemonSchedule services one explicit sandbox. Timer invocations never
// resolve a cwd default, sync configuration, create keys or start VMs.
func (r *RunFlow) DaemonSchedule(ctx context.Context, id, action, binding string) (string, error) {
	if action == "tick" && binding == "" {
		return "", fmt.Errorf("missing scheduled installation binding")
	}
	if !state.NewStore(r.Env.SandboxDir(id)).Exists() {
		return "", fmt.Errorf("sandbox %q no longer exists", id)
	}
	if action == "status" {
		j, err := r.readJournal(id)
		if err != nil {
			return "", err
		}
		return r.manageTask(ctx, id, action, j)
	}
	unlock, err := state.TryAcquireFileLock(filepath.Join(r.Env.SandboxDir(id), "harness.lock"))
	if err != nil {
		return "", err
	}
	if unlock == nil {
		if action == "tick" {
			return "Deployment in progress", nil
		}
		return "", fmt.Errorf("harness deployment in progress")
	}
	defer unlock()
	j, err := r.readJournal(id)
	if err != nil {
		return "", err
	}
	switch action {
	case "disable", "remove":
		return r.manageTask(ctx, id, action, j)
	case "register", "tick", "run":
	default:
		return "", fmt.Errorf("unknown schedule action %q", action)
	}
	st, err := r.loadState(id)
	if err != nil {
		return "", err
	}
	m, _, err := harnesses.Load(r.Env.StateRoot, orchestrator)
	if err != nil {
		return "", err
	}
	expected, err := daemonBinding(id, st, m)
	if err != nil {
		return "", err
	}
	if action == "register" {
		if err := j.bind(expected); err != nil {
			return "", err
		}
		return r.manageTask(ctx, id, action, j)
	}
	if action == "run" && j.Binding == "" {
		j.Binding = expected
	}
	if j.Binding != expected || action == "tick" && (binding != expected || j.Disabled || !j.Registered) {
		return "", fmt.Errorf("disabled or stale daemon schedule")
	}
	ctx, cancel := context.WithTimeout(ctx, 35*time.Minute)
	defer cancel()
	return r.serviceDaemon(ctx, st, m, j, false, nil)
}

// Automatic cleanup preserves an explicit user disable across recreation.
func (r *RunFlow) cleanupTask(ctx context.Context, id string, j *daemonJournal) error {
	if j.Transaction != "" {
		return fmt.Errorf("resolve outstanding maintenance before removing the sandbox")
	}
	if !j.Registered {
		return nil
	}
	disabled := j.Disabled
	if _, err := r.manageTask(ctx, id, "remove", j); err != nil {
		return err
	}
	j.Disabled = disabled
	return j.save()
}

func (r *RunFlow) removeDaemonSchedule(ctx context.Context, id string) error {
	unlock, err := r.lockHarness(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	j, err := r.readJournal(id)
	if err != nil {
		return err
	}
	return r.cleanupTask(ctx, id, j)
}
