package app

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"asb/internal/harnesses"
	"asb/internal/state"
)

func TestDaemonPolicyTransition(t *testing.T) {
	for _, tc := range []struct {
		applied, policy, tag, action string
		managed                      bool
	}{
		{"pinned", "stable", "v2.0.0", "update", false},
		{"pinned", "stable", "v1.0.0", "reconfigure", false},
		{"asb", "exact", "v1.0.0", "reconfigure", false},
		{"asb", "stable", "v1.0.0", "current", true},
		{"pinned", "exact", "v1.0.0", "current", false},
	} {
		t.Run(tc.applied+"-"+tc.policy+"-"+tc.tag, func(t *testing.T) {
			m := &harnesses.Manifest{Name: orchestrator, HostSchedule: true, Release: &harnesses.ReleaseSource{Policy: tc.policy}, Env: map[string]string{"AO_DAEMON_UPDATE_MODE": "asb"}}
			b := state.HarnessBundle{Current: "/release", Release: &state.HarnessRelease{Tag: "v1.0.0"}, UpdateMode: tc.applied}
			st := &state.State{VMS: &state.VMS{Sandbox: state.VMRef{Name: "vm"}}, Harnesses: map[string]string{orchestrator: "vm"}, HarnessBundles: map[string]state.HarnessBundle{orchestrator: b}}
			if got := managedDaemon(m, b); got != tc.managed {
				t.Errorf("protocol eligibility = %v, want %v", got, tc.managed)
			}
			plan, err := selectHarnessDeployment(st, m, &harnesses.Offer{Release: state.HarnessRelease{Tag: tc.tag}})
			if err != nil || plan.Action != tc.action {
				t.Fatalf("action = %q, want %q: %v", plan.Action, tc.action, err)
			}
		})
	}
}

func TestDaemonRetryAfterSuccessfulPublication(t *testing.T) {
	ctx := t.Context()
	j := &daemonJournal{file: filepath.Join(t.TempDir(), "journal")}
	now := time.Now()
	status := daemonStatus{HostID: "host", Mode: "asb", Phase: "idle", InstalledTag: "v1.0.0"}
	c := daemonCoordinator{now: now, j: j, installed: state.HarnessBundle{HostID: "host", Release: &state.HarnessRelease{Tag: status.InstalledTag}}}
	checks := 0
	c.resolve = func(context.Context, string) (*harnesses.Offer, error) {
		checks++
		if checks == 2 {
			return nil, errors.New("GitHub offline")
		}
		return &harnesses.Offer{Release: state.HarnessRelease{Tag: "v2.0.0", SHA256: "digest"}}, nil
	}
	c.call = func(_ context.Context, m hostMessage) (daemonStatus, error) {
		switch m.Action {
		case "publish":
			status.CheckedAt = c.now.UnixMilli()
			status.OfferedTag, status.SHA256 = "v2.0.0", "digest"
		case "check-failed":
			status.OfferedTag, status.SHA256 = "", ""
		case "poll":
		default:
			t.Fatalf("unexpected action %s", m.Action)
		}
		return status, nil
	}
	if _, err := c.service(ctx, false); err != nil {
		t.Fatal(err)
	}
	c.now = now.Add(time.Minute)
	if _, err := c.service(ctx, true); err == nil {
		t.Fatal("failed CLI check reported success")
	}
	c.now = now.Add(16*time.Minute - time.Second)
	if _, err := c.service(ctx, false); err != nil || checks != 2 {
		t.Fatal(err, checks)
	}
	c.now = now.Add(16 * time.Minute)
	if _, err := c.service(ctx, false); err != nil || checks != 3 || status.OfferedTag == "" || !j.RetryAfter.IsZero() {
		t.Fatal("due retry skipped", err, checks, status, j.RetryAfter)
	}
	if _, err := c.service(ctx, false); err != nil || checks != 3 {
		t.Fatal("successful retry not cached", err, checks)
	}
}

