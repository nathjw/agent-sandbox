package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"asb/internal/harnesses"
	"asb/internal/state"
	"asb/internal/virt"
)

const txID = "fc3aa12c-c97f-466d-931c-d4a8b12436eb"

func TestDaemonWorker(t *testing.T) {
	for _, scenario := range []string{"manual", "auto", "cli", "busy", "unknown", "stale", "wrong digest", "wrong host", "wrong tag", "cancelled", "auth", "lost claim", "lost result", "failed probe", "rollback", "changed offer", "force", "forced stale", "forced staging failure", "forced lost claim", "forced lost result", "forced rollback", "forced failed probe", "forced automatic"} {
		t.Run(scenario, func(t *testing.T) {
			forced := strings.HasPrefix(scenario, "force")
			scenario = strings.TrimPrefix(scenario, "forced ")
			ctx := t.Context()
			root := t.TempDir()
			r := RunFlow{Env: &Env{StateRoot: root}}
			if err := os.MkdirAll(r.Env.SandboxDir("dev"), 0700); err != nil {
				t.Fatal(err)
			}
			j, err := r.readJournal("dev")
			if err != nil {
				t.Fatal(err)
			}
			release := state.HarnessRelease{Tag: "v2.0.0", SHA256: strings.Repeat("a", 64)}
			answer := daemonStatus{HostID: "host", Mode: "asb", Phase: "idle", InstalledTag: "v1.0.0"}
			c := daemonCoordinator{j: j, now: time.Now(), installed: state.HarnessBundle{HostID: "host", Release: &state.HarnessRelease{Tag: answer.InstalledTag}}}
			var switches, claims, checks, pickups int
			var result string
			request := func() {
				answer.Phase = "pending"
				answer.RequestID = "paired"
				answer.Transaction = txID
				if forced {
					answer.Forced = true
					answer.AutoUpdateWhenIdle = true
					answer.Automatic = scenario == "automatic"
					answer.Phase = "deferred"
					j.DeferredTransaction, j.DeferredUntil = txID, c.now.Add(5*time.Minute)
				}
				if scenario == "auto" || scenario == "cancelled" {
					answer.Automatic = true
					answer.AutoUpdateWhenIdle = scenario == "auto"
					answer.RequestID = txID
				}
			}
			c.call = func(ctx context.Context, msg hostMessage) (daemonStatus, error) {
				if msg.HostID != "host" {
					t.Fatal("identity")
				}
				switch msg.Action {
				case "poll":
				case "publish", "apply":
					if string(msg.Feed) != `{"tag":"v2.0.0"}` {
						t.Fatal(msg)
					}
					answer.OfferedTag, answer.SHA256, answer.CheckedAt = release.Tag, release.SHA256, c.now.UnixMilli()
					if msg.Action == "apply" {
						request()
					}
				case "check-failed":
					result = "auth"
				case "staging":
					if !forced || msg.Transaction != txID || msg.Tag != release.Tag || c.j.DeferredTransaction != "" || !c.j.DeferredUntil.IsZero() {
						t.Fatal("unexpected pickup", msg)
					}
					pickups++
					answer.Phase = "pending"
				case "claim":
					claims++
					if msg.Transaction != txID || msg.Tag != release.Tag {
						t.Fatal(msg)
					}
					if scenario == "busy" || scenario == "unknown" {
						answer.Phase = "deferred"
						return daemonStatus{}, errConflict
					}
					answer.Phase = "switching"
					if scenario == "lost claim" {
						return daemonStatus{}, errors.New("SSH interrupted")
					}
				case "result":
					if msg.Transaction != txID || msg.Tag != answer.OfferedTag {
						t.Fatal(msg)
					}
					if scenario == "lost result" && result == "" {
						result = "lost"
						return daemonStatus{}, errors.New("interrupted")
					}
					if msg.Result == "failed" {
						want := ""
						if forced {
							want = "selection"
							if scenario == "staging failure" {
								want = "stage"
							}
						}
						if msg.Failure != want {
							t.Fatalf("failure category = %q, want %q", msg.Failure, want)
						}
					}
					result = msg.Result
					if result != "recovery-required" {
						answer.Phase = "idle"
					}
				default:
					t.Fatal(msg)
				}
				return answer, nil
			}
			c.resolve = func(ctx context.Context, tag string) (*harnesses.Offer, error) {
				checks++
				if tag != "" && tag != release.Tag {
					t.Fatal("untrusted input", tag)
				}
				if scenario == "auth" {
					return nil, errors.New("GitHub access failed")
				}
				rel := release
				if scenario == "changed offer" && tag != "" {
					rel.SourceCommit = "changed"
				}
				return &harnesses.Offer{Release: rel, Feed: json.RawMessage(`{"tag":"v2.0.0"}`)}, nil
			}
			c.deploy = func(ctx context.Context, o *harnesses.Offer, claim func(context.Context, state.HarnessRelease) error) error {
				if forced && pickups != 1 {
					t.Fatal("no staging acknowledgement")
				}
				if scenario == "staging failure" {
					return errors.New("fixture: archive rejected")
				}
				if err := claim(ctx, o.Release); err != nil {
					return err
				}
				switches++
				if scenario == "rollback" {
					return errors.New("previous service restored")
				}
				answer.InstalledTag = o.Release.Tag
				return nil
			}
			c.verify = func(ctx context.Context, s daemonStatus) (string, error) {
				if scenario == "failed probe" {
					return "", errors.New("verification failed")
				}
				if scenario == "rollback" {
					return "rolled-back", nil
				}
				if answer.InstalledTag == release.Tag {
					return "ready", nil
				}
				return "interrupted", nil
			}
			_, err = c.service(ctx, scenario == "cli")
			if scenario == "auth" {
				if err == nil || result != "auth" {
					t.Fatal(err, result)
				}
				_, _ = c.service(ctx, false)
				if checks != 1 {
					t.Fatal("auth retry loop")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if scenario != "cli" {
				if switches != 0 || claims != 0 {
					t.Fatal("installed without request")
				}
				request()
				switch scenario {
				case "stale":
					c.now = c.now.Add(25 * time.Hour)
				case "wrong digest":
					answer.SHA256 = "other"
				case "wrong tag":
					answer.OfferedTag = "v9.0.0"
				case "wrong host":
					answer.HostID = "other"
				}
				_, err = c.service(ctx, false)
			}
			// Reload only durable host state, as on reboot.
			restart := func() {
				journal, e := r.readJournal("dev")
				if e != nil {
					t.Fatal(e)
				}
				c.j = journal
				if answer.InstalledTag == release.Tag {
					c.installed.Release = &release
				}
			}
			switch scenario {
			case "busy", "unknown":
				if err != nil || answer.Phase != "deferred" || switches != 0 || c.j.Transaction != "" {
					t.Fatal(err, answer)
				}
				restart()
				if _, err := c.service(ctx, false); err != nil || claims != 1 {
					t.Fatal("repeated busy deployment", err, claims)
				}
			case "staging failure", "automatic", "wrong host", "stale", "wrong digest", "wrong tag", "changed offer", "cancelled":
				if err == nil || switches != 0 || claims != 0 || scenario != "wrong host" && result != "failed" {
					t.Fatal(err, result)
				}
			case "lost claim", "lost result":
				if err == nil {
					t.Fatal("lost reply accepted")
				}
				restart()
				if _, err := c.service(ctx, false); err != nil {
					t.Fatal(err)
				}
				if claims != 1 || scenario == "lost claim" && (result != "interrupted" || switches != 0) || scenario == "lost result" && (result != "ready" || switches != 1) {
					t.Fatal(result, switches, claims)
				}
			case "failed probe":
				if err == nil || result != "recovery-required" || c.j.Transaction != txID {
					t.Fatal(err, result)
				}
				restart()
				_, _ = c.service(ctx, false)
				if switches != 1 || claims != 1 {
					t.Fatal("repeated switch")
				}
			case "rollback":
				if err == nil || result != "rolled-back" {
					t.Fatal(err, result)
				}
			default:
				if err != nil || result != "ready" || switches != 1 {
					t.Fatal(err, result, switches)
				}
				restart()
				answer.OfferedTag = ""
				if _, err := c.service(ctx, false); err != nil || switches != 1 {
					t.Fatal(err, switches)
				}
			}
		})
	}
}

func TestDaemonScheduleBindingAndLock(t *testing.T) {
	root := t.TempDir()
	r := RunFlow{Env: &Env{StateRoot: root}}
	rel := state.HarnessRelease{Repository: "nathanw-io/agent-orchestrator", Target: harnesses.DaemonTarget, SHA256: strings.Repeat("a", 64), Tag: "v1.0.0"}
	b := state.HarnessBundle{UpdateMode: "asb", HostID: "host", Release: &rel, Current: "/home/agent/ao/releases/fork-" + rel.SHA256, SHA256: rel.SHA256, ExecutableSHA256: strings.Repeat("b", 64)}
	st := &state.State{ID: "dev", SchemaVersion: state.SchemaVersion, VMS: &state.VMS{Sandbox: state.VMRef{Name: "vm"}}, Harnesses: map[string]string{orchestrator: "vm"}, HarnessBundles: map[string]state.HarnessBundle{orchestrator: b}}
	m := &harnesses.Manifest{Name: orchestrator, HostSchedule: true, Env: map[string]string{"AO_DAEMON_UPDATE_MODE": "asb", "AO_DATA_DIR": "/data/ao"}, Bundle: &harnesses.BundleSpec{Root: "/home/agent/ao"}, Release: &harnesses.ReleaseSource{Policy: "stable", Repository: rel.Repository, Target: rel.Target}}
	binding, err := daemonBinding("dev", st, m)
	if err != nil {
		t.Fatal(err)
	}
	if err := state.NewStore(r.Env.SandboxDir("dev")).Save(st); err != nil {
		t.Fatal(err)
	}
	unlock, err := r.lockHarness(t.Context(), "dev")
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	status, err := r.DaemonSchedule(t.Context(), "dev", "tick", binding)
	if err != nil || status != "Deployment in progress" {
		t.Fatal(status, err)
	}
	if _, err := r.DaemonSchedule(t.Context(), "gone", "tick", binding); err == nil {
		t.Fatal("deleted VM")
	}
	if _, err := os.Stat(filepath.Join(root, "sandboxes", "gone")); !os.IsNotExist(err) {
		t.Fatal("recreated deleted sandbox")
	}
	st.VMS.Sandbox.Name = "other"
	if _, err := daemonBinding("dev", st, m); err == nil {
		t.Fatal("stale stamp")
	}
	st.Harnesses[orchestrator] = "other"
	next, err := daemonBinding("dev", st, m)
	if err != nil || next == binding {
		t.Fatal("old task adopted replacement VM")
	}
	m.Release.Policy = "exact"
	if _, err := daemonBinding("dev", st, m); err == nil {
		t.Fatal("exact pin")
	}
	m.Release.Policy = "stable"
	b.Release = nil
	st.HarnessBundles[orchestrator] = b
	if _, err := daemonBinding("dev", st, m); err == nil {
		t.Fatal("source pin")
	}
}

type stoppedSandbox struct{ virt.Provider }

func (stoppedSandbox) SnapshotVMs(context.Context, []string) (map[string]virt.VMInfo, error) {
	return map[string]virt.VMInfo{"vm": {Found: true, State: virt.StateStopped}}, nil
}

func TestDaemonScheduleStoppedVM(t *testing.T) {
	flow := RunFlow{Env: &Env{StateRoot: t.TempDir(), testProvider: stoppedSandbox{}}}
	st := &state.State{VMS: &state.VMS{Sandbox: state.VMRef{Name: "vm"}}}
	j := &daemonJournal{file: filepath.Join(flow.Env.StateRoot, "journal")}
	status, err := flow.serviceDaemon(t.Context(), st, nil, j, false, nil)
	if err != nil || status != "Sandbox stopped" {
		t.Fatal(status, err)
	}
}

func TestBulkPreservesDeferredPairedRequest(t *testing.T) {
	now := time.Now()
	frozen := state.HarnessRelease{Tag: "v1.1.0", SHA256: strings.Repeat("a", 64)}
	confirmed := state.HarnessRelease{Tag: "v1.2.0", SHA256: strings.Repeat("b", 64)}
	j := &daemonJournal{Offer: &frozen, Checked: now, PublishedAt: now.UnixMilli(), DeferredTransaction: txID, DeferredUntil: now.Add(time.Minute)}
	before := *j
	c := daemonCoordinator{expected: &confirmed, now: now, j: j, installed: state.HarnessBundle{HostID: "host", Release: &state.HarnessRelease{Tag: "v1.0.0"}}}
	c.call = func(ctx context.Context, msg hostMessage) (daemonStatus, error) {
		if msg.Action != "poll" {
			t.Errorf("unexpected daemon message: %+v", msg)
		}
		return daemonStatus{HostID: "host", Mode: "asb", Phase: "deferred", InstalledTag: "v1.0.0", RequestID: "paired", Transaction: txID, OfferedTag: frozen.Tag, SHA256: frozen.SHA256, CheckedAt: j.PublishedAt}, nil
	}
	c.resolve = func(context.Context, string) (*harnesses.Offer, error) {
		t.Fatal("tried to resolve a different paired request")
		return nil, nil
	}
	c.deploy = func(context.Context, *harnesses.Offer, func(context.Context, state.HarnessRelease) error) error {
		t.Fatal("deployed a different paired request")
		return nil
	}
	if _, err := c.service(t.Context(), true); !errors.Is(err, errConflict) || *j != before {
		t.Fatalf("expected a bulk conflict without changing the paired request, got %v, journal %+v", err, j)
	}
}

func TestScheduledDiscoveryAndQueuedChecks(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(100000, 0)
	j := &daemonJournal{file: filepath.Join(t.TempDir(), "journal")}
	status := daemonStatus{HostID: "host", Mode: "asb", Phase: "idle", InstalledTag: "v1.0.0"}
	c := daemonCoordinator{now: now, j: j, installed: state.HarnessBundle{HostID: "host", Release: &state.HarnessRelease{Tag: status.InstalledTag}}}
	checks := 0
	c.resolve = func(_ context.Context, tag string) (*harnesses.Offer, error) {
		if tag != "" {
			t.Fatal("unexpected staging", tag)
		}
		checks++
		if checks == 4 {
			return nil, errors.New("offline")
		}
		return &harnesses.Offer{Release: state.HarnessRelease{Tag: "v2.0.0", SHA256: "digest"}}, nil
	}
	c.call = func(_ context.Context, msg hostMessage) (daemonStatus, error) {
		switch msg.Action {
		case "poll":
		case "publish":
			status.CheckState = "idle"
			status.CheckedAt = c.now.UnixMilli()
			status.OfferedTag, status.SHA256 = "v2.0.0", "digest"
		case "check-failed":
			status.CheckState = "idle"
			status.OfferedTag, status.SHA256 = "", ""
		default:
			t.Fatalf("check attempted %s", msg.Action)
		}
		return status, nil
	}
	run := func(elapsed time.Duration, want int, fail bool) {
		t.Helper()
		c.now = now.Add(elapsed)
		if _, err := c.service(ctx, false); (err != nil) != fail || checks != want {
			t.Fatalf("at %s: checks=%d, err=%v", elapsed, checks, err)
		}
	}
	run(0, 1, false)
	run(30*time.Minute-time.Millisecond, 1, false)
	run(30*time.Minute, 2, false)
	status.CheckState = "queued"
	run(31*time.Minute, 3, false)
	run(32*time.Minute, 3, false)
	status.CheckState = "queued"
	run(33*time.Minute, 4, true)
	if !j.Checked.Equal(now.Add(31*time.Minute)) || !j.RetryAfter.Equal(now.Add(48*time.Minute)) {
		t.Fatal("failure changed last success or retry deadline")
	}
	run(34*time.Minute, 4, false)
	status.CheckState = "queued"
	run(35*time.Minute, 5, false)
	run(36*time.Minute, 5, false)
	if !j.RetryAfter.IsZero() || j.Transaction != "" {
		t.Fatal("unexpected retry or transaction")
	}
}