func TestDaemonInterruptedRollback(t *testing.T) {
	for _, scenario := range []string{"original", "incompatible", "failed verification", "candidate"} {
		t.Run(scenario, func(t *testing.T) {
			store := state.NewStore(t.TempDir())
			original := state.HarnessBundle{Current: "old", Release: &state.HarnessRelease{Tag: "v1.0.0", Schema: "schema"}, HostID: "host", ExecutableSHA256: "old-digest", Compatibility: "schema", Backup: "earlier-backup"}
			candidate := nextReceipt(original, state.HarnessBundle{Current: "new", Release: &state.HarnessRelease{Tag: "v2.0.0", Schema: "schema", SHA256: "archive-digest"}, Compatibility: "schema", Backup: "verified-backup", ExecutableSHA256: "new-digest"})
			if scenario == "incompatible" {
				candidate.Compatibility = "migrated"
				candidate.Release.Schema = "migrated"
			}
			st := &state.State{ID: "dev", SchemaVersion: state.SchemaVersion, VMS: &state.VMS{Sandbox: state.VMRef{Name: "vm"}}, HarnessBundles: map[string]state.HarnessBundle{orchestrator: original}, HarnessPending: map[string]state.HarnessBundle{orchestrator: candidate}}
			if err := store.Save(st); err != nil {
				t.Fatal(err)
			}
			st, err := store.Load()
			if err != nil {
				t.Fatal(err)
			}
			running, want := original, "rolled-back"
			if scenario == "candidate" {
				running, want = candidate, "ready"
			}
			j := &daemonJournal{file: filepath.Join(t.TempDir(), "journal"), Transaction: txID, Claimed: true, Offer: candidate.Release}
			c := daemonCoordinator{installed: original, j: j}
			verified := false
			var reported string
			c.call = func(ctx context.Context, msg hostMessage) (daemonStatus, error) {
				switch msg.Action {
				case "poll":
				case "result":
					if msg.Transaction != txID || msg.Tag != candidate.Release.Tag {
						t.Fatal(msg)
					}
					reported = msg.Result
					durable, err := store.Load()
					if err != nil {
						t.Fatal(err)
					}
					_, pending := durable.HarnessPending[orchestrator]
					if pending != (reported == "recovery-required") {
						t.Fatal("reported before saving recovery outcome")
					}
				default:
					t.Fatal("unexpected action during recovery", msg.Action)
				}
				return daemonStatus{Mode: "asb", HostID: original.HostID, Phase: "switching", Transaction: txID, InstalledTag: running.Release.Tag, OfferedTag: candidate.Release.Tag, SHA256: candidate.Release.SHA256}, nil
			}
			c.verify = func(ctx context.Context, s daemonStatus) (string, error) {
				return reconcileDaemonReceipt(st, original, *candidate.Release, s, store, func(tx *harnessBundleTransaction) error {
					if tx.Receipt.Current != running.Current || tx.Receipt.ExecutableSHA256 != running.ExecutableSHA256 || !tx.Changed || tx.Receipt.Backup != candidate.Backup || tx.Original.HostID != original.HostID {
						return errors.New("wrong running release or backup")
					}
					if scenario == "failed verification" {
						return errors.New("pairing mismatch")
					}
					verified = true
					return nil
				})
			}
			result, err := c.service(t.Context(), false)
			saved, e := store.Load()
			if e != nil {
				t.Fatal(e)
			}
			_, pending := saved.HarnessPending[orchestrator]
			installed := saved.HarnessBundles[orchestrator]
			if scenario == "incompatible" || scenario == "failed verification" {
				if err == nil || !pending || installed.Current != original.Current || reported != "recovery-required" || j.Transaction != txID {
					t.Fatal("unsafe rollback accepted", result, err)
				}
				return
			}
			if err != nil || !verified || result != want || reported != want || j.Transaction != "" || pending || installed.Current != running.Current || installed.Backup != running.Backup {
				t.Fatalf("result=%s, pending=%t, installed=%+v: %v", result, pending, installed, err)
			}
		})
	}
}
